package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	ordinaryDetailPieceLimit       = 32 << 10
	ordinaryDetailOutstandingLimit = 16 << 10
)

type ordinaryDetailStreamFixture struct {
	handler  http.Handler
	served   *server
	root     string
	children []string
	blockers []string
	titles   map[string]string
	trees    map[string]json.RawMessage
}

func styledLinkTitle(name string) (string, json.RawMessage) {
	href := "https://example.test/" + strings.Repeat("a", 192) + "?a=1&b=2&id=" + name
	title := "[" + strings.TrimSuffix(strings.Repeat("**x** *y* ", 8), " ") + "](" + href + ")"
	x := `{"type":"text","text":"x","marks":[{"type":"link","attrs":{"href":"` + href + `"}},{"type":"strong","attrs":{"marker":"*"}}]}`
	space := `{"type":"text","text":" ","marks":[{"type":"link","attrs":{"href":"` + href + `"}}]}`
	y := `{"type":"text","text":"y","marks":[{"type":"emphasis","attrs":{"marker":"*"}},{"type":"link","attrs":{"href":"` + href + `"}}]}`
	pair := x + "," + space + "," + y
	content := strings.Repeat(pair+","+space+",", 7) + pair
	return title, json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[` + content + `]}]}`)
}

func newOrdinaryDetailStreamFixture(t *testing.T) ordinaryDetailStreamFixture {
	t.Helper()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	writeAs(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ODST", "name": "Ordinary details"}, http.StatusCreated)
	fixture := ordinaryDetailStreamFixture{handler: handler, served: served, titles: map[string]string{}, trees: map[string]json.RawMessage{}}
	create := func(name, parent string, styled bool) string {
		t.Helper()
		title := name
		var tree json.RawMessage
		if styled {
			title, tree = styledLinkTitle(name)
		}
		body := map[string]any{"project": "ODST", "title": title, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		issue := decodeBody[model.Issue](t, writeAs(t, handler, http.MethodPost, "/api/v1/issues", body, http.StatusCreated))
		fixture.titles[issue.Key], fixture.trees[issue.Key] = title, tree
		return issue.Key
	}
	fixture.root = create("root", "", false)
	follower := create("follower", "", false)
	writeAs(t, handler, http.MethodPatch, "/api/v1/issues/"+follower, map[string]any{"blocked_by": []string{fixture.root}}, http.StatusOK)
	for index := range 2 {
		fixture.blockers = append(fixture.blockers, create(fmt.Sprintf("blocker-%d", index), "", true))
	}
	for index := range 8 {
		key := create(fmt.Sprintf("child-%d", index), fixture.root, true)
		fixture.children = append(fixture.children, key)
		writeAs(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"blocked_by": fixture.blockers}, http.StatusOK)
	}
	slices.Sort(fixture.children)
	slices.Sort(fixture.blockers)
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	return fixture
}

func (f ordinaryDetailStreamFixture) adopt(t *testing.T, count int) {
	t.Helper()
	for _, key := range f.children {
		var parent any
		if slices.Contains(f.children[:count], key) {
			parent = f.root
		}
		writeAs(t, f.handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"parent": parent}, http.StatusOK)
	}
	awaitBackgroundWrites(t, f.served)
	safeHorizon(t, f.served)
}

type ordinaryDetailStreamObservation struct {
	maxPiece    int
	maxTagHold  int
	maxPastHold int
	writes      int
}

func (o *ordinaryDetailStreamObservation) inspect(w http.ResponseWriter) {
	for {
		switch writer := w.(type) {
		case *taggingWriter:
			if writer.held != nil {
				o.maxTagHold = max(o.maxTagHold, writer.held.Len())
			}
		case *pastAnswer:
			if writer.held != nil {
				o.maxPastHold = max(o.maxPastHold, writer.held.Len())
			}
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = unwrapper.Unwrap()
	}
}

type ordinaryDetailObservedWriter struct {
	http.ResponseWriter
	observation *ordinaryDetailStreamObservation
}

func (w *ordinaryDetailObservedWriter) Write(body []byte) (int, error) {
	w.observation.maxPiece = max(w.observation.maxPiece, len(body))
	w.observation.writes++
	written, err := w.ResponseWriter.Write(body)
	w.observation.inspect(w.ResponseWriter)
	return written, err
}

func (w *ordinaryDetailObservedWriter) WriteHeader(status int) {
	w.ResponseWriter.WriteHeader(status)
	w.observation.inspect(w.ResponseWriter)
}

func (w *ordinaryDetailObservedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type ordinaryDetailDiscardWriter struct {
	header   http.Header
	status   int
	bytes    int
	writes   int
	maxPiece int
}

func (w *ordinaryDetailDiscardWriter) Header() http.Header { return w.header }

func (w *ordinaryDetailDiscardWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *ordinaryDetailDiscardWriter) Write(body []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	w.bytes += len(body)
	w.writes++
	w.maxPiece = max(w.maxPiece, len(body))
	return len(body), nil
}

type ordinaryDetailBrokenWriter struct {
	ordinaryDetailDiscardWriter
	cancel func()
}

func (w *ordinaryDetailBrokenWriter) Write(body []byte) (int, error) {
	if w.cancel != nil {
		w.cancel()
		return w.ordinaryDetailDiscardWriter.Write(body)
	}
	if w.bytes > 0 {
		return 0, errors.New("the connection broke")
	}
	return w.ordinaryDetailDiscardWriter.Write(body)
}

func (f ordinaryDetailStreamFixture) observedHandler(t *testing.T, version string, observation *ordinaryDetailStreamObservation) http.Handler {
	t.Helper()
	pattern := "/api/" + version + "/issues/{key}"
	for _, route := range f.served.routes() {
		if route.Method != http.MethodGet || route.Pattern != pattern {
			continue
		}
		own := route.Handler
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			own(&ordinaryDetailObservedWriter{ResponseWriter: w, observation: observation}, r)
			observation.inspect(w)
		}
		mux := http.NewServeMux()
		mux.HandleFunc(route.Method+" "+route.Pattern, f.served.routeHandler(route))
		return mux
	}
	t.Fatalf("no ordinary detail route %s", pattern)
	return nil
}

func ordinaryDetailRequest(t *testing.T, target string, trees, gzip bool) *http.Request {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	if gzip {
		request.Header.Set("Accept-Encoding", "gzip")
	}
	return request
}

func marshalLine(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the whole answer: %v", err)
	}
	return append(encoded, '\n')
}

func childrenWithTitleTrees(children []displaymodel.IssueChild) []displaymodel.IssueChild {
	if children == nil {
		return nil
	}
	filled := make([]displaymodel.IssueChild, len(children))
	for index, child := range children {
		child.TitleTree = displaymodel.DisplayTree(pmdoc.DisplayJSON(child.Title, pmdoc.DisplayLatest))
		if child.Blockers != nil {
			blockers := make([]displaymodel.IssueBlocker, len(child.Blockers))
			for at, blocker := range child.Blockers {
				blocker.TitleTree = displaymodel.DisplayTree(pmdoc.DisplayJSON(blocker.Title, pmdoc.DisplayLatest))
				blockers[at] = blocker
			}
			child.Blockers = blockers
		}
		filled[index] = child
	}
	return filled
}

func streamedDetail(t *testing.T, stream *issueDetailStream, omitted []string) ([]byte, error) {
	t.Helper()
	var out bytes.Buffer
	err := stream.write(t.Context(), newIssueDetailPieces(&out), omitted)
	return out.Bytes(), err
}

func TestOrdinaryIssueDetailStreamsWithoutAggregateHolds(t *testing.T) {
	t.Parallel()
	fixture := newOrdinaryDetailStreamFixture(t)
	for _, count := range []int{2, 8} {
		fixture.adopt(t, count)
		cut := databaseCut(t, fixture.served.deps.Store)
		awaitDatabasePast(t, fixture.served.deps.Store, cut.Time())
		for _, version := range []string{"v1", "v2", "v1-past"} {
			for _, trees := range []bool{false, true} {
				for _, gzip := range []bool{false, true} {
					t.Run(fmt.Sprintf("children=%d/%s/trees=%t/gzip=%t", count, version, trees, gzip), func(t *testing.T) {
						apiVersion := strings.TrimSuffix(version, "-past")
						target := "/api/" + apiVersion + "/issues/" + fixture.root
						if apiVersion == "v2" {
							target += "?include=children&exclude=artifacts"
						}
						if version == "v1-past" {
							target = withAsOf(t, target, cut)
						}
						observation := &ordinaryDetailStreamObservation{}
						handler := fixture.observedHandler(t, apiVersion, observation)
						sink := &ordinaryDetailDiscardWriter{header: http.Header{}}
						handler.ServeHTTP(sink, ordinaryDetailRequest(t, target, trees, gzip))
						if sink.status != http.StatusOK || sink.bytes == 0 {
							t.Fatalf("ordinary detail status=%d bytes=%d, want complete 200", sink.status, sink.bytes)
						}
						t.Logf("piece=%d tag_hold=%d past_hold=%d writes=%d wire_piece=%d wire_bytes=%d", observation.maxPiece, observation.maxTagHold, observation.maxPastHold, observation.writes, sink.maxPiece, sink.bytes)
						if observation.maxTagHold != 0 || observation.maxPastHold != 0 {
							t.Errorf("response wrappers retained tag=%d past=%d bytes, want prepared streaming with neither aggregate hold", observation.maxTagHold, observation.maxPastHold)
						}
						if observation.maxPiece > ordinaryDetailPieceLimit || sink.maxPiece > ordinaryDetailPieceLimit {
							t.Errorf("writes reached handler=%d wire=%d bytes, want at most %d independent of child count", observation.maxPiece, sink.maxPiece, ordinaryDetailPieceLimit)
						}
						if version == "v2" && !strongETag(sink.header.Get("ETag")) {
							t.Errorf("tagged detail has no strong ETag: %v", sink.header)
						}
						if version != "v2" && sink.header.Get("ETag") != "" {
							t.Errorf("untagged detail carries ETag %q", sink.header.Get("ETag"))
						}
						if version == "v1-past" && (sink.header.Get(contracts.DispatchAsOfHeader) != cut.String() || sink.header.Get(contracts.DispatchAsOfAbsentHeader) == "") {
							t.Errorf("historical detail lost cut or omission headers: %v", sink.header)
						}
					})
				}
			}
		}
	}
}

func TestOrdinaryIssueDetailResolvesEachTitleTreeOnlyAsItWritesIt(t *testing.T) {
	t.Parallel()
	fixture := newOrdinaryDetailStreamFixture(t)
	for _, count := range []int{2, 8} {
		fixture.adopt(t, count)
		t.Run(fmt.Sprintf("children=%d", count), func(t *testing.T) {
			read, err := fixture.served.readIssue(t.Context(), model.Actor{}, fixture.root, true, everyIssueReadPart)
			if err != nil {
				t.Fatal(err)
			}
			for index := range read.Children {
				if len(read.Children[index].TitleTree) != 0 {
					t.Fatalf("the read's snapshot holds child %s's expanded title tree before the writer reaches it", read.Children[index].Key)
				}
			}
			stream, err := newIssueDetailV1Stream(read, true)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			var handed []json.RawMessage
			handedBytes, outstanding := 0, 0
			stream.tree = func(title string) json.RawMessage {
				outstanding = max(outstanding, handedBytes-out.Len())
				if len(handed) > 0 {
					previous := handed[len(handed)-1]
					for at := range previous {
						previous[at] = '!'
					}
				}
				tree := append(json.RawMessage(nil), issueTitleTree(title)...)
				handed = append(handed, tree)
				handedBytes += len(tree)
				return tree
			}
			if err := stream.write(t.Context(), newIssueDetailPieces(&out), nil); err != nil {
				t.Fatalf("stream the detail: %v", err)
			}
			if want := count * (1 + len(fixture.blockers)); len(handed) != want {
				t.Errorf("the writer resolved %d title trees, want one for each of the %d tree fields", len(handed), want)
			}
			if outstanding > ordinaryDetailOutstandingLimit {
				t.Errorf("a title tree was resolved while %d bytes of earlier trees had not reached the writer's output, want at most %d", outstanding, ordinaryDetailOutstandingLimit)
			}
			var answer struct {
				Children []struct {
					Key       string          `json:"key"`
					TitleTree json.RawMessage `json:"title_tree"`
					Blockers  []struct {
						Key       string          `json:"key"`
						TitleTree json.RawMessage `json:"title_tree"`
					} `json:"blockers"`
				} `json:"children"`
			}
			if err := json.Unmarshal(out.Bytes(), &answer); err != nil {
				t.Fatalf("decode the streamed detail: %v", err)
			}
			if len(answer.Children) != count {
				t.Fatalf("streamed %d children, want %d", len(answer.Children), count)
			}
			for _, child := range answer.Children {
				if !bytes.Equal(sameShape(t, child.TitleTree), sameShape(t, fixture.trees[child.Key])) {
					t.Errorf("%s's title tree is not its literal tree once the next tree was resolved", child.Key)
				}
				for _, blocker := range child.Blockers {
					if !bytes.Equal(sameShape(t, blocker.TitleTree), sameShape(t, fixture.trees[blocker.Key])) {
						t.Errorf("%s's blocker %s title tree is not its literal tree once the next tree was resolved", child.Key, blocker.Key)
					}
				}
			}
		})
	}
}

func TestOrdinaryIssueDetailStreamWritesTheWholeAnswersBytes(t *testing.T) {
	t.Parallel()
	fixture := newOrdinaryDetailStreamFixture(t)
	omissions := []string{
		"/design_gates", "/referenced_by_count", "/pull_request", "/holder_state", "/route_status",
		"/components/ids", "/artifacts/*/approval/documents", "/artifacts/0/approval/content_sha256",
		"/approval_gate/*/approval/documents", "/open_asks/*/referenced_by_count",
	}
	for _, trees := range []bool{false, true} {
		t.Run(fmt.Sprintf("v1/trees=%t", trees), func(t *testing.T) {
			read, err := fixture.served.readIssue(t.Context(), model.Actor{}, fixture.root, trees, everyIssueReadPart)
			if err != nil {
				t.Fatal(err)
			}
			if len(read.Blocks) == 0 || len(read.Children) == 0 || len(read.Artifacts) == 0 {
				t.Fatalf("the snapshot streams no blocks (%d), children (%d) or artifacts (%d), so it proves no streamed array", len(read.Blocks), len(read.Children), len(read.Artifacts))
			}
			whole := read
			if trees {
				whole.Children = childrenWithTitleTrees(read.Children)
			}
			wholeBytes := marshalLine(t, whole)
			stream, err := newIssueDetailV1Stream(read, trees)
			if err != nil {
				t.Fatal(err)
			}
			for _, omitted := range [][]string{nil, omissions} {
				want, err := asof.OmitAbsent(wholeBytes, omitted)
				if err != nil {
					t.Fatal(err)
				}
				got, err := streamedDetail(t, stream, omitted)
				if err != nil {
					t.Fatalf("stream leaving out %v: %v", omitted, err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("leaving out %v the stream wrote\n\t%s\nwant the whole answer's\n\t%s", omitted, got, want)
				}
			}
			for _, refused := range [][]string{{"/blocks/0"}, {"/children/*/title"}, {"design_gates"}} {
				var omission *issueDetailOmissionError
				if _, err := streamedDetail(t, stream, refused); !errors.As(err, &omission) {
					t.Errorf("leaving out %v answered %v, want an omission the body cannot apply", refused, err)
				}
			}
		})
	}
	title, _ := styledLinkTitle("synthetic")
	activeAt := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	children := []displaymodel.IssueChild{
		{
			Key: "ODST-90", Title: title, Status: "todo", SubtreeDone: 1, SubtreeTotal: 3, ActiveAt: activeAt,
			ExternalLinks: []model.ExternalLink{{URL: "https://github.com/owner/repo/pull/12", Kind: "github_pr"}},
			Needs:         []string{"ODST-91"},
			Blockers:      []displaymodel.IssueBlocker{{Key: "ODST-91", Title: "The <b>blocker</b> & co", Status: "done"}},
			Claim:         &model.IssueClaim{Actor: model.Actor{Kind: "user", ID: "alice"}, At: activeAt},
		},
		{Key: "ODST-92", Status: "triage", ActiveAt: activeAt, Blockers: []displaymodel.IssueBlocker{}},
		{Key: "ODST-93", Title: "Plain", Status: "triage", ActiveAt: activeAt},
	}
	blocks, empty := []string{"ODST-94", "ODST-95"}, []string{}
	var none []displaymodel.IssueChild
	count := 2
	issue := model.Issue{Key: "ODST-89", Project: "ODST", Title: "A <synthetic> root & more", Status: "todo", Labels: []string{}}
	artifacts := []artifactV2{
		{ID: "a-1", Project: "ODST", Kind: "doc", CreatedBy: model.Actor{Kind: "user", ID: "alice"}, CreatedAt: activeAt},
		{ID: "a-2", Project: "ODST", Kind: "file", CreatedBy: model.Actor{Kind: "user", ID: "bob"}, CreatedAt: activeAt},
	}
	for name, answer := range map[string]issueReadV2{
		"bare":   {Issue: issue},
		"empty":  {Issue: issue, Blocks: &empty, Children: &[]displaymodel.IssueChild{}, OpenAsks: &[]askV2{}},
		"full":   {Issue: issue, Blocks: &blocks, Children: &children, Artifacts: artifacts, Progress: &model.IssueProgress{}, CommentCount: &count, StartWait: "held"},
		"absent": {Issue: issue, Children: &none},
	} {
		for _, trees := range []bool{false, true} {
			t.Run(fmt.Sprintf("v2/%s/trees=%t", name, trees), func(t *testing.T) {
				whole := answer
				if trees && answer.Children != nil {
					filled := childrenWithTitleTrees(*answer.Children)
					whole.Children = &filled
				}
				want := marshalLine(t, whole)
				stream, err := newIssueDetailV2Stream(answer, trees)
				if err != nil {
					t.Fatal(err)
				}
				got, err := streamedDetail(t, stream, nil)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("the stream wrote\n\t%s\nwant the whole answer's\n\t%s", got, want)
				}
			})
		}
	}
}

func TestOrdinaryIssueDetailKeepsCompleteStyledChildren(t *testing.T) {
	t.Parallel()
	fixture := newOrdinaryDetailStreamFixture(t)
	cut := databaseCut(t, fixture.served.deps.Store)
	awaitDatabasePast(t, fixture.served.deps.Store, cut.Time())
	root := "/api/v2/issues/" + fixture.root
	for _, read := range []struct {
		name, target string
		children     bool
	}{
		{"v1", "/api/v1/issues/" + fixture.root, true},
		{"v1-past", withAsOf(t, "/api/v1/issues/"+fixture.root, cut), true},
		{"v2", root + "?include=children&exclude=artifacts", true},
		{"v2-every-member", root + "?include=children,blocks,open_asks,progress,comment_count,design_gates,referenced_by_count,reach", true},
		{"v2-no-children", root + "?exclude=artifacts", false},
	} {
		for _, trees := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/trees=%t", read.name, trees), func(t *testing.T) {
				var plain []byte
				var plainTag string
				for _, gzip := range []bool{false, true} {
					response := httptest.NewRecorder()
					fixture.handler.ServeHTTP(response, ordinaryDetailRequest(t, read.target, trees, gzip))
					if response.Code != http.StatusOK {
						t.Fatalf("ordinary detail status=%d body=%s", response.Code, response.Body.String())
					}
					body := response.Body.Bytes()
					if gzip && response.Header().Get("Content-Encoding") == "gzip" {
						body = gunzip(t, body)
					}
					if gzip && !bytes.Equal(body, plain) {
						t.Error("plain and gzip detail decoded to different bytes")
					}
					if gzip && len(body) >= compressibleMinimum && response.Header().Get("Content-Encoding") != "gzip" {
						t.Errorf("a %d-byte detail was not gzip encoded: %v", len(body), response.Header())
					}
					if !gzip {
						plain = bytes.Clone(body)
						plainTag = response.Header().Get("ETag")
					}
					var members map[string]json.RawMessage
					if err := json.Unmarshal(body, &members); err != nil {
						t.Fatal(err)
					}
					if _, sent := members["children"]; sent != read.children {
						t.Fatalf("children sent=%t, want %t", sent, read.children)
					}
					if !trees {
						recorded := httptest.NewRecorder()
						_, _ = recorded.Write(body)
						requireNoTrees(t, read.target, recorded)
					}
					if read.name == "v1-past" {
						for _, name := range []string{"design_gates", "referenced_by_count", "pull_request"} {
							if _, present := members[name]; present {
								t.Errorf("historical detail still sends %s", name)
							}
						}
						if response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
							t.Errorf("historical detail names cut %q, want %s", response.Header().Get(contracts.DispatchAsOfHeader), cut)
						}
					}
					if read.children {
						requireStyledChildren(t, fixture, body, trees)
					}
					if strings.HasPrefix(read.name, "v2") {
						requireTaggedDetail(t, fixture, read.target, trees, gzip, response, plainTag)
					}
				}
			})
		}
	}
}

func requireStyledChildren(t *testing.T, fixture ordinaryDetailStreamFixture, body []byte, trees bool) {
	t.Helper()
	var answer struct {
		Children []struct {
			Key          string          `json:"key"`
			Title        string          `json:"title"`
			TitleTree    json.RawMessage `json:"title_tree"`
			Status       string          `json:"status"`
			SubtreeDone  int             `json:"subtree_done"`
			SubtreeTotal int             `json:"subtree_total"`
			Needs        []string        `json:"needs"`
			Blockers     []struct {
				Key       string          `json:"key"`
				Title     string          `json:"title"`
				TitleTree json.RawMessage `json:"title_tree"`
				Status    string          `json:"status"`
			} `json:"blockers"`
		} `json:"children"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Children) != len(fixture.children) {
		t.Fatalf("got %d children, want all %d", len(answer.Children), len(fixture.children))
	}
	checkTree := func(key string, tree json.RawMessage) {
		t.Helper()
		if !trees {
			if len(tree) != 0 {
				t.Errorf("%s sent a tree without the header", key)
			}
			return
		}
		if !bytes.Equal(sameShape(t, tree), sameShape(t, fixture.trees[key])) {
			t.Errorf("%s title tree is\n\t%s\nwant its literal styled-link tree\n\t%s", key, sameShape(t, tree), sameShape(t, fixture.trees[key]))
		}
	}
	for index, child := range answer.Children {
		if child.Key != fixture.children[index] || child.Title != fixture.titles[child.Key] || child.Status != "triage" || child.SubtreeDone != 0 || child.SubtreeTotal != 1 || !slices.Equal(child.Needs, fixture.blockers) {
			t.Errorf("child %d lost order or ordinary fields: %+v", index, child)
		}
		checkTree(child.Key, child.TitleTree)
		if len(child.Blockers) != len(fixture.blockers) {
			t.Fatalf("%s has %d blockers, want %d", child.Key, len(child.Blockers), len(fixture.blockers))
		}
		for at, blocker := range child.Blockers {
			if blocker.Key != fixture.blockers[at] || blocker.Title != fixture.titles[blocker.Key] || blocker.Status != "triage" {
				t.Errorf("%s blocker %d lost order or fields: %+v", child.Key, at, blocker)
			}
			checkTree(blocker.Key, blocker.TitleTree)
		}
	}
}

