package state

import (
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestAuthorizeTransitionsAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	start := time.Date(2026, 7, 17, 10, 0, 0, 123456789, time.FixedZone("other", 3600))
	now := start
	s := openTestStore(t, path, 30*time.Minute, &now)

	first, err := s.Authorize("alice", "openai", netip.MustParseAddr("::ffff:192.0.2.1"))
	if err != nil || !first.Allowed {
		t.Fatalf("first authorize = %+v, %v", first, err)
	}
	doc := readDocument(t, path)
	got := doc.Bindings["alice"]["openai"]
	wantDeadline := start.UTC().Add(30 * time.Minute).Format(time.RFC3339Nano)
	if got.IP != "192.0.2.1" || got.LockedUntil != wantDeadline {
		t.Fatalf("persisted binding = %+v, want canonical IP and deadline %q", got, wantDeadline)
	}

	writes := 0
	realPersist := s.persist
	s.persist = func(path string, bindings map[string]map[string]binding, fs filesystemOps) persistOutcome {
		writes++
		return realPersist(path, bindings, fs)
	}
	now = start.Add(29 * time.Minute)
	same, err := s.Authorize("alice", "openai", netip.MustParseAddr("192.0.2.1"))
	if err != nil || !same.Allowed || writes != 0 {
		t.Fatalf("same authorize = %+v, %v, writes=%d", same, err, writes)
	}
	if after := readDocument(t, path).Bindings["alice"]["openai"].LockedUntil; after != wantDeadline {
		t.Fatalf("same-IP renewed deadline to %q", after)
	}

	now = start.Add(29*time.Minute + 59*time.Second + time.Nanosecond)
	locked, err := s.Authorize("alice", "openai", netip.MustParseAddr("192.0.2.2"))
	if err != nil || locked.Allowed || !locked.Locked || locked.RetryAfterSeconds != 1 || writes != 0 {
		t.Fatalf("locked authorize = %+v, %v, writes=%d", locked, err, writes)
	}

	now = start.Add(30 * time.Minute)
	rebound, err := s.Authorize("alice", "openai", netip.MustParseAddr("192.0.2.2"))
	if err != nil || !rebound.Allowed || writes != 1 {
		t.Fatalf("rebind authorize = %+v, %v, writes=%d", rebound, err, writes)
	}

	reopened := openTestStore(t, path, 30*time.Minute, &now)
	conflict, err := reopened.Authorize("alice", "openai", netip.MustParseAddr("192.0.2.3"))
	if err != nil || conflict.Allowed || !conflict.Locked || conflict.RetryAfterSeconds != 1800 {
		t.Fatalf("reopened conflict = %+v, %v", conflict, err)
	}
}

func TestOpenMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "state.json")
	s, err := Open(path, time.Minute)
	if err != nil || s == nil {
		t.Fatalf("Open missing = %v, %v", s, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing state unexpectedly created: %v", err)
	}
}

