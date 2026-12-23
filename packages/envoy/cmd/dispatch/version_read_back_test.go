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

// unreadHeaders is every header whose value the comparison leaves out of every answer, with the
// reason. A served answer carries both, where TestADeltaRowReadsAsItsWholeRow's recorder carries
// neither. Where presence is set, the comparison still holds whether each answer carries the
// header: a Content-Length beside a chunked answer is a fact of the header that the body cannot
// hold.
var unreadHeaders = []struct {
	name, reason string
	presence     bool
}{
	{"Date", "the moment the process wrote the answer, which each answer takes from its process's own clock", false},
	{"Content-Length", "the length of the body, which the body's own comparison holds; an addition, or a member unreadMembers leaves out, changes it with that member", true},
}

// readingBuilds is which builds gave the two readings a comparison holds: the base, which is the
// previous release's reading, and the other, which the comparison holds to the base.
type readingBuilds int

const (
	// oneBuild is two readings of one build: a member that one answer holds and the other lacks is
	// a difference.
	oneBuild readingBuilds = iota
	// acrossBuilds is the previous release's reading as the base and this build's as the other: a
	// JSON member that only this build's answer holds is an addition, which a deployed client
	// ignores, so the comparison names it and compares nothing below it. So is a query key that
	// only this build's refusal of an undeclared key declares (declaredKeysAdded).
	acrossBuilds
)

// jsonPointerToken writes a member's name as a reference token of a JSON pointer (RFC 6901 §3).
var jsonPointerToken = strings.NewReplacer("~", "~0", "/", "~1")

// answerDifference says how other differs from base, two answers of one read of route, and is
// empty when it does not, with the JSON pointer of each addition it found (readingBuilds). base is
// the previous release's answer, or the earlier of two answers of one build. It holds the status;
// every header, its presence and its values, but the value of each of unreadHeaders, whose
// presence it holds where that entry says so, and an ETag by its presence alone:
// both answers carry one or neither does, and its value is each build's own validator; and the
// body, byte for byte where base is not JSON, and where it is, decoded and compared but for route's
// unreadMembers (versionJSONDifference), and across builds a refusal of an undeclared query key
// with its declared keys held as declaredKeysAdded holds them. No header is an addition. Across
// builds, a /api/v2 refusal this build answers as an RFC 9457 problem, where the previous release
// answered application/json, is held as that JSON (problemOfARefusal): a deployed client reads
// either type as JSON, and the problem's own members are additions.
func answerDifference(route string, base, other versionAnswer, builds readingBuilds) (string, []string) {
	if base.status != other.status {
		return fmt.Sprintf("it answered %d %s, where the manifest holds %d %s",
			other.status, abbreviatedBody(other.body), base.status, abbreviatedBody(base.body)), nil
	}
	baseHeader, otherHeader := base.header.Clone(), other.header.Clone()
	if builds == acrossBuilds && problemOfARefusal(route, base, other) {
		otherHeader.Set("Content-Type", base.header.Get("Content-Type"))
	}
	for _, unread := range unreadHeaders {
		if unread.presence {
			name := http.CanonicalHeaderKey(unread.name)
			_, inBase := baseHeader[name]
			_, inOther := otherHeader[name]
			switch {
			case inBase && !inOther:
				return fmt.Sprintf("it carries no header %s, where the manifest's answer carries one", name), nil
			case inOther && !inBase:
				return fmt.Sprintf("it carries the header %s, which the manifest's answer does not", name), nil
			}
		}
		baseHeader.Del(unread.name)
		otherHeader.Del(unread.name)
	}
	etag := http.CanonicalHeaderKey("ETag")
	baseTag, baseTagged := baseHeader[etag]
	otherTag, otherTagged := otherHeader[etag]
	switch {
	case baseTagged && !otherTagged:
		return fmt.Sprintf("it carries no ETag, where the manifest's answer carries %q", baseTag), nil
	case otherTagged && !baseTagged:
		return fmt.Sprintf("it carries the ETag %q, where the manifest's answer carries none", otherTag), nil
	}
	baseHeader.Del(etag)
	otherHeader.Del(etag)
	for _, name := range slices.Sorted(maps.Keys(baseHeader)) {
		values, carried := otherHeader[name]
		switch {
		case !carried:
			return fmt.Sprintf("it carries no header %s, where the manifest's answer carries %q", name, baseHeader[name]), nil
		case !slices.Equal(values, baseHeader[name]):
			return fmt.Sprintf("its header %s is %q, where the manifest holds %q", name, values, baseHeader[name]), nil
		}
	}
	for _, name := range slices.Sorted(maps.Keys(otherHeader)) {
		if _, held := baseHeader[name]; !held {
			return fmt.Sprintf("it carries the header %s %q, which the manifest's answer does not", name, otherHeader[name]), nil
		}
	}
	if !strings.HasPrefix(base.header.Get("Content-Type"), "application/json") {
		if !bytes.Equal(base.body, other.body) {
			return fmt.Sprintf("its %d bytes %s are not the manifest's %d bytes %s",
				len(other.body), abbreviatedBody(other.body), len(base.body), abbreviatedBody(base.body)), nil
		}
		return "", nil
	}
	baseDoc, baseErr := decodeVersionJSON(base.body)
	otherDoc, otherErr := decodeVersionJSON(other.body)
	if baseErr != nil || otherErr != nil {
		return fmt.Sprintf("its JSON reads %v, and the manifest's %v (it answered %s, the manifest holds %s)",
			otherErr, baseErr, abbreviatedBody(other.body), abbreviatedBody(base.body)), nil
	}
	for _, member := range unreadMembers {
		if member.route == route {
			dropVersionMember(baseDoc, member.path)
			dropVersionMember(otherDoc, member.path)
		}
	}
	var additions []string
	if builds == acrossBuilds {
		var difference string
		if difference, additions = declaredKeysAdded(baseDoc, otherDoc); difference != "" {
			return difference, nil
		}
	}
	difference, members := versionJSONDifference(baseDoc, otherDoc, builds)
	return difference, append(additions, members...)
}

