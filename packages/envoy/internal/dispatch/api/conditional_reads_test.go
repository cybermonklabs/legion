package api

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

// conditional_reads_test.go exercises the conditional-read layer (conditional_reads.go): every
// /api/v2 GET whose answer is JSON carries a strong ETag of the bytes it sends and answers 304 to
// it, a route that makes its own validator keeps it, a row that names NoETag carries none,
// If-None-Match is read as RFC 9110 §13.1.2 reads it, and the version read answers a quoted tag
// and a 304 for each form whose bytes it sends itself. The route tour's subtest conditional-reads
// reads every route the tour walks through requireConditionalReads.
// The tour leaves out the sixteen GET rows marked OfINFRA979, so two tests read them:
// TestTheTwelveINFRA979ReadsAnswerAnETagOrNoneAsTheirRowsSay the seven that carry an ETag and five
// that name NoETag, and TestTheFourINFRA979ReadsOfR3CarryNoETag the four whose computed_at is the
// clock. No test of this file reads the test hooks' /api/v2/_test GET mounts, which the layer
// serves as it serves every other /api/v2 GET.

// routeCacheControls are the /api/v2 GET routes whose JSON answer carries a Cache-Control its
// handler sets, each with that value, which the layer keeps rather than its own
// (revalidateEachUse). They are the routes a search of the package's non-test files for
// Cache-Control finds: the others it finds set it on a file's bytes, a Markdown download, an event
// stream or a /api/v1 answer alone. Every other tagged answer carries taggedAnswerCacheControl.
var routeCacheControls = map[string]string{
	// getProjectController: a project's controller binding, which no cache may keep.
	"GET /api/v2/projects/{key}/controller": "private, no-store",
}

// routesWithTheirOwnValidator are the five /api/v2 reads that make their own validator: each
// handler reads its validator from a metadata row or from its own answer and sets it
// (answerNotModified), and the layer passes that tag through rather than hashing the body, so it
// is the same tag for each content coding.
var routesWithTheirOwnValidator = map[string]bool{
	"GET /api/v2/artifacts/{id}/comments": true,
	"GET /api/v2/issues/{key}/comments":   true,
	"GET /api/v2/issues/{key}/events":     true,
	"GET /api/v2/issues/{key}/references": true,
	"GET /api/v2/reference-targets":       true,
}

// conditionalRead sends one GET of the route under test, under gzip where gzip is true and with no
// Accept-Encoding otherwise, naming ifNoneMatch in If-None-Match where it is not empty.
type conditionalRead func(gzip bool, ifNoneMatch string) *httptest.ResponseRecorder

