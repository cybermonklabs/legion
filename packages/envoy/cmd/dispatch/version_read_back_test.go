package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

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

func (r versionRead) key() string {
	return r.target + " trees=" + strconv.FormatBool(r.trees)
}

func (r versionRead) pastVersionTree() bool {
	return r.trees && strings.HasSuffix(r.route, "/versions/{number}")
}

type versionAnswer struct {
	status int
	header http.Header
	body   []byte
}

type unreadMember struct {
	route  string
	path   []string
	reason string
}

var unreadMembers = []unreadMember{
	{"GET /api/v1/search", []string{"took_ms"}, "how long the search ran, which each read times on its own clock"},
	{"GET /api/v1/search", []string{"search_id"}, "the id of the search's own record, which each search writes afresh"},
	{"GET /api/v1/search/results", []string{"took_ms"}, "how long the search ran, which each read times on its own clock"},
	{"GET /api/v1/search/results", []string{"search_id"}, "the id of the search's own record, which each search writes afresh"},
	{"GET /api/v2/search-results", []string{"took_ms"}, "how long the search ran, which each read times on its own clock"},
	{"GET /api/v2/search-results", []string{"search_id"}, "the id of the search's own record, which each search writes afresh"},
	{"GET /api/v2/asks", []string{"as_of"}, "the moment the list was read, which each read takes from its own clock"},
}

var unreadHeaders = []struct {
	name, reason string
	presence     bool
}{
	{"Date", "the moment the process wrote the answer, which each answer takes from its process's own clock", false},
	{"Content-Length", "the length of the body, which the body's own comparison holds; an addition, or a member unreadMembers leaves out, changes it with that member", true},
}

const addedCallerHeader = "Dispatch-Caller"

var callerVaryFields = []string{"Authorization", "Cookie", "X-Dispatch-User", "X-Goog-IAP-JWT-Assertion"}

type readingBuilds int

const (
	oneBuild readingBuilds = iota
	acrossBuilds
)

var jsonPointerToken = strings.NewReplacer("~", "~0", "/", "~1")

func versionCallerCacheDifference(previous, current http.Header, status int) string {
	if status < http.StatusBadRequest {
		if values := current.Values(addedCallerHeader); len(values) != 1 || values[0] == "" {
			return fmt.Sprintf("its signed-in answer carries Dispatch-Caller %q, want one resolved caller", values)
		}
	}
	wantVary := slices.Clone(previous.Values("Vary"))
	for _, name := range callerVaryFields {
		found := false
		for _, line := range wantVary {
			for member := range strings.SplitSeq(line, ",") {
				found = found || strings.EqualFold(strings.TrimSpace(member), name)
			}
		}
		if !found {
			wantVary = append(wantVary, name)
		}
	}
	if got := current.Values("Vary"); !slices.Equal(got, wantVary) {
		return fmt.Sprintf("its caller-aware Vary is %q, want the manifest's fields plus credential fields %q", got, wantVary)
	}
	wantCache := previous.Values("Cache-Control")
	noStore := false
	for _, line := range wantCache {
		for directive := range strings.SplitSeq(line, ",") {
			name, _, _ := strings.Cut(directive, "=")
			noStore = noStore || strings.EqualFold(strings.TrimSpace(name), "no-store")
		}
	}
	if current.Get(addedCallerHeader) != "" && !noStore {
		policy := "private, no-cache"
		if status >= http.StatusBadRequest {
			policy = "private, no-store"
		}
		wantCache = []string{policy}
	}
	if got := current.Values("Cache-Control"); !slices.Equal(got, wantCache) {
		return fmt.Sprintf("its caller-aware Cache-Control is %q, want %q", got, wantCache)
	}
	return ""
}

func TestReadBackAllowsOnlyTheCallerCachePolicyDelta(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		cache  []string
		want   string
	}{
		{"success", http.StatusOK, nil, "private, no-cache"},
		{"fresh version", http.StatusOK, []string{"private, max-age=31536000, immutable"}, "private, no-cache"},
		{"error", http.StatusInternalServerError, nil, "private, no-store"},
		{"existing no-store", http.StatusOK, []string{"no-store"}, "no-store"},
		{"mixed no-store", http.StatusInternalServerError, []string{"private", "max-age=60, No-StOrE"}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			previous := http.Header{"Vary": {"Accept-Encoding", "Dispatch-Trees, cookie"}, "Etag": {`"same"`}}
			if row.cache != nil {
				previous["Cache-Control"] = row.cache
			}
			current := previous.Clone()
			current.Add("Vary", "Authorization")
			current.Add("Vary", "X-Dispatch-User")
			current.Add("Vary", "X-Goog-IAP-JWT-Assertion")
			current.Set(addedCallerHeader, `kind="user", person="alice"`)
			if row.want != "" {
				current.Set("Cache-Control", row.want)
			}
			base := versionAnswer{status: row.status, header: previous, body: []byte("unchanged")}
			other := versionAnswer{status: row.status, header: current, body: []byte("unchanged")}
			if difference, _ := answerDifference(versionRead{route: "GET /api/v1/artifacts/{id}/versions/{number}"}, base, other, acrossBuilds); difference != "" {
				t.Fatalf("the exact policy delta differs: %s", difference)
			}
			if difference, _ := answerDifference(versionRead{}, base, other, oneBuild); difference == "" {
				t.Error("the policy delta was ignored within one build")
			}
			for _, change := range []struct {
				name string
				edit func(*versionAnswer)
			}{
				{"fresh caller cache", func(answer *versionAnswer) { answer.header.Set("Cache-Control", "private, max-age=300") }},
				{"missing credential field", func(answer *versionAnswer) { answer.header["Vary"] = slices.Clone(previous.Values("Vary")) }},
				{"missing previous field", func(answer *versionAnswer) { answer.header["Vary"] = slices.Clone(current.Values("Vary")[1:]) }},
				{"extra field", func(answer *versionAnswer) { answer.header.Add("Vary", "X-Unrelated") }},
				{"validator", func(answer *versionAnswer) { answer.header.Del("ETag") }},
				{"body", func(answer *versionAnswer) { answer.body = []byte("changed") }},
				{"status", func(answer *versionAnswer) { answer.status = http.StatusNotFound }},
				{"other header", func(answer *versionAnswer) { answer.header.Set("X-Unrelated", "changed") }},
			} {
				t.Run(change.name, func(t *testing.T) {
					changed := other
					changed.header = current.Clone()
					change.edit(&changed)
					if difference, _ := answerDifference(versionRead{}, base, changed, acrossBuilds); difference == "" {
						t.Error("the comparison ignored a change outside the permitted policy delta")
					}
				})
			}
			if row.status < http.StatusBadRequest {
				missingCaller := other
				missingCaller.header = current.Clone()
				missingCaller.header.Del(addedCallerHeader)
				if difference, _ := answerDifference(versionRead{}, base, missingCaller, acrossBuilds); difference == "" {
					t.Error("the signed-in success lost its caller without failing the comparison")
				}
			} else {
				unresolved := other
				unresolved.header = current.Clone()
				unresolved.header.Del(addedCallerHeader)
				unresolved.header.Del("Cache-Control")
				if row.cache != nil {
					unresolved.header["Cache-Control"] = row.cache
				}
				if difference, _ := answerDifference(versionRead{}, base, unresolved, acrossBuilds); difference != "" {
					t.Errorf("a refusal that resolved no caller differs: %s", difference)
				}
			}
		})
	}
}