// queryKeyUnknownCode is the code of a route's refusal of a query key it does not declare: its
// body lists every key the route declares (declared), sorted, and its message names them (error).
// A read at the cut of a route that answers no as_of reads this refusal.
const queryKeyUnknownCode = "QUERY_KEY_UNKNOWN"

// declaredKeysAdded holds other, this build's refusal of a query key its route does not declare,
// to base, the previous release's refusal of the same read: other declares every key base
// declares, in base's order, and each key it declares beside them is an addition, a key this
// build's route reads that a deployed client may leave out, named by its JSON pointer. It then
// writes base's keys in place of other's in other's list and in its message, so the comparison
// holds every other member, the rest of the message among them, equal. It changes nothing where
// either answer is not that refusal with a list of keys.
func declaredKeysAdded(base, other any) (string, []string) {
	baseRefusal, baseKeys, baseRefused := queryKeyRefusal(base)
	otherRefusal, otherKeys, otherRefused := queryKeyRefusal(other)
	if !baseRefused || !otherRefused {
		return "", nil
	}
	var kept, additions []string
	for index, key := range otherKeys {
		if slices.Contains(baseKeys, key) {
			kept = append(kept, key)
		} else {
			additions = append(additions, "/declared/"+strconv.Itoa(index))
		}
	}
	if !slices.Equal(kept, baseKeys) {
		return fmt.Sprintf("/declared holds %s of the keys the manifest's answer declares, %s",
			abbreviatedValue(kept), abbreviatedValue(baseKeys)), nil
	}
	if message, isText := otherRefusal["error"].(string); isText {
		otherRefusal["error"] = strings.Replace(message, strings.Join(otherKeys, ", "), strings.Join(baseKeys, ", "), 1)
	}
	otherRefusal["declared"] = baseRefusal["declared"]
	return "", additions
}

