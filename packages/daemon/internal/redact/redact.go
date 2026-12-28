package redact

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/answerreason"
	"github.com/sjawhar/envoy/natsurl"
)

const URLNotPrinted = "(a URL that is not printed)"

const URLWithCredentials = "[a URL with credentials]"

const NotASCIIHostError = "(the request failed; its error is not printed: it names the host of an address that holds a credential, and that host is not ASCII)"

const AddressError = "(the request failed; its error is not printed: the address holds a credential, and the dialer refused it as no valid host and port)"

func HostShown(host, port string, err error) string {
	text := URLCredentials(err.Error())
	if host == "" && port == "" {
		return text
	}
	var address *net.AddrError
	switch {
	case strings.IndexFunc(host, func(r rune) bool { return r > unicode.MaxASCII }) >= 0:
		return NotASCIIHostError
	case errors.As(err, &address):
		return AddressError
	}
	if host != "" {
		text = strings.ReplaceAll(text, host, URLWithCredentials)
	}
	if port != "" {
		text = portShown(text, port)
		if n, err := strconv.Atoi(port); err == nil && strconv.Itoa(n) != port {
			text = portShown(text, strconv.Itoa(n))
		}
	}
	return text
}

func portShown(text, port string) string {
	var out strings.Builder
	needle := ":" + port
	for {
		i := strings.Index(text, needle)
		if i < 0 {
			out.WriteString(text)
			return out.String()
		}
		end := i + len(needle)
		out.WriteString(text[:i])
		if end < len(text) && '0' <= text[end] && text[end] <= '9' {
			out.WriteString(needle)
		} else {
			out.WriteString(":" + URLWithCredentials)
		}
		text = text[end:]
	}
}

// RequestError is err, a failed request to server at route, with the route's credentials withheld;
// a request failure said by its kind (answerreason.Request) prints that reason alone.
func RequestError(server, route string, err error) error {
	if reason, failed := answerreason.Request(err); failed {
		return &requestError{URL(route) + ": " + reason, err}
	}
	shown := err
	var transport *url.Error
	if errors.As(err, &transport) {
		if transport.Op == "parse" {
			return &requestError{server + ": its address does not parse as a URL", err}
		}
		shown = transport.Err
	}
	host, port := "", ""
	if u, parseErr := url.Parse(route); parseErr == nil && (u.User != nil || natsurl.UserinfoPastHost(u)) {
		host, port = u.Hostname(), u.Port()
	}
	return &requestError{URL(route) + ": " + HostShown(host, port, shown), err}
}

type requestError struct {
	text string
	err  error
}

func (e *requestError) Error() string { return e.text }
func (e *requestError) Unwrap() error { return e.err }

func URL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || natsurl.UserinfoPastHost(u) || strings.Contains(u.EscapedPath(), "@") {
		return URLNotPrinted
	}
	if u.User != nil {
		return u.Scheme + "://" + URLWithCredentials + u.EscapedPath()
	}
	u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = "", false, "", ""
	return u.String()
}

func URLCredentials(text string) string {
	if !strings.Contains(text, "://") {
		return text
	}
	var out strings.Builder
	kept := 0
	replace := func(from, to int, with string) {
		if kept == 0 {
			out.Grow(len(text))
		}
		out.WriteString(text[kept:from])
		out.WriteString(with)
		kept = to
	}
	remove := func(from, to int) { replace(from, to, "") }
	query, fragment := -1, -1
	end, lastAt, prevAt, pinned := -1, -1, -1, false
	slash, question, hash := nextByte{c: '/', at: -1}, nextByte{c: '?', at: -1}, nextByte{c: '#', at: -1}
	for at := 0; ; {
		i := strings.Index(text[at:], "://")
		if query >= 0 && (i < 0 || at+i >= query) {
			remove(query, fragment)
			at, query = fragment, -1
			continue
		}
		if i < 0 {
			break
		}
		sep := at + i
		at = sep + len("://")
		if !schemeEndsAt(text, sep) {
			continue
		}
		if end < at {
			end = at + orLen(strings.IndexFunc(text[at:], endsURL), len(text)-at)
			lastAt, prevAt, pinned = strings.LastIndexByte(text[at:end], '@'), -1, false
			if lastAt >= 0 {
				lastAt += at
				if prevAt = strings.LastIndexByte(text[at:lastAt], '@'); prevAt >= 0 {
					prevAt += at
				}
				pinned = versionPin(text[lastAt+1 : end])
			}
		}
		host := min(slash.from(text, at), question.from(text, at), hash.from(text, at), end)
		if lastAt >= host && !localFilePath(text, sep, at, host, min(question.from(text, host), hash.from(text, host), end), lastAt) &&
			!dispatchPin(text, sep, host, min(question.from(text, host), end), min(hash.from(text, host), end), end, prevAt, lastAt, pinned) {
			replace(at, end, URLWithCredentials)
			at = end
			query = -1
			continue
		}
		if strings.IndexByte(text[at:host], '@') >= 0 {
			replace(at, host, URLWithCredentials)
		}
		if fileSchemeEndsAt(text, sep) {
			continue
		}
		frag := min(hash.from(text, host), end)
		if q := question.from(text, host); q < frag {
			query, fragment = q, frag
		}
	}
	if kept == 0 {
		return text
	}
	out.WriteString(text[kept:])
	return out.String()
}

