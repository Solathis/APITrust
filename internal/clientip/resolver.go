// Package clientip resolves a request's canonical client address across trusted proxies.
package clientip

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Resolver applies an immutable trusted-proxy policy.
type Resolver struct {
	trusted []netip.Prefix
}

// New constructs a Resolver with a defensive, canonical copy of trusted.
func New(trusted []netip.Prefix) (*Resolver, error) {
	prefixes := make([]netip.Prefix, 0, len(trusted))
	mappedBase := netip.MustParseAddr("::ffff:0.0.0.0")
	for i, prefix := range trusted {
		if !prefix.IsValid() {
			return nil, fmt.Errorf("trusted prefix %d is invalid", i)
		}
		prefix = prefix.Masked()
		addr := prefix.Addr()
		bits := prefix.Bits()
		if addr.Is4In6() {
			addr = addr.Unmap()
			bits -= 96
		} else if addr.Is6() && bits < 96 && prefix.Contains(mappedBase) {
			return nil, fmt.Errorf("trusted prefix %q mixes mapped and non-mapped addresses", prefix)
		}
		prefixes = append(prefixes, netip.PrefixFrom(addr, bits).Masked())
	}
	return &Resolver{trusted: prefixes}, nil
}

// Resolve returns the direct peer unless it is trusted, in which case forwarding
// information is parsed strictly and the first untrusted hop is returned.
func (r Resolver) Resolve(req *http.Request) (netip.Addr, error) {
	if req == nil {
		return netip.Addr{}, errors.New("resolve client IP: nil request")
	}
	peer, err := parseRemoteAddr(req.RemoteAddr)
	if err != nil {
		return netip.Addr{}, err
	}
	if !r.isTrusted(peer) {
		return peer, nil
	}

	if values, present := headerValues(req.Header, "Forwarded"); present {
		hops, err := parseForwarded(values)
		if err != nil {
			return netip.Addr{}, fmt.Errorf("resolve client IP: invalid Forwarded: %w", err)
		}
		return r.firstUntrusted(hops), nil
	}
	if values, present := headerValues(req.Header, "X-Forwarded-For"); present {
		hops, err := parseXForwardedFor(values)
		if err != nil {
			return netip.Addr{}, fmt.Errorf("resolve client IP: invalid X-Forwarded-For: %w", err)
		}
		return r.firstUntrusted(hops), nil
	}
	if values, present := headerValues(req.Header, "X-Real-IP"); present {
		addr, err := parseXRealIP(values)
		if err != nil {
			return netip.Addr{}, fmt.Errorf("resolve client IP: invalid X-Real-IP: %w", err)
		}
		return addr, nil
	}
	return peer, nil
}

func parseRemoteAddr(value string) (netip.Addr, error) {
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("resolve client IP: invalid RemoteAddr %q: %w", value, err)
	}
	if !validPort(port) {
		return netip.Addr{}, fmt.Errorf("resolve client IP: invalid RemoteAddr %q: invalid port", value)
	}
	addr, err := parseBareIP(host)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("resolve client IP: invalid RemoteAddr %q: %w", value, err)
	}
	return addr, nil
}