func TestOpenRejectsInvalidState(t *testing.T) {
	tests := map[string]string{
		"malformed":             `{`,
		"trailing":              `{"version":1,"bindings":{}} true`,
		"duplicate version":     `{"version":1,"version":1,"bindings":{}}`,
		"duplicate bindings":    `{"version":1,"bindings":{},"bindings":{}}`,
		"missing version":       `{"bindings":{}}`,
		"missing bindings":      `{"version":1}`,
		"null bindings":         `{"version":1,"bindings":null}`,
		"unsupported version":   `{"version":2,"bindings":{}}`,
		"unknown field":         `{"version":1,"bindings":{},"extra":true}`,
		"top field casing":      `{"Version":1,"bindings":{}}`,
		"empty account":         `{"version":1,"bindings":{"":{"p":{"ip":"192.0.2.1","locked_until":"2026-07-17T00:00:00Z"}}}}`,
		"null proxies":          `{"version":1,"bindings":{"a":null}}`,
		"empty proxy":           `{"version":1,"bindings":{"a":{"":{"ip":"192.0.2.1","locked_until":"2026-07-17T00:00:00Z"}}}}`,
		"duplicate account":     `{"version":1,"bindings":{"a":{},"a":{}}}`,
		"duplicate proxy":       `{"version":1,"bindings":{"a":{"p":{"ip":"192.0.2.1","locked_until":"2026-07-17T00:00:00Z"},"p":{"ip":"192.0.2.2","locked_until":"2026-07-17T00:00:00Z"}}}}`,
		"invalid IP":            `{"version":1,"bindings":{"a":{"p":{"ip":"bad","locked_until":"2026-07-17T00:00:00Z"}}}}`,
		"noncanonical IP":       `{"version":1,"bindings":{"a":{"p":{"ip":"::ffff:192.0.2.1","locked_until":"2026-07-17T00:00:00Z"}}}}`,
		"invalid timestamp":     `{"version":1,"bindings":{"a":{"p":{"ip":"192.0.2.1","locked_until":"later"}}}}`,
		"timestamp offset":      `{"version":1,"bindings":{"a":{"p":{"ip":"192.0.2.1","locked_until":"2026-07-17T01:00:00+01:00"}}}}`,
		"timestamp UTC offset":  `{"version":1,"bindings":{"a":{"p":{"ip":"192.0.2.1","locked_until":"2026-07-17T00:00:00+00:00"}}}}`,
		"timestamp fraction":    `{"version":1,"bindings":{"a":{"p":{"ip":"192.0.2.1","locked_until":"2026-07-17T00:00:00.000Z"}}}}`,
		"duplicate IP":          `{"version":1,"bindings":{"a":{"p":{"ip":"192.0.2.1","ip":"192.0.2.2","locked_until":"2026-07-17T00:00:00Z"}}}}`,
		"duplicate deadline":    `{"version":1,"bindings":{"a":{"p":{"ip":"192.0.2.1","locked_until":"2026-07-17T00:00:00Z","locked_until":"2026-07-17T00:01:00Z"}}}}`,
		"binding field casing":  `{"version":1,"bindings":{"a":{"p":{"IP":"192.0.2.1","locked_until":"2026-07-17T00:00:00Z"}}}}`,
		"binding unknown field": `{"version":1,"bindings":{"a":{"p":{"ip":"192.0.2.1","locked_until":"2026-07-17T00:00:00Z","extra":true}}}}`,
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(path, time.Minute); err == nil {
				t.Fatal("Open succeeded for invalid state")
			}
		})
	}
}

func TestReopenActiveAndExpiredBindings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	start := time.Date(2026, 7, 17, 12, 0, 0, 123456789, time.UTC)
	now := start
	s := openTestStore(t, path, 30*time.Minute, &now)
	if decision, err := s.Authorize("a", "p", netip.MustParseAddr("192.0.2.1")); err != nil || !decision.Allowed {
		t.Fatalf("initial bind = %+v, %v", decision, err)
	}

	now = start.Add(10 * time.Minute)
	active := openTestStore(t, path, 30*time.Minute, &now)
	decision, err := active.Authorize("a", "p", netip.MustParseAddr("192.0.2.2"))
	if err != nil || !decision.Locked || decision.RetryAfterSeconds != 1200 {
		t.Fatalf("active restart conflict = %+v, %v", decision, err)
	}

	now = start.Add(31 * time.Minute)
	expired := openTestStore(t, path, 30*time.Minute, &now)
	writes := 0
	realPersist := expired.persist
	expired.persist = func(path string, bindings map[string]map[string]binding, fs filesystemOps) persistOutcome {
		writes++
		return realPersist(path, bindings, fs)
	}
	same, err := expired.Authorize("a", "p", netip.MustParseAddr("192.0.2.1"))
	if err != nil || !same.Allowed || writes != 0 {
		t.Fatalf("expired same-IP restart = %+v, %v, writes=%d", same, err, writes)
	}
	if got := readDocument(t, path).Bindings["a"]["p"].LockedUntil; got != start.Add(30*time.Minute).Format(time.RFC3339Nano) {
		t.Fatalf("expired same-IP renewed deadline to %q", got)
	}

	rebound, err := expired.Authorize("a", "p", netip.MustParseAddr("192.0.2.2"))
	if err != nil || !rebound.Allowed || writes != 1 {
		t.Fatalf("expired restart rebind = %+v, %v, writes=%d", rebound, err, writes)
	}
	wantDeadline := now.Add(30 * time.Minute).Format(time.RFC3339Nano)
	if got := readDocument(t, path).Bindings["a"]["p"].LockedUntil; got != wantDeadline {
		t.Fatalf("restart rebind deadline = %q, want %q", got, wantDeadline)
	}
	if _, err := Open(path, 30*time.Minute); err != nil {
		t.Fatalf("reopen writer timestamp: %v", err)
	}
}

