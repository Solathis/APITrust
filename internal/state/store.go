package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"
)

const formatVersion = 1

type Decision struct {
	Allowed           bool
	Locked            bool
	RetryAfterSeconds int64
}

type binding struct {
	IP          netip.Addr
	LockedUntil time.Time
}

type diskDocument struct {
	Version  int                               `json:"version"`
	Bindings map[string]map[string]diskBinding `json:"bindings"`
}

type diskBinding struct {
	IP          string `json:"ip"`
	LockedUntil string `json:"locked_until"`
}

type Store struct {
	mu       sync.Mutex
	path     string
	duration time.Duration
	bindings map[string]map[string]binding
	now      func() time.Time
	fs       filesystemOps
	persist  func(string, map[string]map[string]binding, filesystemOps) persistOutcome
}

type persistOutcome struct {
	committed bool
	err       error
}

type filesystemOps struct {
	createTemp func(string, string) (*os.File, error)
	chmod      func(*os.File, os.FileMode) error
	encode     func(io.Writer, diskDocument) error
	syncFile   func(*os.File) error
	closeFile  func(*os.File) error
	rename     func(string, string) error
	openDir    func(string) (*os.File, error)
	syncDir    func(*os.File) error
	closeDir   func(*os.File) error
}

var productionFilesystem = filesystemOps{
	createTemp: os.CreateTemp,
	chmod:      func(file *os.File, mode os.FileMode) error { return file.Chmod(mode) },
	encode: func(writer io.Writer, doc diskDocument) error {
		encoder := json.NewEncoder(writer)
		encoder.SetIndent("", "  ")
		return encoder.Encode(doc)
	},
	syncFile:  func(file *os.File) error { return file.Sync() },
	closeFile: func(file *os.File) error { return file.Close() },
	rename:    os.Rename,
	openDir:   os.Open,
	syncDir:   func(dir *os.File) error { return dir.Sync() },
	closeDir:  func(dir *os.File) error { return dir.Close() },
}

func Open(path string, duration time.Duration) (*Store, error) {
	if path == "" {
		return nil, errors.New("state path must not be empty")
	}
	if duration <= 0 {
		return nil, errors.New("lock duration must be positive")
	}

	bindings, err := load(path)
	if err != nil {
		return nil, err
	}

	return &Store{
		path:     path,
		duration: duration,
		bindings: bindings,
		now:      time.Now,
		fs:       productionFilesystem,
		persist:  persist,
	}, nil
}

func (s *Store) Authorize(account, proxy string, ip netip.Addr) (Decision, error) {
	if account == "" {
		return Decision{}, errors.New("account must not be empty")
	}
	if proxy == "" {
		return Decision{}, errors.New("proxy must not be empty")
	}
	if !ip.IsValid() || ip.Zone() != "" {
		return Decision{}, errors.New("IP must be a valid address without a zone")
	}
	ip = ip.Unmap()

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	current, exists := lookup(s.bindings, account, proxy)
	if exists && current.IP == ip {
		return Decision{Allowed: true}, nil
	}
	if exists && now.Before(current.LockedUntil) {
		remaining := current.LockedUntil.Sub(now)
		retrySeconds := int64(remaining / time.Second)
		if remaining%time.Second != 0 {
			retrySeconds++
		}
		return Decision{
			Allowed:           false,
			Locked:            true,
			RetryAfterSeconds: retrySeconds,
		}, nil
	}

	next := cloneBindings(s.bindings)
	if next[account] == nil {
		next[account] = make(map[string]binding)
	}
	next[account][proxy] = binding{IP: ip, LockedUntil: now.Add(s.duration).UTC()}
	outcome := s.persist(s.path, next, s.fs)
	if outcome.committed {
		s.bindings = next
	}
	if outcome.err != nil {
		return Decision{}, fmt.Errorf("persist state: %w", outcome.err)
	}
	return Decision{Allowed: true}, nil
}

