package envoysettings

import (
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

var defaultPorts = map[string]int{"http": 80, "https": 443}

var domainProfile = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.Transitional(false), idna.CheckHyphens(false),
	idna.CheckJoiners(true), idna.StrictDomainName(false), idna.VerifyDNSLength(false))

func httpOrigin(input string) (string, bool) {
	listener, ok := parseListener(input)
	return origin(listener), ok
}

func origin(listener *url.URL) string {
	if listener == nil {
		return ""
	}
	return listener.Scheme + "://" + listener.Host
}

func parseListener(input string) (*url.URL, bool) {
	input = strings.TrimFunc(input, func(r rune) bool { return r <= ' ' })
	input = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, input)
	scheme, rest, found := strings.Cut(input, ":")
	if !found || !validScheme(scheme) {
		return nil, false
	}
	scheme = strings.ToLower(scheme)
	defaultPort, special := defaultPorts[scheme]
	if !special {
		return nil, false
	}
	authority, tail := strings.TrimLeft(rest, `/\`), ""
	if end := strings.IndexAny(authority, `/\?#`); end >= 0 {
		authority, tail = authority[:end], authority[end:]
	}
	var user *url.Userinfo
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		name, password, hasPassword := strings.Cut(authority[:at], ":")
		switch {
		case hasPassword:
			user = url.UserPassword(percentDecode(name), percentDecode(password))
		case name != "":
			user = url.User(percentDecode(name))
		}
		authority = authority[at+1:]
	}
	hostText, port := authority, ""
	if strings.HasPrefix(hostText, "[") {
		end := strings.IndexByte(hostText, ']')
		if end < 0 {
			return nil, false
		}
		if after := hostText[end+1:]; after != "" {
			if after[0] != ':' {
				return nil, false
			}
			port = after[1:]
		}
		hostText = hostText[:end+1]
	} else if colon := strings.IndexByte(hostText, ':'); colon >= 0 {
		hostText, port = hostText[:colon], hostText[colon+1:]
	}
	host, ok := parseHost(hostText)
	if !ok {
		return nil, false
	}
	if port != "" {
		if strings.Trim(port, "0123456789") != "" {
			return nil, false
		}
		n := 0
		for _, digit := range port {
			n = n*10 + int(digit-'0')
			if n > 65535 {
				return nil, false
			}
		}
		if n != defaultPort {
			host += ":" + strconv.Itoa(n)
		}
	}
	beforeFragment, fragment, _ := strings.Cut(tail, "#")
	path, query, hasQuery := strings.Cut(beforeFragment, "?")
	path = strings.TrimRight(strings.ReplaceAll(path, `\`, "/"), "/")
	listener, err := url.Parse(scheme + "://" + host + path)
	if err != nil || listener.Host != host {
		return nil, false
	}
	listener.User, listener.RawQuery, listener.Fragment, listener.ForceQuery = user, query, fragment, hasQuery && query == ""
	return listener, true
}

func proxyFor(listener *url.URL, get func(string) string) *url.URL {
	host := listener.Hostname()
	if isLoopback(host) || noProxy(host, first(get, "no_proxy", "NO_PROXY")) {
		return nil
	}
	value := ""
	switch listener.Scheme {
	case "http":
		value = get("http_proxy")
	case "https":
		value = first(get, "https_proxy", "HTTPS_PROXY")
	}
	if value == "" {
		value = first(get, "all_proxy", "ALL_PROXY")
	}
	if value == "" {
		return nil
	}
	if !strings.Contains(value, "://") {
		value = "http://" + value
	}
	proxy, err := url.Parse(value)
	if err != nil || proxy.Host == "" {
		return nil
	}
	return proxy
}

func first(get func(string) string, names ...string) string {
	for _, name := range names {
		if value := strings.TrimSpace(get(name)); value != "" {
			return value
		}
	}
	return ""
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func noProxy(host, list string) bool {
	addr, addrErr := netip.ParseAddr(host)
	for _, entry := range strings.Split(list, ",") {
		entry = strings.ToLower(strings.Trim(strings.TrimSpace(entry), "[]"))
		switch {
		case entry == "":
		case entry == "*":
			return true
		case addrErr == nil:
			if prefix, err := netip.ParsePrefix(entry); err == nil && prefix.Contains(addr) {
				return true
			}
			if other, err := netip.ParseAddr(entry); err == nil && other == addr {
				return true
			}
		default:
			entry = strings.TrimPrefix(entry, ".")
			if host == entry || strings.HasSuffix(host, "."+entry) {
				return true
			}
		}
	}
	return false
}

func validScheme(scheme string) bool {
	if scheme == "" || !isASCIIAlpha(scheme[0]) {
		return false
	}
	for i := 1; i < len(scheme); i++ {
		c := scheme[i]
		if !isASCIIAlpha(c) && (c < '0' || c > '9') && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func isASCIIAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func parseHost(input string) (string, bool) {
	if strings.HasPrefix(input, "[") {
		if !strings.HasSuffix(input, "]") {
			return "", false
		}
		return parseIPv6(input[1 : len(input)-1])
	}
	if input == "" {
		return "", false
	}
	domain := strings.ToValidUTF8(percentDecode(input), "\uFFFD")
	ascii, err := domainProfile.ToASCII(domain)
	if err != nil || ascii == "" || strings.ContainsFunc(ascii, forbiddenDomainCodePoint) {
		return "", false
	}
	if endsInANumber(ascii) {
		return parseIPv4(ascii)
	}
	return ascii, true
}

func forbiddenDomainCodePoint(r rune) bool {
	return r <= 0x1f || r == 0x7f || strings.ContainsRune(" #%/:<>?@[\\]^|", r)
}

func percentDecode(input string) string {
	if !strings.Contains(input, "%") {
		return input
	}
	var out []byte
	for i := 0; i < len(input); i++ {
		if input[i] == '%' && i+2 < len(input) && isHex(input[i+1]) && isHex(input[i+2]) {
			value, _ := strconv.ParseUint(input[i+1:i+3], 16, 8)
			out = append(out, byte(value))
			i += 2
			continue
		}
		out = append(out, input[i])
	}
	return string(out)
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

func endsInANumber(host string) bool {
	parts := strings.Split(host, ".")
	if parts[len(parts)-1] == "" {
		if len(parts) == 1 {
			return false
		}
		parts = parts[:len(parts)-1]
	}
	last := parts[len(parts)-1]
	if last != "" && strings.Trim(last, "0123456789") == "" {
		return true
	}
	_, ok := ipv4Number(last)
	return ok
}

func ipv4Number(part string) (uint64, bool) {
	if part == "" {
		return 0, false
	}
	radix := 10
	switch {
	case len(part) >= 2 && (part[:2] == "0x" || part[:2] == "0X"):
		part, radix = part[2:], 16
	case len(part) >= 2 && part[0] == '0':
		part, radix = part[1:], 8
	}
	if part == "" {
		return 0, true
	}
	var n uint64
	for i := range len(part) {
		digit, ok := digitValue(part[i])
		if !ok || digit >= radix {
			return 0, false
		}
		if n <= 1<<40 {
			n = n*uint64(radix) + uint64(digit)
		}
	}
	return n, true
}

func digitValue(c byte) (int, bool) {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0'), true
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10, true
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10, true
	}
	return 0, false
}

func parseIPv4(host string) (string, bool) {
	parts := strings.Split(host, ".")
	if parts[len(parts)-1] == "" && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > 4 {
		return "", false
	}
	numbers := make([]uint64, len(parts))
	for i, part := range parts {
		n, ok := ipv4Number(part)
		if !ok {
			return "", false
		}
		numbers[i] = n
	}
	for _, n := range numbers[:len(numbers)-1] {
		if n > 255 {
			return "", false
		}
	}
	last := numbers[len(numbers)-1]
	if last >= 1<<(8*(5-len(numbers))) {
		return "", false
	}
	address := last
	for i, n := range numbers[:len(numbers)-1] {
		address += n << (8 * (3 - i))
	}
	return netip.AddrFrom4([4]byte{byte(address >> 24), byte(address >> 16), byte(address >> 8), byte(address)}).String(), true
}

func parseIPv6(input string) (string, bool) {
	if strings.Contains(input, "%") {
		return "", false
	}
	addr, err := netip.ParseAddr(input)
	if err != nil || !addr.Is6() {
		return "", false
	}
	bytes := addr.As16()
	var pieces [8]uint16
	for i := range pieces {
		pieces[i] = uint16(bytes[2*i])<<8 | uint16(bytes[2*i+1])
	}
	compressStart, compressLength := -1, 1
	for i := 0; i < 8; {
		if pieces[i] != 0 {
			i++
			continue
		}
		j := i
		for j < 8 && pieces[j] == 0 {
			j++
		}
		if j-i > compressLength {
			compressStart, compressLength = i, j-i
		}
		i = j
	}
	var out strings.Builder
	out.WriteByte('[')
	for i := 0; i < 8; i++ {
		if i == compressStart {
			if i == 0 {
				out.WriteString("::")
			} else {
				out.WriteByte(':')
			}
			i += compressLength - 1
			continue
		}
		out.WriteString(strconv.FormatUint(uint64(pieces[i]), 16))
		if i < 7 {
			out.WriteByte(':')
		}
	}
	out.WriteByte(']')
	return out.String(), true
}