func TestValidation(t *testing.T) {
	if _, err := Open("", time.Minute); err == nil {
		t.Fatal("Open accepted empty path")
	}
	if _, err := Open(filepath.Join(t.TempDir(), "state.json"), 0); err == nil {
		t.Fatal("Open accepted non-positive duration")
	}
	now := time.Now()
	s := openTestStore(t, filepath.Join(t.TempDir(), "state.json"), time.Minute, &now)
	tests := []struct {
		account string
		proxy   string
		ip      netip.Addr
	}{
		{"", "p", netip.MustParseAddr("192.0.2.1")},
		{"a", "", netip.MustParseAddr("192.0.2.1")},
		{"a", "p", netip.Addr{}},
		{"a", "p", netip.MustParseAddr("fe80::1%eth0")},
	}
	for _, tc := range tests {
		if decision, err := s.Authorize(tc.account, tc.proxy, tc.ip); err == nil || decision.Allowed {
			t.Fatalf("Authorize(%q, %q, %v) = %+v, %v", tc.account, tc.proxy, tc.ip, decision, err)
		}
	}
}

func TestPersistenceFailureLeavesMemoryAndDiskUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	now := time.Date(2026, 7, 17, 0, 0, 0, 0, time.UTC)
	s := openTestStore(t, path, time.Minute, &now)
	if _, err := s.Authorize("a", "p", netip.MustParseAddr("192.0.2.1")); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	s.persist = func(string, map[string]map[string]binding, filesystemOps) persistOutcome {
		return persistOutcome{err: errors.New("injected failure")}
	}
	if decision, err := s.Authorize("a", "p", netip.MustParseAddr("192.0.2.2")); err == nil || decision.Allowed {
		t.Fatalf("failed persistence authorize = %+v, %v", decision, err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("disk state changed after persistence failure")
	}
	allowed, err := s.Authorize("a", "p", netip.MustParseAddr("192.0.2.1"))
	if err != nil || !allowed.Allowed {
		t.Fatalf("memory state changed after persistence failure: %+v, %v", allowed, err)
	}
}

func TestPersistenceStageOutcomes(t *testing.T) {
	injected := errors.New("injected failure")
	precommit := map[string]func(*filesystemOps){
		"create": func(fs *filesystemOps) {
			fs.createTemp = func(string, string) (*os.File, error) { return nil, injected }
		},
		"chmod": func(fs *filesystemOps) {
			fs.chmod = func(*os.File, os.FileMode) error { return injected }
		},
		"encode": func(fs *filesystemOps) {
			fs.encode = func(io.Writer, diskDocument) error { return injected }
		},
		"sync file": func(fs *filesystemOps) {
			fs.syncFile = func(*os.File) error { return injected }
		},
		"close file": func(fs *filesystemOps) {
			fs.closeFile = func(file *os.File) error {
				if err := file.Close(); err != nil {
					return err
				}
				return injected
			}
		},
		"rename": func(fs *filesystemOps) {
			fs.rename = func(string, string) error { return injected }
		},
	}
	for name, inject := range precommit {
		t.Run(name, func(t *testing.T) {
			s, path, now, oldDisk := preparedExpiredStore(t)
			inject(&s.fs)
			decision, err := s.Authorize("a", "p", netip.MustParseAddr("192.0.2.2"))
			if err == nil || decision.Allowed || decision.Locked {
				t.Fatalf("precommit decision = %+v, %v", decision, err)
			}
			assertFileEquals(t, path, oldDisk)
			assertNoTemps(t, filepath.Dir(path))
			old, err := s.Authorize("a", "p", netip.MustParseAddr("192.0.2.1"))
			if err != nil || !old.Allowed {
				t.Fatalf("old in-memory binding after precommit failure at %v = %+v, %v", *now, old, err)
			}
		})
	}

	postcommit := map[string]func(*filesystemOps){
		"open directory": func(fs *filesystemOps) {
			fs.openDir = func(string) (*os.File, error) { return nil, injected }
		},
		"sync directory": func(fs *filesystemOps) {
			fs.syncDir = func(*os.File) error { return injected }
		},
		"close directory": func(fs *filesystemOps) {
			fs.closeDir = func(dir *os.File) error {
				if err := dir.Close(); err != nil {
					return err
				}
				return injected
			}
		},
	}
	for name, inject := range postcommit {
		t.Run(name, func(t *testing.T) {
			s, path, _, oldDisk := preparedExpiredStore(t)
			inject(&s.fs)
			decision, err := s.Authorize("a", "p", netip.MustParseAddr("192.0.2.2"))
			if err == nil || decision.Allowed || decision.Locked {
				t.Fatalf("postcommit decision = %+v, %v", decision, err)
			}
			newDisk, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(newDisk) == string(oldDisk) || readDocument(t, path).Bindings["a"]["p"].IP != "192.0.2.2" {
				t.Fatal("postcommit failure did not leave new visible disk state")
			}
			assertNoTemps(t, filepath.Dir(path))
			committed, err := s.Authorize("a", "p", netip.MustParseAddr("192.0.2.2"))
			if err != nil || !committed.Allowed {
				t.Fatalf("new in-memory binding after postcommit failure = %+v, %v", committed, err)
			}
		})
	}
}