func (r Resolver) isTrusted(addr netip.Addr) bool {
	for _, prefix := range r.trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// hops are ordered farthest-to-nearest, as Forwarded and XFF appear on the wire.
func (r Resolver) firstUntrusted(hops []netip.Addr) netip.Addr {
	for i := len(hops) - 1; i >= 0; i-- {
		if !r.isTrusted(hops[i]) {
			return hops[i]
		}
	}
	// When every advertised hop is trusted, preserve the original (leftmost)
	// address rather than collapsing identity to the direct proxy.
	return hops[0]
}

func headerValues(header http.Header, name string) ([]string, bool) {
	var values []string
	present := false
	for key, current := range header {
		if strings.EqualFold(key, name) {
			present = true
			values = append(values, current...)
		}
	}
	return values, present
}

func parseForwarded(lines []string) ([]netip.Addr, error) {
	if len(lines) == 0 {
		return nil, errors.New("header has no values")
	}
	var hops []netip.Addr
	for _, line := range lines {
		elements, err := splitOutsideQuotes(line, ',')
		if err != nil {
			return nil, err
		}
		for _, element := range elements {
			if strings.TrimSpace(element) == "" {
				return nil, errors.New("empty element")
			}
			params, err := splitOutsideQuotes(element, ';')
			if err != nil {
				return nil, err
			}
			seen := make(map[string]struct{}, len(params))
			var found bool
			for _, param := range params {
				name, raw, ok := strings.Cut(param, "=")
				name = strings.TrimSpace(name)
				raw = strings.TrimSpace(raw)
				if !ok || !validToken(name) || raw == "" {
					return nil, errors.New("malformed parameter")
				}
				canonicalName := strings.ToLower(name)
				if _, duplicate := seen[canonicalName]; duplicate {
					return nil, fmt.Errorf("duplicate %s parameter", canonicalName)
				}
				seen[canonicalName] = struct{}{}
				value, quoted, err := parseParameterValue(raw)
				if err != nil {
					return nil, err
				}
				switch canonicalName {
				case "by":
					if err := validateForwardedBy(value, quoted); err != nil {
						return nil, err
					}
					continue
				case "host":
					if err := validateForwardedHost(value); err != nil {
						return nil, err
					}
					continue
				case "proto":
					if !validScheme(value) {
						return nil, errors.New("invalid proto parameter")
					}
					continue
				case "for":
				default:
					continue
				}
				found = true
				if strings.EqualFold(value, "unknown") || strings.HasPrefix(value, "_") {
					return nil, errors.New("non-IP for value")
				}
				addr, err := parseForwardedNode(value, quoted)
				if err != nil {
					return nil, err
				}
				hops = append(hops, addr)
			}
			if !found {
				return nil, errors.New("element has no for parameter")
			}
		}
	}
	if len(hops) == 0 {
		return nil, errors.New("header has no elements")
	}
	return hops, nil
}

func parseXForwardedFor(lines []string) ([]netip.Addr, error) {
	if len(lines) == 0 {
		return nil, errors.New("header has no values")
	}
	var hops []netip.Addr
	for _, line := range lines {
		for _, token := range strings.Split(line, ",") {
			token = strings.TrimSpace(token)
			if token == "" {
				return nil, errors.New("empty address")
			}
			addr, err := parseNodeIdentifier(token)
			if err != nil {
				return nil, err
			}
			hops = append(hops, addr)
		}
	}
	return hops, nil
}

func parseXRealIP(lines []string) (netip.Addr, error) {
	if len(lines) != 1 || strings.Contains(lines[0], ",") {
		return netip.Addr{}, errors.New("expected exactly one address")
	}
	token := strings.TrimSpace(lines[0])
	if token == "" {
		return netip.Addr{}, errors.New("empty address")
	}
	// X-Real-IP is an IP field, not a node identifier with an optional port.
	return parseBareIP(token)
}

func parseNodeIdentifier(value string) (netip.Addr, error) {
	if strings.Contains(value, "%") {
		return netip.Addr{}, errors.New("zone-qualified address")
	}
	if strings.HasPrefix(value, "[") {
		end := strings.IndexByte(value, ']')
		if end < 0 {
			return netip.Addr{}, errors.New("malformed bracketed address")
		}
		host := value[1:end]
		rest := value[end+1:]
		if rest != "" {
			if rest[0] != ':' || !validPort(rest[1:]) {
				return netip.Addr{}, errors.New("invalid address port")
			}
		}
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return netip.Addr{}, errors.New("invalid bracketed IPv6 address")
		}
		return addr.Unmap(), nil
	}
	if addr, err := parseBareIP(value); err == nil {
		return addr, nil
	}
	addrPort, err := netip.ParseAddrPort(value)
	if err != nil || !addrPort.Addr().Is4() {
		return netip.Addr{}, errors.New("invalid IP node identifier")
	}
	return addrPort.Addr().Unmap(), nil
}

func parseForwardedNode(value string, quoted bool) (netip.Addr, error) {
	if strings.Contains(value, "%") {
		return netip.Addr{}, errors.New("zone-qualified address")
	}
	if !quoted {
		addr, err := parseBareIP(value)
		if err != nil || !addr.Is4() {
			return netip.Addr{}, errors.New("unquoted for value must be IPv4 without port")
		}
		return addr, nil
	}
	if strings.HasPrefix(value, "[") {
		end := strings.IndexByte(value, ']')
		if end < 0 {
			return netip.Addr{}, errors.New("malformed bracketed IPv6 address")
		}
		host := value[1:end]
		rest := value[end+1:]
		if rest != "" && (rest[0] != ':' || !validPort(rest[1:])) {
			return netip.Addr{}, errors.New("invalid address port")
		}
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return netip.Addr{}, errors.New("invalid bracketed IPv6 address")
		}
		return addr.Unmap(), nil
	}
	if addr, err := parseBareIP(value); err == nil && addr.Is4() {
		return addr, nil
	}
	addrPort, err := netip.ParseAddrPort(value)
	if err != nil || !addrPort.Addr().Is4() {
		return netip.Addr{}, errors.New("invalid quoted IP node identifier")
	}
	return addrPort.Addr().Unmap(), nil
}

func validateForwardedBy(value string, quoted bool) error {
	node := value
	port := ""
	if strings.HasPrefix(value, "[") {
		end := strings.IndexByte(value, ']')
		if end < 0 {
			return errors.New("invalid bracketed by node")
		}
		node = value[:end+1]
		if rest := value[end+1:]; rest != "" {
			if rest[0] != ':' {
				return errors.New("invalid by node")
			}
			port = rest[1:]
		}
	} else if candidate, candidatePort, present := strings.Cut(value, ":"); present {
		node, port = candidate, candidatePort
	}

	if !validByNodename(node) {
		return errors.New("invalid by nodename")
	}
	if port != "" && !validPort(port) && !validObfuscated(port) {
		return errors.New("invalid by node-port")
	}
	if strings.HasSuffix(value, ":") {
		return errors.New("empty by node-port")
	}
	if !quoted && strings.Contains(value, ":") {
		return errors.New("by value with port must be quoted")
	}
	return nil
}