func requireTaggedDetail(t *testing.T, fixture ordinaryDetailStreamFixture, target string, trees, gzip bool, response *httptest.ResponseRecorder, plainTag string) {
	t.Helper()
	tag := response.Header().Get("ETag")
	if tag != bodyETag(response.Body.Bytes()) {
		t.Errorf("tag=%s, want %s, the hash of the content-coded bytes sent", tag, bodyETag(response.Body.Bytes()))
	}
	if response.Header().Get("Cache-Control") != taggedAnswerCacheControl {
		t.Errorf("Cache-Control=%q, want %q", response.Header().Get("Cache-Control"), taggedAnswerCacheControl)
	}
	if gzip && response.Header().Get("Content-Encoding") == "gzip" && tag == plainTag {
		t.Error("plain and gzip reused one strong tag")
	}
	matching := ordinaryDetailRequest(t, target, trees, gzip)
	matching.Header.Set("If-None-Match", tag)
	notModified := &ordinaryDetailDiscardWriter{header: http.Header{}}
	fixture.handler.ServeHTTP(notModified, matching)
	if notModified.status != http.StatusNotModified || notModified.bytes != 0 || notModified.header.Get("ETag") != tag {
		t.Errorf("a read naming its tag answered status=%d bytes=%d tag=%s, want 304 with no body", notModified.status, notModified.bytes, notModified.header.Get("ETag"))
	}
	for _, describesABody := range []string{"Content-Type", "Content-Encoding", "Content-Length"} {
		if got := notModified.header.Values(describesABody); len(got) > 0 {
			t.Errorf("the 304 carries %s %q, want none", describesABody, got)
		}
	}
	if got, want := notModified.header.Values("Vary"), response.Header().Values("Vary"); !slices.Equal(got, want) {
		t.Errorf("the 304 varies on %q, want the 200's %q", got, want)
	}
	other := ordinaryDetailRequest(t, target, trees, gzip)
	other.Header.Set("If-None-Match", `"another answer"`)
	again := httptest.NewRecorder()
	fixture.handler.ServeHTTP(again, other)
	if again.Code != http.StatusOK || !bytes.Equal(again.Body.Bytes(), response.Body.Bytes()) || again.Header().Get("ETag") != tag {
		t.Errorf("a read naming another tag answered %d with %d bytes and tag %s, want 200 with the %d bytes of tag %s", again.Code, again.Body.Len(), again.Header().Get("ETag"), response.Body.Len(), tag)
	}
}