// requireConditionalReads reads route four times through read and holds the answers to the
// conditional-read rules of a /api/v2 GET: read 1 plain, read 2 under gzip, read 3 plain naming
// read 1's tag, read 4 under gzip naming read 2's. It logs one line naming the route, whether its
// row names NoETag and each read's status, so a run shows which routes it read, and it reports
// whether read 1 answered JSON, the one kind of answer the layer tags: any other passes as its
// handler wrote it, and nothing more is asked of it.
func requireConditionalReads(t *testing.T, route apiRoute, read conditionalRead) bool {
	t.Helper()
	name := route.Method + " " + route.Pattern
	noETag := route.Shape.NoETag != ""
	plain := read(false, "")
	if plain.Code != http.StatusOK {
		t.Logf("%s NoETag=%t reads %d", name, noETag, plain.Code)
		t.Fatalf("%s: read 1 answered %d %s, want 200", name, plain.Code, plain.Body.String())
	}
	if mediaType, _, _ := mime.ParseMediaType(plain.Header().Get("Content-Type")); mediaType != "application/json" {
		t.Logf("%s NoETag=%t reads %d: not JSON (%s): not held", name, noETag, plain.Code, plain.Header().Get("Content-Type"))
		return false
	}
	gzipped := read(true, "")
	plainTag, gzipTag := plain.Header().Get("ETag"), gzipped.Header().Get("ETag")
	if noETag {
		// The row's answer has no tag to name, so its revalidations name every tag, which the layer
		// would match had it been mounted around the route.
		plainTag, gzipTag = "*", "*"
	}
	revalidated := read(false, plainTag)
	gzipRevalidated := read(true, gzipTag)
	t.Logf("%s NoETag=%t reads %d %d %d (gzip conditional %d)", name, noETag, plain.Code, gzipped.Code, revalidated.Code, gzipRevalidated.Code)

	if noETag {
		for index, answer := range []*httptest.ResponseRecorder{plain, gzipped, revalidated, gzipRevalidated} {
			if tag := answer.Header().Get("ETag"); tag != "" {
				t.Errorf("%s names NoETag (%s), and read %d carries ETag %s, want none", name, route.Shape.NoETag, index+1, tag)
			}
		}
		if revalidated.Code != http.StatusOK || gzipRevalidated.Code != http.StatusOK {
			t.Errorf("%s names NoETag, and its reads naming If-None-Match: * answered %d and %d under gzip, want 200: no layer is there to match it",
				name, revalidated.Code, gzipRevalidated.Code)
		}
		return true
	}

	ownValidator := routesWithTheirOwnValidator[name]
	wantCacheControl := cmp.Or(routeCacheControls[name], taggedAnswerCacheControl)
	for index, answer := range []*httptest.ResponseRecorder{plain, gzipped} {
		tag := answer.Header().Get("ETag")
		if answer.Code != http.StatusOK {
			t.Errorf("%s: read %d answered %d %s, want 200", name, index+1, answer.Code, answer.Body.String())
		}
		if !strongETag(tag) {
			t.Errorf("%s: read %d carries ETag %q, want a strong tag: quoted, with no W/", name, index+1, tag)
		}
		if !ownValidator && tag != bodyETag(answer.Body.Bytes()) {
			t.Errorf("%s: read %d carries ETag %s, want %s, the SHA-256 of the %d bytes it sent", name, index+1, tag,
				bodyETag(answer.Body.Bytes()), answer.Body.Len())
		}
		if got := answer.Header().Get("Cache-Control"); got != wantCacheControl {
			t.Errorf("%s: read %d carries Cache-Control %q, want %q", name, index+1, got, wantCacheControl)
		}
	}
	switch encoding := gzipped.Header().Get("Content-Encoding"); {
	case ownValidator:
		if gzipTag != plainTag {
			t.Errorf("%s makes its own validator, and read 2 under gzip carries %s where read 1 carries %s, want one tag for both codings",
				name, gzipTag, plainTag)
		}
	case encoding == "gzip":
		if gzipTag == plainTag {
			t.Errorf("%s: read 2 under gzip carries read 1's tag %s, want a tag of its own coding", name, plainTag)
		}
	case encoding == "":
		// An answer under compressibleMinimum goes out as it is, under gzip too, so its bytes and
		// its tag are read 1's.
		if gzipTag != plainTag {
			t.Errorf("%s: read 2 under gzip was not compressed, and carries %s where read 1 carries %s, want the same tag", name, gzipTag, plainTag)
		}
	default:
		t.Errorf("%s: read 2 under gzip carries Content-Encoding %q, want gzip or none", name, encoding)
	}

	if revalidated.Code != http.StatusNotModified {
		t.Errorf("%s: read 3, naming read 1's tag %s, answered %d, want 304%s", name, plainTag, revalidated.Code,
			whereTheAnswerMoved(plain.Body.Bytes(), revalidated.Body.Bytes()))
	} else {
		if revalidated.Body.Len() != 0 {
			t.Errorf("%s: read 3's 304 carries %d bytes of body, want none", name, revalidated.Body.Len())
		}
		if got := revalidated.Header().Get("ETag"); got != plainTag {
			t.Errorf("%s: read 3's 304 carries ETag %s, want read 1's %s", name, got, plainTag)
		}
		if got, want := revalidated.Header().Get("Cache-Control"), plain.Header().Get("Cache-Control"); got != want {
			t.Errorf("%s: read 3's 304 carries Cache-Control %q, want read 1's %q", name, got, want)
		}
		if got, want := revalidated.Header().Values("Vary"), plain.Header().Values("Vary"); !slices.Equal(got, want) {
			t.Errorf("%s: read 3's 304 carries Vary %q, want read 1's %q", name, got, want)
		}
		for _, describesABody := range []string{"Content-Type", "Content-Encoding", "Content-Length"} {
			if got := revalidated.Header().Values(describesABody); len(got) > 0 {
				t.Errorf("%s: read 3's 304 carries %s %q, want none: it has no body", name, describesABody, got)
			}
		}
	}
	if gzipRevalidated.Code != http.StatusNotModified || gzipRevalidated.Header().Get("ETag") != gzipTag {
		t.Errorf("%s: read 4 under gzip, naming read 2's tag %s, answered %d with ETag %q, want 304 with that tag",
			name, gzipTag, gzipRevalidated.Code, gzipRevalidated.Header().Get("ETag"))
	}
	return true
}

// strongETag reports whether tag is a strong entity-tag (RFC 9110 §8.8.3): quoted, and not
// marked weak by W/.
func strongETag(tag string) bool {
	return len(tag) >= 2 && !strings.HasPrefix(tag, "W/") && strings.HasPrefix(tag, `"`) && strings.HasSuffix(tag, `"`)
}

// bodyETag is the tag the layer gives an answer whose bytes are body: their SHA-256 in hex,
// quoted.
func bodyETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// whereTheAnswerMoved names where two plain answers of one read part, for a read that should have
// answered 304: the first byte at which they differ, with the bytes before and after it in each,
// which is where a time that moves on every read shows.
func whereTheAnswerMoved(first, again []byte) string {
	at := 0
	for at < len(first) && at < len(again) && first[at] == again[at] {
		at++
	}
	if at == len(first) && at == len(again) {
		return fmt.Sprintf(", with the same %d bytes as read 1", len(first))
	}
	from := max(at-120, 0)
	return fmt.Sprintf(", its body parting from read 1's at byte %d: read 1 …%s… read 3 …%s…", at,
		first[from:min(at+60, len(first))], again[from:min(at+60, len(again))])
}