func answerDifference(read versionRead, base, other versionAnswer, builds readingBuilds) (string, []string) {
	if key := gainedQueryKey(read, base, other); builds == acrossBuilds && key != "" {
		return "", []string{"query key " + key}
	}
	if base.status != other.status {
		return fmt.Sprintf("it answered %d %s, where the manifest holds %d %s",
			other.status, abbreviatedBody(other.body), base.status, abbreviatedBody(base.body)), nil
	}
	baseHeader, otherHeader := base.header.Clone(), other.header.Clone()
	if builds == acrossBuilds && problemOfARefusal(read.route, base, other) {
		otherHeader.Set("Content-Type", base.header.Get("Content-Type"))
	}
	if values := otherHeader.Values("Vary"); builds == acrossBuilds && len(values) != 0 {
		otherHeader["Vary"] = withoutGainedVary(read.route, baseHeader.Values("Vary"), values)
	}
	_, baseNames := baseHeader[addedCallerHeader]
	_, otherNames := otherHeader[addedCallerHeader]
	if builds == acrossBuilds && !baseNames && (otherNames || other.status >= http.StatusBadRequest) {
		if difference := versionCallerCacheDifference(baseHeader, otherHeader, other.status); difference != "" {
			return difference, nil
		}
		for _, name := range []string{"Vary", "Cache-Control"} {
			if values := otherHeader.Values(name); len(values) != 0 {
				baseHeader[http.CanonicalHeaderKey(name)] = slices.Clone(values)
			} else {
				baseHeader.Del(name)
			}
		}
		otherHeader.Del(addedCallerHeader)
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
	if builds == acrossBuilds && grewPastCompression(base, other) {
		otherHeader.Del("Content-Encoding")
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
			if builds == acrossBuilds && name == "Link" && namesTheSpecFormSuccessor(read.route, baseHeader[name], values) {
				continue
			}
			return fmt.Sprintf("its header %s is %q, where the manifest holds %q", name, values, baseHeader[name]), nil
		}
	}
	for _, name := range slices.Sorted(maps.Keys(otherHeader)) {
		if _, held := baseHeader[name]; !held {
			return fmt.Sprintf("it carries the header %s %q, which the manifest's answer does not", name, otherHeader[name]), nil
		}
	}
	if !carriesJSON(base.header) {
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
		if member.route == read.route {
			dropVersionMember(baseDoc, member.path)
			dropVersionMember(otherDoc, member.path)
		}
	}
	if builds == acrossBuilds {
		giveTheSharedCode(read.route, baseDoc, otherDoc)
	}
	if builds == acrossBuilds && read.pastVersionTree() {
		if difference := removeAddedBlockIDs(baseDoc, otherDoc); difference != "" {
			return difference, nil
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

const answerCompressedFrom = 1024

func grewPastCompression(base, other versionAnswer) bool {
	return base.header.Get("Content-Encoding") == "" && other.header.Get("Content-Encoding") == "gzip" &&
		carriesJSON(other.header) &&
		len(base.body) < answerCompressedFrom && len(other.body) >= answerCompressedFrom
}

var inlineNodeTypes = []string{"text", "hardbreak", "image", "html", "footnote_reference"}

func removeAddedBlockIDs(base, other any) string {
	baseAnswer, _ := base.(map[string]any)
	otherAnswer, _ := other.(map[string]any)
	baseTree, given := baseAnswer["markdown_tree"].(map[string]any)
	tree, held := otherAnswer["markdown_tree"].(map[string]any)
	if !given || !held {
		return ""
	}
	ids := map[string]int{}
	countBlockIDs(tree, ids)
	if difference := removeNodeBlockIDs("/markdown_tree", baseTree, tree, ids); difference != "" {
		return difference
	}
	difference, _ := versionJSONDifference(map[string]any{"markdown_tree": baseTree}, map[string]any{"markdown_tree": tree}, oneBuild)
	return difference
}

func countBlockIDs(node any, ids map[string]int) {
	object, _ := node.(map[string]any)
	attrs, _ := object["attrs"].(map[string]any)
	if id, isText := attrs["blockId"].(string); isText {
		ids[id]++
	}
	children, _ := object["content"].([]any)
	for _, child := range children {
		countBlockIDs(child, ids)
	}
}

func removeNodeBlockIDs(path string, base any, node map[string]any, ids map[string]int) string {
	baseNode, isNode := base.(map[string]any)
	if !isNode {
		return ""
	}
	attrs, _ := node["attrs"].(map[string]any)
	baseAttrs, baseHasAttrs := baseNode["attrs"].(map[string]any)
	id, carried := attrs["blockId"]
	text, _ := id.(string)
	kind, _ := node["type"].(string)
	ordinary := kind != "doc" && !pmdoc.IsTypedBlock(kind) && !slices.Contains(inlineNodeTypes, kind)
	_, given := baseAttrs["blockId"]
	switch {
	case given:
	case !carried && ordinary:
		return fmt.Sprintf("%s is a %q node with no blockId, where the manifest's answer gives none and this build gives each ordinary block one", path, kind)
	case !carried:
	case !ordinary:
		return fmt.Sprintf("%s/attrs/blockId is %s on a %q node, which the manifest's answer gives no id", path, abbreviatedValue(id), kind)
	case text == "":
		return fmt.Sprintf("%s/attrs/blockId is %s, where the manifest's answer gives no id and an added id is a non-empty string", path, abbreviatedValue(id))
	case ids[text] > 1:
		return fmt.Sprintf("%s/attrs/blockId %q is the id of %d blocks of the version", path, text, ids[text])
	default:
		delete(attrs, "blockId")
		if len(attrs) == 0 && !baseHasAttrs {
			delete(node, "attrs")
		}
	}
	children, _ := node["content"].([]any)
	baseChildren, _ := baseNode["content"].([]any)
	for index := range min(len(children), len(baseChildren)) {
		child, isChild := children[index].(map[string]any)
		if !isChild {
			continue
		}
		if difference := removeNodeBlockIDs(path+"/content/"+strconv.Itoa(index), baseChildren[index], child, ids); difference != "" {
			return difference
		}
	}
	return ""
}

const (
	queryKeyUnknownCode = "QUERY_KEY_UNKNOWN"
	problemContentType  = "application/problem+json"
)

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
			additions = append(additions, "member /declared/"+strconv.Itoa(index))
		}
	}
	if !slices.Equal(kept, baseKeys) {
		return fmt.Sprintf("/declared holds %s of the keys the manifest's answer declares, %s",
			abbreviatedValue(kept), abbreviatedValue(baseKeys)), nil
	}
	for _, member := range []string{"error", "detail"} {
		if message, isText := otherRefusal[member].(string); isText {
			otherRefusal[member] = strings.Replace(message, strings.Join(otherKeys, ", "), strings.Join(baseKeys, ", "), 1)
		}
	}
	otherRefusal["declared"] = baseRefusal["declared"]
	return "", additions
}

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

func gainedQueryKey(read versionRead, base, other versionAnswer) string {
	refused, err := decodeVersionJSON(base.body)
	if err != nil || base.status != http.StatusBadRequest || !readsAPastTime(other) {
		return ""
	}
	refusal, _, unknown := queryKeyRefusal(refused)
	target, err := url.ParseRequestURI(read.target)
	if err != nil || !unknown {
		return ""
	}
	if key, _ := refusal["key"].(string); target.Query().Has(key) {
		return key
	}
	return ""
}

func readsAPastTime(answer versionAnswer) bool {
	if answer.status == http.StatusOK {
		return true
	}
	var refusal struct{ Code string }
	return answer.status == http.StatusBadRequest && json.Unmarshal(answer.body, &refusal) == nil &&
		(refusal.Code == contracts.DispatchAsOfNotServed || refusal.Code == contracts.DispatchInvalidAsOf)
}

