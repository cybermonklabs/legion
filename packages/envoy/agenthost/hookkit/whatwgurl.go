package hookkit

import (
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// URL is a URL as the WHATWG URL Standard parses it, the URL class of JavaScript.
type URL struct {
	scheme     string
	username   string
	password   string
	host       *string
	port       *int
	path       []string
	opaquePath *string
	query      *string
	fragment   *string
}

// ErrInvalidURL is the failure of ParseURL, JavaScript's TypeError "Invalid URL".
var ErrInvalidURL = errors.New("Invalid URL")

var specialPorts = map[string]int{"ftp": 21, "file": -1, "http": 80, "https": 443, "ws": 80, "wss": 443}

func isSpecialScheme(scheme string) bool {
	_, ok := specialPorts[scheme]
	return ok
}

func (u *URL) special() bool { return isSpecialScheme(u.scheme) }

func (u *URL) includesCredentials() bool { return u.username != "" || u.password != "" }

// ParseURL parses input against base, as new URL(input, base) does.
func ParseURL(input string, base *URL) (*URL, error) {
	u, ok := parseBasic(input, base)
	if !ok {
		return nil, ErrInvalidURL
	}
	return u, nil
}

// CanParseURL is URL.canParse(input).
func CanParseURL(input string) bool {
	_, ok := parseBasic(input, nil)
	return ok
}

// HTTPURL is input parsed when it is an http or https URL, as the plugins' httpUrl reads a setting.
func HTTPURL(input string) (*URL, bool) {
	u, ok := parseBasic(input, nil)
	if !ok || (u.scheme != "http" && u.scheme != "https") {
		return nil, false
	}
	return u, true
}

// Clone is a copy of u.
func (u *URL) Clone() *URL {
	c := *u
	c.path = append([]string(nil), u.path...)
	return &c
}

// Href is the URL's text, url.href.
func (u *URL) Href() string {
	var out strings.Builder
	out.WriteString(u.scheme)
	out.WriteByte(':')
	if u.host != nil {
		out.WriteString("//")
		if u.includesCredentials() {
			out.WriteString(u.username)
			if u.password != "" {
				out.WriteByte(':')
				out.WriteString(u.password)
			}
			out.WriteByte('@')
		}
		out.WriteString(*u.host)
		if u.port != nil {
			out.WriteByte(':')
			out.WriteString(strconv.Itoa(*u.port))
		}
	} else if u.opaquePath == nil && len(u.path) > 1 && u.path[0] == "" {
		out.WriteString("/.")
	}
	out.WriteString(u.Pathname())
	if u.query != nil {
		out.WriteByte('?')
		out.WriteString(*u.query)
	}
	if u.fragment != nil {
		out.WriteByte('#')
		out.WriteString(*u.fragment)
	}
	return out.String()
}

// String is Href.
func (u *URL) String() string { return u.Href() }

// Origin is url.origin: scheme://host[:port] for http, https, ws, wss and ftp, else "null".
func (u *URL) Origin() string {
	switch u.scheme {
	case "http", "https", "ws", "wss", "ftp":
		return u.scheme + "://" + u.Host()
	case "blob":
		if inner, ok := parseBasic(u.Pathname(), nil); ok && (inner.scheme == "http" || inner.scheme == "https") {
			return inner.Origin()
		}
	}
	return "null"
}

// Protocol is url.protocol, such as "https:".
func (u *URL) Protocol() string { return u.scheme + ":" }

// Username is url.username.
func (u *URL) Username() string { return u.username }

// Password is url.password.
func (u *URL) Password() string { return u.password }

// Hostname is url.hostname.
func (u *URL) Hostname() string {
	if u.host == nil {
		return ""
	}
	return *u.host
}

// Port is url.port: "" for none or the scheme's default.
func (u *URL) Port() string {
	if u.port == nil {
		return ""
	}
	return strconv.Itoa(*u.port)
}

// Host is url.host: the hostname with a port when there is one.
func (u *URL) Host() string {
	if u.host == nil {
		return ""
	}
	if u.port == nil {
		return *u.host
	}
	return *u.host + ":" + strconv.Itoa(*u.port)
}

// Pathname is url.pathname.
func (u *URL) Pathname() string {
	if u.opaquePath != nil {
		return *u.opaquePath
	}
	var out strings.Builder
	for _, segment := range u.path {
		out.WriteByte('/')
		out.WriteString(segment)
	}
	return out.String()
}

// Search is url.search: "" or "?" and the query.
func (u *URL) Search() string {
	if u.query == nil || *u.query == "" {
		return ""
	}
	return "?" + *u.query
}

// Hash is url.hash: "" or "#" and the fragment.
func (u *URL) Hash() string {
	if u.fragment == nil || *u.fragment == "" {
		return ""
	}
	return "#" + *u.fragment
}

// SearchParams is url.searchParams as name and value pairs.
func (u *URL) SearchParams() [][2]string {
	if u.query == nil {
		return nil
	}
	return ParseSearchParams(*u.query)
}

// SetSearchParams replaces the query as url.searchParams writes it: the pairs form-encoded, and no
// query at all when there are none.
func (u *URL) SetSearchParams(pairs [][2]string) {
	encoded := FormEncode(pairs)
	if encoded == "" {
		u.query = nil
		return
	}
	u.query = &encoded
}

// SetHash is url.hash = value.
func (u *URL) SetHash(value string) {
	if value == "" {
		u.fragment = nil
		return
	}
	value = strings.TrimPrefix(value, "#")
	encoded := percentEncodeString(stripTabNewline(value), inFragmentSet)
	u.fragment = &encoded
}

// SetSearch is url.search = value.
func (u *URL) SetSearch(value string) {
	if value == "" {
		u.query = nil
		return
	}
	value = strings.TrimPrefix(value, "?")
	set := inQuerySet
	if u.special() {
		set = inSpecialQuerySet
	}
	encoded := percentEncodeString(stripTabNewline(value), set)
	u.query = &encoded
}

func inC0ControlSet(c rune) bool { return c < 0x20 || c > 0x7e }

func inFragmentSet(c rune) bool {
	return inC0ControlSet(c) || c == ' ' || c == '"' || c == '<' || c == '>' || c == '`'
}

func inQuerySet(c rune) bool {
	return inC0ControlSet(c) || c == ' ' || c == '"' || c == '#' || c == '<' || c == '>'
}

func inSpecialQuerySet(c rune) bool { return inQuerySet(c) || c == '\'' }

func inPathSet(c rune) bool {
	return inQuerySet(c) || c == '?' || c == '^' || c == '`' || c == '{' || c == '}'
}

func inUserinfoSet(c rune) bool {
	return inPathSet(c) || c == '/' || c == ':' || c == ';' || c == '=' || c == '@' || (c >= '[' && c <= '^') || c == '|'
}

func percentEncodeRune(out *strings.Builder, c rune, set func(rune) bool) {
	if !set(c) {
		out.WriteRune(c)
		return
	}
	var buf [4]byte
	n := utf8.EncodeRune(buf[:], c)
	for _, b := range buf[:n] {
		fmt.Fprintf(out, "%%%02X", b)
	}
}

func percentEncodeString(s string, set func(rune) bool) string {
	var out strings.Builder
	for _, c := range s {
		percentEncodeRune(&out, c, set)
	}
	return out.String()
}

func stripTabNewline(s string) string {
	if !strings.ContainsAny(s, "\t\n\r") {
		return s
	}
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, s)
}