// queryKeyRefusal is answer, decoded as JSON, as a refusal of an undeclared query key, with the
// keys it declares, and false where it is no such refusal or its declared member is no list of
// strings.
func queryKeyRefusal(answer any) (map[string]any, []string, bool) {
	refusal, isObject := answer.(map[string]any)
	if !isObject || refusal["code"] != queryKeyUnknownCode {
		return nil, nil, false
	}
	listed, isList := refusal["declared"].([]any)
	if !isList {
		return nil, nil, false
	}
	keys := make([]string, 0, len(listed))
	for _, member := range listed {
		key, isText := member.(string)
		if !isText {
			return nil, nil, false
		}
		keys = append(keys, key)
	}
	return refusal, keys, true
}

// problemOfARefusal reports whether other is a /api/v2 refusal of route that this build answers as
// application/problem+json where the previous release's base answered application/json.
func problemOfARefusal(route string, base, other versionAnswer) bool {
	return strings.Contains(route, " /api/v2/") && base.status >= http.StatusBadRequest &&
		strings.HasPrefix(base.header.Get("Content-Type"), "application/json") &&
		other.header.Get("Content-Type") == "application/problem+json"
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

// versionJSONDifference is the first member at which other differs from base, two answers decoded
// as JSON, by JSON pointer, with the pointer of each addition (readingBuilds): a member, in an
// object at any depth, that only other holds, below which it compares nothing. Every member base
// holds, at any depth through objects and arrays, is in other with an equal value: a member other
// lacks, a changed value, a changed type and a changed array length each differ. Between two
// answers of one build there is no addition, and a member that only other holds differs too.
func versionJSONDifference(base, other any, builds readingBuilds) (string, []string) {
	var difference string
	var additions []string
	differs := func(format string, args ...any) {
		if difference == "" {
			difference = fmt.Sprintf(format, args...)
		}
	}
	var compare func(path string, base, other any)
	compare = func(path string, base, other any) {
		switch based := base.(type) {
		case map[string]any:
			held, ok := other.(map[string]any)
			if !ok {
				break
			}
			keys := slices.Collect(maps.Keys(based))
			for key := range held {
				if _, in := based[key]; !in {
					keys = append(keys, key)
				}
			}
			slices.Sort(keys)
			for _, key := range keys {
				baseMember, baseHeld := based[key]
				otherMember, otherHeld := held[key]
				member := path + "/" + jsonPointerToken.Replace(key)
				switch {
				case !otherHeld:
					differs("%s is not in the answer, and is %s in the manifest", member, abbreviatedValue(baseMember))
				case baseHeld:
					compare(member, baseMember, otherMember)
				case builds == acrossBuilds:
					additions = append(additions, member)
				default:
					differs("%s is %s, and is not in the manifest's answer", member, abbreviatedValue(otherMember))
				}
			}
			return
		case []any:
			held, ok := other.([]any)
			if !ok {
				break
			}
			for index := range min(len(based), len(held)) {
				compare(path+"/"+strconv.Itoa(index), based[index], held[index])
			}
			if len(based) != len(held) {
				differs("%s holds %d elements, and %d in the manifest", cmp.Or(path, "the answer"), len(held), len(based))
			}
			return
		}
		if !reflect.DeepEqual(base, other) {
			differs("%s is %s, and %s in the manifest", cmp.Or(path, "the answer"), abbreviatedValue(other), abbreviatedValue(base))
		}
	}
	compare("", base, other)
	return difference, additions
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
// reads, its route and its request, and is empty when it does not; with each addition reading's
// answer holds (readingBuilds), named the same way and then by the member's JSON pointer.
func (m versionManifest) difference(read versionRead, reading versionManifest, builds readingBuilds) (string, []string) {
	base, recorded := m.answers[read.key()]
	other, answered := reading.answers[read.key()]
	var difference string
	var additions []string
	switch {
	case !recorded:
		difference = "the manifest holds no answer to it"
	case !answered:
		difference = "the reading holds no answer to it"
	default:
		difference, additions = answerDifference(read.route, base, other, builds)
	}
	named := read.subject + ", " + read.String()
	for index, pointer := range additions {
		additions[index] = named + ", member " + pointer
	}
	if difference == "" {
		return "", additions
	}
	return named + ": " + difference, additions
}

// differences is one line for each read of the manifest whose answer in reading differs from the
// manifest's (difference), in the manifest's order, and every addition of reading's answers.
func (m versionManifest) differences(reading versionManifest, builds readingBuilds) (lines, additions []string) {
	for _, read := range m.reads {
		line, added := m.difference(read, reading, builds)
		if line != "" {
			lines = append(lines, line)
		}
		additions = append(additions, added...)
	}
	return lines, additions
}

// withAnswer is the reading with its answer to read changed by change, which is handed a copy of
// the answer, its header and body included.
func (m versionManifest) withAnswer(read versionRead, change func(*versionAnswer)) versionManifest {
	answer := m.answers[read.key()]
	answer.header = answer.header.Clone()
	answer.body = bytes.Clone(answer.body)
	change(&answer)
	changed := versionManifest{reads: m.reads, answers: maps.Clone(m.answers)}
	changed.answers[read.key()] = answer
	return changed
}

// oneByteChanged is text with its last ASCII letter or digit moved to its neighbour, and false
// where text holds no letter or digit.
func oneByteChanged(text []byte) ([]byte, bool) {
	at := bytes.LastIndexFunc(text, func(r rune) bool {
		return r < 0x80 && ('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9')
	})
	if at < 0 {
		return nil, false
	}
	changed := bytes.Clone(text)
	switch changed[at] {
	case 'a', 'A', '0':
		changed[at]++
	default:
		changed[at]--
	}
	return changed, true
}

// withOneByteChanged is the manifest with the answer to read changed by one byte of its body
// (oneByteChanged). It is the control of the comparison: the changed entry must fail it, naming
// read's version and route, so the control reads an entry whose last letter or digit is no member
// unreadMembers leaves out, as a version's raw bytes are. A body that holds no letter or digit
// fails t.
func (m versionManifest) withOneByteChanged(t *testing.T, read versionRead) versionManifest {
	t.Helper()
	answer, recorded := m.answers[read.key()]
	if !recorded {
		t.Fatalf("the manifest holds no answer to %s, %s, to change", read.subject, read)
	}
	body, changed := oneByteChanged(answer.body)
	if !changed {
		t.Fatalf("the manifest's answer to %s, %s, holds no ASCII letter or digit to change: %s", read.subject, read, abbreviatedBody(answer.body))
	}
	return m.withAnswer(read, func(entry *versionAnswer) { entry.body = body })
}

// changeVersionJSON changes answer's body, a JSON object, by change: decoded with its numbers kept
// as written, changed, and encoded again. A body that is no JSON object fails t.
func changeVersionJSON(t *testing.T, answer *versionAnswer, change func(object map[string]any)) {
	t.Helper()
	decoded, err := decodeVersionJSON(answer.body)
	object, isObject := decoded.(map[string]any)
	if err != nil || !isObject {
		t.Fatalf("the answer %s is no JSON object to change (%v)", abbreviatedBody(answer.body), err)
	}
	change(object)
	body, err := json.Marshal(object)
	if err != nil {
		t.Fatalf("encode the changed answer: %v", err)
	}
	answer.body = body
}

// The manifest stands for the previous release's answers and a later reading for this build's.
// The comparison holds the status, headers and body equal, except for unreadHeaders and
// unreadMembers, for their recorded reasons. An ETag is held to its presence, not its value, which
// is each build's own validator. A member this build adds is an addition a deployed client ignores,
// so the comparison names it by its read and JSON pointer and does not compare it, and so is a
// query key this build's refusal of an undeclared key declares beside the previous release's keys.
// Each change in the tables below fails the comparison with one line naming its read. Between two
// readings of one build, a member or a declared key that the later answer holds and the earlier
// one lacks differs, and is no addition.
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
		{subject: "chain.md version 3 at the cut", route: "GET /api/v2/artifacts/{id}/versions/{number}", target: "/api/v2/artifacts/a1/versions/3?as_of=2026-12-04T05%3A00%3A00Z"},
	}
	// names reports whether line is a difference line of read, naming its subject, route and
	// request.
	names := func(line string, read versionRead) bool {
		return strings.HasPrefix(line, read.subject+", "+read.String()+": ")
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
		reads[4].key(): func() versionAnswer {
			// The previous release's conditional-read layer tags every /api/v2 JSON answer.
			version := answer("application/json", `{"number":3,"markdown":"# Chain\n\nThe lighthouse of version 3.\n"}`)
			version.header.Set("ETag", `"sha256-of-the-previous-answer"`)
			version.header.Set("Cache-Control", "private, no-cache")
			return version
		}(),
		reads[5].key(): func() versionAnswer {
			questions := answer("application/json", `{"questions":[{"block_id":"q1","ref":"dispatch://RBK-1/ask/k1"}]}`)
			questions.header.Set("ETag", `"qm3.sealed-under-one-nonce"`)
			return questions
		}(),
		reads[6].key(): func() versionAnswer {
			// A route that answers no as_of refuses it, naming every key it declares.
			refusal := answer("application/json", `{"code":"QUERY_KEY_UNKNOWN","error":"this route does not declare the query key \"as_of\"; it declares download, include, session","key":"as_of","declared":["download","include","session"]}`)
			refusal.status = http.StatusBadRequest
			return refusal
		}(),
	}
	manifest := readEvery(reads, func(r versionRead) versionAnswer { return recorded[r.key()] })
	later := readEvery(reads, func(r versionRead) versionAnswer {
		answer := recorded[r.key()]
		answer.header = answer.header.Clone()
		answer.header.Set("Date", "Fri, 04 Dec 2026 05:00:09 GMT")
		switch r {
		case reads[0]:
			answer.header.Set("ETag", `"chain-v3-moved"`)
		case reads[1]:
			answer.body = []byte(`{"number":3,"markdown":"# Chain\n\nThe lighthouse of version 3.\n","markdown_tree":{"type":"doc"},"text_form":{"version":2}}`)
		case reads[2]:
			answer.body = []byte(`{"took_ms":12,"search_id":"s2","results":[{"id":"a1","rank":0.5}]}`)
		case reads[3]:
			answer.body = []byte(`{"members":[{"ref_key":"RBK-1","versions":[{"number":3,"size":39,"approved":true}]}]}`)
			answer.header.Set("ETag", `"current-build"`)
		case reads[4]:
			answer.header.Set("ETag", `"sha256-of-this-answer"`)
		case reads[5]:
			answer.header.Set("ETag", `"qm3.sealed-under-another-nonce"`)
		case reads[6]:
			answer.body = []byte(`{"code":"QUERY_KEY_UNKNOWN","error":"this route does not declare the query key \"as_of\"; it declares download, include, session, task-identities","key":"as_of","declared":["download","include","session","task-identities"]}`)
		}
		answer.header.Set("Content-Length", strconv.Itoa(len(answer.body)))
		return answer
	})
	wantAdditions := []string{
		reads[1].subject + ", " + reads[1].String() + ", member /text_form",
		reads[3].subject + ", " + reads[3].String() + ", member /members/0/versions/0/approved",
		reads[6].subject + ", " + reads[6].String() + ", member /declared/3",
	}
	if lines, additions := manifest.differences(later, acrossBuilds); len(lines) != 0 || !slices.Equal(additions, wantAdditions) {
		t.Fatalf("a reading that differs from the manifest only in the Date and Content-Length headers, the search's took_ms and search_id, the ETag values of the download, the issue references, the /api/v2 version and the question map, two members it adds and a query key its refusal declares beside the manifest's fails the comparison with the lines\n%s\nand names the additions %q; want no line, and the additions %q",
			strings.Join(lines, "\n"), additions, wantAdditions)
	}

	for _, read := range reads {
		lines, _ := manifest.withOneByteChanged(t, read).differences(later, acrossBuilds)
		if len(lines) != 1 || !names(lines[0], read) {
			t.Errorf("the manifest with its answer to %s, %s, changed by one byte fails the comparison with %q; want one line naming that version and route",
				read.subject, read, lines)
		}
	}

	// referencedVersion is the one version of the one member of an issue references answer.
	referencedVersion := func(object map[string]any) map[string]any {
		return object["members"].([]any)[0].(map[string]any)["versions"].([]any)[0].(map[string]any)
	}
	changedJSON := func(change func(object map[string]any)) func(*versionAnswer) {
		return func(answer *versionAnswer) { changeVersionJSON(t, answer, change) }
	}
	dropped := func(name string) func(*versionAnswer) {
		return func(answer *versionAnswer) { answer.header.Del(name) }
	}
	for _, change := range []struct {
		name   string
		read   versionRead
		change func(*versionAnswer)
	}{
		{"a member the previous release sends, which this build's answer lacks at the top level", reads[1],
			changedJSON(func(object map[string]any) { delete(object, "number") })},
		{"a member the previous release sends, which this build's answer lacks in a nested object", reads[1],
			changedJSON(func(object map[string]any) { delete(object["markdown_tree"].(map[string]any), "type") })},
		{"a member the previous release sends, which this build's answer lacks in an array", reads[3],
			changedJSON(func(object map[string]any) { delete(referencedVersion(object), "size") })},
		{"one byte of a member's value at the top level", reads[1],
			changedJSON(func(object map[string]any) { object["number"] = json.Number("4") })},
		{"one byte of a member's value in an array", reads[3],
			changedJSON(func(object map[string]any) { referencedVersion(object)["size"] = json.Number("38") })},
		{"a header this build adds, which the previous release does not send", reads[1],
			func(answer *versionAnswer) { answer.header.Set("X-Content-Type-Options", "nosniff") }},
		{"an ETag this build sends where the previous release's /api/v1 answer carries none", reads[1],
			func(answer *versionAnswer) { answer.header.Set("ETag", `"v3"`) }},
		{"the issue references' ETag, which this build drops", reads[3], dropped("ETag")},
		{"the question map's ETag, which this build drops", reads[5], dropped("ETag")},
		{"the download's ETag, which this build drops", reads[0], dropped("ETag")},
		{"the /api/v2 version's ETag, which this build drops", reads[4], dropped("ETag")},
		{"the /api/v2 version's Cache-Control, which this build drops", reads[4], dropped("Cache-Control")},
		{"the Content-Length this build drops", reads[1], dropped("Content-Length")},
		{"a Content-Type that differs", reads[1],
			func(answer *versionAnswer) { answer.header.Set("Content-Type", "application/json; charset=utf-8") }},
		{"a Cache-Control that differs", reads[4],
			func(answer *versionAnswer) { answer.header.Set("Cache-Control", "no-store") }},
		{"a status this build changes", reads[1],
			func(answer *versionAnswer) { answer.status = http.StatusInternalServerError }},
		{"a query key the previous release's refusal declares, which this build's refusal does not", reads[6],
			changedJSON(func(object map[string]any) {
				object["declared"] = []any{"download", "include", "task-identities"}
				object["error"] = `this route does not declare the query key "as_of"; it declares download, include, task-identities`
			})},
		{"the previous release's declared keys in another order", reads[6],
			changedJSON(func(object map[string]any) {
				object["declared"] = []any{"include", "download", "session", "task-identities"}
				object["error"] = `this route does not declare the query key "as_of"; it declares include, download, session, task-identities`
			})},
		{"the refusal's message, changed beside the keys it names", reads[6],
			changedJSON(func(object map[string]any) {
				object["error"] = strings.Replace(object["error"].(string), "does not declare", "never declares", 1)
			})},
		{"the key the refusal names, changed", reads[6],
			changedJSON(func(object map[string]any) { object["key"] = "as_at" })},
	} {
		lines, _ := manifest.differences(later.withAnswer(change.read, change.change), acrossBuilds)
		if len(lines) != 1 || !names(lines[0], change.read) {
			t.Errorf("%s fails the comparison with %q; want one line naming %s, %s", change.name, lines, change.read.subject, change.read)
		}
	}

	if lines, additions := manifest.differences(later, oneBuild); len(lines) != 3 ||
		!names(lines[0], reads[1]) || !strings.Contains(lines[0], ": /text_form ") ||
		!names(lines[1], reads[3]) || !strings.Contains(lines[1], ": /members/0/versions/0/approved ") ||
		!names(lines[2], reads[6]) || !strings.Contains(lines[2], ": /declared holds 4 elements, and 3 in the manifest") || len(additions) != 0 {
		t.Errorf("two readings of one build, the later of which holds /text_form of %s, %s, /members/0/versions/0/approved of %s, %s, and a fourth declared key of %s, %s, which the earlier lacks, compare with the lines %q and the additions %q; want one line naming each of those members, and no addition",
			reads[1].subject, reads[1], reads[3].subject, reads[3], reads[6].subject, reads[6], lines, additions)
	}
}