// TestTheTwelveINFRA979ReadsAnswerAnETagOrNoneAsTheirRowsSay reads the /api/v2 GET rows marked
// OfINFRA979 but the four TestTheFourINFRA979ReadsOfR3CarryNoETag reads, as the route tour's
// conditional-reads reads every route it walks: the tour leaves those rows out. Seven name no
// NoETag, so each answers a strong ETag of its bytes and a 304 to a read naming it. Five name
// NoETag, since each answer holds a time that moves with the clock (each row's reason), so none
// carries an ETag and a read naming If-None-Match: * answers 200. Each row is held to the kind its
// line names first, so a row that gains or loses its reason fails here rather than being read the
// other way.
func TestTheTwelveINFRA979ReadsAnswerAnETagOrNoneAsTheirRowsSay(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedLegionProjects(t, handler, "CONDREAD")
	nameLegionDaemon(t, handler, "CONDREAD", "http://legion-condread.internal:13370")
	// Delivery is on from one source, whose run 302 ships no pull request and so counts for the
	// project whose source reads its repository: the timeline and the run's drill-down answer 200.
	putDeploySources(t, database, "CONDREAD", true, deployRunSource("acme/condread"))
	deployRunIn(t, database, "acme/condread", 302, time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC))
	// One eval, so its own read and its items answer 200.
	registerLastSeries(t, handler, "CONDREAD", "steps", []string{"queue"}, chartList())
	// The layout's window is named, so a UTC midnight between its reads moves none of its days.
	window := "?from=2020-01-01T00:00:00Z&to=2020-01-08T00:00:00Z"
	routes := served.routes()
	for _, read := range []struct {
		noETag          bool
		pattern, target string
	}{
		{false, "/api/v2/projects/{key}/legion/daemon", "/api/v2/projects/CONDREAD/legion/daemon"},
		{false, "/api/v2/settings/delivery", "/api/v2/settings/delivery"},
		{false, "/api/v2/projects/{key}/evals-layout", "/api/v2/projects/CONDREAD/evals-layout" + window},
		{false, "/api/v2/projects/{key}/production-events", "/api/v2/projects/CONDREAD/production-events"},
		{false, "/api/v2/projects/{key}/deploy-runs/{id}", "/api/v2/projects/CONDREAD/deploy-runs/302?repo=acme/condread"},
		{false, "/api/v2/projects/{key}/legion/read", "/api/v2/projects/CONDREAD/legion/read"},
		{false, "/api/v2/projects/{key}/settings/delivery", "/api/v2/projects/CONDREAD/settings/delivery"},
		{true, "/api/v2/evals", "/api/v2/evals"},
		{true, "/api/v2/projects/{key}/evals", "/api/v2/projects/CONDREAD/evals"},
		{true, "/api/v2/projects/{key}/evals/{slug}", "/api/v2/projects/CONDREAD/evals/steps"},
		{true, "/api/v2/projects/{key}/evals/{slug}/items", "/api/v2/projects/CONDREAD/evals/steps/items"},
		{true, "/api/v2/projects/{key}/timeline", "/api/v2/projects/CONDREAD/timeline"},
	} {
		t.Run(read.pattern, func(t *testing.T) {
			index := slices.IndexFunc(routes, func(route apiRoute) bool {
				return route.Method == http.MethodGet && route.Pattern == read.pattern
			})
			if index < 0 {
				t.Fatalf("the server mounts no GET %s", read.pattern)
			}
			route := routes[index]
			if !route.OfINFRA979 {
				t.Fatalf("GET %s is no row of the INFRA-979 tree, so the route tour reads it", read.pattern)
			}
			if named := route.Shape.NoETag != ""; named != read.noETag {
				t.Fatalf("GET %s names NoETag %q, want a reason %t", read.pattern, route.Shape.NoETag, read.noETag)
			}
			held := requireConditionalReads(t, route, func(gzip bool, ifNoneMatch string) *httptest.ResponseRecorder {
				return listRead(t, handler, read.target, listReadOptions{gzip: gzip, etag: ifNoneMatch})
			})
			if !held {
				t.Fatalf("UNKNOWN: GET %s answered no JSON, so its reads prove nothing of the layer", read.target)
			}
		})
	}
}

// TestTheFourINFRA979ReadsOfR3CarryNoETag reads four of the nine /api/v2 GET rows marked
// OfINFRA979 that name NoETag, which the route tour leaves out with the rest of those rows: the
// delivery timeline, measures and pipeline and the Legion board, the four whose answer holds
// computed_at (the timeline's measures.computed_at), the moment its handler computed it, so it
// moves with the clock: no two reads send the same bytes, and a tag of them would answer no 304
// and cost the layer its hold and its hash on every read. The test holds that each row names
// NoETag, that two reads of it a while apart both answer 200 with no ETag, and that their
// computed_at differs, which is the reason the row names.
func TestTheFourINFRA979ReadsOfR3CarryNoETag(t *testing.T) {
	t.Parallel()
	// readsApart is how long each route's second read waits after its first. The four handlers
	// take computed_at from time.Now().UTC() (getDeliveryTimeline, getDeliveryMeasures,
	// getDeliveryPipeline, getLegionBoard), and encoding/json writes it in RFC 3339 to the
	// nanosecond, so two reads share it only where the host's clock does not tick between them.
	// 1.1 s is more than a whole second, so the two differ even on a clock that ticks no finer
	// than the second, and the tenth over it keeps them apart under a wall clock that time sync
	// slows.
	const readsApart = 1100 * time.Millisecond
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	// Without the delivery settings row the delivery reads answer 404 DELIVERY_NOT_CONFIGURED, and
	// without a daemon the board answers 404 LEGION_NOT_CONFIGURED.
	seedMeasuresSettings(t, database)
	seedLegionProjects(t, handler, "NOETAG")
	nameLegionDaemon(t, handler, "NOETAG", "http://legion-noetag.internal:13370")
	routes := served.routes()
	for _, read := range []struct {
		pattern, target string
		// computedAt is the path of the answer's computed_at member.
		computedAt []string
	}{
		{"/api/v2/delivery/timeline", "/api/v2/delivery/timeline", []string{"measures", "computed_at"}},
		{"/api/v2/delivery/measures", "/api/v2/delivery/measures", []string{"computed_at"}},
		{"/api/v2/delivery/pipeline", "/api/v2/delivery/pipeline", []string{"computed_at"}},
		{"/api/v2/projects/{key}/legion/board", "/api/v2/projects/NOETAG/legion/board", []string{"computed_at"}},
	} {
		t.Run(read.pattern, func(t *testing.T) {
			// The four routes wait side by side, so the test waits readsApart once.
			t.Parallel()
			index := slices.IndexFunc(routes, func(route apiRoute) bool {
				return route.Method == http.MethodGet && route.Pattern == read.pattern
			})
			if index < 0 {
				t.Fatalf("the server mounts no GET %s", read.pattern)
			}
			route := routes[index]
			name := route.Method + " " + route.Pattern
			member := strings.Join(read.computedAt, ".")
			if !route.OfINFRA979 {
				t.Errorf("%s is no row of the INFRA-979 tree, so the route tour reads it", name)
			}
			if route.Shape.NoETag == "" {
				t.Errorf("%s names no NoETag, want a reason: its %s is the clock", name, member)
			}
			first := listRead(t, handler, read.target, listReadOptions{})
			time.Sleep(readsApart)
			again := listRead(t, handler, read.target, listReadOptions{})
			var computedAt [2]string
			for index, answer := range []*httptest.ResponseRecorder{first, again} {
				if answer.Code != http.StatusOK {
					t.Fatalf("%s: read %d answered %d %s, want 200", name, index+1, answer.Code, answer.Body.String())
				}
				if tag := answer.Header().Get("ETag"); tag != "" {
					t.Errorf("%s: read %d carries ETag %s, want none: its %s moves with the clock, so no read answers 304 to it",
						name, index+1, tag, member)
				}
				var value any
				mediaType, _, _ := mime.ParseMediaType(answer.Header().Get("Content-Type"))
				if mediaType != "application/json" || json.Unmarshal(answer.Body.Bytes(), &value) != nil {
					t.Fatalf("UNKNOWN: %s: read %d answered no JSON (Content-Type %q), so it shows no %s: %s",
						name, index+1, answer.Header().Get("Content-Type"), member, answer.Body.String())
				}
				for _, key := range read.computedAt {
					object, _ := value.(map[string]any)
					value = object[key]
				}
				computedAt[index], _ = value.(string)
				if computedAt[index] == "" {
					t.Errorf("%s: read %d answers %s %v, want the time it was computed", name, index+1, member, value)
				}
			}
			t.Logf("%s NoETag=%t reads %d %d %s apart, ETag %q %q, %s %s then %s", name, route.Shape.NoETag != "",
				first.Code, again.Code, readsApart, first.Header().Get("ETag"), again.Header().Get("ETag"), member, computedAt[0], computedAt[1])
			if computedAt[0] == computedAt[1] {
				t.Errorf("%s: two reads %s apart both answer %s %s, want two times: its NoETag reason is that it moves with the clock",
					name, readsApart, member, computedAt[0])
			}
		})
	}
}