func TestPreviousComparisonPassesOverAQueryKeyThatOnlyThisBuildServes(t *testing.T) {
	t.Parallel()
	const refused = `{"code":"QUERY_KEY_UNKNOWN","error":"this route does not declare the query key \"as_of\"; it declares include","key":"as_of","declared":["include"]}`
	const served = `{"id":"a1"}`
	const elsewhere = `{"code":"AS_OF_NOT_SERVED","error":"this read has no text at a past time"}`
	for _, row := range []struct {
		name, query       string
		builds            readingBuilds
		oldStatus, status int
		old, current      string
		want              string
		additionOfTheKey  bool
	}{
		{name: "this build answers it", query: "?as_of=2026-12-01", builds: acrossBuilds, oldStatus: http.StatusBadRequest, old: refused, status: http.StatusOK, current: served, additionOfTheKey: true},
		{name: "this build refuses it for another reason", query: "?as_of=2026-12-01", builds: acrossBuilds, oldStatus: http.StatusBadRequest, old: refused, status: http.StatusBadRequest, current: elsewhere, additionOfTheKey: true},
		{name: "this build cannot read that past time", query: "?as_of=2026-12-01", builds: acrossBuilds, oldStatus: http.StatusBadRequest, old: refused, status: http.StatusBadRequest, current: `{"code":"INVALID_AS_OF"}`, additionOfTheKey: true},
		{name: "this build refuses the query with another code", query: "?as_of=2026-12-01", builds: acrossBuilds, oldStatus: http.StatusBadRequest, old: refused, status: http.StatusBadRequest, current: `{"code":"INVALID_QUERY"}`, want: "INVALID_QUERY"},
		{name: "this build refuses it with no JSON", query: "?as_of=2026-12-01", builds: acrossBuilds, oldStatus: http.StatusBadRequest, old: refused, status: http.StatusBadRequest, current: "bad request", want: "bad request"},
		{name: "this build refuses it too", query: "?as_of=2026-12-01", builds: acrossBuilds, oldStatus: http.StatusBadRequest, old: refused, status: http.StatusBadRequest, current: refused},
		{name: "one build answers it later", query: "?as_of=2026-12-01", builds: oneBuild, oldStatus: http.StatusBadRequest, old: refused, status: http.StatusOK, current: served, want: "it answered 200"},
		{name: "this build fails", query: "?as_of=2026-12-01", builds: acrossBuilds, oldStatus: http.StatusBadRequest, old: refused, status: http.StatusInternalServerError, current: `{"code":"INTERNAL"}`, want: "it answered 500"},
		{name: "this build finds nothing", query: "?as_of=2026-12-01", builds: acrossBuilds, oldStatus: http.StatusBadRequest, old: refused, status: http.StatusNotFound, current: `{"code":"NOT_FOUND"}`, want: "it answered 404"},
		{name: "the read does not send the key", builds: acrossBuilds, oldStatus: http.StatusBadRequest, old: refused, status: http.StatusOK, current: served, want: "it answered 200"},
		{name: "the previous release refused for another reason", query: "?as_of=2026-12-01", builds: acrossBuilds, oldStatus: http.StatusBadRequest, old: elsewhere, status: http.StatusOK, current: served, want: "it answered 200"},
		{name: "this build no longer serves it", query: "?as_of=2026-12-01", builds: acrossBuilds, oldStatus: http.StatusOK, old: served, status: http.StatusBadRequest, current: refused, want: "it answered 400"},
	} {
		t.Run(row.name, func(t *testing.T) {
			read := versionRead{subject: "plan.md", route: "GET /api/v2/artifacts/{id}", target: "/api/v2/artifacts/a1" + row.query}
			reading := func(status int, body string) versionManifest {
				return readEvery([]versionRead{read}, func(versionRead) versionAnswer {
					return versionAnswer{status: status, header: http.Header{"Content-Type": {"application/json"}, "Vary": slices.Clone(callerVaryFields)}, body: []byte(body)}
				})
			}
			line, additions := reading(row.oldStatus, row.old).difference(read, reading(row.status, row.current), row.builds)
			if (line == "") != (row.want == "") || !strings.Contains(line, row.want) {
				t.Errorf("the comparison fails with %q; want %q", line, row.want)
			}
			var want []string
			if row.additionOfTheKey {
				want = []string{read.subject + ", " + read.String() + ", query key as_of"}
			}
			if !slices.Equal(additions, want) {
				t.Errorf("the comparison names the additions %q; want %q", additions, want)
			}
		})
	}
}

func carriesJSON(header http.Header) bool {
	contentType := header.Get("Content-Type")
	return strings.HasPrefix(contentType, "application/json") || contentType == problemContentType
}

func problemOfARefusal(route string, base, other versionAnswer) bool {
	return strings.Contains(route, " /api/v2/") && base.status >= http.StatusBadRequest &&
		strings.HasPrefix(base.header.Get("Content-Type"), "application/json") &&
		other.header.Get("Content-Type") == problemContentType
}

func TestPreviousComparisonPassesOverAQueryKeyThatAProblemDeclaresBesideThePreviousReleases(t *testing.T) {
	t.Parallel()
	read := versionRead{subject: "the issue's checks at the cut", route: "GET /api/v2/issues/{key}/checks", target: "/api/v2/issues/RBK-1/checks?as_of=2026-12-04T05%3A00%3A00Z"}
	problem := func(words string, declared ...string) versionManifest {
		message := words + strings.Join(declared, ", ")
		body, err := json.Marshal(map[string]any{
			"type": "https://example.com/problems/#query_key_unknown", "title": "Bad Request", "status": http.StatusBadRequest,
			"detail": message, "error": message, "code": queryKeyUnknownCode, "key": "as_of", "declared": declared,
		})
		if err != nil {
			t.Fatalf("encode the problem: %v", err)
		}
		return readEvery([]versionRead{read}, func(versionRead) versionAnswer {
			return versionAnswer{status: http.StatusBadRequest, header: http.Header{"Content-Type": {problemContentType}, "Vary": slices.Clone(callerVaryFields)}, body: body}
		})
	}
	const words = `this route does not declare the query key "as_of"; it declares `
	compressed := func(reading versionManifest) versionManifest {
		return reading.withAnswer(read, func(answer *versionAnswer) { answer.header.Set("Content-Encoding", "gzip") })
	}
	previous := problem(words, "at", "limit", "session")
	long := strings.Repeat("x", (answerCompressedFrom-20-len(previous.answers[read.key()].body))/2) + words
	for _, row := range []struct {
		name      string
		builds    readingBuilds
		previous  versionManifest
		current   versionManifest
		want      string
		additions []string
	}{
		{name: "this build declares two more", builds: acrossBuilds, previous: previous, current: problem(words, "at", "check", "limit", "offset", "session"), additions: []string{"/declared/1", "/declared/3"}},
		{name: "this build declares the same", builds: acrossBuilds, previous: previous, current: previous},
		{name: "this build declares one fewer", builds: acrossBuilds, previous: previous, current: problem(words, "at", "session"), want: "/declared holds"},
		{name: "this build says it in other words", builds: acrossBuilds, previous: previous, current: problem("no such key; the route declares ", "at", "check", "limit", "session"), want: "/detail"},
		{name: "one build declares one more later", builds: oneBuild, previous: previous, current: problem(words, "at", "check", "limit", "session"), want: "/declared"},
		{name: "this build declares two more, which take its answer past the size that is compressed", builds: acrossBuilds, previous: problem(long, "at", "limit", "session"), current: compressed(problem(long, "at", "check", "limit", "offset", "session")), additions: []string{"/declared/1", "/declared/3"}},
		{name: "this build compresses an answer under that size", builds: acrossBuilds, previous: previous, current: compressed(previous), want: "Content-Encoding"},
	} {
		t.Run(row.name, func(t *testing.T) {
			line, additions := row.previous.difference(read, row.current, row.builds)
			if (line == "") != (row.want == "") || !strings.Contains(line, row.want) {
				t.Errorf("the comparison fails with %q; want %q", line, row.want)
			}
			if row.want != "" {
				return
			}
			var want []string
			for _, pointer := range row.additions {
				want = append(want, read.subject+", "+read.String()+", member "+pointer)
			}
			if !slices.Equal(additions, want) {
				t.Errorf("the comparison names the additions %q; want %q", additions, want)
			}
		})
	}
}

func decodeVersionJSON(body []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return value, nil
}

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
					additions = append(additions, "member "+member)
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

func abbreviatedBody(body []byte) string {
	const most = 240
	if len(body) <= most {
		return strconv.Quote(string(body))
	}
	return strconv.Quote(string(body[:most])) + fmt.Sprintf("… (%d bytes)", len(body))
}

func abbreviatedValue(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return abbreviatedBody(encoded)
}

type versionManifest struct {
	reads   []versionRead
	answers map[string]versionAnswer
}

