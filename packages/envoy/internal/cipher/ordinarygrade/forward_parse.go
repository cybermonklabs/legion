package ordinarygrade

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	forwardHandle    = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,200}$`)
	forwardSegment   = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,149}$`)
	forwardSHA       = regexp.MustCompile(`^[0-9a-f]{40}$`)
	forwardDigest    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	forwardImage     = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]*@sha256:[0-9a-f]{64}$`)
	forwardUTCStamp  = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?Z$`)
	forwardLinkEntry = regexp.MustCompile(`^[ \t]*<([^<>\r\n]+)>[ \t]*;[ \t]*rel="(next|prev|first|last)"[ \t]*(,|$)`)
)

const forwardZero = "0000000000000000000000000000000000000000"

func validForwardSegment(segment string) bool {
	return forwardSegment.MatchString(segment) && !strings.Contains(segment, "..") && !strings.HasSuffix(segment, ".")
}

func validForwardRepo(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	return ok && len(repo) <= 150 && validForwardSegment(owner) && validForwardSegment(name)
}

func validForwardWorkflow(workflow string) bool {
	name, ok := strings.CutPrefix(workflow, ".github/workflows/")
	return ok && validForwardSegment(name) && (strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml"))
}

func validForwardRef(ref string) bool {
	if len(ref) > 512 {
		return false
	}
	for _, part := range strings.Split(ref, "/") {
		if !validForwardSegment(part) || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func forwardCommit(sha string) bool { return sha != forwardZero && forwardSHA.MatchString(sha) }

func forwardTime(t time.Time) bool { return !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999 }

func readForwardTime(value string) time.Time {
	if !forwardUTCStamp.MatchString(value) {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, value)
	return t
}

func forwardID(value string) int64 {
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != value {
		return 0
	}
	return n
}

func forwardTarget(target string) (string, url.Values, bool) {
	if len(target) == 0 || len(target) > forwardMaxTarget || !strings.HasPrefix(target, "/") ||
		strings.HasPrefix(target, "//") || !printableForwardASCII(target) || strings.ContainsAny(target, "#\\") {
		return "", nil, false
	}
	u, err := url.ParseRequestURI(target)
	if err != nil || u.IsAbs() || u.Host != "" || u.ForceQuery || u.RawPath != "" ||
		strings.Contains(u.EscapedPath(), "%") || strings.Contains(u.Path, "//") || strings.HasSuffix(u.Path, "/") {
		return "", nil, false
	}
	for _, part := range strings.Split(u.Path[1:], "/") {
		if !validForwardSegment(part) {
			return "", nil, false
		}
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil || strings.Contains(u.RawQuery, "&&") || strings.HasPrefix(u.RawQuery, "&") || strings.HasSuffix(u.RawQuery, "&") {
		return "", nil, false
	}
	for _, values := range query {
		if len(values) != 1 || values[0] == "" || !printableForwardASCII(values[0]) {
			return "", nil, false
		}
	}
	return u.Path, query, true
}

func printableForwardASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func equalForwardQuery(a, b url.Values) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if !slices.Equal(value, b[key]) {
			return false
		}
	}
	return true
}

func forwardPageQuery(page int) url.Values {
	return url.Values{"per_page": {strconv.Itoa(forwardPageSize)}, "page": {strconv.Itoa(page)}}
}

func forwardHeaderValues(h http.Header, name string) []string {
	var values []string
	for key, raw := range h {
		if strings.EqualFold(key, name) {
			values = append(values, raw...)
		}
	}
	return values
}

func nextForwardLink(header http.Header) (string, bool) {
	values := forwardHeaderValues(header, "Link")
	if len(values) == 0 {
		return "", true
	}
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 16384 {
		return "", false
	}
	var next string
	relations := make(map[string]bool, 4)
	remaining := values[0]
	for remaining != "" {
		parts := forwardLinkEntry.FindStringSubmatch(remaining)
		if parts == nil || relations[parts[2]] || (parts[3] == "," && len(parts[0]) == len(remaining)) {
			return "", false
		}
		relations[parts[2]] = true
		if parts[2] == "next" {
			next = parts[1]
		}
		remaining = remaining[len(parts[0]):]
	}
	return next, true
}

// ActivityNextCursor reads the Link field of a page of a ref's activity with the forward path's
// parser, which takes GitHub's form of the field alone: link-values `<target>; rel="…"`, with
// next, prev, first or last as the relation type, each at most once. It answers the `after`
// cursor of the next link, or "" when the page links no next page. Its second answer is false
// when the field is in another form, or when the next link's target holds no single, nonempty
// `after` cursor.
func ActivityNextCursor(header http.Header) (string, bool) {
	link, ok := nextForwardLink(header)
	if !ok || link == "" {
		return "", ok
	}
	target, err := url.Parse(link)
	if err != nil {
		return "", false
	}
	cursor := target.Query()["after"]
	if len(cursor) != 1 || cursor[0] == "" {
		return "", false
	}
	return cursor[0], true
}

func (f *Forward) linkQuery(link, route string) (url.Values, bool) {
	target, ok := strings.CutPrefix(link, githubAPI)
	if !ok {
		return nil, false
	}
	path, query, ok := forwardTarget(target)
	return query, ok && (path == f.root+route || path == "/repositories/"+strconv.FormatInt(f.scope.RepositoryID, 10)+route)
}

func forwardNextLink(target string) string { return "<" + githubAPI + target + `>; rel="next"` }

func decodeForwardJSON(data []byte, target any, closed bool) bool {
	if len(data) == 0 {
		return false
	}
	shape := json.NewDecoder(bytes.NewReader(data))
	shape.UseNumber()
	if !validForwardJSONValue(shape, 0) {
		return false
	}
	if _, err := shape.Token(); err != io.EOF {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if closed {
		decoder.DisallowUnknownFields()
	}
	return decoder.Decode(target) == nil
}

func validForwardJSONValue(decoder *json.Decoder, depth int) bool {
	if depth > 64 {
		return false
	}
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	switch token {
	case json.Delim('{'):
		keys := make(map[string]bool)
		for decoder.More() {
			keyToken, err := decoder.Token()
			key, ok := keyToken.(string)
			if err != nil || !ok || !printableForwardASCII(key) {
				return false
			}
			key = strings.ToLower(key)
			if keys[key] || !validForwardJSONValue(decoder, depth+1) {
				return false
			}
			keys[key] = true
		}
	case json.Delim('['):
		for decoder.More() {
			if !validForwardJSONValue(decoder, depth+1) {
				return false
			}
		}
	default:
		_, delimiter := token.(json.Delim)
		return !delimiter
	}
	_, err = decoder.Token()
	return err == nil
}
