package main

// The comparison the two-build version tests (twobuild_versions_test.go, `go test -tags
// twobuild`) hold each answer to: the manifest of what the previous build answered to each read of
// a route that returns version text, and how a later answer of the same read differs from it. This
// file carries no build constraint, so the untagged run holds the comparison to its control
// (TestAManifestEntryChangedByOneByteFailsTheComparisonNamingItsVersionAndRoute) with no build of
// the previous release.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// versionRead is one read of a route that returns version text: what it reads, as a failure names
// it (a version, a document or a list), the route of the table it reaches as the route names
// itself ("GET <pattern>"), the request (its path and query), and whether it asks for the display
// trees (Dispatch-Trees: 1).
type versionRead struct {
	subject string
	route   string
	target  string
	trees   bool
}

func (r versionRead) String() string {
	if r.trees {
		return r.route + " (" + r.target + ", with Dispatch-Trees: 1)"
	}
	return r.route + " (" + r.target + ")"
}

// key is what a manifest keeps the read's answer under: its request and its trees header.
func (r versionRead) key() string {
	return r.target + " trees=" + strconv.FormatBool(r.trees)
}

// versionAnswer is one answer of a read: its status, its headers and its body as sent.
type versionAnswer struct {
	status int
	header http.Header
	body   []byte
}

// unreadMember is a member of a route's JSON answers that a server makes again on each read, so two
// reads of one state differ in it: the comparison leaves it out, with the reason. path names it
// from the answer's top level.
type unreadMember struct {
	route  string
	path   []string
	reason string
}

// unreadMembers is every member the comparison leaves out, by route. They are the members
// TestADeltaRowReadsAsItsWholeRow (internal/dispatch/api) leaves out, for the same reasons.
var unreadMembers = []unreadMember{
	{"GET /api/v1/search", []string{"took_ms"}, "how long the search ran, which each read times on its own clock"},
	{"GET /api/v1/search", []string{"search_id"}, "the id of the search's own record, which each search writes afresh"},
	{"GET /api/v1/search/results", []string{"took_ms"}, "how long the search ran, which each read times on its own clock"},
	{"GET /api/v1/search/results", []string{"search_id"}, "the id of the search's own record, which each search writes afresh"},
	{"GET /api/v2/search-results", []string{"took_ms"}, "how long the search ran, which each read times on its own clock"},
	{"GET /api/v2/search-results", []string{"search_id"}, "the id of the search's own record, which each search writes afresh"},
	{"GET /api/v2/asks", []string{"as_of"}, "the moment the list was read, which each read takes from its own clock"},
}

// unreadHeaders is every header the comparison leaves out of every answer, with the reason. A
// served answer carries both, where TestADeltaRowReadsAsItsWholeRow's recorder carries neither.
var unreadHeaders = []struct{ name, reason string }{
	{"Date", "the moment the process wrote the answer, which each answer takes from its process's own clock"},
	{"Content-Length", "the length of the body, which the body's own comparison holds; a member left out above changes it with that member"},
}

// presenceHeaders is every header whose value differs between two answers of one state by design,
// by route, with the reason. The comparison holds such a header to being on the answer exactly
// where the manifest's answer carries it, and reads no value of it: the body's own comparison
// holds the answer.
var presenceHeaders = []struct{ route, name, reason string }{
	{"GET /api/v1/issues/{key}/references", "ETag",
		"the validator of a reference list names the serving build's commit and its display-tree parser (api's referencesETag, which listETag ends), so that no validator one build gave answers another build's reading"},
	{"GET /api/v1/references/questions", "ETag",
		"the validator of a question map is its state sealed under AES-256-GCM with a random nonce on each answer (api's questionMapETagSeal), so two answers of one state carry two values"},
}

// conditionalReadHeaders are the headers of a conditional read (RFC 9110 §13.1.2, RFC 9111
// §5.2): a strong ETag that hashes the bytes an answer sends and the Cache-Control that comes with
// it, which api's tagAnswers puts on every /api/v2 JSON answer and no /api/v1 one. A previous
// release that has no such layer answers /api/v2 untagged, so on a route under
// conditionalReadPrefix the comparison leaves such a header out of an answer whose manifest answer
// carries none: its body, which the comparison holds, is what it validates. Where the manifest's
// answer carries one, and on every other route, the comparison holds it as any other header.
var conditionalReadHeaders = []string{"ETag", "Cache-Control"}