func readEvery(reads []versionRead, read func(versionRead) versionAnswer) versionManifest {
	reading := versionManifest{reads: reads, answers: make(map[string]versionAnswer, len(reads))}
	for _, r := range reads {
		reading.answers[r.key()] = read(r)
	}
	return reading
}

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
		difference, additions = answerDifference(read, base, other, builds)
	}
	named := read.subject + ", " + read.String()
	for index, addition := range additions {
		additions[index] = named + ", " + addition
	}
	if difference == "" {
		return "", additions
	}
	return named + ": " + difference, additions
}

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

const releaseV42_2_0 = "854c264ee3aa8477c7c4077acd9e76796c06094d"

// Each marker names a member that its read gained. A release without the member does not name it in
// Dispatch-As-Of-Absent, so the comparison leaves the marker out, and never the entire header. An
// entry with a release stands beside that release alone. With none, the builds' own live answers say
// whether the member is new: the entry stands beside every release without it, and does nothing
// beside the first release that has it.
var newAbsentMarkers = map[string]struct{ release, marker string }{
	"GET /api/v1/issues/{key}":         {marker: "/conversation_nodes"},
	"GET /api/v1/issues/{key}/results": {releaseV42_2_0, "/checks/*/repo"},
}

func (m versionManifest) withoutNewAbsentMarkers(previous string, reading versionManifest) versionManifest {
	const header = "Dispatch-As-Of-Absent"
	cloned := false
	for _, read := range m.reads {
		added, listed := newAbsentMarkers[read.route]
		if !listed || added.release != "" && added.release != previous {
			continue
		}
		target, err := url.ParseRequestURI(read.target)
		if err != nil || target.Query().Get("as_of") == "" {
			continue
		}
		live := versionRead{target: target.Path, trees: read.trees}.key()
		if added.release == "" && !gainedMember(m.answers[live], reading.answers[live], added.marker) {
			continue
		}
		key := read.key()
		base, other := m.answers[key], reading.answers[key]
		if base.status != http.StatusOK || other.status != http.StatusOK {
			continue
		}
		want, got := base.header.Values(header), other.header.Values(header)
		if len(want) != 1 || len(got) != 1 {
			continue
		}
		known, observed := strings.Split(want[0], ","), strings.Split(got[0], ",")
		at := slices.Index(observed, added.marker)
		if at < 0 || slices.Contains(known, added.marker) || !slices.Equal(slices.Delete(observed, at, at+1), known) {
			continue
		}
		if !cloned {
			reading.answers = maps.Clone(reading.answers)
			cloned = true
		}
		other.header = other.header.Clone()
		other.header.Set(header, want[0])
		reading.answers[key] = other
	}
	return reading
}

// gainedMember says whether the second of two live answers has the top-level member a marker names and the
// first does not. An answer that cannot say so is no evidence, so nothing is gained.
func gainedMember(before, after versionAnswer, marker string) bool {
	had, answered := before.holds(marker)
	if !answered || had {
		return false
	}
	has, answered := after.holds(marker)
	return answered && has
}

// holds says whether an answer has the top-level member a marker names, and whether it is an
// answer that can say so.
func (a versionAnswer) holds(marker string) (held, answered bool) {
	var members map[string]json.RawMessage
	if a.status != http.StatusOK || json.Unmarshal(a.body, &members) != nil || members == nil {
		return false, false
	}
	_, held = members[strings.TrimPrefix(marker, "/")]
	return held, true
}

var v1PlanNeedMembers = []string{"plan_needs", "plan_needed_by"}

func isV1PlanNeedMarker(marker string) bool {
	if marker == "/plan_needs" || marker == "/plan_needed_by" {
		return true
	}
	rest, child := strings.CutPrefix(marker, "/children/")
	index, member := strings.CutSuffix(rest, "/plan_needs")
	if !child || !member || index == "" {
		return false
	}
	if index == "*" {
		return true
	}
	_, err := strconv.ParseUint(index, 10, 32)
	return err == nil
}

// Once the previous release sends none of these members or markers,
// TestEveryVersionThePreviousReleaseWroteReadsBackTheSame says this helper can go.
func (m versionManifest) withoutV1PlanNeeds(reading versionManifest) (versionManifest, []string) {
	const header = "Dispatch-As-Of-Absent"
	comparable := versionManifest{reads: m.reads, answers: m.answers}
	var leftOut []string
	for _, read := range m.reads {
		if read.route != "GET /api/v1/issues/{key}" {
			continue
		}
		key := read.key()
		base, other := m.answers[key], reading.answers[key]
		if base.status != http.StatusOK || other.status != http.StatusOK {
			continue
		}
		var dropped []string
		changed := base
		baseDoc, baseErr := decodeVersionJSON(base.body)
		otherDoc, otherErr := decodeVersionJSON(other.body)
		baseObject, baseIsObject := baseDoc.(map[string]any)
		otherObject, otherIsObject := otherDoc.(map[string]any)
		if baseErr == nil && otherErr == nil && baseIsObject && otherIsObject {
			for _, member := range v1PlanNeedMembers {
				_, inBase := baseObject[member]
				if _, inOther := otherObject[member]; inBase && !inOther {
					delete(baseObject, member)
					dropped = append(dropped, "/"+member)
				}
			}
			baseChildren, _ := baseObject["children"].([]any)
			otherChildren, _ := otherObject["children"].([]any)
			for index, row := range baseChildren {
				child, isObject := row.(map[string]any)
				if _, inBase := child["plan_needs"]; !isObject || !inBase {
					continue
				}
				if index < len(otherChildren) {
					if otherChild, isObject := otherChildren[index].(map[string]any); isObject {
						if _, inOther := otherChild["plan_needs"]; inOther {
							continue
						}
					}
				}
				delete(child, "plan_needs")
				dropped = append(dropped, "/children/"+strconv.Itoa(index)+"/plan_needs")
			}
			if len(dropped) > 0 {
				var encoded bytes.Buffer
				encoder := json.NewEncoder(&encoded)
				encoder.SetEscapeHTML(false)
				if err := encoder.Encode(baseObject); err != nil {
					continue
				}
				changed.body = bytes.TrimSuffix(encoded.Bytes(), []byte("\n"))
			}
		}
		if want := base.header.Values(header); len(want) == 1 {
			observed := other.header.Values(header)
			var kept []string
			for _, marker := range strings.Split(want[0], ",") {
				if isV1PlanNeedMarker(marker) && (len(observed) != 1 || !slices.Contains(strings.Split(observed[0], ","), marker)) {
					dropped = append(dropped, header+" "+marker)
					continue
				}
				kept = append(kept, marker)
			}
			if len(kept) != len(strings.Split(want[0], ",")) {
				changed.header = base.header.Clone()
				changed.header.Set(header, strings.Join(kept, ","))
			}
		}
		if len(dropped) == 0 {
			continue
		}
		if len(leftOut) == 0 {
			comparable.answers = maps.Clone(m.answers)
		}
		comparable.answers[key] = changed
		leftOut = append(leftOut, read.subject+", "+read.String()+": "+strings.Join(dropped, ", "))
	}
	return comparable, leftOut
}