func TestAPreparedPastIssueDetailLeavesItsMembersOutAndFailsClosed(t *testing.T) {
	t.Parallel()
	const (
		route    = "GET /api/v1/issues/{key}"
		internal = `{"code":"INTERNAL","error":"internal server error"}` + "\n"
	)
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	live := model.RouteLive
	read := issueDetail{
		Issue:    model.Issue{Key: "ASOA-1", Project: "ASOA", Title: "Name the cut", Status: "todo"},
		Blocks:   []string{"ASOA-3"},
		Children: []displaymodel.IssueChild{{Key: "ASOA-2", Title: "A **child**", Status: "todo", Blockers: []displaymodel.IssueBlocker{}}},
	}
	read.RouteStatus = &live
	serve := func(handler http.HandlerFunc) (response *httptest.ResponseRecorder, answer *pastAnswer, problems []string, aborted any) {
		response = httptest.NewRecorder()
		answer = &pastAnswer{ResponseWriter: response, route: route, cut: cut, misnamed: func(_, problem string) {
			problems = append(problems, problem)
		}}
		defer func() { aborted = recover() }()
		answer.serve(httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil), handler)
		return response, answer, problems, nil
	}
	detail := func(t *testing.T, w http.ResponseWriter, r *http.Request) {
		t.Helper()
		stream, err := newIssueDetailV1Stream(read, false)
		if err != nil {
			t.Fatal(err)
		}
		(&server{}).writeIssueDetail(w, r, stream)
	}

	t.Run("its omissions", func(t *testing.T) {
		members := []string{"/route_status", "/design_gates"}
		response, answer, problems, aborted := serve(func(w http.ResponseWriter, r *http.Request) {
			leaveOut(r.Context(), members...)
			detail(t, w, r)
		})
		if aborted != nil || len(problems) != 0 {
			t.Fatalf("the answer aborted with %v and reported %q", aborted, problems)
		}
		want, err := asof.OmitAbsent(marshalLine(t, read), members)
		if err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), want) {
			t.Errorf("the answer is %d\n\t%s\nwant 200\n\t%s", response.Code, response.Body.Bytes(), want)
		}
		if answer.held != nil {
			t.Errorf("the past-time answer holds %d bytes of a prepared body", answer.held.Len())
		}
		if got := response.Header().Get(contracts.DispatchAsOfHeader); got != cut.String() {
			t.Errorf("%s = %q, want %s", contracts.DispatchAsOfHeader, got, cut)
		}
		if got, want := response.Header().Get(contracts.DispatchAsOfAbsentHeader), asof.HeaderValue(members); got != want {
			t.Errorf("%s = %q, want %q", contracts.DispatchAsOfAbsentHeader, got, want)
		}
	})

	for _, row := range []struct {
		name, member, problem string
	}{
		{"a member AbsentFields does not hold for the route", "/title", "/title"},
		{"a member of a child the stream cannot leave out", "/children/*/title", "children"},
		{"a pointer naming an element", "/blocks/0", "element"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response, _, problems, aborted := serve(func(w http.ResponseWriter, r *http.Request) {
				leaveOut(r.Context(), row.member)
				detail(t, w, r)
			})
			if aborted != nil {
				t.Fatalf("the answer aborted with %v, want a 500", aborted)
			}
			if len(problems) != 1 || !strings.Contains(problems[0], row.problem) {
				t.Errorf("the writer reported %q, want one problem naming %q", problems, row.problem)
			}
			if response.Code != http.StatusInternalServerError || response.Body.String() != internal {
				t.Errorf("the answer is %d %q, want 500 %q with none of the detail", response.Code, response.Body.String(), internal)
			}
			for _, header := range []string{contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader} {
				if value := response.Header().Get(header); value != "" {
					t.Errorf("the 500 carries %s %q, which describes the refused answer", header, value)
				}
			}
		})
	}

	t.Run("a member named after the prepared body went out", func(t *testing.T) {
		_, _, problems, aborted := serve(func(w http.ResponseWriter, r *http.Request) {
			detail(t, w, r)
			leaveOut(r.Context(), "/route_status")
		})
		if aborted != http.ErrAbortHandler {
			t.Errorf("the end of the response panicked with %v, want http.ErrAbortHandler, which drops the connection", aborted)
		}
		if len(problems) != 1 || !strings.Contains(problems[0], "/route_status") {
			t.Errorf("the writer reported %q, want one problem naming /route_status", problems)
		}
	})
}

