// Package redact removes the credentials a URL can carry from text the daemon did not write: a
// far side's error, an HTTP client's error, a log line. Such text can hold a URL with a token in
// its query or in its userinfo (a redirect to a signed download, a DSN, a remote with a token as
// its user name), and the daemon carries it on into a claim, the state, the store and the log.
//
// The rule is for error text only. Text that a person or an agent wrote (a handoff summary, a
// review body, an ask's note) keeps its links whole, query included (`?plain=1#L10`, `?pr=M`), so
// the store's own rule (internal/store/storetext.Text) does not apply this one.
//
// The daemon's own log takes the rule in its handler (HandlerOptions). The log of the worker's and
// the pod's own processes (the commands cmd/legion's podLogs names) takes it whole, through
// Writer: such a log mixes a far side's error with what an agent wrote (a tool call's summary),
// and a link of an agent's that loses its query in that log keeps it everywhere else.
//
// A far side's text that is cut to a bound is cut here, by Runes, Bytes or Tail, which give the
// whole text through URLCredentials before they cut it, or by Read, for a text a bounded read cut
// already. A far side is anything outside the process that writes the text: an HTTP answer, a
// child process's output, a frame from the daemon or the agent, a kubelet's message, an error that
// wraps any of those. The order is the point: a cut made before the rule can stop inside a URL's
// userinfo or its query and leave a part of either where the rule no longer finds it. Every such
// cut in the legion binary, the daemon's and the pod's commands alike, is one of theirs but those
// named here, each of which says where it cuts and what of a URL's credential it can keep: the
// role log's cut of a line longer than its bound (the launcher's logLineCut); the sandbox's drop
// of the head a cut log read starts inside, up to its first newline or else its first byte that
// ends a URL (dropCutHead, which readLog and lastBytes share), and readLog's drop of the line its
// read bound stopped inside; storetext.LogWhole's parts of a text the rule has read whole; and a
// detail whose own rules have masked every userinfo before its cut (capabilities' cleanDetail). A
// text the URL rule has already read whole, through URLCredentials or one of these helpers, may be
// cut by any means after it, as the workflow's quote of a failed claim's sentence and its death
// account is (quoteBounded): the supervisor keeps both through storetext's FarSideError and
// FarSideText. So what is cut and how is read from their callers and those rather than from every
// way Go shortens a string.
package redact

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/natsurl"
)

// URLNotPrinted stands for a URL value URL will not print.
const URLNotPrinted = "(a URL that is not printed)"

// URLWithCredentials stands in place of the authority of a URL whose authority holds an "@", in
// what URL, URLCredentials and the state's endpointOf print: its userinfo is a credential, and a
// password holding an unencoded "@" leaves its tail after the last "@", which reads as a host
// (`http://user:p@ssword` names the host `ssword`), so nothing of such an authority is printed.
// URLCredentials writes it for the whole of a URL with an "@" past its host
// (natsurl.UserinfoPastHost).
const URLWithCredentials = "[a URL with credentials]"

// NotASCIIHostError stands for the error of a request to a URL with credentials whose host is not
// ASCII (HostShown).
const NotASCIIHostError = "(the request failed; its error is not printed: it names the host of an address that holds a credential, and that host is not ASCII)"

// AddressError stands for the error of a request to a URL with credentials whose address the
// dialer refused as no host and port (*net.AddrError, `address <port>: invalid port`): the part it
// quotes can be a password's head that url.Parse read as the port (HostShown).
const AddressError = "(the request failed; its error is not printed: the address holds a credential, and the dialer refused it as no valid host and port)"

// HostShown is err, the error of a request to host and port, the address of a URL that holds a
// user name, a password or an "@" past its host, as a line prints it: through the URL rule
// (URLCredentials), with the host and the port written as URLWithCredentials. A dial's or a
// resolver's error names the host (`lookup <host>: no such host`) and the port (`dial tcp
// <ip>:<port>`), and either can be part of the credential: a password holding an unencoded "@"
// leaves its tail where the host goes, and a credential holding a "/" whose head is digits leaves
// that head where the port goes (`http://user:4821/<tail>@host`). A host that is not ASCII is dialed
// by its ASCII form (`xn--…`, its ASCII letters kept, lower-cased), which no replacement of the host
// as written finds, so such an error is NotASCIIHostError alone; and an address the dialer refused
// as no host and port is AddressError alone, since *net.AddrError quotes the part it refused. The
// port is masked as written and as the dialer writes it back, a number with no leading zeros
// (`:0048213` is dialed and printed as `:48213`). A host and port of "" (no credential, or none
// parsed) leave the text as the URL rule writes it.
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