func TestPreviousComparisonLeavesOutOnlyTheV1PlanNeedsThisBuildLacks(t *testing.T) {
	const header = "Dispatch-As-Of-Absent"
	const sent = `{"key":"KEEP-1","blocks":[],"plan_needs":[],"plan_needed_by":[{"issue":"KEEP-2","task":"t1","reference":"dispatch://KEEP-1"}],` +
		`"children":[{"key":"KEEP-3","title":"child","plan_needs":[{"issue":"KEEP-2","task":"t2","reference":"dispatch://KEEP-2"}]},{"key":"KEEP-4","title":"other"}]}`
	const lacking = `{"key":"KEEP-1","blocks":[],"children":[{"key":"KEEP-3","title":"child"},{"key":"KEEP-4","title":"other"}]}`
	const markers = "/children/*/plan_needs,/children/0/plan_needs,/design_gates,/plan_needed_by,/plan_needs,/pull_request,/referenced_by_count"
	const withoutMarkers = "/design_gates,/pull_request,/referenced_by_count"
	const withConversationNodes = "/conversation_nodes,/design_gates,/pull_request,/referenced_by_count"
	const liveWithoutConversationNodes = `{"key":"KEEP-1"}`
	const liveWithConversationNodes = `{"key":"KEEP-1","conversation_nodes":false}`
	const releaseV62_8_0 = "4a975a39f108a781a84707f06cb64d76455ab0c6"
	cut := "?as_of=2026-12-01"
	for _, row := range []struct {
		name, commit, route, query, oldBody, currentBody, oldAbsent, currentAbsent, currentVary string
		oldLive, currentLive                                                                    string
		equal                                                                                   bool
		leftOut                                                                                 int
		lineNames, lineLacks                                                                    string
	}{
		{name: "62.8.0's body: the three members, which this build lacks", commit: releaseV62_8_0, oldBody: sent, currentBody: lacking, equal: true, leftOut: 1},
		{name: "another member this build lacks", commit: releaseV62_8_0, oldBody: sent, currentBody: `{"key":"KEEP-1","children":[{"key":"KEEP-3","title":"child"},{"key":"KEEP-4","title":"other"}]}`,
			leftOut: 1, lineNames: "/blocks is not in the answer"},
		{name: "a child's other member this build lacks", commit: releaseV62_8_0, oldBody: sent, currentBody: `{"key":"KEEP-1","blocks":[],"children":[{"key":"KEEP-3"},{"key":"KEEP-4","title":"other"}]}`,
			leftOut: 1, lineNames: "/children/0/title is not in the answer"},
		{name: "a plan member this build still sends is compared", commit: releaseV62_8_0, oldBody: sent, leftOut: 1, lineNames: "/plan_needs holds 1 elements",
			currentBody: `{"key":"KEEP-1","blocks":[],"plan_needs":[{"issue":"KEEP-9"}],"children":[{"key":"KEEP-3","title":"child"},{"key":"KEEP-4","title":"other"}]}`},
		{name: "a plan_needs member at another path", commit: releaseV62_8_0, oldBody: `{"key":"KEEP-1","open_asks":[{"id":"a","plan_needs":[]}]}`, currentBody: `{"key":"KEEP-1","open_asks":[{"id":"a"}]}`,
			lineNames: "/open_asks/0/plan_needs is not in the answer"},
		{name: "another route", commit: releaseV62_8_0, route: "/children", oldBody: sent, currentBody: lacking, lineNames: "/children/0/plan_needs is not in the answer"},
		{name: "62.8.0's cut: the plan markers gone", commit: releaseV62_8_0, query: cut, oldBody: lacking, currentBody: lacking,
			oldAbsent: markers, currentAbsent: withoutMarkers, equal: true, leftOut: 1},
		{name: "conversation_nodes stays its own line when neither live read holds it", commit: releaseV62_8_0, query: cut, oldBody: lacking, currentBody: lacking,
			oldLive: liveWithoutConversationNodes, currentLive: liveWithoutConversationNodes,
			oldAbsent: markers, currentAbsent: withConversationNodes, leftOut: 1, lineNames: "/conversation_nodes", lineLacks: "plan_need"},
		{name: "the plan markers are gone and the live issue gained conversation_nodes", commit: releaseV62_8_0, query: cut, oldBody: lacking, currentBody: lacking,
			oldLive: liveWithoutConversationNodes, currentLive: liveWithConversationNodes,
			oldAbsent: markers, currentAbsent: withConversationNodes, equal: true, leftOut: 1},
		{name: "another marker gone", commit: releaseV62_8_0, query: cut, oldBody: lacking, currentBody: lacking,
			oldAbsent: markers, currentAbsent: "/design_gates,/referenced_by_count", leftOut: 1, lineNames: "/pull_request", lineLacks: "plan_need"},
		{name: "Vary stays its own line", commit: releaseV62_8_0, query: cut, oldBody: sent, currentBody: lacking,
			oldAbsent: markers, currentAbsent: withoutMarkers, currentVary: "Accept-Encoding, Authorization", leftOut: 1, lineNames: "Vary", lineLacks: "plan_need"},
		{name: "a release that sends none", commit: releaseV42_2_0, query: cut, oldBody: lacking, currentBody: lacking,
			oldAbsent: withoutMarkers, currentAbsent: withoutMarkers, equal: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			live := versionRead{subject: "the issue", route: "GET /api/v1/issues/{key}" + row.route, target: "/api/v1/issues/KEEP-1" + row.route}
			read := live
			read.target += row.query
			answer := func(absent, vary, text string) versionAnswer {
				h := http.Header{"Content-Type": {"application/json"}, "Vary": {"Accept-Encoding"}}
				if absent != "" {
					h.Set(header, absent)
				}
				if vary != "" {
					h.Set("Vary", vary)
				}
				return versionAnswer{status: http.StatusOK, header: h, body: []byte(text)}
			}
			answers := func(absent, vary, body, liveBody string) versionManifest {
				reads := []versionRead{read}
				if liveBody != "" {
					reads = append(reads, live)
				}
				return readEvery(reads, func(r versionRead) versionAnswer {
					if r == read {
						return answer(absent, vary, body)
					}
					return answer("", "", liveBody)
				})
			}
			old := answers(row.oldAbsent, "", row.oldBody, row.oldLive)
			current := answers(row.currentAbsent, row.currentVary, row.currentBody, row.currentLive)
			comparable, leftOut := old.withoutV1PlanNeeds(current)
			reading := comparable.withoutNewAbsentMarkers(row.commit, current)
			line, _ := comparable.difference(read, reading, acrossBuilds)
			if (line == "") != row.equal || !strings.Contains(line, row.lineNames) || (row.lineLacks != "" && strings.Contains(line, row.lineLacks)) {
				t.Errorf("comparison = %q, want equal %t, naming %q and not %q", line, row.equal, row.lineNames, row.lineLacks)
			}
			if len(leftOut) != row.leftOut {
				t.Errorf("left out %q, want %d lines", leftOut, row.leftOut)
			}
			if got := old.answers[read.key()]; string(got.body) != row.oldBody || got.header.Get(header) != row.oldAbsent {
				t.Errorf("the exception changed the manifest it was given: %s, %q", got.body, got.header.Get(header))
			}
		})
	}
}