func load(path string) (map[string]map[string]binding, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]map[string]binding), nil
	}
	if err != nil {
		return nil, fmt.Errorf("open state: %w", err)
	}
	defer f.Close()

	dec := json.NewDecoder(f)
	doc, err := decodeDocument(dec)
	if err != nil {
		return nil, fmt.Errorf("decode state: %w", err)
	}
	if doc.Version != formatVersion {
		return nil, fmt.Errorf("unsupported state version %d", doc.Version)
	}

	bindings := make(map[string]map[string]binding, len(doc.Bindings))
	for account, proxies := range doc.Bindings {
		bindings[account] = make(map[string]binding, len(proxies))
		for proxy, raw := range proxies {
			ip, err := netip.ParseAddr(raw.IP)
			if err != nil || ip.Zone() != "" {
				return nil, fmt.Errorf("invalid IP for account %q proxy %q", account, proxy)
			}
			ip = ip.Unmap()
			if raw.IP != ip.String() {
				return nil, fmt.Errorf("noncanonical IP for account %q proxy %q", account, proxy)
			}
			lockedUntil, err := time.Parse(time.RFC3339Nano, raw.LockedUntil)
			if err != nil {
				return nil, fmt.Errorf("invalid lock deadline for account %q proxy %q: %w", account, proxy, err)
			}
			if raw.LockedUntil != lockedUntil.UTC().Format(time.RFC3339Nano) {
				return nil, fmt.Errorf("noncanonical lock deadline for account %q proxy %q", account, proxy)
			}
			bindings[account][proxy] = binding{IP: ip, LockedUntil: lockedUntil.UTC()}
		}
	}
	return bindings, nil
}

func decodeDocument(dec *json.Decoder) (diskDocument, error) {
	if err := expectObjectStart(dec, "state"); err != nil {
		return diskDocument{}, err
	}
	var doc diskDocument
	seen := make(map[string]bool, 2)
	for dec.More() {
		name, err := readMemberName(dec)
		if err != nil {
			return diskDocument{}, err
		}
		if seen[name] {
			return diskDocument{}, fmt.Errorf("duplicate state field %q", name)
		}
		seen[name] = true
		switch name {
		case "version":
			if err := dec.Decode(&doc.Version); err != nil {
				return diskDocument{}, fmt.Errorf("decode version: %w", err)
			}
		case "bindings":
			doc.Bindings, err = decodeBindings(dec)
			if err != nil {
				return diskDocument{}, err
			}
		default:
			return diskDocument{}, fmt.Errorf("unknown state field %q", name)
		}
	}
	if err := expectObjectEnd(dec); err != nil {
		return diskDocument{}, err
	}
	if !seen["version"] {
		return diskDocument{}, errors.New("missing state field \"version\"")
	}
	if !seen["bindings"] {
		return diskDocument{}, errors.New("missing state field \"bindings\"")
	}
	if token, err := dec.Token(); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("unexpected trailing token %v", token)
		}
		return diskDocument{}, fmt.Errorf("decode trailing state data: %w", err)
	}
	return doc, nil
}

func decodeBindings(dec *json.Decoder) (map[string]map[string]diskBinding, error) {
	if err := expectObjectStart(dec, "bindings"); err != nil {
		return nil, err
	}
	bindings := make(map[string]map[string]diskBinding)
	for dec.More() {
		account, err := readMemberName(dec)
		if err != nil {
			return nil, err
		}
		if account == "" {
			return nil, errors.New("state contains an empty account ID")
		}
		if _, exists := bindings[account]; exists {
			return nil, fmt.Errorf("duplicate account ID %q", account)
		}
		bindings[account], err = decodeProxies(dec, account)
		if err != nil {
			return nil, err
		}
	}
	if err := expectObjectEnd(dec); err != nil {
		return nil, err
	}
	return bindings, nil
}

func decodeProxies(dec *json.Decoder, account string) (map[string]diskBinding, error) {
	if err := expectObjectStart(dec, "proxies"); err != nil {
		return nil, err
	}
	proxies := make(map[string]diskBinding)
	for dec.More() {
		proxy, err := readMemberName(dec)
		if err != nil {
			return nil, err
		}
		if proxy == "" {
			return nil, errors.New("state contains an empty proxy ID")
		}
		if _, exists := proxies[proxy]; exists {
			return nil, fmt.Errorf("duplicate proxy ID %q for account %q", proxy, account)
		}
		proxies[proxy], err = decodeBinding(dec)
		if err != nil {
			return nil, fmt.Errorf("decode binding for account %q proxy %q: %w", account, proxy, err)
		}
	}
	if err := expectObjectEnd(dec); err != nil {
		return nil, err
	}
	return proxies, nil
}

func decodeBinding(dec *json.Decoder) (diskBinding, error) {
	if err := expectObjectStart(dec, "binding"); err != nil {
		return diskBinding{}, err
	}
	var binding diskBinding
	seen := make(map[string]bool, 2)
	for dec.More() {
		name, err := readMemberName(dec)
		if err != nil {
			return diskBinding{}, err
		}
		if seen[name] {
			return diskBinding{}, fmt.Errorf("duplicate binding field %q", name)
		}
		seen[name] = true
		switch name {
		case "ip":
			err = dec.Decode(&binding.IP)
		case "locked_until":
			err = dec.Decode(&binding.LockedUntil)
		default:
			return diskBinding{}, fmt.Errorf("unknown binding field %q", name)
		}
		if err != nil {
			return diskBinding{}, fmt.Errorf("decode binding field %q: %w", name, err)
		}
	}
	if err := expectObjectEnd(dec); err != nil {
		return diskBinding{}, err
	}
	if !seen["ip"] || !seen["locked_until"] {
		return diskBinding{}, errors.New("binding must contain exactly ip and locked_until")
	}
	return binding, nil
}