// RequestError is err, the error of a request of route that got no answer (http.Client.Do's, a
// body read's, or http.NewRequest's), as a line, a refusal or a stored error prints it. route is
// a URL the daemon was configured with, and it can carry a credential: a user name and a password,
// one holding an unencoded "@" whose tail url.Parse reads as the host, or a credential holding a
// "/", "?" or "#" whose head it reads as the host and the port. So the error names route through
// URL, never as *url.Error quotes it (only a password masked); the error under it through the URL
// rule (URLCredentials), and, when route holds a user name, a password or an "@" past its host,
// through HostShown, since a dial's or a resolver's error names the host and the port (`lookup
// <the password's tail>: no such host`, its `xn--` form, or `address <the password's head>: invalid
// port`); and a route that does not parse in fixed words naming server, since url.Parse's error
// quotes what it could not read (`invalid port ":<the password's head>"`). The error unwraps to
// err, so errors.Is and errors.As (a deadline, a refused certificate, a TLS alert) still read the
// request's own error.
func RequestError(server, route string, err error) error {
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

// URL is raw, one value known to be a URL (a setting's, an environment variable's), as a line
// prints it: read by url.Parse, with its query and fragment removed, and its authority, when it
// holds an "@", as URLWithCredentials. The rule on text, URLCredentials, finds a URL's end at a
// character such as "'", which a password may hold; a value known to be a URL is read whole here
// instead. A raw that does not parse as a URL with a host, or that holds an "@" past its host
// (natsurl.UserinfoPastHost: where a credential holding a "/", "?" or "#" written in the userinfo
// lands, its head read as the host), prints as URLNotPrinted.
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

// URLCredentials is text with the query of every URL written in it removed, but for the query of
// a `file:` URL, the authority of every URL whose authority holds an "@" written as
// URLWithCredentials, and every URL with an "@" past its host written whole, after its "://", as
// URLWithCredentials.
//
// A URL starts at <scheme>://, where the scheme is a letter followed by letters, digits, "+", "-"
// or ".". It ends at the first white-space character, `"`, `'`, "`", "<" or ">" after the "://",
// or at the end of the text, so a URL that an error quotes (Go's %q, as a *url.Error writes its
// URL) or writes inside <…> ends where the quote does. In the URL:
//
//   - the authority runs from after the "://" up to the first "/", "?" or "#". One that holds an
//     "@" holds userinfo, a password and a token written as the user name alike, and a password
//     holding an unencoded "@" leaves its tail after the last "@", which reads as a host; such an
//     authority is written URLWithCredentials, nothing of it kept;
//   - an "@" after the authority, in the path, the query or the fragment, is where a credential
//     holding a "/", "?" or "#" written in the userinfo lands, its head then read as the authority
//     (`https://<head>?<tail>@host`): such a URL is written URLWithCredentials from its "://" to
//     its end, nothing of it kept (natsurl.UserinfoPastHost's rule, read on the text). A file URL
//     of this machine, its authority empty or `localhost`, keeps an "@" in its path: RFC 8089
//     gives it no userinfo to write a credential in, and a path's own "@" is common there
//     (`file:///…/node_modules/@scope/…`). An "@" in such a URL's query or fragment, or in any
//     file URL that names a host, marks it as any other. A Dispatch reference (dispatchPin) keeps
//     the one "@" past its host that pins a version, `@v<N>`, in its path (a document's version,
//     `artifact/<slug>@v2`) or its fragment (a block's, `#b-<id>@v2`): Dispatch writes every
//     other "@" of a reference encoded, so a raw one there is only ever a pin, and no request
//     dials a `dispatch:` URL, so nothing reads a host from it. Its "@" in the query, a second
//     "@" past its host, or any other word after the "@" marks it as any other;
//   - the fragment starts at the first "#" after the authority, and it stays. A "?" after that "#"
//     is the fragment's;
//   - the query runs from the first "?" after the authority up to the fragment, or up to the end
//     of the URL, and it is removed with its "?". A URL whose scheme is `file`, in any case, keeps
//     its query: no network request carries a `file:` URL, and its query is a module loader's own
//     (`?mtime=1`), which a message naming the module it loaded must keep.
//
// The rule names no parameter it removes: a list of the names a credential goes by fails open, on
// each name a service picks that the list lacks (`X-Amz-Signature`, `X-Goog-Credential`, `code`,
// `state`, `client_assertion`), so every other URL loses its whole query.
//
// A URL written in the path or the fragment of another (a redirect's target, an archived page)
// is a URL of its own, under the same rule; one holding an "@" puts that "@" past the other's
// host too, so the other is written whole as the mark. One written in a query goes with that
// query, a `file:` URL's own query aside. Nothing else changes: the scheme, an authority with no
// "@", the path, the fragment and every word around the URLs stay as written. Neither a part nor
// the length of a credential is left, and URLCredentials(URLCredentials(s)) == URLCredentials(s):
// URLWithCredentials holds a space, which ends the URL it stands in.
//
// A text the rule does not change, a text with no "://" above all, is returned as it is, with no
// allocation. The rule takes time linear in the text's length, a run of "://" that nothing ends
// included.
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

// EndsURLByte reports whether c is a byte that ends a URL for URLCredentials: an ASCII white-space
// character, `"`, `'`, "`", "<" or ">". None of them is part of a longer UTF-8 sequence, so a cut
// just after one never splits a rune.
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

// HandlerOptions is a copy of opts, or of the zero options when opts is nil, whose ReplaceAttr
// gives the text of every attribute through URLCredentials: a string value, an error value (its
// Error()) and a fmt.Stringer value (its String()), the record's message among them. An error or a
// Stringer comes out as a string attribute of what the rule leaves. Every other value (a number, a
// time, a bool, any other type) stays as it is. The caller's own ReplaceAttr, when opts has one,
// runs first, and the rule reads what it returns. A handler calls ReplaceAttr for each attribute
// inside a group and for each attribute a Logger.With carries too, so those take the rule as well.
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