func isASCIIAlpha(c rune) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

func isASCIIDigit(c rune) bool { return c >= '0' && c <= '9' }

func isASCIIHex(c rune) bool {
	return isASCIIDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isWindowsDriveLetter(s []rune, normalizedOnly bool) bool {
	if len(s) != 2 || !isASCIIAlpha(s[0]) {
		return false
	}
	return s[1] == ':' || (!normalizedOnly && s[1] == '|')
}

func startsWithWindowsDriveLetter(s []rune) bool {
	if len(s) < 2 || !isWindowsDriveLetter(s[:2], false) {
		return false
	}
	if len(s) == 2 {
		return true
	}
	switch s[2] {
	case '/', '\\', '?', '#':
		return true
	}
	return false
}

func isSingleDot(s string) bool {
	return s == "." || strings.EqualFold(s, "%2e")
}

func isDoubleDot(s string) bool {
	switch strings.ToLower(s) {
	case "..", ".%2e", "%2e.", "%2e%2e":
		return true
	}
	return false
}

func (u *URL) shortenPath() {
	if u.scheme == "file" && len(u.path) == 1 && isWindowsDriveLetter([]rune(u.path[0]), true) {
		return
	}
	if len(u.path) > 0 {
		u.path = u.path[:len(u.path)-1]
	}
}

type parseState int

const (
	stSchemeStart parseState = iota
	stScheme
	stNoScheme
	stSpecialRelativeOrAuthority
	stPathOrAuthority
	stRelative
	stRelativeSlash
	stSpecialAuthoritySlashes
	stSpecialAuthorityIgnoreSlashes
	stAuthority
	stHost
	stPort
	stFile
	stFileSlash
	stFileHost
	stPathStart
	stPath
	stOpaquePath
	stQuery
	stFragment
)

const eof rune = -1

func trimC0Space(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r <= 0x20 })
}