// conditionalReadPrefix is the start of every route whose answers tagAnswers tags.
const conditionalReadPrefix = "GET /api/v2/"

// answerDifference says how got differs from want, two answers of one read of route, and is empty
// when it does not: the status, every header but unreadHeaders and, on a route under
// conditionalReadPrefix, a conditionalReadHeaders header that want lacks, each of route's
// presenceHeaders by its presence alone, and the body, decoded where want is JSON and compared
// but for route's unreadMembers, and byte for byte where it is not.
func answerDifference(route string, want, got versionAnswer) string {
	if want.status != got.status {
		return fmt.Sprintf("it answered %d %s, where the manifest holds %d %s",
			got.status, abbreviatedBody(got.body), want.status, abbreviatedBody(want.body))
	}
	wantHeader, gotHeader := want.header.Clone(), got.header.Clone()
	for _, unread := range unreadHeaders {
		wantHeader.Del(unread.name)
		gotHeader.Del(unread.name)
	}
	for _, named := range presenceHeaders {
		if named.route != route {
			continue
		}
		key := http.CanonicalHeaderKey(named.name)
		_, wanted := wantHeader[key]
		_, carried := gotHeader[key]
		if wanted != carried {
			return fmt.Sprintf("it carries the header %s %t, where the manifest's answer carries it %t", named.name, carried, wanted)
		}
		wantHeader.Del(key)
		gotHeader.Del(key)
	}
	if strings.HasPrefix(route, conditionalReadPrefix) {
		for _, name := range conditionalReadHeaders {
			if key := http.CanonicalHeaderKey(name); wantHeader[key] == nil {
				gotHeader.Del(key)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wantHeader)) {
		if !slices.Equal(wantHeader.Values(name), gotHeader.Values(name)) {
			return fmt.Sprintf("its header %s is %q, where the manifest holds %q", name, gotHeader.Values(name), wantHeader.Values(name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(gotHeader)) {
		if _, held := wantHeader[name]; !held {
			return fmt.Sprintf("it carries the header %s %q, which the manifest's answer does not", name, gotHeader.Values(name))
		}
	}
	if !strings.HasPrefix(want.header.Get("Content-Type"), "application/json") {
		if !bytes.Equal(want.body, got.body) {
			return fmt.Sprintf("its %d bytes %s are not the manifest's %d bytes %s",
				len(got.body), abbreviatedBody(got.body), len(want.body), abbreviatedBody(want.body))
		}
		return ""
	}
	wantDoc, wantErr := decodeVersionJSON(want.body)
	gotDoc, gotErr := decodeVersionJSON(got.body)
	if wantErr != nil || gotErr != nil {
		return fmt.Sprintf("its JSON reads %v, and the manifest's %v (it answered %s, the manifest holds %s)",
			gotErr, wantErr, abbreviatedBody(got.body), abbreviatedBody(want.body))
	}
	for _, member := range unreadMembers {
		if member.route == route {
			dropVersionMember(wantDoc, member.path)
			dropVersionMember(gotDoc, member.path)
		}
	}
	if difference, found := versionJSONDifference("", wantDoc, gotDoc); found {
		return difference
	}
	return ""
}

// decodeVersionJSON is body as JSON, its numbers kept as written.
func decodeVersionJSON(body []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return value, nil
}

// dropVersionMember deletes the member path names from value, an answer decoded as JSON.
func dropVersionMember(value any, path []string) {
	object, ok := value.(map[string]any)
	if !ok || len(path) == 0 {
		return
	}
	if len(path) == 1 {
		delete(object, path[0])
		return
	}
	dropVersionMember(object[path[0]], path[1:])
}

// versionJSONDifference is the first member at which got differs from want, by JSON pointer.
func versionJSONDifference(path string, want, got any) (string, bool) {
	switch wanted := want.(type) {
	case map[string]any:
		held, ok := got.(map[string]any)
		if !ok {
			break
		}
		keys := slices.Collect(maps.Keys(wanted))
		for key := range held {
			if _, in := wanted[key]; !in {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		for _, key := range keys {
			wantMember, wantHeld := wanted[key]
			gotMember, gotHeld := held[key]
			member := path + "/" + key
			switch {
			case !gotHeld:
				return fmt.Sprintf("%s is not in the answer, and is %s in the manifest", member, abbreviatedValue(wantMember)), true
			case !wantHeld:
				return fmt.Sprintf("%s is %s, and is not in the manifest's answer", member, abbreviatedValue(gotMember)), true
			}
			if difference, found := versionJSONDifference(member, wantMember, gotMember); found {
				return difference, true
			}
		}
		return "", false
	case []any:
		held, ok := got.([]any)
		if !ok {
			break
		}
		for index := range min(len(wanted), len(held)) {
			if difference, found := versionJSONDifference(path+"/"+strconv.Itoa(index), wanted[index], held[index]); found {
				return difference, true
			}
		}
		if len(wanted) != len(held) {
			return fmt.Sprintf("%s holds %d elements, and %d in the manifest", cmp.Or(path, "the answer"), len(held), len(wanted)), true
		}
		return "", false
	}
	if reflect.DeepEqual(want, got) {
		return "", false
	}
	return fmt.Sprintf("%s is %s, and %s in the manifest", cmp.Or(path, "the answer"), abbreviatedValue(got), abbreviatedValue(want)), true
}

// abbreviatedBody is body quoted, cut to a length a failure line can hold.
func abbreviatedBody(body []byte) string {
	const most = 240
	if len(body) <= most {
		return strconv.Quote(string(body))
	}
	return strconv.Quote(string(body[:most])) + fmt.Sprintf("… (%d bytes)", len(body))
}

// abbreviatedValue is value as JSON, cut to a length a failure line can hold.
func abbreviatedValue(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return abbreviatedBody(encoded)
}

// versionManifest is the answer of each of reads, kept by the read's key: what one build answered
// to them at one time. The manifest of the two-build tests is the previous build's reading, which
// every later reading of the same reads is held to (differences).
type versionManifest struct {
	reads   []versionRead
	answers map[string]versionAnswer
}

// readEvery is a reading of reads: read's answer to each, in order.
func readEvery(reads []versionRead, read func(versionRead) versionAnswer) versionManifest {
	reading := versionManifest{reads: reads, answers: make(map[string]versionAnswer, len(reads))}
	for _, r := range reads {
		reading.answers[r.key()] = read(r)
	}
	return reading
}

// difference says how reading's answer to read differs from the manifest's, naming what read
// reads, its route and its request, and is empty when it does not.
func (m versionManifest) difference(read versionRead, reading versionManifest) string {
	want, recorded := m.answers[read.key()]
	got, answered := reading.answers[read.key()]
	var difference string
	switch {
	case !recorded:
		difference = "the manifest holds no answer to it"
	case !answered:
		difference = "the reading holds no answer to it"
	default:
		difference = answerDifference(read.route, want, got)
	}
	if difference == "" {
		return ""
	}
	return read.subject + ", " + read.String() + ": " + difference
}

// differences is one line for each read of the manifest whose answer in reading differs from the
// manifest's (difference), in the manifest's order.
func (m versionManifest) differences(reading versionManifest) []string {
	var lines []string
	for _, read := range m.reads {
		if line := m.difference(read, reading); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// withOneByteChanged is the manifest with the answer to read changed by one byte of its body: the
// last ASCII letter or digit, moved to its neighbour, so a JSON body stays JSON. It is the control
// of the comparison: the changed entry must fail it, naming read's version and route, so the
// control reads an entry whose last letter or digit is no member unreadMembers leaves out, as a
// version's raw bytes are. A body that holds no letter or digit fails t.
func (m versionManifest) withOneByteChanged(t *testing.T, read versionRead) versionManifest {
	t.Helper()
	answer, recorded := m.answers[read.key()]
	if !recorded {
		t.Fatalf("the manifest holds no answer to %s, %s, to change", read.subject, read)
	}
	body := bytes.Clone(answer.body)
	at := bytes.LastIndexFunc(body, func(r rune) bool {
		return r < 0x80 && ('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9')
	})
	if at < 0 {
		t.Fatalf("the manifest's answer to %s, %s, holds no ASCII letter or digit to change: %s", read.subject, read, abbreviatedBody(body))
	}
	switch body[at] {
	case 'a', 'A', '0':
		body[at]++
	default:
		body[at]--
	}
	changed := versionManifest{reads: m.reads, answers: maps.Clone(m.answers)}
	answer.body = body
	changed.answers[read.key()] = answer
	return changed
}

// The comparison the two-build version tests hold each answer to. A later reading that differs
// from the manifest only in what the comparison leaves out (the Date and Content-Length headers,
// the search's took_ms and search_id, the value of the issue references' ETag, which names the
// build that answered, the value of the question map's ETag, which each answer seals afresh, and
// an ETag and Cache-Control on an /api/v2 answer whose manifest answer carries none) differs in
// nothing. Each entry of the manifest changed by one byte (withOneByteChanged), a raw download
// and five JSON answers, fails the comparison with one line, which names that entry's version and
// route; so does a header or a member the later answer adds, a status it changes, an ETag and
// Cache-Control an /api/v1 answer adds, an issue references or question map answer that drops its
// ETag, and a download whose ETag, which the manifest's answer carries, changes.
func TestAManifestEntryChangedByOneByteFailsTheComparisonNamingItsVersionAndRoute(t *testing.T) {
	t.Parallel()
	const versionRoute = "GET /api/v1/artifacts/{id}/versions/{number}"
	reads := []versionRead{
		{subject: "chain.md version 3", route: versionRoute, target: "/api/v1/artifacts/a1/versions/3?download=true"},
		{subject: "chain.md version 3", route: versionRoute, target: "/api/v1/artifacts/a1/versions/3", trees: true},
		{subject: "the search for zeppelin", route: "GET /api/v1/search", target: "/api/v1/search?q=zeppelin"},
		{subject: "the issue's references", route: "GET /api/v1/issues/{key}/references", target: "/api/v1/issues/RBK-1/references"},
		{subject: "chain.md version 3", route: "GET /api/v2/artifacts/{id}/versions/{number}", target: "/api/v2/artifacts/a1/versions/3", trees: true},
		{subject: "the spec's questions", route: "GET /api/v1/references/questions", target: "/api/v1/references/questions?id=a1&kind=artifact"},
	}
	header := func(contentType string, length int) http.Header {
		return http.Header{
			"Content-Type":   {contentType},
			"Date":           {"Fri, 04 Dec 2026 05:00:00 GMT"},
			"Content-Length": {strconv.Itoa(length)},
		}
	}
	answer := func(contentType, body string) versionAnswer {
		return versionAnswer{status: http.StatusOK, header: header(contentType, len(body)), body: []byte(body)}
	}
	recorded := map[string]versionAnswer{
		reads[0].key(): func() versionAnswer {
			download := answer("text/markdown; charset=utf-8", "# Chain\n\nThe lighthouse of version 3.\n")
			download.header.Set("ETag", `"chain-v3"`)
			return download
		}(),
		reads[1].key(): answer("application/json", `{"number":3,"markdown":"# Chain\n\nThe lighthouse of version 3.\n","markdown_tree":{"type":"doc"}}`),
		reads[2].key(): answer("application/json", `{"took_ms":7,"search_id":"s1","results":[{"id":"a1","rank":0.5}]}`),
		reads[3].key(): func() versionAnswer {
			references := answer("application/json", `{"members":[{"ref_key":"RBK-1","versions":[{"number":3,"size":39}]}]}`)
			references.header.Set("ETag", `"previous-build"`)
			return references
		}(),
		reads[4].key(): answer("application/json", `{"number":3,"markdown":"# Chain\n\nThe lighthouse of version 3.\n"}`),
		reads[5].key(): func() versionAnswer {
			questions := answer("application/json", `{"questions":[{"block_id":"q1","ref":"dispatch://RBK-1/ask/k1"}]}`)
			questions.header.Set("ETag", `"qm3.sealed-under-one-nonce"`)
			return questions
		}(),
	}
	manifest := readEvery(reads, func(r versionRead) versionAnswer { return recorded[r.key()] })
	later := readEvery(reads, func(r versionRead) versionAnswer {
		answer := recorded[r.key()]
		answer.header = answer.header.Clone()
		answer.header.Set("Date", "Fri, 04 Dec 2026 05:00:09 GMT")
		if r.route == "GET /api/v1/search" {
			answer.body = []byte(`{"took_ms":12,"search_id":"s2","results":[{"id":"a1","rank":0.5}]}`)
			answer.header.Set("Content-Length", strconv.Itoa(len(answer.body)))
		}
		if r == reads[4] {
			answer.header.Set("ETag", `"sha256-of-the-answer"`)
			answer.header.Set("Cache-Control", "private, no-cache")
		}
		if r == reads[3] {
			answer.header.Set("ETag", `"current-build"`)
		}
		if r == reads[5] {
			answer.header.Set("ETag", `"qm3.sealed-under-another-nonce"`)
		}
		return answer
	})
	if differences := manifest.differences(later); len(differences) != 0 {
		t.Fatalf("a reading that differs only in the Date and Content-Length headers, the search's took_ms and search_id, the issue references' and the question map's ETag values, and the ETag and Cache-Control an /api/v2 answer adds differs from the manifest:\n%s",
			strings.Join(differences, "\n"))
	}

	for _, read := range reads {
		differences := manifest.withOneByteChanged(t, read).differences(later)
		if len(differences) != 1 || !strings.HasPrefix(differences[0], read.subject+", "+read.route+" ("+read.target) {
			t.Errorf("the manifest with its answer to %s, %s, changed by one byte fails the comparison with %q; want one line naming that version and route",
				read.subject, read, differences)
		}
	}

	for _, change := range []struct {
		name   string
		change func(*versionAnswer)
	}{
		{"a header the answer adds", func(a *versionAnswer) { a.header.Set("X-Content-Type-Options", "nosniff") }},
		{"an ETag and Cache-Control an /api/v1 answer adds", func(a *versionAnswer) {
			a.header.Set("ETag", `"v3"`)
			a.header.Set("Cache-Control", "private, no-cache")
		}},
		{"a member the answer adds", func(a *versionAnswer) {
			a.body = []byte(`{"number":3,"markdown":"# Chain\n\nThe lighthouse of version 3.\n","markdown_tree":{"type":"doc"},"text_form":2}`)
		}},
		{"a status the answer changes", func(a *versionAnswer) { a.status = http.StatusInternalServerError }},
	} {
		changed := readEvery(reads, func(r versionRead) versionAnswer {
			answer := later.answers[r.key()]
			answer.header = answer.header.Clone()
			if r == reads[1] {
				change.change(&answer)
			}
			return answer
		})
		if differences := manifest.differences(changed); len(differences) != 1 || !strings.HasPrefix(differences[0], reads[1].subject+", "+reads[1].route) {
			t.Errorf("%s fails the comparison with %q; want one line naming %s, %s", change.name, differences, reads[1].subject, reads[1])
		}
	}

	for _, held := range []versionRead{reads[3], reads[5]} {
		dropped := readEvery(reads, func(r versionRead) versionAnswer {
			answer := later.answers[r.key()]
			answer.header = answer.header.Clone()
			if r == held {
				answer.header.Del("ETag")
			}
			return answer
		})
		if differences := manifest.differences(dropped); len(differences) != 1 || !strings.HasPrefix(differences[0], held.subject+", "+held.route) {
			t.Errorf("an answer to %s with no ETag fails the comparison with %q; want one line naming %s, %s", held.route, differences, held.subject, held)
		}
	}

	retagged := readEvery(reads, func(r versionRead) versionAnswer {
		answer := later.answers[r.key()]
		answer.header = answer.header.Clone()
		if r == reads[0] {
			answer.header.Set("ETag", `"chain-v3-moved"`)
		}
		return answer
	})
	if differences := manifest.differences(retagged); len(differences) != 1 || !strings.HasPrefix(differences[0], reads[0].subject+", "+reads[0].route) {
		t.Errorf("a download whose ETag the manifest's answer carries, changed, fails the comparison with %q; want one line naming %s, %s", differences, reads[0].subject, reads[0])
	}
}