// TestAWriteChangesTheTagOfTheReadThatShowsIt holds that a write changing the answer changes its
// tag: a comment raises the issue read's comment_count, so a reader holding the tag it had before
// is answered the whole new answer, not a 304 that would keep the old count on its page.
func TestAWriteChangesTheTagOfTheReadThatShowsIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	key := issueWithComments(t, handler, "TAGMOVES", 1)
	// The spec's settlement writes after the create answers, and would move the answer between
	// the first read and the control.
	awaitSettledDocuments(t, database)
	target := "/api/v2/issues/" + key + "?include=comment_count"
	type commentCount struct {
		CommentCount int `json:"comment_count"`
	}

	first := listRead(t, handler, target, listReadOptions{})
	tag := listETagOf(t, first, "GET "+target)
	before := decodeBody[commentCount](t, first).CommentCount
	requireNotModified(t, listRead(t, handler, target, listReadOptions{etag: tag}), tag, "GET "+target+" holding its own tag, before the write")

	writeAs(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "A comment the issue read counts."}, http.StatusCreated)
	after := listRead(t, handler, target, listReadOptions{etag: tag})
	if after.Code != http.StatusOK {
		t.Fatalf("GET %s holding the tag it had before a comment answered %d %s, want 200 and the new answer", target, after.Code, after.Body.String())
	}
	if moved := after.Header().Get("ETag"); moved == "" || moved == tag {
		t.Errorf("GET %s after a comment carries ETag %q, want a tag other than the %s it had before", target, moved, tag)
	}
	if count := decodeBody[commentCount](t, after).CommentCount; count <= before {
		t.Errorf("GET %s after a comment answers comment_count %d, want more than the %d it answered before", target, count, before)
	}
}

// TestEachContentCodingHasItsOwnTag holds that a gzip answer and a plain answer of one read carry
// different tags and the tag of one never matches the other (RFC 9110 §8.8.3.3) on the route
// index, an answer well over compressibleMinimum: a reader that names one coding's tag while it
// takes the other is answered that other coding's bytes whole, never a 304 for bytes it does not
// hold.
func TestEachContentCodingHasItsOwnTag(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	const target = "/api/v2"
	plain := listRead(t, handler, target, listReadOptions{})
	plainTag := listETagOf(t, plain, "GET "+target)
	if plain.Body.Len() < compressibleMinimum {
		t.Fatalf("GET %s answers %d bytes, under the %d a compressed answer needs", target, plain.Body.Len(), compressibleMinimum)
	}
	gzipped := listRead(t, handler, target, listReadOptions{gzip: true})
	gzipTag := listETagOf(t, gzipped, "GET "+target+" under gzip")
	if encoding := gzipped.Header().Get("Content-Encoding"); encoding != "gzip" {
		t.Fatalf("GET %s under gzip carries Content-Encoding %q, want gzip: with one coding the test proves nothing", target, encoding)
	}
	if gzipTag == plainTag {
		t.Fatalf("GET %s carries one tag %s plain and under gzip, want one for each coding", target, plainTag)
	}

	for _, read := range []struct {
		name    string
		gzip    bool
		etag    string
		want    int
		wantTag string
	}{
		{"plain naming its own tag (control)", false, plainTag, http.StatusNotModified, plainTag},
		{"under gzip naming its own tag (control)", true, gzipTag, http.StatusNotModified, gzipTag},
		{"under gzip naming the plain answer's tag", true, plainTag, http.StatusOK, gzipTag},
		{"plain naming the gzip answer's tag", false, gzipTag, http.StatusOK, plainTag},
	} {
		answer := listRead(t, handler, target, listReadOptions{gzip: read.gzip, etag: read.etag})
		if answer.Code != read.want || answer.Header().Get("ETag") != read.wantTag {
			t.Errorf("GET %s %s answered %d with ETag %q, want %d with %s", target, read.name, answer.Code,
				answer.Header().Get("ETag"), read.want, read.wantTag)
		}
	}
}