func TestUnsupportedDirectorySyncDoesNotFailCommit(t *testing.T) {
	s, path, _, oldDisk := preparedExpiredStore(t)
	s.fs.syncDir = func(*os.File) error { return syscall.EINVAL }
	decision, err := s.Authorize("a", "p", netip.MustParseAddr("192.0.2.2"))
	if err != nil || !decision.Allowed {
		t.Fatalf("unsupported directory sync = %+v, %v", decision, err)
	}
	newDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(newDisk) == string(oldDisk) {
		t.Fatal("successful commit left old disk state")
	}
}

func TestRealFilesystemReplacesExistingDestination(t *testing.T) {
	s, path, _, oldDisk := preparedExpiredStore(t)
	decision, err := s.Authorize("a", "p", netip.MustParseAddr("192.0.2.2"))
	if err != nil || !decision.Allowed {
		t.Fatalf("real replacement = %+v, %v", decision, err)
	}
	newDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(newDisk) == string(oldDisk) || readDocument(t, path).Bindings["a"]["p"].IP != "192.0.2.2" {
		t.Fatal("real replacement did not replace existing destination")
	}
}

func TestConcurrentDistinctIPFirstBindAndExpiredRebind(t *testing.T) {
	for _, expired := range []bool{false, true} {
		name := "first"
		if expired {
			name = "expired"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.json")
			now := time.Date(2026, 7, 17, 0, 0, 0, 0, time.UTC)
			s := openTestStore(t, path, time.Minute, &now)
			if expired {
				if _, err := s.Authorize("a", "p", netip.MustParseAddr("192.0.2.254")); err != nil {
					t.Fatal(err)
				}
				now = now.Add(time.Minute)
			}

			const contenders = 32
			start := make(chan struct{})
			var wg sync.WaitGroup
			type result struct {
				ip       netip.Addr
				decision Decision
				err      error
			}
			results := make(chan result, contenders)
			for i := 1; i <= contenders; i++ {
				ip := netip.AddrFrom4([4]byte{198, 51, 100, byte(i)})
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					decision, err := s.Authorize("a", "p", ip)
					results <- result{ip: ip, decision: decision, err: err}
				}()
			}
			close(start)
			wg.Wait()
			close(results)
			var winner netip.Addr
			for result := range results {
				if result.err != nil {
					t.Error(result.err)
					continue
				}
				if result.decision.Allowed {
					if winner.IsValid() {
						t.Errorf("multiple winners: %v and %v", winner, result.ip)
					}
					winner = result.ip
					continue
				}
				if !result.decision.Locked || result.decision.RetryAfterSeconds != 60 {
					t.Errorf("loser %v = %+v", result.ip, result.decision)
				}
			}
			if !winner.IsValid() {
				t.Fatal("no winner")
			}
			if got := readDocument(t, path).Bindings["a"]["p"].IP; got != winner.String() {
				t.Fatalf("disk winner = %q, want %q", got, winner)
			}
			reopened := openTestStore(t, path, time.Minute, &now)
			if decision, err := reopened.Authorize("a", "p", winner); err != nil || !decision.Allowed {
				t.Fatalf("reopened winner = %+v, %v", decision, err)
			}
		})
	}
}

func preparedExpiredStore(t *testing.T) (*Store, string, *time.Time, []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	now := time.Date(2026, 7, 17, 0, 0, 0, 0, time.UTC)
	s := openTestStore(t, path, time.Minute, &now)
	if _, err := s.Authorize("a", "p", netip.MustParseAddr("192.0.2.1")); err != nil {
		t.Fatal(err)
	}
	oldDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	return s, path, &now, oldDisk
}

func assertFileEquals(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatal("disk state changed before commit")
	}
}

func assertNoTemps(t *testing.T, dir string) {
	t.Helper()
	temps, err := filepath.Glob(filepath.Join(dir, ".state-*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(temps) != 0 {
		t.Fatalf("temporary files remain: %v", temps)
	}
}

func openTestStore(t *testing.T, path string, duration time.Duration, now *time.Time) *Store {
	t.Helper()
	s, err := Open(path, duration)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return *now }
	return s
}

func readDocument(t *testing.T, path string) diskDocument {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc diskDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}
