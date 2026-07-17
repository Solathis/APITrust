package clientip

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

func TestResolveTrustAndChainSelection(t *testing.T) {
	resolver := testResolver("10.0.0.0/8", "2001:db8:ffff::/48")
	tests := []struct {
		name    string
		remote  string
		headers http.Header
		want    string
		wantErr bool
	}{
		{"untrusted ignores malformed spoof", "192.0.2.10:1234", http.Header{"Forwarded": {`for="unterminated`}, "X-Forwarded-For": {"bad"}}, "192.0.2.10", false},
		{"trusted Forwarded priority", "10.0.0.3:443", http.Header{"Forwarded": {"for=198.51.100.4;proto=https, for=10.0.0.2"}, "X-Forwarded-For": {"203.0.113.9"}}, "198.51.100.4", false},
		{"one trusted hop", "10.0.0.3:443", http.Header{"X-Forwarded-For": {"198.51.100.4"}}, "198.51.100.4", false},
		{"multiple trusted hops", "10.0.0.3:443", http.Header{"X-Forwarded-For": {"198.51.100.4, 10.0.0.1, 10.0.0.2"}}, "198.51.100.4", false},
		{"nearest untrusted wins", "10.0.0.3:443", http.Header{"X-Forwarded-For": {"198.51.100.4, 203.0.113.8, 10.0.0.2"}}, "203.0.113.8", false},
		{"all hops trusted returns original", "10.0.0.3:443", http.Header{"X-Forwarded-For": {"10.0.0.1, 10.0.0.2"}}, "10.0.0.1", false},
		{"XFF multiple lines", "10.0.0.3:443", http.Header{"X-Forwarded-For": {"198.51.100.4", "10.0.0.1, 10.0.0.2"}}, "198.51.100.4", false},
		{"quoted Forwarded IPv6 and ports", "[2001:db8:ffff::3]:443", http.Header{"Forwarded": {`for="[2001:db8::4]:8443", for="[2001:db8:ffff::2]:443"`}}, "2001:db8::4", false},
		{"Forwarded quoted IPv4 port", "10.0.0.3:443", http.Header{"Forwarded": {`for="198.51.100.4:8080", for=10.0.0.2`}}, "198.51.100.4", false},
		{"Forwarded quoted escape", "10.0.0.3:443", http.Header{"Forwarded": {`for="198.51.100.\4"`}}, "198.51.100.4", false},
		{"X-Real fallback", "10.0.0.3:443", http.Header{"X-Real-IP": {"198.51.100.4"}}, "198.51.100.4", false},
		{"no forwarding headers", "10.0.0.3:443", nil, "10.0.0.3", false},
		{"mapped peer normalization", "[::ffff:192.0.2.10]:1234", nil, "192.0.2.10", false},
		{"mapped forwarded normalization", "10.0.0.3:443", http.Header{"X-Forwarded-For": {"::ffff:198.51.100.4"}}, "198.51.100.4", false},
		{"mapped bracketed Forwarded normalization", "10.0.0.3:443", http.Header{"Forwarded": {`for="[::ffff:198.51.100.4]:443"`}}, "198.51.100.4", false},
		{"mapped bracketed XFF normalization", "10.0.0.3:443", http.Header{"X-Forwarded-For": {"[::ffff:198.51.100.4]:443"}}, "198.51.100.4", false},
		{"bare IPv6 XFF", "10.0.0.3:443", http.Header{"X-Forwarded-For": {"2001:db8::4"}}, "2001:db8::4", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &http.Request{RemoteAddr: tt.remote, Header: tt.headers}
			got, err := resolver.Resolve(req)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Resolve() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && got.String() != tt.want {
				t.Fatalf("Resolve() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestResolveRejectsMalformedForwardingFromTrustedPeer(t *testing.T) {
	resolver := testResolver("10.0.0.0/8")
	tests := []struct {
		name    string
		headers http.Header
	}{
		{"Forwarded present empty", http.Header{"Forwarded": {""}, "X-Forwarded-For": {"198.51.100.1"}}},
		{"Forwarded no values", http.Header{"Forwarded": nil}},
		{"Forwarded empty element", http.Header{"Forwarded": {"for=198.51.100.1,,for=10.0.0.2"}}},
		{"Forwarded missing for", http.Header{"Forwarded": {"by=10.0.0.1"}}},
		{"Forwarded duplicate for", http.Header{"Forwarded": {"for=198.51.100.1;For=198.51.100.2"}}},
		{"Forwarded duplicate extension", http.Header{"Forwarded": {"for=198.51.100.1;Foo=one;fOO=two"}}},
		{"Forwarded unknown", http.Header{"Forwarded": {"for=unknown"}}},
		{"Forwarded obfuscated", http.Header{"Forwarded": {"for=_hidden"}}},
		{"Forwarded hostname", http.Header{"Forwarded": {"for=example.com"}}},
		{"Forwarded malformed quote", http.Header{"Forwarded": {`for="198.51.100.1`}}},
		{"Forwarded malformed escape", http.Header{"Forwarded": {`for="198.51.100.1\"`}}},
		{"Forwarded zone", http.Header{"Forwarded": {`for="[fe80::1%eth0]"`}}},
		{"Forwarded bad port", http.Header{"Forwarded": {`for="[2001:db8::1]:bad"`}}},
		{"Forwarded malformed parameter", http.Header{"Forwarded": {"for=198.51.100.1;proto"}}},
		{"Forwarded invalid unquoted value token", http.Header{"Forwarded": {"for=198.51.100.1;proto=https/path"}}},
		{"Forwarded invalid quoted control", http.Header{"Forwarded": {"for=198.51.100.1;proto=\"https\x01\""}}},
		{"Forwarded invalid quoted escape", http.Header{"Forwarded": {"for=198.51.100.1;proto=\"https\\\x01\""}}},
		{"Forwarded unquoted IPv4 port", http.Header{"Forwarded": {"for=198.51.100.1:443"}}},
		{"Forwarded unquoted IPv6", http.Header{"Forwarded": {"for=2001:db8::1"}}},
		{"Forwarded quoted bare IPv6", http.Header{"Forwarded": {`for="2001:db8::1"`}}},
		{"Forwarded bracketed IPv4", http.Header{"Forwarded": {`for="[198.51.100.1]:443"`}}},
		{"XFF present empty no real fallback", http.Header{"X-Forwarded-For": {""}, "X-Real-IP": {"198.51.100.1"}}},
		{"XFF empty token", http.Header{"X-Forwarded-For": {"198.51.100.1, ,10.0.0.2"}}},
		{"XFF hostname", http.Header{"X-Forwarded-For": {"example.com"}}},
		{"XFF zone", http.Header{"X-Forwarded-For": {"fe80::1%eth0"}}},
		{"XFF unbracketed IPv6 port", http.Header{"X-Forwarded-For": {"2001:db8::1]:443"}}},
		{"X-Real multiple lines", http.Header{"X-Real-IP": {"198.51.100.1", "198.51.100.2"}}},
		{"X-Real CSV", http.Header{"X-Real-IP": {"198.51.100.1, 198.51.100.2"}}},
		{"X-Real port", http.Header{"X-Real-IP": {"198.51.100.1:80"}}},
		{"X-Real invalid", http.Header{"X-Real-IP": {"unknown"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := resolver.Resolve(&http.Request{RemoteAddr: "10.0.0.3:443", Header: tt.headers})
			if err == nil {
				t.Fatal("Resolve() error = nil, want malformed forwarding error")
			}
		})
	}
}

func TestResolveValidatesRecognizedForwardedParameters(t *testing.T) {
	resolver := testResolver("10.0.0.0/8")
	valid := []string{
		`for=198.51.100.1;by=10.0.0.2`,
		`for=198.51.100.1;BY="10.0.0.2:443"`,
		`for=198.51.100.1;by="[2001:db8::2]:443"`,
		`for=198.51.100.1;by=unknown`,
		`for=198.51.100.1;by=_proxy`,
		`for=198.51.100.1;by="_proxy:_port"`,
		`for=198.51.100.1;by="unknown:443"`,
		`for=198.51.100.1;by="unknown:_port"`,
		`for=198.51.100.1;by="10.0.0.2:_port"`,
		`for=198.51.100.1;by="[2001:db8::2]:_port"`,
		`for=198.51.100.1;by="_proxy:443"`,
		`for=198.51.100.1;host=example.com`,
		`for=198.51.100.1;HOST="example.com:8443"`,
		`for=198.51.100.1;host=192.0.2.2`,
		`for=198.51.100.1;host="[2001:db8::2]:443"`,
		`for=198.51.100.1;host=service_name`,
		`for=198.51.100.1;host=service~name`,
		`for=198.51.100.1;host=service%2Dname`,
		`for=198.51.100.1;host="!$&'()*+,;="`,
		`for=198.51.100.1;host="service_name%2Dnode!$&'()*+,;=:8443"`,
		`for=198.51.100.1;proto=https`,
		`for=198.51.100.1;PrOtO="web+v2.1"`,
		`for=198.51.100.1;x-extension=value`,
		`for=198.51.100.1;x-extension="quoted value"`,
	}
	for _, forwarded := range valid {
		t.Run("valid "+forwarded, func(t *testing.T) {
			got, err := resolver.Resolve(&http.Request{RemoteAddr: "10.0.0.3:443", Header: http.Header{"Forwarded": {forwarded}}})
			if err != nil {
				t.Fatalf("Resolve() error = %v", err)
			}
			if got.String() != "198.51.100.1" {
				t.Fatalf("Resolve() = %s, want 198.51.100.1", got)
			}
		})
	}

	invalid := []string{
		`for=198.51.100.1;by=example.com`,
		`for=198.51.100.1;by="_bad!:443"`,
		`for=198.51.100.1;by="10.0.0.2:bad"`,
		`for=198.51.100.1;by="unknown:bad"`,
		`for=198.51.100.1;by="[2001:db8::2]:bad"`,
		`for=198.51.100.1;by="_proxy:bad"`,
		`for=198.51.100.1;by="10.0.0.2:"`,
		`for=198.51.100.1;by="[2001:db8::2]tail"`,
		`for=198.51.100.1;by="[2001:db8::2"`,
		`for=198.51.100.1;by="example.com:_port"`,
		`for=198.51.100.1;by="2001:db8::2"`,
		`for=198.51.100.1;host="user@example.com"`,
		`for=198.51.100.1;host="example.com/path"`,
		`for=198.51.100.1;host="example.com?x"`,
		`for=198.51.100.1;host="example.com#x"`,
		`for=198.51.100.1;host="example.com:service"`,
		`for=198.51.100.1;host="2001:db8::2"`,
		`for=198.51.100.1;host=bad%`,
		`for=198.51.100.1;host=bad%2`,
		`for=198.51.100.1;host=bad%GG`,
		`for=198.51.100.1;host="bad%2/path"`,
		`for=198.51.100.1;host="bad@host"`,
		`for=198.51.100.1;host="bad\\host"`,
		`for=198.51.100.1;host="[v1.address]"`,
		`for=198.51.100.1;host="example.com:"`,
		`for=198.51.100.1;proto=123https`,
		`for=198.51.100.1;proto="http/path"`,
		`for=198.51.100.1;proto="https scheme"`,
	}
	for _, forwarded := range invalid {
		t.Run("invalid "+forwarded, func(t *testing.T) {
			_, err := resolver.Resolve(&http.Request{RemoteAddr: "10.0.0.3:443", Header: http.Header{"Forwarded": {forwarded}}})
			if err == nil {
				t.Fatal("Resolve() error = nil, want invalid recognized parameter error")
			}
		})
	}
}

func TestResolveRejectsInvalidRemoteAddr(t *testing.T) {
	resolver := testResolver("10.0.0.0/8")
	for _, remote := range []string{"", "192.0.2.1", "host:80", "[fe80::1%eth0]:80", "192.0.2.1:bad"} {
		t.Run(strings.ReplaceAll(remote, "/", "_"), func(t *testing.T) {
			_, err := resolver.Resolve(&http.Request{RemoteAddr: remote})
			if err == nil {
				t.Fatalf("Resolve(RemoteAddr %q) error = nil", remote)
			}
		})
	}
	if _, err := resolver.Resolve(nil); err == nil {
		t.Fatal("Resolve(nil) error = nil")
	}
}

func TestNewResolverDefensivelyCopiesAndNormalizesPrefixes(t *testing.T) {
	prefixes := []netip.Prefix{netip.MustParsePrefix("::ffff:10.0.0.99/120")}
	resolver, err := New(prefixes)
	if err != nil {
		t.Fatal(err)
	}
	prefixes[0] = netip.MustParsePrefix("192.0.2.0/24")

	got, err := resolver.Resolve(&http.Request{
		RemoteAddr: "10.0.0.3:443",
		Header:     http.Header{"X-Forwarded-For": {"198.51.100.4"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != "198.51.100.4" {
		t.Fatalf("Resolve() = %s, want 198.51.100.4", got)
	}
}

func TestNewPrefixNormalizationBoundaries(t *testing.T) {
	tests := []struct {
		name    string
		prefix  netip.Prefix
		peer    string
		trusted bool
		wantErr bool
	}{
		{"invalid", netip.Prefix{}, "10.0.0.1:80", false, true},
		{"mapped straddling slash 95", netip.MustParsePrefix("::fffe:0:0/95"), "10.0.0.1:80", false, true},
		{"mapped boundary slash 96", netip.MustParsePrefix("::ffff:0:0/96"), "192.0.2.1:80", true, false},
		{"mapped slash 120", netip.MustParsePrefix("::ffff:10.0.0.99/120"), "10.0.0.1:80", true, false},
		{"ordinary IPv6", netip.MustParsePrefix("2001:db8::1234/32"), "[2001:db8::1]:80", true, false},
		{"ordinary IPv4", netip.MustParsePrefix("192.0.2.99/24"), "192.0.2.1:80", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolver, err := New([]netip.Prefix{tt.prefix})
			if (err != nil) != tt.wantErr {
				t.Fatalf("New() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			got, err := resolver.Resolve(&http.Request{
				RemoteAddr: tt.peer,
				Header:     http.Header{"X-Forwarded-For": {"198.51.100.4"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if trusted := got.String() == "198.51.100.4"; trusted != tt.trusted {
				t.Fatalf("trusted = %v, want %v (resolved %s)", trusted, tt.trusted, got)
			}
		})
	}
}

func TestResolveDoesNotMutateRequest(t *testing.T) {
	resolver := testResolver("10.0.0.0/8")
	req := &http.Request{RemoteAddr: "10.0.0.3:443", Header: http.Header{"X-Forwarded-For": {"198.51.100.4"}}}
	before := req.Header.Clone()
	if _, err := resolver.Resolve(req); err != nil {
		t.Fatal(err)
	}
	if req.RemoteAddr != "10.0.0.3:443" || req.Header.Get("X-Forwarded-For") != before.Get("X-Forwarded-For") {
		t.Fatal("Resolve mutated request")
	}
}

func testResolver(prefixes ...string) *Resolver {
	trusted := make([]netip.Prefix, len(prefixes))
	for i, prefix := range prefixes {
		trusted[i] = netip.MustParsePrefix(prefix)
	}
	resolver, err := New(trusted)
	if err != nil {
		panic(err)
	}
	return resolver
}