// v1IssueReadHeaders are the names of the headers GET /api/v1/issues/{key} answers, the Link that
// names the route's /api/v2 successor (v1_successor.go) among them: the conditional-read layer
// never wraps a /api/v1 mount (apiRoute.tagsItsAnswers).
var v1IssueReadHeaders = []string{"Content-Type", "Link", "Vary", "X-Content-Type-Options"}

// TestAV1ReadAnswersAsItDidBefore holds that /api/v1 answers stay outside the conditional-read
// layer: the issue read carries no ETag, no Cache-Control and only v1IssueReadHeaders, and a read
// that names any tag, the /api/v2 read's of the same issue among them, is answered the same bytes
// whole.
func TestAV1ReadAnswersAsItDidBefore(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	key := issueWithComments(t, handler, "VONE", 1)
	// The spec's settlement writes after the create answers, and would move the answer between
	// two reads.
	awaitSettledDocuments(t, database)
	target := "/api/v1/issues/" + key
	first := listRead(t, handler, target, listReadOptions{})
	if first.Code != http.StatusOK {
		t.Fatalf("GET %s answered %d %s, want 200", target, first.Code, first.Body.String())
	}
	for _, name := range []string{"ETag", "Cache-Control"} {
		if got := first.Header().Values(name); len(got) > 0 {
			t.Errorf("GET %s carries %s %q, want none", target, name, got)
		}
	}
	if got := slices.Sorted(maps.Keys(first.Header())); !slices.Equal(got, v1IssueReadHeaders) {
		t.Errorf("GET %s answers the headers %q, want %q as before", target, got, v1IssueReadHeaders)
	}

	v2Tag := listETagOf(t, listRead(t, handler, "/api/v2/issues/"+key, listReadOptions{}), "GET /api/v2/issues/"+key)
	for _, tag := range []string{"*", v2Tag} {
		again := listRead(t, handler, target, listReadOptions{etag: tag})
		if again.Code != http.StatusOK || !bytes.Equal(again.Body.Bytes(), first.Body.Bytes()) {
			t.Errorf("GET %s naming If-None-Match: %s answered %d with %d bytes, want 200 with the %d bytes it answered without",
				target, tag, again.Code, again.Body.Len(), first.Body.Len())
		}
	}
}

// TestAnAnswerThatCarriesItsOwnETagKeepsIt holds that a route keeps its own ETag and its own
// Cache-Control on two made-up /api/v2 reads served through the server's own chain (routeHandler):
// an answer whose handler set an ETag keeps it on its 200 and on the 304 its handler answers,
// where a hash of the body would discard a validator the route chose, and an answer whose handler
// set a Cache-Control keeps it beside the layer's tag.
func TestAnAnswerThatCarriesItsOwnETagKeepsIt(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	ownTag := madeUpRow()
	ownTag.Pattern, ownTag.Versions = "/widgets-with-a-tag", onlyV2
	ownTag.Handler = func(w http.ResponseWriter, r *http.Request) {
		if answerNotModified(w, r, `"own"`) {
			return
		}
		WriteJSON(w, http.StatusOK, []string{"a widget with a tag of its own"})
	}
	ownCacheControl := madeUpRow()
	ownCacheControl.Pattern, ownCacheControl.Versions = "/widgets-with-a-cache-control", onlyV2
	ownCacheControl.Handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		WriteJSON(w, http.StatusOK, []string{"a widget with a Cache-Control of its own"})
	}
	mux := http.NewServeMux()
	for _, row := range []routeRow{ownTag, ownCacheControl} {
		for _, route := range mountRow(row) {
			if !route.tagsItsAnswers() {
				t.Fatalf("%s %s is no route the conditional-read layer serves, so the test reads no layer", route.Method, route.Pattern)
			}
			mux.HandleFunc(route.Method+" "+route.Pattern, served.routeHandler(route))
		}
	}

	const tagged = "/api/v2/widgets-with-a-tag"
	answered := listRead(t, mux, tagged, listReadOptions{})
	if answered.Code != http.StatusOK || answered.Header().Get("ETag") != `"own"` ||
		answered.Header().Get("Cache-Control") != taggedAnswerCacheControl {
		t.Errorf("GET %s answered %d with ETag %q and Cache-Control %q, want 200 with its handler's \"own\" and %q", tagged,
			answered.Code, answered.Header().Get("ETag"), answered.Header().Get("Cache-Control"), taggedAnswerCacheControl)
	}
	notModified := listRead(t, mux, tagged, listReadOptions{etag: `"own"`})
	requireNotModified(t, notModified, `"own"`, "GET "+tagged+` naming "own"`)
	if got := notModified.Header().Get("Cache-Control"); got != taggedAnswerCacheControl {
		t.Errorf("GET %s naming \"own\": its 304 carries Cache-Control %q, want %q as its 200 does", tagged, got, taggedAnswerCacheControl)
	}

	const cached = "/api/v2/widgets-with-a-cache-control"
	kept := listRead(t, mux, cached, listReadOptions{})
	if kept.Code != http.StatusOK || kept.Header().Get("ETag") != bodyETag(kept.Body.Bytes()) || kept.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("GET %s answered %d with ETag %q and Cache-Control %q, want 200 with the layer's %s and its handler's no-store", cached,
			kept.Code, kept.Header().Get("ETag"), kept.Header().Get("Cache-Control"), bodyETag(kept.Body.Bytes()))
	}
}