func TestPreviousComparisonAllowsOnlyTheMarkerOfANewMember(t *testing.T) {
	const header = "Dispatch-As-Of-Absent"
	const at = "?as_of=2026-12-01"
	const other = "ffffffffffffffffffffffffffffffffffffffff"
	const known = "/design_gates,/referenced_by_count"
	const added = "/conversation_nodes,/design_gates,/referenced_by_count"
	const knownOfResults = "/checks/*/pass_stands,/checks/*/sha256"
	const addedOfResults = "/checks/*/pass_stands,/checks/*/repo,/checks/*/sha256"
	const body = `{"key":"KEEP-1"}`
	const without, with = `{"key":"KEEP-1","design_gates":[]}`, `{"key":"KEEP-1","design_gates":[],"conversation_nodes":false}`
	const refused, unread = "refused", "unread"
	for _, row := range []struct {
		name, previous, route, query, old, current, currentBody, oldLive, currentLive string
		equal                                                                         bool
	}{
		{"new member", other, "", at, known, added, body, without, with, true},
		{"unrelated marker added", other, "", at, known, added + ",/unrelated", body, without, with, false},
		{"known marker removed", other, "", at, known, "/conversation_nodes,/design_gates", body, without, with, false},
		{"duplicate new marker", other, "", at, known, added + ",/conversation_nodes", body, without, with, false},
		{"marker was already known", other, "", at, added, known, body, without, with, false},
		{"changed old body", other, "", at, known, added, `{"key":"KEEP-2"}`, without, with, false},
		{"no historical cut", other, "", "?trees=1", known, added, body, without, with, false},
		{"different route", other, "/results", at, known, added, body, without, with, false},
		{"the previous build has the member", other, "", at, known, added, body, with, with, false},
		{"the current build does not have it", other, "", at, known, added, body, without, without, false},
		{"the previous build refused the live read", other, "", at, known, added, body, refused, with, false},
		{"the current build refused the live read", other, "", at, known, added, body, without, refused, false},
		{"the previous build's live read is null", other, "", at, known, added, body, "null", with, false},
		{"the previous build's live read is missing", other, "", at, known, added, body, unread, with, false},
		{"the current build's live read is missing", other, "", at, known, added, body, without, unread, false},
		{"results: new marker", releaseV42_2_0, "/results", at, knownOfResults, addedOfResults, body, unread, unread, true},
		{"results: another release", other, "/results", at, knownOfResults, addedOfResults, body, without, with, false},
		{"results: unrelated marker added", releaseV42_2_0, "/results", at, knownOfResults, addedOfResults + ",/unrelated", body, unread, unread, false},
		{"results: no historical cut", releaseV42_2_0, "/results", "?trees=1", knownOfResults, addedOfResults, body, unread, unread, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			const issue = "/api/v1/issues/KEEP-1"
			route := "GET /api/v1/issues/{key}" + row.route
			read := versionRead{route: route, target: issue + row.route + row.query, trees: true}
			live := versionRead{route: route, target: issue + row.route, trees: true}
			otherTrees := versionRead{route: route, target: live.target}
			otherIssue := versionRead{route: route, target: "/api/v1/issues/KEEP-2" + row.route, trees: true}
			answers := func(absent, text, liveText, decoy string) versionManifest {
				reads := []versionRead{read, otherTrees, otherIssue}
				if liveText != unread {
					reads = append(reads, live)
				}
				return readEvery(reads, func(r versionRead) versionAnswer {
					h := http.Header{"Content-Type": {"application/json"}}
					switch {
					case r == read:
						h.Set(header, absent)
						return versionAnswer{status: http.StatusOK, header: h, body: []byte(text)}
					case r != live:
						return versionAnswer{status: http.StatusOK, header: h, body: []byte(decoy)}
					case liveText == refused:
						return versionAnswer{status: http.StatusInternalServerError, header: h}
					default:
						return versionAnswer{status: http.StatusOK, header: h, body: []byte(liveText)}
					}
				})
			}
			// The answers of another issue and of the other Dispatch-Trees say the opposite.
			oldDecoy := without
			if row.equal {
				oldDecoy = with
			}
			old := answers(row.old, body, row.oldLive, oldDecoy)
			current := answers(row.current, row.currentBody, row.currentLive, with)
			comparable := old.withoutNewAbsentMarkers(row.previous, current)
			if line, _ := old.difference(read, comparable, acrossBuilds); (line == "") != row.equal {
				t.Errorf("comparison = %q, want equal %t", line, row.equal)
			}
			if got := current.answers[read.key()].header.Get(header); got != row.current {
				t.Errorf("comparison mutated the observed header: got %q, want %q", got, row.current)
			}
		})
	}
}

func TestPastVersionTreesDifferAcrossBuildsOnlyByTheOrdinaryBlocksIDsAndTheCompressionTheyCause(t *testing.T) {
	t.Parallel()
	version := versionRead{subject: "chain.md version 2", route: "GET /api/v1/artifacts/{id}/versions/{number}", target: "/api/v1/artifacts/a1/versions/2", trees: true}
	latest := versionRead{subject: "chain.md", route: "GET /api/v1/artifacts/{id}/text", target: "/api/v1/artifacts/a1/text", trees: true}
	words := func(text string) map[string]any { return map[string]any{"type": "text", "text": text} }
	block := func(kind, name string, ids map[string]string, attrs map[string]any, content ...any) map[string]any {
		node := map[string]any{"type": kind}
		attrs = maps.Clone(attrs)
		if id, given := ids[name]; given {
			if attrs == nil {
				attrs = map[string]any{}
			}
			attrs["blockId"] = id
		}
		if attrs != nil {
			node["attrs"] = attrs
		}
		if len(content) > 0 {
			node["content"] = content
		}
		return node
	}
	answer := func(ids map[string]string, padding int) map[string]any {
		return map[string]any{
			"number":   2,
			"markdown": strings.Repeat("x", padding),
			"markdown_tree": block("doc", "", nil, nil,
				block("heading", "heading", ids, map[string]any{"level": 1}, words("Chain")),
				block("paragraph", "paragraph", ids, nil, words("The lighthouse.")),
				block("check", "check", ids, map[string]any{"title": "Same"},
					block("paragraph", "check paragraph", ids, nil, words("Run it."))),
				block("bullet_list", "list", ids, nil,
					block("list_item", "item", ids, nil,
						block("paragraph", "item paragraph", ids, nil, words("One"))))),
		}
	}
	previousIDs := map[string]string{"check": "c-same"}
	currentIDs := maps.Clone(previousIDs)
	for index, name := range []string{"heading", "paragraph", "check paragraph", "list", "item", "item paragraph"} {
		currentIDs[name] = fmt.Sprintf("%08d-0000-4000-8000-000000000000", index+1)
	}
	node := func(object map[string]any, path ...int) map[string]any {
		for _, index := range path {
			object = object["content"].([]any)[index].(map[string]any)
		}
		return object
	}
	tree := func(answer map[string]any, path ...int) map[string]any {
		return node(answer["markdown_tree"].(map[string]any), path...)
	}
	encoded := func(object map[string]any) []byte {
		body, err := json.Marshal(object)
		if err != nil {
			t.Fatalf("encode %v: %v", object, err)
		}
		return body
	}
	unpadded := len(encoded(answer(previousIDs, 0)))
	for _, row := range []struct {
		name              string
		read              versionRead
		builds            readingBuilds
		previousSize      int
		previous, current func(object map[string]any)
		currentEncoding   string
		want              string
		additions         bool
	}{
		{name: "the ids of the ordinary blocks", read: version, builds: acrossBuilds},
		{name: "gzip on an answer the ids grew past 1024 bytes", read: version, builds: acrossBuilds, previousSize: 1000, currentEncoding: "gzip"},
		{name: "a text changed beside the ids", read: version, builds: acrossBuilds,
			current: func(object map[string]any) { tree(object, 1, 0)["text"] = "The lighthouse!" },
			want:    "/markdown_tree/content/1/content/0/text is"},
		{name: "a typed block's id changed", read: version, builds: acrossBuilds,
			current: func(object map[string]any) { tree(object, 2)["attrs"].(map[string]any)["blockId"] = "c-moved" },
			want:    "/markdown_tree/content/2/attrs/blockId is"},
		{name: "an id on a typed block the previous release gives none", read: version, builds: acrossBuilds,
			previous: func(object map[string]any) { delete(tree(object, 2)["attrs"].(map[string]any), "blockId") },
			want:     `/markdown_tree/content/2/attrs/blockId is "\"c-same\"" on a "check" node`},
		{name: "an id on a text node", read: version, builds: acrossBuilds,
			current: func(object map[string]any) {
				tree(object, 1, 0)["attrs"] = map[string]any{"blockId": "00000009-0000-4000-8000-000000000000"}
			},
			want: `/markdown_tree/content/1/content/0/attrs/blockId is "\"00000009-0000-4000-8000-000000000000\"" on a "text" node`},
		{name: "an empty id", read: version, builds: acrossBuilds,
			current: func(object map[string]any) { tree(object, 1)["attrs"].(map[string]any)["blockId"] = "" },
			want:    "/markdown_tree/content/1/attrs/blockId is"},
		{name: "one id on two blocks", read: version, builds: acrossBuilds,
			current: func(object map[string]any) {
				tree(object, 1)["attrs"].(map[string]any)["blockId"] = currentIDs["heading"]
			},
			want: "is the id of 2 blocks of the version"},
		{name: "a member added beside the id", read: version, builds: acrossBuilds,
			current: func(object map[string]any) { tree(object, 1)["attrs"].(map[string]any)["align"] = "center" },
			want:    "/markdown_tree/content/1/attrs is"},
		{name: "an ordinary block left without an id", read: version, builds: acrossBuilds,
			current: func(object map[string]any) { delete(tree(object, 3, 0)["attrs"].(map[string]any), "blockId") },
			want:    `/markdown_tree/content/3/content/0 is a "list_item" node with no blockId`},
		{name: "the ids between two readings of one build", read: version, builds: oneBuild,
			want: "is not in the manifest's answer"},
		{name: "the ids on a read of no version, an addition as before", read: latest, builds: acrossBuilds, additions: true},
		{name: "gzip on an answer under 1024 bytes", read: version, builds: acrossBuilds, currentEncoding: "gzip",
			want: "Content-Encoding"},
		{name: "gzip where the previous answer was 1024 bytes or more", read: version, builds: acrossBuilds, previousSize: 1100, currentEncoding: "gzip",
			want: "Content-Encoding"},
		{name: "gzip between two readings of one build", read: version, builds: oneBuild, previousSize: 1000, currentEncoding: "gzip",
			want: "Content-Encoding"},
	} {
		t.Run(row.name, func(t *testing.T) {
			padding := 0
			if row.previousSize > 0 {
				padding = row.previousSize - unpadded
			}
			previous, current := answer(previousIDs, padding), answer(currentIDs, padding)
			if row.previous != nil {
				row.previous(previous)
			}
			if row.current != nil {
				row.current(current)
			}
			sent := func(object map[string]any, encoding string) versionAnswer {
				header := http.Header{"Content-Type": {"application/json"}}
				if encoding != "" {
					header.Set("Content-Encoding", encoding)
				}
				return versionAnswer{status: http.StatusOK, header: header, body: encoded(object)}
			}
			manifest := readEvery([]versionRead{row.read}, func(versionRead) versionAnswer { return sent(previous, "") })
			reading := readEvery([]versionRead{row.read}, func(versionRead) versionAnswer { return sent(current, row.currentEncoding) })
			before := bytes.Clone(reading.answers[row.read.key()].body)
			line, additions := manifest.difference(row.read, reading, row.builds)
			switch {
			case row.want == "" && line != "":
				t.Errorf("the comparison fails with %q; want no line", line)
			case row.want != "" && !strings.Contains(line, row.want):
				t.Errorf("the comparison fails with %q; want a line holding %q", line, row.want)
			case row.want == "" && (len(additions) > 0) != row.additions:
				t.Errorf("the comparison names the additions %q; want additions %t", additions, row.additions)
			}
			if !bytes.Equal(reading.answers[row.read.key()].body, before) {
				t.Error("the comparison changed the answer it read")
			}
		})
	}
}