func parseBasic(raw string, base *URL) (*URL, bool) {
	input := []rune(stripTabNewline(trimC0Space(raw)))
	u := &URL{}
	state := stSchemeStart
	var buffer []rune
	atSignSeen, insideBrackets, passwordTokenSeen := false, false, false
	var queryBuffer strings.Builder
	var fragmentBuffer strings.Builder
	var opaque strings.Builder
	at := func(i int) rune {
		if i < len(input) {
			return input[i]
		}
		return eof
	}
	for pointer := 0; ; pointer++ {
		c := at(pointer)
		switch state {
		case stSchemeStart:
			if isASCIIAlpha(c) {
				buffer = append(buffer, toLowerASCII(c))
				state = stScheme
			} else {
				state = stNoScheme
				pointer--
			}
		case stScheme:
			if isASCIIAlpha(c) || isASCIIDigit(c) || c == '+' || c == '-' || c == '.' {
				buffer = append(buffer, toLowerASCII(c))
			} else if c == ':' {
				u.scheme = string(buffer)
				buffer = buffer[:0]
				switch {
				case u.scheme == "file":
					state = stFile
				case u.special() && base != nil && base.scheme == u.scheme:
					state = stSpecialRelativeOrAuthority
				case u.special():
					state = stSpecialAuthoritySlashes
				case at(pointer+1) == '/':
					state = stPathOrAuthority
					pointer++
				default:
					empty := ""
					u.opaquePath = &empty
					state = stOpaquePath
				}
			} else {
				buffer = buffer[:0]
				u.scheme = ""
				state = stNoScheme
				pointer = -1
			}
		case stNoScheme:
			if base == nil || (base.opaquePath != nil && c != '#') {
				return nil, false
			}
			if base.opaquePath != nil && c == '#' {
				u.scheme = base.scheme
				op := *base.opaquePath
				u.opaquePath = &op
				u.query = copyString(base.query)
				empty := ""
				u.fragment = &empty
				state = stFragment
			} else if base.scheme != "file" {
				state = stRelative
				pointer--
			} else {
				state = stFile
				pointer--
			}
		case stSpecialRelativeOrAuthority:
			if c == '/' && at(pointer+1) == '/' {
				state = stSpecialAuthorityIgnoreSlashes
				pointer++
			} else {
				state = stRelative
				pointer--
			}
		case stPathOrAuthority:
			if c == '/' {
				state = stAuthority
			} else {
				state = stPath
				pointer--
			}
		case stRelative:
			u.scheme = base.scheme
			if c == '/' {
				state = stRelativeSlash
			} else if u.special() && c == '\\' {
				state = stRelativeSlash
			} else {
				u.username, u.password = base.username, base.password
				u.host = copyString(base.host)
				u.port = copyInt(base.port)
				u.path = append([]string(nil), base.path...)
				u.query = copyString(base.query)
				if c == '?' {
					empty := ""
					u.query = &empty
					state = stQuery
				} else if c == '#' {
					empty := ""
					u.fragment = &empty
					state = stFragment
				} else if c != eof {
					u.query = nil
					u.shortenPath()
					state = stPath
					pointer--
				}
			}
		case stRelativeSlash:
			if u.special() && (c == '/' || c == '\\') {
				state = stSpecialAuthorityIgnoreSlashes
			} else if c == '/' {
				state = stAuthority
			} else {
				u.username, u.password = base.username, base.password
				u.host = copyString(base.host)
				u.port = copyInt(base.port)
				state = stPath
				pointer--
			}
		case stSpecialAuthoritySlashes:
			if c == '/' && at(pointer+1) == '/' {
				state = stSpecialAuthorityIgnoreSlashes
				pointer++
			} else {
				state = stSpecialAuthorityIgnoreSlashes
				pointer--
			}
		case stSpecialAuthorityIgnoreSlashes:
			if c != '/' && c != '\\' {
				state = stAuthority
				pointer--
			}
		case stAuthority:
			if c == '@' {
				if atSignSeen {
					buffer = append([]rune("%40"), buffer...)
				}
				atSignSeen = true
				for _, cp := range buffer {
					if cp == ':' && !passwordTokenSeen {
						passwordTokenSeen = true
						continue
					}
					var enc strings.Builder
					percentEncodeRune(&enc, cp, inUserinfoSet)
					if passwordTokenSeen {
						u.password += enc.String()
					} else {
						u.username += enc.String()
					}
				}
				buffer = buffer[:0]
			} else if c == eof || c == '/' || c == '?' || c == '#' || (u.special() && c == '\\') {
				if atSignSeen && len(buffer) == 0 {
					return nil, false
				}
				pointer -= len(buffer) + 1
				buffer = buffer[:0]
				state = stHost
			} else {
				buffer = append(buffer, c)
			}
		case stHost:
			if c == ':' && !insideBrackets {
				if len(buffer) == 0 {
					return nil, false
				}
				host, ok := parseHost(string(buffer), !u.special())
				if !ok {
					return nil, false
				}
				u.host = &host
				buffer = buffer[:0]
				state = stPort
			} else if c == eof || c == '/' || c == '?' || c == '#' || (u.special() && c == '\\') {
				pointer--
				if u.special() && len(buffer) == 0 {
					return nil, false
				}
				host, ok := parseHost(string(buffer), !u.special())
				if !ok {
					return nil, false
				}
				u.host = &host
				buffer = buffer[:0]
				state = stPathStart
			} else {
				if c == '[' {
					insideBrackets = true
				}
				if c == ']' {
					insideBrackets = false
				}
				buffer = append(buffer, c)
			}
		case stPort:
			if isASCIIDigit(c) {
				buffer = append(buffer, c)
			} else if c == eof || c == '/' || c == '?' || c == '#' || (u.special() && c == '\\') {
				if len(buffer) != 0 {
					n := new(big.Int)
					n.SetString(string(buffer), 10)
					if n.Cmp(big.NewInt(65535)) > 0 {
						return nil, false
					}
					port := int(n.Int64())
					if def, ok := specialPorts[u.scheme]; ok && def == port {
						u.port = nil
					} else {
						u.port = &port
					}
					buffer = buffer[:0]
				}
				state = stPathStart
				pointer--
			} else {
				return nil, false
			}
		case stFile:
			u.scheme = "file"
			empty := ""
			u.host = &empty
			if c == '/' || c == '\\' {
				state = stFileSlash
			} else if base != nil && base.scheme == "file" {
				u.host = copyString(base.host)
				u.path = append([]string(nil), base.path...)
				u.query = copyString(base.query)
				if c == '?' {
					e := ""
					u.query = &e
					state = stQuery
				} else if c == '#' {
					e := ""
					u.fragment = &e
					state = stFragment
				} else if c != eof {
					u.query = nil
					if !startsWithWindowsDriveLetter(input[pointer:]) {
						u.shortenPath()
					} else {
						u.path = nil
					}
					state = stPath
					pointer--
				}
			} else {
				state = stPath
				pointer--
			}
		case stFileSlash:
			if c == '/' || c == '\\' {
				state = stFileHost
			} else {
				if base != nil && base.scheme == "file" {
					u.host = copyString(base.host)
					if !startsWithWindowsDriveLetter(input[pointer:]) && len(base.path) > 0 && isWindowsDriveLetter([]rune(base.path[0]), true) {
						u.path = append(u.path, base.path[0])
					}
				}
				state = stPath
				pointer--
			}
		case stFileHost:
			if c == eof || c == '/' || c == '\\' || c == '?' || c == '#' {
				pointer--
				if isWindowsDriveLetter(buffer, false) {
					state = stPath
				} else if len(buffer) == 0 {
					empty := ""
					u.host = &empty
					state = stPathStart
				} else {
					host, ok := parseHost(string(buffer), false)
					if !ok {
						return nil, false
					}
					if host == "localhost" {
						host = ""
					}
					u.host = &host
					buffer = buffer[:0]
					state = stPathStart
				}
			} else {
				buffer = append(buffer, c)
			}
		case stPathStart:
			if u.special() {
				state = stPath
				if c != '/' && c != '\\' {
					pointer--
				}
			} else if c == '?' {
				e := ""
				u.query = &e
				state = stQuery
			} else if c == '#' {
				e := ""
				u.fragment = &e
				state = stFragment
			} else if c != eof {
				state = stPath
				if c != '/' {
					pointer--
				}
			}
		case stPath:
			if c == eof || c == '/' || (u.special() && c == '\\') || c == '?' || c == '#' {
				segment := string(buffer)
				if isDoubleDot(segment) {
					u.shortenPath()
					if c != '/' && !(u.special() && c == '\\') {
						u.path = append(u.path, "")
					}
				} else if isSingleDot(segment) && c != '/' && !(u.special() && c == '\\') {
					u.path = append(u.path, "")
				} else if !isSingleDot(segment) {
					if u.scheme == "file" && len(u.path) == 0 && isWindowsDriveLetter(buffer, false) {
						buffer[1] = ':'
						segment = string(buffer)
					}
					u.path = append(u.path, segment)
				}
				buffer = buffer[:0]
				if c == '?' {
					e := ""
					u.query = &e
					state = stQuery
				}
				if c == '#' {
					e := ""
					u.fragment = &e
					state = stFragment
				}
			} else {
				var enc strings.Builder
				percentEncodeRune(&enc, c, inPathSet)
				buffer = append(buffer, []rune(enc.String())...)
			}
		case stOpaquePath:
			if c == '?' {
				op := opaque.String()
				u.opaquePath = &op
				e := ""
				u.query = &e
				state = stQuery
			} else if c == '#' {
				op := opaque.String()
				u.opaquePath = &op
				e := ""
				u.fragment = &e
				state = stFragment
			} else if c == ' ' {
				next := at(pointer + 1)
				if next == '?' || next == '#' {
					opaque.WriteString("%20")
				} else {
					opaque.WriteByte(' ')
				}
			} else if c != eof {
				percentEncodeRune(&opaque, c, inC0ControlSet)
			} else {
				op := opaque.String()
				u.opaquePath = &op
			}
		case stQuery:
			if c == '#' || c == eof {
				set := inQuerySet
				if u.special() {
					set = inSpecialQuerySet
				}
				q := *u.query + percentEncodeString(queryBuffer.String(), set)
				u.query = &q
				queryBuffer.Reset()
				if c == '#' {
					e := ""
					u.fragment = &e
					state = stFragment
				}
			} else {
				queryBuffer.WriteRune(c)
			}
		case stFragment:
			if c != eof {
				percentEncodeRune(&fragmentBuffer, c, inFragmentSet)
			}
		}
		if c == eof && pointer >= len(input) {
			break
		}
	}
	if fragmentBuffer.Len() > 0 || u.fragment != nil {
		f := ""
		if u.fragment != nil {
			f = *u.fragment
		}
		f += fragmentBuffer.String()
		u.fragment = &f
	}
	return u, true
}