// TestAnErrorThatCarriesItsOwnETagIsNotMadeStorable holds that an error answer carrying a route's
// own ETag passes through the conditional-read layer without Cache-Control: a list route that sets
// its metadata validator before reading its rows (answerNotModified) and then fails with 500 must
// not gain `private, no-cache`, which would let a private cache store the error (RFC 9111 §3) and
// stick on 304 until the metadata changes.
func TestAnErrorThatCarriesItsOwnETagIsNotMadeStorable(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	failing := madeUpRow()
	failing.Pattern, failing.Versions = "/widgets-failing-after-etag", onlyV2
	failing.Handler = func(w http.ResponseWriter, r *http.Request) {
		if answerNotModified(w, r, `"own"`) {
			return
		}
		writeError(w, r, apicode.InternalError, "internal server error")
	}
	mux := http.NewServeMux()
	for _, route := range mountRow(failing) {
		if !route.tagsItsAnswers() {
			t.Fatalf("%s %s is no route the conditional-read layer serves, so the test reads no layer", route.Method, route.Pattern)
		}
		mux.HandleFunc(route.Method+" "+route.Pattern, served.routeHandler(route))
	}

	const target = "/api/v2/widgets-failing-after-etag"
	answered := listRead(t, mux, target, listReadOptions{})
	if answered.Code != http.StatusInternalServerError {
		t.Fatalf("GET %s answered %d %s, want 500", target, answered.Code, answered.Body.String())
	}
	if answered.Header().Get("ETag") != `"own"` {
		t.Errorf("GET %s answered ETag %q, want its handler's \"own\"", target, answered.Header().Get("ETag"))
	}
	if got := answered.Header().Values("Cache-Control"); len(got) > 0 {
		t.Errorf("GET %s answered 500 with Cache-Control %q, want none", target, got)
	}
}