func expectObjectStart(dec *json.Decoder, name string) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if delimiter, ok := token.(json.Delim); !ok || delimiter != '{' {
		return fmt.Errorf("%s must be an object", name)
	}
	return nil
}

func expectObjectEnd(dec *json.Decoder) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if delimiter, ok := token.(json.Delim); !ok || delimiter != '}' {
		return errors.New("expected object end")
	}
	return nil
}

func readMemberName(dec *json.Decoder) (string, error) {
	token, err := dec.Token()
	if err != nil {
		return "", err
	}
	name, ok := token.(string)
	if !ok {
		return "", errors.New("object member name must be a string")
	}
	return name, nil
}

func persist(path string, bindings map[string]map[string]binding, fs filesystemOps) persistOutcome {
	doc := diskDocument{Version: formatVersion, Bindings: make(map[string]map[string]diskBinding, len(bindings))}
	for account, proxies := range bindings {
		doc.Bindings[account] = make(map[string]diskBinding, len(proxies))
		for proxy, current := range proxies {
			doc.Bindings[account][proxy] = diskBinding{
				IP:          current.IP.String(),
				LockedUntil: current.LockedUntil.UTC().Format(time.RFC3339Nano),
			}
		}
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return persistOutcome{err: fmt.Errorf("create state directory: %w", err)}
	}
	tmp, err := fs.createTemp(dir, ".state-*.tmp")
	if err != nil {
		return persistOutcome{err: fmt.Errorf("create temporary state: %w", err)}
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	closed := false
	defer func() {
		if !closed {
			_ = fs.closeFile(tmp)
		}
	}()
	if err := fs.chmod(tmp, 0o600); err != nil {
		return persistOutcome{err: fmt.Errorf("set temporary state permissions: %w", err)}
	}
	if err := fs.encode(tmp, doc); err != nil {
		return persistOutcome{err: fmt.Errorf("encode temporary state: %w", err)}
	}
	if err := fs.syncFile(tmp); err != nil {
		return persistOutcome{err: fmt.Errorf("sync temporary state: %w", err)}
	}
	if err := fs.closeFile(tmp); err != nil {
		closed = true
		return persistOutcome{err: fmt.Errorf("close temporary state: %w", err)}
	}
	closed = true
	if err := fs.rename(tmpName, path); err != nil {
		return persistOutcome{err: fmt.Errorf("replace state: %w", err)}
	}

	// Rename is the visible commit point. Errors after it cannot be rolled back.
	d, err := fs.openDir(dir)
	if err != nil {
		return persistOutcome{committed: true, err: fmt.Errorf("open state directory for sync: %w", err)}
	}
	if err := fs.syncDir(d); err != nil && !isUnsupportedDirectorySync(err) {
		_ = fs.closeDir(d)
		return persistOutcome{committed: true, err: fmt.Errorf("sync state directory: %w", err)}
	}
	if err := fs.closeDir(d); err != nil {
		return persistOutcome{committed: true, err: fmt.Errorf("close state directory: %w", err)}
	}
	return persistOutcome{committed: true}
}

func isUnsupportedDirectorySync(err error) bool {
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.ENOTSUP) {
		return true
	}
	if runtime.GOOS == "windows" {
		var errno syscall.Errno
		// os.Open cannot request the Windows directory-handle access needed by
		// FlushFileBuffers, which commonly reports ERROR_ACCESS_DENIED.
		return errors.As(err, &errno) && (errno == 1 || errno == 5 || errno == 6)
	}
	return false
}

func lookup(bindings map[string]map[string]binding, account, proxy string) (binding, bool) {
	proxies := bindings[account]
	if proxies == nil {
		return binding{}, false
	}
	b, ok := proxies[proxy]
	return b, ok
}

func cloneBindings(source map[string]map[string]binding) map[string]map[string]binding {
	clone := make(map[string]map[string]binding, len(source))
	for account, proxies := range source {
		clone[account] = make(map[string]binding, len(proxies))
		for proxy, current := range proxies {
			clone[account][proxy] = current
		}
	}
	return clone
}