func toLowerASCII(c rune) rune {
	if c >= 'A' && c <= 'Z' {
		return c + 32
	}
	return c
}

func copyString(s *string) *string {
	if s == nil {
		return nil
	}
	c := *s
	return &c
}

func copyInt(n *int) *int {
	if n == nil {
		return nil
	}
	c := *n
	return &c
}

func percentDecodeBytes(s string) []byte {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isASCIIHex(rune(s[i+1])) && isASCIIHex(rune(s[i+2])) {
			v, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			out = append(out, byte(v))
			i += 2
			continue
		}
		out = append(out, s[i])
	}
	return out
}

func utf8DecodeWithoutBOM(b []byte) string {
	if len(b) >= 3 && b[0] == 0xef && b[1] == 0xbb && b[2] == 0xbf {
		b = b[3:]
	}
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

const forbiddenHostCodePoints = "\x00\t\n\r #/:<>?@[\\]^|"

func isForbiddenHost(c rune) bool {
	return c < 0x80 && strings.ContainsRune(forbiddenHostCodePoints, c)
}

func isForbiddenDomain(c rune) bool {
	return isForbiddenHost(c) || (c >= 0 && c <= 0x1f) || c == '%' || c == 0x7f
}

var uts46 = idna.New(
	idna.MapForLookup(),
	idna.Transitional(false),
	idna.CheckHyphens(false),
	idna.BidiRule(),
	idna.CheckJoiners(true),
	idna.StrictDomainName(false),
	idna.VerifyDNSLength(false),
)

func parseHost(input string, notSpecial bool) (string, bool) {
	if strings.HasPrefix(input, "[") {
		if !strings.HasSuffix(input, "]") {
			return "", false
		}
		address, ok := parseIPv6([]rune(input[1 : len(input)-1]))
		if !ok {
			return "", false
		}
		return "[" + serializeIPv6(address) + "]", true
	}
	if notSpecial {
		for _, c := range input {
			if isForbiddenHost(c) {
				return "", false
			}
		}
		return percentEncodeString(input, inC0ControlSet), true
	}
	domain := utf8DecodeWithoutBOM(percentDecodeBytes(input))
	ascii, ok := domainToASCII(domain)
	if !ok {
		return "", false
	}
	for _, c := range ascii {
		if isForbiddenDomain(c) {
			return "", false
		}
	}
	if endsInANumber(ascii) {
		address, ok := parseIPv4(ascii)
		if !ok {
			return "", false
		}
		return serializeIPv4(address), true
	}
	return ascii, true
}

func domainToASCII(domain string) (string, bool) {
	plain := true
	for i := range len(domain) {
		if domain[i] >= 0x80 {
			plain = false
			break
		}
	}
	lower := strings.ToLower(domain)
	if plain && !strings.Contains(lower, "xn--") {
		if lower == "" {
			return "", false
		}
		return lower, true
	}
	ascii, err := uts46.ToASCII(domain)
	if err != nil || ascii == "" {
		return "", false
	}
	return ascii, true
}

func endsInANumber(input string) bool {
	parts := strings.Split(input, ".")
	if parts[len(parts)-1] == "" {
		if len(parts) == 1 {
			return false
		}
		parts = parts[:len(parts)-1]
	}
	last := parts[len(parts)-1]
	if last != "" {
		digits := true
		for _, c := range last {
			if !isASCIIDigit(c) {
				digits = false
				break
			}
		}
		if digits {
			return true
		}
	}
	_, ok := parseIPv4Number(last)
	return ok
}

func parseIPv4Number(input string) (*big.Int, bool) {
	if input == "" {
		return nil, false
	}
	radix := 10
	if len(input) >= 2 && (input[:2] == "0x" || input[:2] == "0X") {
		input = input[2:]
		radix = 16
	} else if len(input) >= 2 && input[0] == '0' {
		input = input[1:]
		radix = 8
	}
	if input == "" {
		return big.NewInt(0), true
	}
	for _, c := range input {
		switch radix {
		case 10:
			if !isASCIIDigit(c) {
				return nil, false
			}
		case 16:
			if !isASCIIHex(c) {
				return nil, false
			}
		case 8:
			if c < '0' || c > '7' {
				return nil, false
			}
		}
	}
	n := new(big.Int)
	n.SetString(input, radix)
	return n, true
}

func parseIPv4(input string) (uint32, bool) {
	parts := strings.Split(input, ".")
	if parts[len(parts)-1] == "" && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > 4 {
		return 0, false
	}
	numbers := make([]*big.Int, 0, len(parts))
	for _, part := range parts {
		n, ok := parseIPv4Number(part)
		if !ok {
			return 0, false
		}
		numbers = append(numbers, n)
	}
	limit := big.NewInt(255)
	for i, n := range numbers {
		if n.Cmp(limit) > 0 && i != len(numbers)-1 {
			return 0, false
		}
	}
	lastLimit := new(big.Int).Exp(big.NewInt(256), big.NewInt(int64(5-len(numbers))), nil)
	if numbers[len(numbers)-1].Cmp(lastLimit) >= 0 {
		return 0, false
	}
	ipv4 := new(big.Int).Set(numbers[len(numbers)-1])
	for i, n := range numbers[:len(numbers)-1] {
		shift := new(big.Int).Exp(big.NewInt(256), big.NewInt(int64(3-i)), nil)
		ipv4.Add(ipv4, new(big.Int).Mul(n, shift))
	}
	return uint32(ipv4.Uint64()), true
}

func serializeIPv4(address uint32) string {
	return fmt.Sprintf("%d.%d.%d.%d", address>>24, (address>>16)&0xff, (address>>8)&0xff, address&0xff)
}

func parseIPv6(input []rune) ([8]uint16, bool) {
	var address [8]uint16
	pieceIndex := 0
	compress := -1
	pointer := 0
	at := func(i int) rune {
		if i < len(input) {
			return input[i]
		}
		return eof
	}
	if at(pointer) == ':' {
		if at(pointer+1) != ':' {
			return address, false
		}
		pointer += 2
		pieceIndex++
		compress = pieceIndex
	}
	for at(pointer) != eof {
		if pieceIndex == 8 {
			return address, false
		}
		if at(pointer) == ':' {
			if compress != -1 {
				return address, false
			}
			pointer++
			pieceIndex++
			compress = pieceIndex
			continue
		}
		value, length := 0, 0
		for length < 4 && isASCIIHex(at(pointer)) {
			v, _ := strconv.ParseUint(string(at(pointer)), 16, 8)
			value = value*0x10 + int(v)
			pointer++
			length++
		}
		if at(pointer) == '.' {
			if length == 0 {
				return address, false
			}
			pointer -= length
			if pieceIndex > 6 {
				return address, false
			}
			numbersSeen := 0
			for at(pointer) != eof {
				ipv4Piece := -1
				if numbersSeen > 0 {
					if at(pointer) == '.' && numbersSeen < 4 {
						pointer++
					} else {
						return address, false
					}
				}
				if !isASCIIDigit(at(pointer)) {
					return address, false
				}
				for isASCIIDigit(at(pointer)) {
					number := int(at(pointer) - '0')
					if ipv4Piece == -1 {
						ipv4Piece = number
					} else if ipv4Piece == 0 {
						return address, false
					} else {
						ipv4Piece = ipv4Piece*10 + number
					}
					if ipv4Piece > 255 {
						return address, false
					}
					pointer++
				}
				address[pieceIndex] = address[pieceIndex]*0x100 + uint16(ipv4Piece)
				numbersSeen++
				if numbersSeen == 2 || numbersSeen == 4 {
					pieceIndex++
				}
			}
			if numbersSeen != 4 {
				return address, false
			}
			break
		} else if at(pointer) == ':' {
			pointer++
			if at(pointer) == eof {
				return address, false
			}
		} else if at(pointer) != eof {
			return address, false
		}
		address[pieceIndex] = uint16(value)
		pieceIndex++
	}
	if compress != -1 {
		swaps := pieceIndex - compress
		pieceIndex = 7
		for pieceIndex != 0 && swaps > 0 {
			address[pieceIndex], address[compress+swaps-1] = address[compress+swaps-1], address[pieceIndex]
			pieceIndex--
			swaps--
		}
	} else if pieceIndex != 8 {
		return address, false
	}
	return address, true
}

func serializeIPv6(address [8]uint16) string {
	compress, longest := -1, 1
	for i := 0; i < 8; {
		if address[i] != 0 {
			i++
			continue
		}
		j := i
		for j < 8 && address[j] == 0 {
			j++
		}
		if j-i > longest {
			compress, longest = i, j-i
		}
		i = j
	}
	var out strings.Builder
	ignore0 := false
	for i := range 8 {
		if ignore0 && address[i] == 0 {
			continue
		}
		ignore0 = false
		if compress == i {
			if i == 0 {
				out.WriteString("::")
			} else {
				out.WriteString(":")
			}
			ignore0 = true
			continue
		}
		out.WriteString(strconv.FormatUint(uint64(address[i]), 16))
		if i != 7 {
			out.WriteByte(':')
		}
	}
	return out.String()
}

// ParseSearchParams parses a query (without "?") as application/x-www-form-urlencoded, as
// URLSearchParams reads it.
func ParseSearchParams(query string) [][2]string {
	var pairs [][2]string
	for _, sequence := range strings.Split(query, "&") {
		if sequence == "" {
			continue
		}
		name, value, _ := strings.Cut(sequence, "=")
		name = strings.ReplaceAll(name, "+", " ")
		value = strings.ReplaceAll(value, "+", " ")
		pairs = append(pairs, [2]string{
			utf8DecodeWithoutBOM(percentDecodeBytes(name)),
			utf8DecodeWithoutBOM(percentDecodeBytes(value)),
		})
	}
	return pairs
}

// FormEncode serializes pairs as URLSearchParams does: application/x-www-form-urlencoded, a space
// as "+".
func FormEncode(pairs [][2]string) string {
	var out strings.Builder
	for i, pair := range pairs {
		if i > 0 {
			out.WriteByte('&')
		}
		formEncodeTo(&out, pair[0])
		out.WriteByte('=')
		formEncodeTo(&out, pair[1])
	}
	return out.String()
}

func formEncodeTo(out *strings.Builder, value string) {
	for _, b := range []byte(strings.ToValidUTF8(WellFormed(value), "\uFFFD")) {
		switch {
		case b == ' ':
			out.WriteByte('+')
		case (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '*' || b == '-' || b == '.' || b == '_':
			out.WriteByte(b)
		default:
			fmt.Fprintf(out, "%%%02X", b)
		}
	}
}