// TestAVersionReadAnswers304UnderAQuotedTag exercises GET /api/v2/artifacts/{id}/versions/{number}.
// Three of its forms send bytes that are no JSON, which the layer passes as their handler wrote
// them: a file's bytes inline, the same with download=true, and a document's Markdown with
// download=true. Each carries a strong, quoted ETag of its own (versionETag) and answers a reader
// who names it 304 with no body, under the ETag and the Cache-Control of its 200 and none of the
// headers that describe a body, so a browser that keeps the bytes is not sent them again. The tag
// holds the file name Content-Disposition names, so after a rename a reader who holds the bytes
// under the old name is answered them whole under the new one, not a 304 that would keep the old
// name. On GET /api/v1/artifacts/{id}/versions/{number}, a file's ETag is its stored SHA-256,
// bare, a Markdown download carries none, and no If-None-Match is read, `*` included.
func TestAVersionReadAnswers304UnderAQuotedTag(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := fileIssue(t, handler)
	image := pngBytes("the pixels a version read answers")
	upload := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", image, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload shot.png: status=%d body=%s", upload.Code, upload.Body.String())
	}
	file := decodeBody[uploaded](t, upload).Artifact
	const markdown = "# Notes\n\nThe text a version's download answers.\n"
	document := createIssueDocument(t, handler, issue, "notes.md", markdown)
	// The settlement writes after the create answers, and would move the answer between the reads.
	awaitSettledDocuments(t, database)

	// The rename route corrects a document's title and refuses a file (ARTIFACT_KIND_MISMATCH),
	// which keeps the name it was uploaded with, so the file's row is renamed in the database: the
	// name Content-Disposition reads either way.
	renameFile := func(t *testing.T, name string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `update artifacts set name = $2 where id = $1`, file.ID, name); err != nil {
			t.Fatalf("rename the file to %s: %v", name, err)
		}
	}
	renameDocument := func(t *testing.T, name string) {
		t.Helper()
		correctedTitle(t, handler, document.ID, name)
	}
	fileVersion := "/api/v2/artifacts/" + file.ID + "/versions/1"
	for _, read := range []struct {
		name, target, cacheControl string
		body                       []byte
		rename                     func(*testing.T, string)
		renamed                    string
	}{
		{"the file inline", fileVersion, versionCacheControl, image, renameFile, "renamed-inline.png"},
		{"the file with download=true", fileVersion + "?download=true", downloadCacheControl, image, renameFile, "renamed-download.png"},
		{"the document with download=true", "/api/v2/artifacts/" + document.ID + "/versions/1?download=true", downloadCacheControl, []byte(markdown),
			renameDocument, "renamed-notes.md"},
	} {
		t.Run(read.name, func(t *testing.T) {
			what := "GET " + read.target
			first := listRead(t, handler, read.target, listReadOptions{})
			tag := listETagOf(t, first, what)
			if !strongETag(tag) {
				t.Errorf("%s carries ETag %q, want a strong tag: quoted, with no W/", what, tag)
			}
			if !bytes.Equal(first.Body.Bytes(), read.body) {
				t.Errorf("%s answered %q, want the version's bytes %q", what, first.Body.Bytes(), read.body)
			}
			if got := first.Header().Get("Cache-Control"); got != read.cacheControl {
				t.Errorf("%s carries Cache-Control %q, want %q", what, got, read.cacheControl)
			}

			again := listRead(t, handler, read.target, listReadOptions{etag: tag})
			requireNotModified(t, again, tag, what+" naming its own tag")
			if got := again.Header().Get("Cache-Control"); got != read.cacheControl {
				t.Errorf("%s naming its own tag: its 304 carries Cache-Control %q, want %q as its 200 does", what, got, read.cacheControl)
			}
			for _, describesABody := range []string{"Content-Type", "Content-Length", "Content-Disposition"} {
				if got := again.Header().Values(describesABody); len(got) > 0 {
					t.Errorf("%s naming its own tag: its 304 carries %s %q, want none: it has no body", what, describesABody, got)
				}
			}

			read.rename(t, read.renamed)
			renamed := listRead(t, handler, read.target, listReadOptions{etag: tag})
			if renamed.Code != http.StatusOK || !bytes.Equal(renamed.Body.Bytes(), read.body) {
				t.Fatalf("%s after a rename to %s, naming the tag it had before, answered %d with %q, want 200 with the version's bytes",
					what, read.renamed, renamed.Code, renamed.Body.Bytes())
			}
			if moved := renamed.Header().Get("ETag"); !strongETag(moved) || moved == tag {
				t.Errorf("%s after a rename to %s carries ETag %q, want a strong tag other than the %s it had before", what, read.renamed, moved, tag)
			}
			if before, after := first.Header().Get("Content-Disposition"), renamed.Header().Get("Content-Disposition"); after == before {
				t.Errorf("%s after a rename to %s carries Content-Disposition %q, the one it had before", what, read.renamed, after)
			}
		})
	}

	stored := files.SHA256(image)
	v1File := "/api/v1/artifacts/" + file.ID + "/versions/1"
	v1First := listRead(t, handler, v1File, listReadOptions{})
	v1Tag := v1First.Header().Get("ETag")
	if v1First.Code != http.StatusOK || !bytes.Equal(v1First.Body.Bytes(), image) || v1Tag != stored {
		t.Fatalf("GET %s answered %d with %d bytes and ETag %q, want 200 with the image's %d bytes and its stored SHA-256 %s, bare",
			v1File, v1First.Code, v1First.Body.Len(), v1Tag, len(image), stored)
	}
	for _, ifNoneMatch := range []string{v1Tag, "*"} {
		again := listRead(t, handler, v1File, listReadOptions{etag: ifNoneMatch})
		if again.Code != http.StatusOK || !bytes.Equal(again.Body.Bytes(), image) || again.Header().Get("ETag") != stored {
			t.Errorf("GET %s naming If-None-Match: %s answered %d with %d bytes and ETag %q, want 200 with the image's %d bytes and ETag %s",
				v1File, ifNoneMatch, again.Code, again.Body.Len(), again.Header().Get("ETag"), len(image), stored)
		}
	}
	v1Download := "/api/v1/artifacts/" + document.ID + "/versions/1?download=true"
	downloaded := listRead(t, handler, v1Download, listReadOptions{etag: "*"})
	if downloaded.Code != http.StatusOK || downloaded.Body.String() != markdown || len(downloaded.Header().Values("ETag")) > 0 {
		t.Errorf("GET %s naming If-None-Match: * answered %d with %q and ETag %q, want 200 with the Markdown and no ETag",
			v1Download, downloaded.Code, downloaded.Body.String(), downloaded.Header().Values("ETag"))
	}
}