func TestOrdinaryIssueDetailAbortsTheTransportOnAFailedOrCancelledWrite(t *testing.T) {
	t.Parallel()
	fixture := newOrdinaryDetailStreamFixture(t)
	serveAborting := func(w http.ResponseWriter, r *http.Request) (aborted any) {
		defer func() { aborted = recover() }()
		fixture.handler.ServeHTTP(w, r)
		return nil
	}
	for _, target := range []string{"/api/v1/issues/" + fixture.root, "/api/v2/issues/" + fixture.root + "?include=children&exclude=artifacts"} {
		for _, gzip := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/gzip=%t", target, gzip), func(t *testing.T) {
				whole := &ordinaryDetailDiscardWriter{header: http.Header{}}
				fixture.handler.ServeHTTP(whole, ordinaryDetailRequest(t, target, true, gzip))
				if whole.status != http.StatusOK {
					t.Fatalf("the whole read answered %d", whole.status)
				}

				broken := &ordinaryDetailBrokenWriter{ordinaryDetailDiscardWriter: ordinaryDetailDiscardWriter{header: http.Header{}}}
				if aborted := serveAborting(broken, ordinaryDetailRequest(t, target, true, gzip)); aborted != http.ErrAbortHandler {
					t.Errorf("a failed write ended the read with %v, want http.ErrAbortHandler", aborted)
				}
				if broken.status != http.StatusOK || broken.bytes >= whole.bytes {
					t.Errorf("a failed write answered %d with %d of %d bytes", broken.status, broken.bytes, whole.bytes)
				}

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				gone := &ordinaryDetailBrokenWriter{ordinaryDetailDiscardWriter: ordinaryDetailDiscardWriter{header: http.Header{}}, cancel: cancel}
				if aborted := serveAborting(gone, ordinaryDetailRequest(t, target, true, gzip).WithContext(ctx)); aborted != http.ErrAbortHandler {
					t.Errorf("a cancelled read ended with %v, want http.ErrAbortHandler", aborted)
				}
				if gone.status != http.StatusOK || gone.bytes >= whole.bytes {
					t.Errorf("a cancelled read answered %d with %d of %d bytes", gone.status, gone.bytes, whole.bytes)
				}
			})
		}
	}
}