func localFilePath(text string, sep, at, host, pathEnd, lastAt int) bool {
	if !fileSchemeEndsAt(text, sep) {
		return false
	}
	if authority := text[at:host]; authority != "" && !strings.EqualFold(authority, "localhost") {
		return false
	}
	return lastAt < pathEnd
}

func dispatchPin(text string, sep, host, query, fragment, end, prevAt, lastAt int, pinned bool) bool {
	if !dispatchSchemeEndsAt(text, sep) || prevAt >= host {
		return false
	}
	if lastAt > min(query, fragment) && !(fragment < end && lastAt > fragment) {
		return false
	}
	return pinned
}

func dispatchSchemeEndsAt(text string, sep int) bool {
	return namedSchemeEndsAt(text, sep, "dispatch", false)
}

func versionPin(tail string) bool {
	if len(tail) < 2 || tail[0] != 'v' || tail[1] < '1' || tail[1] > '9' {
		return false
	}
	i := 2
	for i < len(tail) && '0' <= tail[i] && tail[i] <= '9' {
		i++
	}
	for ; i < len(tail); i++ {
		if strings.IndexByte(".,;:!?*_~)", tail[i]) < 0 {
			return false
		}
	}
	return true
}

type nextByte struct {
	c  byte
	at int
}

func (n *nextByte) from(text string, i int) int {
	if n.at < i {
		n.at = i + orLen(strings.IndexByte(text[i:], n.c), len(text)-i)
	}
	return n.at
}

func schemeEndsAt(text string, sep int) bool {
	letter := false
	for i := sep - 1; i >= 0; i-- {
		switch c := text[i]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z':
			letter = true
		case '0' <= c && c <= '9', c == '+', c == '-', c == '.':
		default:
			return letter
		}
	}
	return letter
}

func fileSchemeEndsAt(text string, sep int) bool {
	return namedSchemeEndsAt(text, sep, "file", true)
}

func namedSchemeEndsAt(text string, sep int, scheme string, fold bool) bool {
	start := sep - len(scheme)
	if start < 0 || start > 0 && schemeByte(text[start-1]) {
		return false
	}
	if fold {
		return strings.EqualFold(text[start:sep], scheme)
	}
	return text[start:sep] == scheme
}

func schemeByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'
}

func endsURL(r rune) bool {
	if r < utf8.RuneSelf {
		return EndsURLByte(byte(r))
	}
	return unicode.IsSpace(r)
}

func EndsURLByte(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\v', '\f', '\r', '"', '\'', '`', '<', '>':
		return true
	}
	return false
}

func orLen(i, n int) int {
	if i < 0 {
		return n
	}
	return i
}

func HandlerOptions(opts *slog.HandlerOptions) *slog.HandlerOptions {
	var o slog.HandlerOptions
	if opts != nil {
		o = *opts
	}
	own := o.ReplaceAttr
	o.ReplaceAttr = func(groups []string, a slog.Attr) slog.Attr {
		if own != nil {
			a = own(groups, a)
			a.Value = a.Value.Resolve()
		}
		switch a.Value.Kind() {
		case slog.KindString:
			a.Value = slog.StringValue(URLCredentials(a.Value.String()))
		case slog.KindAny:
			if text, ok := textOf(a.Value.Any()); ok {
				a.Value = slog.StringValue(URLCredentials(text))
			}
		}
		return a
	}
	return &o
}

func textOf(v any) (text string, ok bool) {
	defer func() {
		if recover() != nil {
			text, ok = "", false
		}
	}()
	switch v := v.(type) {
	case error:
		return v.Error(), true
	case fmt.Stringer:
		return v.String(), true
	}
	return "", false
}

// PrintRefusal prints an error after removing URL credentials.
func PrintRefusal(stderr io.Writer, prefix string, err error) {
	fmt.Fprintf(stderr, "%s: %s\n", prefix, URLCredentials(err.Error()))
}