// Across builds, a /api/v2 refusal that this build answers as an RFC 9457 problem reads as the
// previous release's application/json refusal of the same code and words, the problem's own members
// named as additions. Between two readings of one build the type differs, and so does a /api/v1
// refusal answered as a problem, a /api/v2 success answered as one, or a problem whose code changed.
func TestAV2RefusalAnsweredAsAProblemReadsAsThePreviousReleasesRefusal(t *testing.T) {
	t.Parallel()
	v2 := versionRead{subject: "plan.md at the cut", route: "GET /api/v2/artifacts/{id}/versions", target: "/api/v2/artifacts/a1/versions?as_of=2026-12-04T05%3A00%3A00Z"}
	v1 := versionRead{subject: "plan.md", route: "GET /api/v1/artifacts/{id}/versions", target: "/api/v1/artifacts/a1/versions?as_of=2026-12-04T05%3A00%3A00Z"}
	answer := func(status int, contentType, body string) versionAnswer {
		return versionAnswer{status: status, header: http.Header{"Content-Type": {contentType}}, body: []byte(body)}
	}
	refusal := answer(http.StatusBadRequest, "application/json", `{"code":"AS_OF_NOT_SERVED","error":"this route reads no cut"}`)
	problem := answer(http.StatusBadRequest, "application/problem+json",
		`{"type":"https://example.com/problems/#as_of_not_served","title":"Bad Request","status":400,"detail":"this route reads no cut","code":"AS_OF_NOT_SERVED","error":"this route reads no cut"}`)
	reads := []versionRead{v2, v1}
	manifest := readEvery(reads, func(versionRead) versionAnswer { return refusal })
	current := readEvery(reads, func(r versionRead) versionAnswer {
		if r == v2 {
			return problem
		}
		return refusal
	})
	var wantAdditions []string
	for _, member := range []string{"detail", "status", "title", "type"} {
		wantAdditions = append(wantAdditions, v2.subject+", "+v2.String()+", member /"+member)
	}
	lines, additions := manifest.differences(current, acrossBuilds)
	slices.Sort(additions)
	if len(lines) != 0 || !slices.Equal(additions, wantAdditions) {
		t.Fatalf("a /api/v2 refusal answered as a problem compares across builds with the lines %q and the additions %q; want no line and the additions %q", lines, additions, wantAdditions)
	}
	success := readEvery(reads, func(versionRead) versionAnswer {
		return answer(http.StatusOK, "application/json", `{"versions":[]}`)
	})
	for _, change := range []struct {
		name     string
		read     versionRead
		builds   readingBuilds
		manifest versionManifest
		reading  versionManifest
	}{
		{"two readings of one build, the later a problem", v2, oneBuild, manifest, current},
		{"a /api/v1 refusal answered as a problem", v1, acrossBuilds, manifest,
			current.withAnswer(v1, func(a *versionAnswer) { *a = problem })},
		{"a /api/v2 success answered as a problem", v2, acrossBuilds, success,
			success.withAnswer(v2, func(a *versionAnswer) { a.header.Set("Content-Type", "application/problem+json") })},
		{"a problem whose code changed", v2, acrossBuilds, manifest,
			current.withAnswer(v2, func(a *versionAnswer) {
				a.body = bytes.Replace(a.body, []byte(`"code":"AS_OF_NOT_SERVED"`), []byte(`"code":"INVALID_AS_OF"`), 1)
			})},
	} {
		lines, _ := change.manifest.differences(change.reading, change.builds)
		if len(lines) != 1 || !strings.HasPrefix(lines[0], change.read.subject+", "+change.read.String()+": ") {
			t.Errorf("%s compares with the lines %q; want one line naming %s, %s", change.name, lines, change.read.subject, change.read)
		}
	}
}