func validByNodename(value string) bool {
	if strings.EqualFold(value, "unknown") || validObfuscated(value) {
		return true
	}
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		addr, err := netip.ParseAddr(value[1 : len(value)-1])
		return err == nil && addr.Is6() && addr.Zone() == ""
	}
	addr, err := netip.ParseAddr(value)
	return err == nil && addr.Is4()
}

func validateForwardedHost(value string) error {
	if value == "" {
		return errors.New("invalid host parameter")
	}
	host := value
	if strings.HasPrefix(value, "[") {
		end := strings.IndexByte(value, ']')
		if end < 0 {
			return errors.New("invalid bracketed host")
		}
		host = value[1:end]
		rest := value[end+1:]
		if rest != "" && (rest[0] != ':' || !validPort(rest[1:])) {
			return errors.New("invalid host port")
		}
		// IPvFuture is intentionally rejected; this service accepts only IPv6
		// within RFC 3986 IP-literals.
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return errors.New("invalid bracketed host")
		}
		return nil
	}
	if strings.Count(value, ":") > 1 {
		return errors.New("IPv6 host must be bracketed")
	}
	if candidate, port, present := strings.Cut(value, ":"); present {
		if !validPort(port) {
			return errors.New("invalid host port")
		}
		host = candidate
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Is4() {
			return nil
		}
		return errors.New("IPv6 host must be bracketed")
	}
	if !validRegName(host) {
		return errors.New("invalid host reg-name")
	}
	return nil
}

func validRegName(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if ch == '%' {
			if i+2 >= len(value) || !isHex(value[i+1]) || !isHex(value[i+2]) {
				return false
			}
			i += 2
			continue
		}
		if isAlpha(rune(ch)) || ch >= '0' && ch <= '9' || strings.ContainsRune("-._~!$&'()*+,;=", rune(ch)) {
			continue
		}
		return false
	}
	return true
}

func isHex(ch byte) bool {
	return ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f' || ch >= 'A' && ch <= 'F'
}

func validScheme(value string) bool {
	if value == "" || !isAlpha(rune(value[0])) {
		return false
	}
	for _, ch := range value[1:] {
		if !isAlpha(ch) && (ch < '0' || ch > '9') && ch != '+' && ch != '-' && ch != '.' {
			return false
		}
	}
	return true
}

func validObfuscated(value string) bool {
	if len(value) < 2 || value[0] != '_' {
		return false
	}
	for _, ch := range value[1:] {
		if !isAlpha(ch) && (ch < '0' || ch > '9') && ch != '.' && ch != '_' && ch != '-' {
			return false
		}
	}
	return true
}

func isAlpha(ch rune) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z'
}

func parseBareIP(value string) (netip.Addr, error) {
	if value == "" || strings.Contains(value, "%") {
		return netip.Addr{}, errors.New("invalid IP address")
	}
	addr, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Addr{}, errors.New("invalid IP address")
	}
	return addr.Unmap(), nil
}

func validPort(value string) bool {
	if value == "" {
		return false
	}
	for _, ch := range value {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	_, err := netip.ParseAddrPort("127.0.0.1:" + value)
	return err == nil
}

func splitOutsideQuotes(value string, separator byte) ([]string, error) {
	var parts []string
	start := 0
	quoted := false
	escaped := false
	for i := 0; i < len(value); i++ {
		switch {
		case escaped:
			escaped = false
		case quoted && value[i] == '\\':
			escaped = true
		case value[i] == '"':
			quoted = !quoted
		case !quoted && value[i] == separator:
			parts = append(parts, value[start:i])
			start = i + 1
		}
	}
	if quoted || escaped {
		return nil, errors.New("malformed quoted string")
	}
	return append(parts, value[start:]), nil
}

func parseParameterValue(value string) (string, bool, error) {
	if value[0] != '"' {
		if !validToken(value) {
			return "", false, errors.New("malformed parameter value")
		}
		return value, false, nil
	}
	if len(value) < 2 || value[len(value)-1] != '"' {
		return "", false, errors.New("malformed quoted string")
	}
	var result strings.Builder
	for i := 1; i < len(value)-1; i++ {
		if value[i] == '\\' {
			i++
			if i >= len(value)-1 || !validQuotedPairByte(value[i]) {
				return "", false, errors.New("malformed quoted escape")
			}
		} else if value[i] == '"' || !validQuotedByte(value[i]) {
			return "", false, errors.New("malformed quoted string")
		}
		result.WriteByte(value[i])
	}
	return result.String(), true, nil
}

func validQuotedByte(ch byte) bool {
	return ch == '\t' || ch == ' ' || ch == '!' || ch >= '#' && ch <= '[' || ch >= ']' && ch != 0x7f
}

func validQuotedPairByte(ch byte) bool {
	return ch == '\t' || ch == ' ' || ch >= '!' && ch <= '~' || ch >= 0x80
}

func validToken(value string) bool {
	if value == "" {
		return false
	}
	for _, ch := range value {
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			continue
		}
		if !strings.ContainsRune("!#$%&'*+-.^_`|~", ch) {
			return false
		}
	}
	return true
}