// Each route's answers vary on a request header that the previous release does not name.
var gainedVary = map[string]string{
	"GET /api/v1/issues/{key}/results": "Dispatch-Check-Applicability",
	"GET /api/v2/issues/{key}/checks":  "Dispatch-Check-Applicability",
	"GET /api/v1/reference-reads":      "Dispatch-Asks",
	"GET /api/v2/reference-reads":      "Dispatch-Asks",
}

func withoutGainedVary(route string, previous, current []string) []string {
	member, listed := gainedVary[route]
	at := slices.Index(current, member)
	if !listed || at < 0 || slices.Contains(previous, member) {
		return current
	}
	return slices.Delete(slices.Clone(current), at, at+1)
}

func TestPreviousComparisonAllowsOnlyTheVaryMemberThatARouteGained(t *testing.T) {
	const v1 = "GET /api/v1/issues/{key}/results"
	const v2 = "GET /api/v2/issues/{key}/checks"
	const member = "Dispatch-Check-Applicability"
	const reads, asks = "GET /api/v2/reference-reads", "Dispatch-Asks"
	const body = `{"checks":[{"block_id":"build"}]}`
	base := versionAnswer{status: http.StatusOK, body: []byte(body), header: http.Header{
		"Content-Type": {"application/json"},
		"Vary":         {"Accept-Encoding", "Dispatch-Trees"},
	}}
	more := []string{"Accept-Encoding", "Dispatch-Trees", member}
	for _, row := range []struct {
		name, route string
		builds      readingBuilds
		vary        []string
		body        string
		equal       bool
	}{
		{"v1 gains one member", v1, acrossBuilds, more, body, true},
		{"v2 gains one member", v2, acrossBuilds, more, body, true},
		{"the read of several records gains the asks", reads, acrossBuilds, []string{"Accept-Encoding", "Dispatch-Trees", asks}, body, true},
		{"the read of several records gains another route's member", reads, acrossBuilds, more, body, false},
		{"same build changes", v2, oneBuild, more, body, false},
		{"different route", "GET /api/v2/issues/{key}", acrossBuilds, more, body, false},
		{"known member missing", v1, acrossBuilds, []string{"Accept-Encoding", member}, body, false},
		{"known member replaced", v1, acrossBuilds, []string{"Accept-Encoding", "Authorization", member}, body, false},
		{"duplicate member", v1, acrossBuilds, []string{"Accept-Encoding", "Dispatch-Trees", member, member}, body, false},
		{"unrelated member", v1, acrossBuilds, []string{"Accept-Encoding", "Dispatch-Trees", "Authorization"}, body, false},
		{"old body changed", v2, acrossBuilds, more, `{"checks":[{"block_id":"different"}]}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			current := versionAnswer{status: base.status, header: base.header.Clone(), body: []byte(row.body)}
			current.header["Vary"] = row.vary
			if difference, _ := answerDifference(versionRead{route: row.route}, base, current, row.builds); (difference == "") != row.equal {
				t.Errorf("comparison = %q, want equal %t", difference, row.equal)
			}
		})
	}
}

var specFormSuccessorLink = regexp.MustCompile(`^</api/v2/artifacts/[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}/spec-form>; rel="successor-version"$`)

func namesTheSpecFormSuccessor(route string, previous, current []string) bool {
	return route == "GET /api/v1/artifacts/{id}/spec-form" &&
		slices.Equal(previous, []string{`</api/v2>; rel="successor-version"`}) &&
		len(current) == 1 && specFormSuccessorLink.MatchString(current[0])
}

func TestReadBackAllowsOnlyTheSpecFormSuccessorLink(t *testing.T) {
	t.Parallel()
	const route = "GET /api/v1/artifacts/{id}/spec-form"
	const index = `</api/v2>; rel="successor-version"`
	const successor = `</api/v2/artifacts/0b6f8d3e-5c1a-4f2e-9a7b-3d4c5e6f7a8b/spec-form>; rel="successor-version"`
	for _, row := range []struct {
		name, route string
		builds      readingBuilds
		previous    string
		current     []string
		body        string
		equal       bool
	}{
		{"the route gains its successor", route, acrossBuilds, index, []string{successor}, `{"version":1}`, true},
		{"same build changes", route, oneBuild, index, []string{successor}, `{"version":1}`, false},
		{"different route", "GET /api/v1/artifacts/{id}/text", acrossBuilds, index, []string{successor}, `{"version":1}`, false},
		{"another successor", route, acrossBuilds, index, []string{strings.Replace(successor, "/spec-form", "/versions", 1)}, `{"version":1}`, false},
		{"a second link", route, acrossBuilds, index, []string{successor, index}, `{"version":1}`, false},
		{"the successor lost", route, acrossBuilds, successor, []string{index}, `{"version":1}`, false},
		{"body changed", route, acrossBuilds, index, []string{successor}, `{"version":2}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := versionAnswer{status: http.StatusOK, body: []byte(`{"version":1}`), header: http.Header{"Content-Type": {"application/json"}, "Link": {row.previous}}}
			current := versionAnswer{status: base.status, body: []byte(row.body), header: http.Header{"Content-Type": {"application/json"}, "Link": row.current}}
			if difference, _ := answerDifference(versionRead{route: row.route}, base, current, row.builds); (difference == "") != row.equal {
				t.Errorf("comparison = %q, want equal %t", difference, row.equal)
			}
		})
	}
}