// TestAVersionReadGivesEachBlockTheSameIDOnEachRead holds that each read of one stored version
// with its blocks, GET /api/v2/artifacts/{id}/versions/{number}?include=blocks and GET /api/v1's
// ?blocks=true, gives each block the same id, so an unchanged version's JSON with include=blocks
// has the same bytes on each read and a reader who holds its tag is answered 304. The stored text
// holds a typed block that names its id, which keeps it, a typed block that names none, as a
// version another build stored can, and a paragraph. The upload writes an id into each typed
// block's opening line, so the test writes that text into version 1's row itself, and inserts a
// version 2 that holds the same unnamed block in another text: the id a version mints is named
// from that version's own text, so version 2's is not version 1's.
func TestAVersionReadGivesEachBlockTheSameIDOnEachRead(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := fileIssue(t, handler)
	const tasks = ":::plan_task{#named steps=\"implementer\"}\nNamed.\n:::\n\n:::plan_task{steps=\"reviewer\"}\nUnnamed.\n:::\n"
	const stored = tasks + "\nA paragraph.\n"
	document := createIssueDocument(t, handler, issue, "plan.md", stored)
	// The settlement writes after the create answers, and would move the answer between the reads.
	awaitSettledDocuments(t, database)
	// The upload wrote an id of its own into the second task's opening line; the text the reads
	// below are of names none.
	if written, err := database.Pool.Exec(t.Context(), `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, document.ID, stored); err != nil || written.RowsAffected() != 1 {
		t.Fatalf("store version 1's text with a task that names no id: %v, %d rows; want one", err, written.RowsAffected())
	}
	if plain := decodeBody[versionBlocksAnswer](t, listRead(t, handler, "/api/v1/artifacts/"+document.ID+"/versions/1", listReadOptions{})); plain.Markdown != stored {
		t.Fatalf("version 1 answers the text %q, want the stored %q", plain.Markdown, stored)
	}

	// ids is the type and the id of each block answer lists, in its order.
	ids := func(answer versionBlocksAnswer) []string {
		listed := make([]string, len(*answer.Blocks))
		for index, block := range *answer.Blocks {
			listed[index] = block.Type + " " + block.ID
		}
		return listed
	}
	// mintedOf is the id answer gives the task whose stored text names none, beside the task named
	// named, which must keep that id.
	mintedOf := func(t *testing.T, answer versionBlocksAnswer, what string) string {
		t.Helper()
		var minted []string
		keptNamed := false
		for _, block := range *answer.Blocks {
			switch {
			case block.Type != "plan_task":
			case block.ID == "named":
				keptNamed = true
			default:
				minted = append(minted, block.ID)
			}
		}
		if !keptNamed || len(minted) != 1 || minted[0] == "" {
			t.Fatalf("%s lists %q, want the task named named under that id and one other task under an id of its own", what, ids(answer))
		}
		return minted[0]
	}

	v2Read := "/api/v2/artifacts/" + document.ID + "/versions/1?include=blocks"
	what := "GET " + v2Read
	first := listRead(t, handler, v2Read, listReadOptions{})
	tag := listETagOf(t, first, what)
	again := listRead(t, handler, v2Read, listReadOptions{})
	if againTag := listETagOf(t, again, what+" read again"); againTag != tag {
		t.Errorf("%s read twice carries ETag %s, then %s, want one tag", what, tag, againTag)
	}
	if !bytes.Equal(first.Body.Bytes(), again.Body.Bytes()) {
		t.Errorf("%s read twice answers two bodies, want the same bytes:\n%s\n%s", what, first.Body.Bytes(), again.Body.Bytes())
	}
	firstAnswer, againAnswer := decodeBody[versionBlocksAnswer](t, first), decodeBody[versionBlocksAnswer](t, again)
	if firstAnswer.Blocks == nil || againAnswer.Blocks == nil {
		t.Fatalf("%s answers no blocks key: %s", what, first.Body.Bytes())
	}
	if !slices.Equal(ids(firstAnswer), ids(againAnswer)) {
		t.Errorf("%s read twice lists the blocks %q, then %q, want each block under the same id", what, ids(firstAnswer), ids(againAnswer))
	}
	minted := mintedOf(t, firstAnswer, what)
	requireNotModified(t, listRead(t, handler, v2Read, listReadOptions{etag: tag}), tag, what+" naming read 1's tag")

	v1Read := "/api/v1/artifacts/" + document.ID + "/versions/1?blocks=true"
	v1First, v1Again := readVersionBlocks(t, handler, v1Read), readVersionBlocks(t, handler, v1Read)
	if !reflect.DeepEqual(*v1First.Blocks, *v1Again.Blocks) {
		t.Errorf("GET %s read twice lists the blocks\n%+v\nthen\n%+v\nwant the same blocks under the same ids", v1Read, *v1First.Blocks, *v1Again.Blocks)
	}
	if !slices.Equal(ids(v1First), ids(firstAnswer)) {
		t.Errorf("GET %s lists the blocks %q, and %s lists %q, want the same ids from one stored text", v1Read, ids(v1First), what, ids(firstAnswer))
	}

	const secondStored = tasks + "\nAnother paragraph.\n"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, $2, '[]')
	`, document.ID, secondStored); err != nil {
		t.Fatalf("store version 2 with the same task that names no id: %v", err)
	}
	second := "/api/v2/artifacts/" + document.ID + "/versions/2?include=blocks"
	if other := mintedOf(t, readVersionBlocks(t, handler, second), "GET "+second); other == minted {
		t.Errorf("GET %s gives the task that names no id %s, the id version 1 gives it, want one named from version 2's own text", second, other)
	}
}

// TestIfNoneMatchMatchesAListAWeakTagAndAStar holds ifNoneMatchMatches, the one reading of
// If-None-Match for every /api/v2 route, to RFC 9110 §13.1.2: the field is a list over every
// field line, compared weakly, or `*` alone, and a field that does not parse, or names no tag,
// matches nothing, so its read answers 200.
func TestIfNoneMatchMatchesAListAWeakTagAndAStar(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		values []string
		match  bool
	}{
		{"the tag", []string{`"a"`}, true},
		{"the tag marked weak", []string{`W/"a"`}, true},
		{"a list naming the tag", []string{`"b", "a"`}, true},
		{"two field lines, the second naming the tag", []string{`"b"`, `"a"`}, true},
		{"a star", []string{`*`}, true},
		{"an empty field", []string{""}, false},
		{"no field", nil, false},
		{"another tag", []string{`"b"`}, false},
		{"an unquoted tag", []string{`a`}, false},
		{"an unterminated quote", []string{`"a`}, false},
		{"a star inside a list", []string{`"a", *`}, false},
		{"a missing comma", []string{`"a" "b"`}, false},
	} {
		if got := ifNoneMatchMatches(row.values, `"a"`); got != row.match {
			t.Errorf("%s: ifNoneMatchMatches(%q, %q) = %t, want %t", row.name, row.values, `"a"`, got, row.match)
		}
	}
}

// TestACommentListAnswers304ToAListOfTags holds that a route making its own validator reads
// If-None-Match as a list of tags on /api/v2: a reader that holds several answers, and names each
// tag in one If-None-Match, is answered 304 for the one the comment list still stands at.
func TestACommentListAnswers304ToAListOfTags(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	target := "/api/v2/issues/" + issueWithComments(t, handler, "TAGLIST", 1) + "/comments"
	// The spec's settlement writes after the create answers, and would move the list's validator
	// between the two reads.
	awaitSettledDocuments(t, database)
	tag := listETagOf(t, listRead(t, handler, target, listReadOptions{}), "GET "+target)
	requireNotModified(t, listRead(t, handler, target, listReadOptions{etag: `"other", ` + tag}), tag,
		"GET "+target+` naming "other" and its own tag`)
}