func giveTheSharedCode(route string, previous, current any) {
	before, _ := previous.(map[string]any)
	now, _ := current.(map[string]any)
	if route != "GET /api/v2/artifacts/{id}/changes" || before["code"] != "INVALID_QUERY" || now["code"] != "INVALID_INPUT" {
		return
	}
	before["code"] = now["code"]
	if problem, typed := before["type"].(string); typed {
		before["type"] = strings.Replace(problem, "#invalid_query", "#invalid_input", 1)
	}
}

func TestReadBackAllowsOnlyTheSharedCodeOfAPairThatNoChangeSetCompares(t *testing.T) {
	t.Parallel()
	const route = "GET /api/v2/artifacts/{id}/changes"
	const words = "version_from (1) must be below version_to (1)"
	refusal := func(code, words string) versionAnswer {
		return versionAnswer{status: http.StatusBadRequest, header: http.Header{"Content-Type": {problemContentType}, "Vary": slices.Clone(callerVaryFields)},
			body: fmt.Appendf(nil, `{"type":"https://example.com/problems/#%s","title":"Bad Request","status":400,"detail":%q,"code":%q,"error":%q}`, strings.ToLower(code), words, code, words)}
	}
	for _, row := range []struct {
		name, route       string
		builds            readingBuilds
		previous, current versionAnswer
		equal             bool
	}{
		{"the pair takes the shared code", route, acrossBuilds, refusal("INVALID_QUERY", words), refusal("INVALID_INPUT", words), true},
		{"same build changes", route, oneBuild, refusal("INVALID_QUERY", words), refusal("INVALID_INPUT", words), false},
		{"the /api/v1 route", "GET /api/v1/artifacts/{id}/changes", acrossBuilds, refusal("INVALID_QUERY", words), refusal("INVALID_INPUT", words), false},
		{"another code", route, acrossBuilds, refusal("INVALID_QUERY", words), refusal("INVALID_VERSION", words), false},
		{"the shared code lost", route, acrossBuilds, refusal("INVALID_INPUT", words), refusal("INVALID_QUERY", words), false},
		{"other words", route, acrossBuilds, refusal("INVALID_QUERY", words), refusal("INVALID_INPUT", "another refusal"), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if difference, _ := answerDifference(versionRead{route: row.route}, row.previous, row.current, row.builds); (difference == "") != row.equal {
				t.Errorf("comparison = %q, want equal %t", difference, row.equal)
			}
		})
	}
}

func (m versionManifest) withAnswer(read versionRead, change func(*versionAnswer)) versionManifest {
	answer := m.answers[read.key()]
	answer.header = answer.header.Clone()
	answer.body = bytes.Clone(answer.body)
	change(&answer)
	changed := versionManifest{reads: m.reads, answers: maps.Clone(m.answers)}
	changed.answers[read.key()] = answer
	return changed
}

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
			refusal := answer("application/problem+json", `{"type":"https://example.com/problems/#query_key_unknown","title":"Bad Request","status":400,"detail":"this route does not declare the query key \"as_of\"; it declares download, include, session","code":"QUERY_KEY_UNKNOWN","key":"as_of","declared":["download","include","session"]}`)
			refusal.status = http.StatusBadRequest
			refusal.header["Vary"] = slices.Clone(callerVaryFields)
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
			answer.body = []byte(`{"type":"https://example.com/problems/#query_key_unknown","title":"Bad Request","status":400,"detail":"this route does not declare the query key \"as_of\"; it declares download, include, session, task-identities","code":"QUERY_KEY_UNKNOWN","key":"as_of","declared":["download","include","session","task-identities"]}`)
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
				object["detail"] = `this route does not declare the query key "as_of"; it declares download, include, task-identities`
			})},
		{"the previous release's declared keys in another order", reads[6],
			changedJSON(func(object map[string]any) {
				object["declared"] = []any{"include", "download", "session", "task-identities"}
				object["detail"] = `this route does not declare the query key "as_of"; it declares include, download, session, task-identities`
			})},
		{"the refusal's message, changed beside the keys it names", reads[6],
			changedJSON(func(object map[string]any) {
				object["detail"] = strings.Replace(object["detail"].(string), "does not declare", "never declares", 1)
			})},
		{"the key the refusal names, changed", reads[6],
			changedJSON(func(object map[string]any) { object["key"] = "as_at" })},
	} {
		lines, _ := manifest.differences(later.withAnswer(change.read, change.change), acrossBuilds)
		if len(lines) != 1 || !names(lines[0], change.read) {
			t.Errorf("%s fails the comparison with %q; want one line naming %s, %s", change.name, lines, change.read.subject, change.read)
		}
	}

	callerRead := reads[0]
	withoutCaller := manifest.withAnswer(callerRead, func(answer *versionAnswer) {
		answer.header.Set("Cache-Control", "private, no-cache")
		answer.header["Vary"] = slices.Clone(callerVaryFields)
	})
	withCaller := withoutCaller.withAnswer(callerRead, func(answer *versionAnswer) {
		answer.header.Set("Dispatch-Caller", `kind="user", person="alice"`)
	})
	changedCaller := withCaller.withAnswer(callerRead, func(answer *versionAnswer) {
		answer.header.Set("Dispatch-Caller", `kind="user", person="bob"`)
	})
	for _, caller := range []struct {
		name           string
		base, other    versionManifest
		builds         readingBuilds
		wantDifference bool
	}{
		{"introduced across builds", withoutCaller, withCaller, acrossBuilds, false},
		{"introduced within one build", withoutCaller, withCaller, oneBuild, true},
		{"changed after introduction", withCaller, changedCaller, acrossBuilds, true},
		{"removed after introduction", withCaller, withoutCaller, acrossBuilds, true},
	} {
		t.Run(caller.name, func(t *testing.T) {
			line, _ := caller.base.difference(callerRead, caller.other, caller.builds)
			if caller.wantDifference {
				if !names(line, callerRead) || !strings.Contains(line, "Dispatch-Caller") {
					t.Errorf("caller-header change differs with %q; want its read and header", line)
				}
			} else if line != "" {
				t.Errorf("new caller header across builds differs with %q", line)
			}
		})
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
// named as additions and its Vary the caller's fields. Between two readings of one build the type
// differs, and so does a /api/v1 refusal answered as a problem, a /api/v2 success answered as one,
// or a problem whose code changed.
func TestAV2RefusalAnsweredAsAProblemReadsAsThePreviousReleasesRefusal(t *testing.T) {
	t.Parallel()
	v2 := versionRead{subject: "plan.md at the cut", route: "GET /api/v2/artifacts/{id}/versions", target: "/api/v2/artifacts/a1/versions?as_of=2026-12-04T05%3A00%3A00Z"}
	v1 := versionRead{subject: "plan.md", route: "GET /api/v1/artifacts/{id}/versions", target: "/api/v1/artifacts/a1/versions?as_of=2026-12-04T05%3A00%3A00Z"}
	answer := func(status int, contentType, body string) versionAnswer {
		return versionAnswer{status: status, header: http.Header{"Content-Type": {contentType}}, body: []byte(body)}
	}
	refusal := answer(http.StatusBadRequest, "application/json", `{"code":"AS_OF_NOT_SERVED","error":"this route reads no cut"}`)
	varied := func(a versionAnswer) versionAnswer {
		a.header = a.header.Clone()
		a.header["Vary"] = slices.Clone(callerVaryFields)
		return a
	}
	problem := varied(answer(http.StatusBadRequest, "application/problem+json",
		`{"type":"https://example.com/problems/#as_of_not_served","title":"Bad Request","status":400,"detail":"this route reads no cut","code":"AS_OF_NOT_SERVED","error":"this route reads no cut"}`))
	reads := []versionRead{v2, v1}
	manifest := readEvery(reads, func(versionRead) versionAnswer { return refusal })
	current := readEvery(reads, func(r versionRead) versionAnswer {
		if r == v2 {
			return problem
		}
		return varied(refusal)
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
		{"two readings of one build, the later a problem", v2, oneBuild,
			current.withAnswer(v2, func(a *versionAnswer) { *a = varied(refusal) }), current},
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
