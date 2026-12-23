//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func init() {
	for _, name := range []string{
		"new-facts", "null-digest", "raw-digest", "reprojection", "cr-lf-equivalent", "same-commit", "same-tree",
		"api-tree", "reference-head", "delivery-live", "exact-paths",
	} {
		registerR4Case(r4Case{
			Name: "architecture-title/" + name, PRow: "P13", DRows: []string{"D22", "D38"},
			Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedArchTitle(t, h, name) },
		})
	}
}

type r4PreparedArchRepo struct {
	commit      string
	treeSHA     string
	files       map[string][]byte
	treeErrCode int
	treeErrBody string
}

type r4PreparedArchGitHub struct {
	server *httptest.Server
	mu     sync.Mutex
	repos  map[string]*r4PreparedArchRepo
	// hold, while set, keeps every installation token request waiting until it is closed.
	hold  chan struct{}
	trees map[string]int
}

func r4PreparedNewArchGitHub(t *testing.T) *r4PreparedArchGitHub {
	t.Helper()
	g := &r4PreparedArchGitHub{repos: map[string]*r4PreparedArchRepo{}, trees: map[string]int{}}
	g.server = githubtest.Serve(t, githubtest.Spec{Handle: g.serve})
	return g
}

func (g *r4PreparedArchGitHub) setRepo(full string, state *r4PreparedArchRepo) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.repos[full] = state
}

// holdTokens holds every installation token request until release: a sync resolves its token
// before it stamps its head lookup, so a held flight is one any caller that asks before release
// takes its answer from.
func (g *r4PreparedArchGitHub) holdTokens() (release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	hold := make(chan struct{})
	g.hold = hold
	return func() {
		g.mu.Lock()
		g.hold = nil
		g.mu.Unlock()
		close(hold)
	}
}

func (g *r4PreparedArchGitHub) treeReads(repo string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.trees[repo]
}

func (g *r4PreparedArchGitHub) resetTreeReads() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.trees = map[string]int{}
}

func (g *r4PreparedArchGitHub) serve(w http.ResponseWriter, r *http.Request) {
	writeJSON := func(status int, payload any) {
		body, _ := json.Marshal(payload)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/installation"):
		writeJSON(http.StatusOK, map[string]any{
			"id": 1, "app_slug": "r4p-arch",
			"permissions": map[string]string{"contents": "read"},
		})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		g.mu.Lock()
		hold := g.hold
		g.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		writeJSON(http.StatusCreated, map[string]any{
			"token":      "ghs_r4p_arch",
			"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/"):
		rest := strings.TrimPrefix(r.URL.Path, "/repos/")
		parts := strings.SplitN(rest, "/", 3)
		if len(parts) < 3 {
			writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		full, tail := parts[0]+"/"+parts[1], parts[2]
		g.mu.Lock()
		state := g.repos[full]
		g.mu.Unlock()
		if state == nil {
			writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		switch {
		case strings.HasPrefix(tail, "commits/"):
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(state.commit))
		case strings.HasPrefix(tail, "git/trees/"):
			g.mu.Lock()
			g.trees[full]++
			g.mu.Unlock()
			if state.treeErrCode != 0 {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(state.treeErrCode)
				_, _ = w.Write([]byte(state.treeErrBody))
				return
			}
			entries := make([]map[string]any, 0, len(state.files))
			for _, name := range slices.Sorted(maps.Keys(state.files)) {
				content := state.files[name]
				sum := sha256.Sum256(content)
				entries = append(entries, map[string]any{
					"path": name, "mode": "100644", "type": "blob",
					"sha": hex.EncodeToString(sum[:20]), "size": len(content),
				})
			}
			writeJSON(http.StatusOK, map[string]any{"sha": state.treeSHA, "truncated": false, "tree": entries})
		case strings.HasPrefix(tail, "git/blobs/"):
			wantSHA := strings.TrimPrefix(tail, "git/blobs/")
			for _, content := range state.files {
				sum := sha256.Sum256(content)
				if hex.EncodeToString(sum[:20]) == wantSHA {
					writeJSON(http.StatusOK, map[string]any{
						"encoding": "base64",
						"content":  base64.StdEncoding.EncodeToString(content),
					})
					return
				}
			}
			writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
		default:
			writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
		}
	default:
		writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

// r4PreparedArchLogStream names the stream of every line the architecture importer logs: a pass's
// failed sync or failed listing (architecture's syncAll), a push's import (push.go) and a
// component tree it could not store (Importer.storeComponentTrees). A sync a route asks for logs
// nothing of its own: its answer carries the failure. A scheduled pass's own two lines go to the
// stream's scheduled-pass stream (r4PreparedObserveProcessLog).
const r4PreparedArchLogStream = "architecture-log"

func r4PreparedArchLogged(_, msg string) bool {
	return strings.HasPrefix(msg, "dispatch architecture: ") || msg == "dispatch: store architecture component display trees failed"
}

// r4PreparedObserveArchLog adds to obs every architecture importer line s's process has written.
func r4PreparedObserveArchLog(obs *r4Observation, s *r4PreparedStack) {
	r4PreparedObserveProcessLog(obs, r4PreparedArchLogStream, s.Process.Output.String(), r4PreparedArchLogged)
}

func r4PreparedSeedArchSource(t *testing.T, s *r4PreparedStack, project, repo string, priorError *string) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'ada@example.test') on conflict (key) do nothing`, project); err != nil {
		t.Fatal(err)
	}
	// Every release's project create inserts the project's row naming project_key alone, so the
	// row takes the delivery rank cutover's default and the cutover stays made.
	if _, err := s.Pool.Exec(ctx, `insert into project_rank_orders (project_key) values ($1) on conflict do nothing`, project); err != nil {
		t.Fatalf("%s seed project_rank_orders: %v", s.Role, err)
	}
	if _, err := s.Pool.Exec(ctx, `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by, last_error)
		values ($1, $2, 'main', 1, '{"kind":"session","id":"0195d1a0-3242-7000-8000-00000000e2e1"}', $3)
		on conflict (project_key, repo) do update set last_error = excluded.last_error`,
		project, repo, priorError); err != nil {
		t.Fatalf("%s seed architecture_sources: %v", s.Role, err)
	}
}

func r4PreparedArchNote(titleYAML string, paths []string, prose string) []byte {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "title: %s\n", titleYAML)
	if len(paths) > 0 {
		b.WriteString("paths:\n")
		for _, p := range paths {
			fmt.Fprintf(&b, "  - %q\n", p)
		}
	}
	b.WriteString("---\n\n")
	b.WriteString(prose)
	b.WriteByte('\n')
	return []byte(b.String())
}

func r4PreparedComponentDigest(title, prose string, paths []string) string {
	if paths == nil {
		paths = []string{}
	}
	encoded, _ := json.Marshal(struct {
		Title     string   `json:"title"`
		Prose     string   `json:"prose"`
		Parent    string   `json:"parent"`
		External  bool     `json:"external"`
		Paths     []string `json:"paths"`
		DependsOn []string `json:"depends_on"`
	}{title, prose, "", false, paths, []string{}})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

const (
	r4PreparedArchTitleProject = "R4AT"
	r4PreparedArchTitleRepo    = "acme/arch-title"
	r4PreparedArchTitleProse   = "Component summary."
	// The case's syncs of its source: the path each is sent on and the route the path is on.
	r4PreparedArchTitleSyncPath    = "/api/v1/projects/" + r4PreparedArchTitleProject + "/architecture-sources/" + r4PreparedArchTitleRepo + "/sync"
	r4PreparedArchTitleSyncPattern = "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync"
)

// r4PreparedArchSeedTime is the made_at and changed_at a case seeds on existing facts rows, which
// no sync of the case can stamp.
var r4PreparedArchSeedTime = time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)

// r4PreparedArchTitleComponent is one note of the case's model: its id, the YAML double-quoted
// title the note spells, the title that spelling decodes to, and its path selectors.
type r4PreparedArchTitleComponent struct {
	id, titleYAML, title string
	paths                []string
}

// r4PreparedArchTitleComponents are the case's notes: engine's title decodes a lone CR and
// carries exact file, directory and glob selectors that decode one too, each between two upper-case
// tokens of its own (r4PreparedArchTitlePathTokens); the others are the title controls, of which
// mixed alone holds a lone CR.
func r4PreparedArchTitleComponents() []r4PreparedArchTitleComponent {
	return []r4PreparedArchTitleComponent{
		{"engine", `"R4ATTITLEA\rR4ATTITLEB"`, "R4ATTITLEA\rR4ATTITLEB", []string{"pkg/R4ATEXACTA\rR4ATEXACTB.go", "pkg/R4ATDIRA\rR4ATDIRB", "pkg/R4ATGLOBA\rR4ATGLOBB*.go"}},
		{"ctl-plain", `"R4ATPLAIN"`, "R4ATPLAIN", nil},
		{"ctl-lf", `"R4ATLF\nTAIL"`, "R4ATLF\nTAIL", nil},
		{"ctl-crlf", `"R4ATCRLF\r\nTAIL"`, "R4ATCRLF\r\nTAIL", nil},
		{"ctl-mixed", `"R4ATMIX\r\r\nTAIL"`, "R4ATMIX\r\r\nTAIL", nil},
		{"ctl-literal", `"R4ATLIT\\rTAIL"`, `R4ATLIT\rTAIL`, nil},
	}
}

// r4PreparedArchTitlePathTokens are the side tokens of each of engine's path selectors, the tokens
// before and after its lone CR, by which a scan of H's output finds any spelling of the selector.
func r4PreparedArchTitlePathTokens() []identifierSideTokenPair {
	var tokens []identifierSideTokenPair
	for _, path := range r4PreparedArchTitleComponents()[0].paths {
		tokens = append(tokens, r4NativeLoneCRTokens("components.paths[]", path)...)
	}
	return tokens
}

func r4PreparedArchTitleFiles(engineYAML string) map[string][]byte {
	files := map[string][]byte{}
	for _, component := range r4PreparedArchTitleComponents() {
		titleYAML := component.titleYAML
		if component.id == "engine" && engineYAML != "" {
			titleYAML = engineYAML
		}
		files[component.id+".md"] = r4PreparedArchNote(titleYAML, component.paths, r4PreparedArchTitleProse)
	}
	return files
}

// r4PreparedSeedDeliveryIssue makes the case's components part of the delivery timeline: the
// timeline names the components of each project whose issue a pull request in its window names.
// The pull request's times are the case's own, so B and H store the same ones. The issue's create,
// which no window holds, goes on obs as answer "delivery-issue" whole with the request sent for it,
// and the issue's row as table "delivery-issue|issues" with every column. It answers the id of the
// issue.created event the create appended, the one event a session's issue creation names and the
// one value of its write_recipients the case cannot know before the write (r4NativeIssueCreatedPrediction).
func r4PreparedSeedDeliveryIssue(t *testing.T, obs *r4Observation, s *r4PreparedStack, mergedAt time.Time) []int64 {
	t.Helper()
	s.ensureSeedProject(t, idRefProjectKey)
	before := r4PreparedLastEventID(t, s)
	key, ans, req, win := r4PreparedCreateIssueAnswered(t, s, "R4 delivery issue")
	created := r4PreparedEventIDsOfKind(t, s, "issue.created", before, r4PreparedLastEventID(t, s))
	r4PreparedObserveAnswer(obs, "delivery-issue", req.Method, ans, win)
	r4PreparedObserveSent(obs, "delivery-issue", s, req, "/api/v1/issues")
	r4PreparedObserveRows(t, obs, "delivery-issue|issues", []string{"key"}, s, `
		select row_to_json(i)::text from issues i where key = $1`, key)
	if _, err := s.Pool.Exec(context.Background(), `
		insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key)
		values ('acme/widgets', 1, 'feat: R4 delivery', 'https://github.com/acme/widgets/pull/1', 'octocat', $1, $2, $3)`,
		mergedAt.Add(-time.Hour), mergedAt, key); err != nil {
		t.Fatalf("%s seed delivery pull request: %v", s.Role, err)
	}
	return created
}

// r4PreparedObserveCall sends method on path as the personal person and adds the answer
// (r4PreparedObserveCallAnswer) and its window to obs as name.
func r4PreparedObserveCall(t *testing.T, obs *r4Observation, name string, s *r4PreparedStack, method, path, pattern string) httpAnswer {
	t.Helper()
	if method == http.MethodGet {
		path = r4PreparedDeliveryReadPath(t, path)
	}
	win := identifierTimeWindow{Start: time.Now()}
	ans, exchange, clocks, effects := s.windowedCallExchanged(t, credPersonalPerson, method, path, "", nil)
	win.End = time.Now()
	r4PreparedObserveCallAnswer(obs, name, s, method, path, pattern, ans, win, clocks, exchange)
	r4ObserveWindow(obs, name, effects)
	r4PreparedObserveSources(t, obs, s)
	return ans
}

// r4PreparedObserveCallAnswer adds ans, the answer to the personal person's method on path on the
// route pattern names, to obs as name with that request, its clocks and its exchange: the
// compatibility list chooses an answer's entries by its request.
func r4PreparedObserveCallAnswer(obs *r4Observation, name string, s *r4PreparedStack, method, path, pattern string, ans httpAnswer, win identifierTimeWindow, clocks map[string]identifierClockValue, exchange *identifierWitnessedExchange) {
	r4PreparedObserveAnswer(obs, name, method, ans, win)
	r4PreparedObserveSent(obs, name, s, identifierBuiltRequest{Method: method, Path: path, Credential: credPersonalPerson}, pattern)
	answer := obs.Answers[name]
	answer.Clocks = clocks
	answer.Exchange = exchange
	obs.Answers[name] = answer
}

func r4PreparedFactsState(at, firstSync, secondStep time.Time) string {
	switch {
	case at.Equal(r4PreparedArchSeedTime):
		return "seed"
	case !secondStep.IsZero() && at.Equal(secondStep):
		return "second-step"
	case at.Equal(firstSync):
		return "first-sync"
	}
	return "before"
}

// r4PreparedObserveArchModel adds the projected model to obs: every component row, each facts
// row as whether its digest is the digest of that component's stored fields and what stamped its
// times, every snapshot's files, and the events appended after lastEvent.
func r4PreparedObserveArchModel(t *testing.T, obs *r4Observation, s *r4PreparedStack, lastEvent int64, firstSync, secondStep time.Time) {
	t.Helper()
	ctx := context.Background()
	components := r4PreparedObserveRows(t, obs, "components", []string{"id"}, s, `
		select row_to_json(r)::text from (
			select id, title, prose, parent, external, paths from components where project_key = $1 order by id
		) r`, r4PreparedArchTitleProject)
	stored := map[string]map[string]any{}
	for _, row := range components {
		stored[fmt.Sprint(row["id"])] = row
	}
	rows, err := s.Pool.Query(ctx, `select id, digest, made_at, changed_at from component_facts where project_key = $1 order by id`, r4PreparedArchTitleProject)
	if err != nil {
		t.Fatalf("%s read component_facts: %v", s.Role, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var digest *string
		var madeAt, changedAt time.Time
		if err := rows.Scan(&id, &digest, &madeAt, &changedAt); err != nil {
			t.Fatal(err)
		}
		component := stored[id]
		title, _ := component["title"].(string)
		prose, _ := component["prose"].(string)
		var paths []string
		if raw, ok := component["paths"].([]any); ok {
			paths = []string{}
			for _, p := range raw {
				paths = append(paths, fmt.Sprint(p))
			}
		}
		r4PreparedObserveRow(obs, "component_facts", "id="+id, map[string]any{
			"digest_of_stored_fields": digest != nil && *digest == r4PreparedComponentDigest(title, prose, paths),
			"digest_null":             digest == nil,
			"made_at":                 r4PreparedFactsState(madeAt, firstSync, secondStep),
			"changed_at":              r4PreparedFactsState(changedAt, firstSync, secondStep),
			"made_at_value":           madeAt.UTC().Format(time.RFC3339Nano),
			"changed_at_value":        changedAt.UTC().Format(time.RFC3339Nano),
		})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	r4PreparedObserveRows(t, obs, "architecture_snapshots", []string{"commit"}, s, `
		select row_to_json(r)::text from (
			select commit, files from architecture_snapshots where project_key = $1 order by id
		) r`, r4PreparedArchTitleProject)
	r4PreparedObserveRows(t, obs, "events", []string{"id"}, s, `
		select row_to_json(e)::text from events e where id > $1 order by id`, lastEvent)
}

// r4PreparedObserveLiveTimeline adds the live socket's timeline snapshot frame as answer "live
// timeline" (r4PreparedObserveLiveTimelineNamed).
func r4PreparedObserveLiveTimeline(t *testing.T, obs *r4Observation, s *r4PreparedStack) {
	t.Helper()
	r4PreparedObserveLiveTimelineNamed(t, obs, s, "live timeline")
}

// r4PreparedObserveLiveTimelineNamed adds to obs, as answer name, the whole snapshot frame a
// timeline subscription is first sent (r4PreparedObserveLiveFrame), with the R4 window its
// subscription and read ran in.
func r4PreparedObserveLiveTimelineNamed(t *testing.T, obs *r4Observation, s *r4PreparedStack, name string) {
	t.Helper()
	window := beginR4Window(t, s.Pool, s.Role+" "+name)
	conn := r4PreparedOpenDeliveryLive(t, s)
	win := identifierTimeWindow{Start: time.Now()}
	const subscription = "r4-prepared-fixed-window"
	identifierLiveSubscribe(t, s.identifierRoleStack, conn, subscription, map[string]any{"kind": "timeline", "window": map[string]any{
		"from": r4PreparedDeliveryTo.Add(-7 * 24 * time.Hour).Format(time.RFC3339Nano),
		"to":   r4PreparedDeliveryTo.Format(time.RFC3339Nano),
	}})
	_ = conn.SetReadDeadline(time.Now().Add(r4PreparedWait))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("%s read the live timeline snapshot: %v", s.Role, err)
		}
		var frame struct {
			Type string `json:"type"`
			Sub  string `json:"sub"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatalf("%s decode a live frame: %v", s.Role, err)
		}
		if frame.Sub != subscription {
			continue
		}
		if frame.Type == "error" {
			t.Fatalf("%s the live timeline subscription was refused", s.Role)
		}
		if frame.Type != "snapshot" {
			continue
		}
		live := identifierLiveSnapshotOf(t, s.identifierRoleStack, conn, subscription, raw)
		win.End = time.Now()
		r4PreparedObserveLiveFrame(t, obs, name, s, live, win)
		r4ObserveWindow(obs, name, window.end(t))
		r4PreparedObserveSources(t, obs, s)
		return
	}
}

// r4PreparedObserveLiveFrame adds live, a snapshot frame read on s's live socket over win, to obs
// as answer name, whole: the timeline body the hub derived, component titles included, the change
// position it reflects and when that change was recorded, and every revision
// (api/delivery_live_diff.go, snapshot). Its mapped clock values bind through its own witness, its
// revisions through its own bytes (r4PreparedLiveRevisionsConfig), and its changed_at to the
// delivery_changes row it reflects (delivery/changes.go ChangesHead).
func r4PreparedObserveLiveFrame(t *testing.T, obs *r4Observation, name string, s *r4PreparedStack, live *identifierLiveFrame, win identifierTimeWindow) {
	t.Helper()
	r4PreparedObserveAnswer(obs, name, http.MethodGet, httpAnswer{status: http.StatusOK, header: http.Header{}, body: live.Raw}, win)
	clocks, err := live.clocks()
	if err != nil {
		t.Errorf("%s %s: %v", s.Role, name, err)
	}
	answer := obs.Answers[name]
	answer.Clocks = clocks
	obs.Answers[name] = answer
	r4PreparedRememberReading(t, obs, name, r4PreparedOwnReading{frame: live})
	var frame struct {
		Seq       *string `json:"seq"`
		ChangedAt *string `json:"changed_at"`
	}
	if err := json.Unmarshal(live.Raw, &frame); err != nil {
		t.Fatalf("%s decode the %s snapshot: %v", s.Role, name, err)
	}
	if frame.Seq != nil && frame.ChangedAt != nil {
		r4PreparedRememberStoredTime(t, obs, s, "answer:"+name+":$.changed_at", "delivery_changes[seq=snapshot seq].at",
			`select at from delivery_changes where seq = $1::bigint`, *frame.Seq)
	}
}

// r4PreparedObserveReferenceHead records the reference read of a comment that mentions engine: a
// component node answers no text of its own (refs.loadComponentNodes sets no whole text), so the
// title a reference shows is the excerpt of the component at the far end of the mention edge.
func r4PreparedObserveReferenceHead(t *testing.T, obs *r4Observation, s *r4PreparedStack) string {
	t.Helper()
	before := r4PreparedArchCatalog(t, s, "issues")
	window := beginR4Window(t, s.Pool, s.Role+" reference issue")
	created := identifierTimeWindow{Start: time.Now()}
	issueKey := r4PreparedCreateIssue(t, s, "R4 component reference")
	created.End = time.Now()
	r4ObserveWindow(obs, "reference-issue", window.end(t))
	issues := r4PreparedArchRememberWrites(t, obs, s, "the issue's create", created, before, r4PreparedArchWatch{
		table: "issues", selectors: map[string]any{"key": issueKey}, columns: []string{"created_at", "updated_at"},
	})
	// The comment's event moves the issue row's updated_at on (events.Broker's append), so the
	// issue.created payload's copy binds to the value the create left, read while the row's
	// last_seq still names that event.
	r4PreparedArchRememberCopies(t, obs, s, `type = 'issue.created' and issue_key = $1`, issueKey, issues, "issues",
		map[string]any{"key": issueKey}, "last_seq", map[string]string{"updated_at": "updated_at"})
	before = r4PreparedArchCatalog(t, s, "comments", "comment_blocks", "comment_block_refs")
	window = beginR4Window(t, s.Pool, s.Role+" reference comment")
	posted := identifierTimeWindow{Start: time.Now()}
	commented := s.call(t, credPersonalPerson, http.MethodPost, "/api/v1/issues/"+url.PathEscape(issueKey)+"/comments",
		r4PreparedJSON(t, map[string]any{
			"body":  "See dispatch://" + r4PreparedArchTitleProject + "/component/engine for the engine.",
			"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		}), nil)
	posted.End = time.Now()
	r4ObserveWindow(obs, "reference-comment", window.end(t))
	if commented.status/100 != 2 {
		t.Fatalf("%s comment naming the component status=%d code=%s", s.Role, commented.status, commented.code())
	}
	commentID := r4PreparedFindID(t, commented.body)
	comments := r4PreparedArchRememberWrites(t, obs, s, "the comment's post", posted, before,
		r4PreparedArchWatch{table: "comments", selectors: map[string]any{"id": commentID}, columns: []string{"created_at"}},
		r4PreparedArchWatch{table: "comment_blocks", selectors: map[string]any{"comment_id": commentID}, columns: []string{"made_at", "changed_at"}},
		r4PreparedArchWatch{table: "comment_block_refs", selectors: map[string]any{"comment_id": commentID}, columns: []string{"created_at"}})
	r4PreparedArchRememberCopies(t, obs, s, `type = 'comment.created' and payload->>'id' = $1`, commentID, comments, "comments",
		map[string]any{"id": commentID}, "", map[string]string{"id": "id", "created_at": "created_at"})
	from := "dispatch://" + issueKey + "/comment/" + commentID
	r4PreparedObserveRows(t, obs, "reference_comment|comments", []string{"issue_key"}, s, `
		select row_to_json(r)::text from (select issue_key, id::text as id from comments where issue_key = $1) r`, issueKey)
	var head string
	r4PreparedPoll(t, s.Role+" mention edge from the comment to the component", r4PreparedWait, func() (string, bool) {
		refs := r4PreparedObserveCall(t, obs, "references", s, http.MethodGet, "/api/v1/references?from="+url.QueryEscape(from), "/api/v1/references")
		if refs.status != http.StatusOK {
			return fmt.Sprintf("status=%d code=%s", refs.status, refs.code()), false
		}
		var resp struct {
			Edges []struct {
				Node struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				} `json:"node"`
				Excerpt *struct {
					Text string `json:"text"`
				} `json:"excerpt"`
			} `json:"edges"`
		}
		if err := json.Unmarshal(refs.body, &resp); err != nil {
			return "decode: " + err.Error(), false
		}
		for _, edge := range resp.Edges {
			if edge.Node.Kind == "component" && edge.Node.ID == r4PreparedArchTitleProject+"/engine" && edge.Excerpt != nil {
				head = edge.Excerpt.Text
				return "", true
			}
		}
		return fmt.Sprintf("edges=%d, none to the component with an excerpt", len(resp.Edges)), false
	})
	r4PreparedArchRememberReferenceSources(t, obs, s)
	return head
}

// r4PreparedArchWatch is one stored row an operation of the case writes: its table, the columns
// that pick it out, and the timestamp columns the operation stamps.
type r4PreparedArchWatch struct {
	table     string
	selectors map[string]any
	columns   []string
}

// r4PreparedArchCatalog reads every row of each of tables on s, as the binder's source catalog
// reads them (r4PreparedObserveSources).
func r4PreparedArchCatalog(t *testing.T, s *r4PreparedStack, tables ...string) r4PreparedSourceCatalog {
	t.Helper()
	catalog := r4PreparedSourceCatalog{}
	for _, table := range tables {
		rows, err := s.Pool.Query(context.Background(), `select row_to_json(r)::text from `+table+` r`)
		if err != nil {
			t.Fatalf("%s read %s: %v", s.Role, table, err)
		}
		catalog[table] = []map[string]any{}
		for rows.Next() {
			var raw string
			err = rows.Scan(&raw)
			var value any
			if err == nil {
				value, err = decodeStrictJSON([]byte(raw))
			}
			if err != nil {
				rows.Close()
				t.Fatalf("%s read a %s row: %v", s.Role, table, err)
			}
			catalog[table] = append(catalog[table], value.(map[string]any))
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatalf("%s read %s: %v", s.Role, table, err)
		}
	}
	return catalog
}

// r4PreparedArchRowSource names row of table as the binder's catalog names a source row
// (r4PreparedSourceCatalog.identity). A comment's block and the block's mention, which that
// catalog does not read, are named under their comment.
func r4PreparedArchRowSource(catalog r4PreparedSourceCatalog, table string, row map[string]any) string {
	if table != "comment_blocks" && table != "comment_block_refs" {
		return catalog.identity(table, row)
	}
	comment := catalog.identity("comments", catalog.find("comments", map[string]any{"id": row["comment_id"]}))
	switch {
	case comment == "":
		return ""
	case table == "comment_blocks":
		return fmt.Sprintf("%s/comment_blocks[block_id=%v]", comment, row["block_id"])
	}
	return fmt.Sprintf("%s/comment_block_refs[block_id=%v,kind=%v,to_kind=%v,to_id=%v]", comment, row["block_id"], row["kind"], row["to_kind"], row["to_id"])
}

// r4PreparedArchRememberWrites remembers, as operation's write over window, each watched timestamp
// column that holds a value it did not hold in before: a row operation added, or a column it moved.
// A column operation left as it was is not its write. It answers the tables of before as they
// stand once operation returned.
func r4PreparedArchRememberWrites(t *testing.T, obs *r4Observation, s *r4PreparedStack, operation string, window identifierTimeWindow, before r4PreparedSourceCatalog, watches ...r4PreparedArchWatch) r4PreparedSourceCatalog {
	t.Helper()
	tables := make([]string, 0, len(before))
	for table := range before {
		tables = append(tables, table)
	}
	after := r4PreparedArchCatalog(t, s, tables...)
	for _, watch := range watches {
		found := 0
	rows:
		for _, row := range after[watch.table] {
			for column, value := range watch.selectors {
				if row[column] != value {
					continue rows
				}
			}
			found++
			source := r4PreparedArchRowSource(after, watch.table, row)
			if source == "" {
				t.Errorf("%s %s: a %s row it wrote has no source identity", s.Role, operation, watch.table)
				continue
			}
			var prior map[string]any
			for _, old := range before[watch.table] {
				if r4PreparedArchRowSource(before, watch.table, old) == source {
					prior = old
				}
			}
			for _, column := range watch.columns {
				value, stamped := row[column].(string)
				if !stamped || (prior != nil && r4PreparedSameTime(prior[column], value)) {
					continue
				}
				r4PreparedRememberWrite(t, obs, source+"."+column, r4PreparedWrite{Operation: operation, Window: window, Value: value})
			}
		}
		if found == 0 {
			t.Errorf("%s %s wrote no %s row", s.Role, operation, watch.table)
		}
	}
	return after
}

// r4PreparedArchRememberCopies remembers, as the source of each named payload member of the one
// event where selects, the column of the table row selectors picks that the member copies, as
// catalog holds that row (r4PreparedArchCopySources).
func r4PreparedArchRememberCopies(t *testing.T, obs *r4Observation, s *r4PreparedStack, where string, arg any, catalog r4PreparedSourceCatalog, table string, selectors map[string]any, newest string, members map[string]string) {
	t.Helper()
	var id, seq int64
	if err := s.Pool.QueryRow(context.Background(), `select id, seq from events where `+where, arg).Scan(&id, &seq); err != nil {
		t.Fatalf("%s read the event that copies a %s row: %v", s.Role, table, err)
	}
	sources, err := r4PreparedArchCopySources(catalog, table, catalog.find(table, selectors), newest, seq, members)
	if err != nil {
		t.Errorf("%s event %d: %v", s.Role, id, err)
		return
	}
	for member, source := range sources {
		r4PreparedArchRememberSource(t, obs, fmt.Sprintf("table:events[id=%d].payload.%s", id, member), source)
	}
}

// r4PreparedArchCopySources answers, for each named payload member of the event of sequence seq,
// the source of the column of row the member copies. Where newest names the row's column that
// holds its owner's newest event sequence (events.Broker's append sets issues.last_seq with every
// event), the row must stand at seq: one a later event's write reached may no longer hold what the
// event copied, so it is no source of the copy.
func r4PreparedArchCopySources(catalog r4PreparedSourceCatalog, table string, row map[string]any, newest string, seq int64, members map[string]string) (map[string]r4PreparedSource, error) {
	source := r4PreparedArchRowSource(catalog, table, row)
	if source == "" {
		return nil, fmt.Errorf("the %s row the event copies has no source identity", table)
	}
	if newest != "" && fmt.Sprint(row[newest]) != fmt.Sprint(seq) {
		return nil, fmt.Errorf("the %s row's %s is %v, not %d, the sequence of the event that copies it: a later write reached the row", table, newest, row[newest], seq)
	}
	sources := map[string]r4PreparedSource{}
	for member, column := range members {
		sources[member] = r4PreparedSource{Value: row[column], Source: source + "." + column, Clock: r4PreparedSameTime(row[column], row[column])}
	}
	return sources, nil
}

// r4PreparedArchRememberSource remembers source at path, where the binder's catalog places none.
// A stored time binds only through the watched operation that wrote it; a path the catalog
// already placed elsewhere keeps its own source, and is refused.
func r4PreparedArchRememberSource(t *testing.T, obs *r4Observation, path string, source r4PreparedSource) {
	t.Helper()
	if _, written := r4PreparedWriteOf(obs, source); source.Clock && !written {
		t.Errorf("%s %s: no watched operation wrote the stored value of %s", obs.Role, path, source.Source)
		return
	}
	r4PreparedRememberSource(obs, path, source)
	if held, _ := r4PreparedSourceAt(obs, path); held.Source != source.Source || held.Value != source.Value {
		t.Errorf("%s %s already holds the source %s", obs.Role, path, held.Source)
	}
}

// r4PreparedArchRememberReferenceSources remembers the stored column behind each time of the
// reference read that the binder's catalog places on no row: a comment node's made_at is its
// row's created_at, and so is the changed_at of a comment never edited (refs' loadCommentNodes and
// setMadeAndChanged); a component node's times are its component_facts row's
// (refs.loadComponentNodes); a comment block's are its comment_blocks row's (refs'
// itemBlockNodes); and a mention edge held by that block takes its comment_block_refs row's
// created_at (refs.Edges' arm over the item's block links).
func r4PreparedArchRememberReferenceSources(t *testing.T, obs *r4Observation, s *r4PreparedStack) {
	t.Helper()
	catalog := r4PreparedArchCatalog(t, s, "comments", "comment_blocks", "comment_block_refs", "component_facts")
	decoded, err := decodeStrictJSON(obs.Answers["references"].Body)
	if err != nil {
		t.Fatalf("%s decode the reference read: %v", s.Role, err)
	}
	object := func(value any) map[string]any {
		member, _ := value.(map[string]any)
		return member
	}
	remember := func(path, table string, row map[string]any, column string) {
		if row == nil || row[column] == nil {
			return
		}
		r4PreparedArchRememberSource(t, obs, "answer:references:"+path, r4PreparedSource{
			Value: row[column], Source: r4PreparedArchRowSource(catalog, table, row) + "." + column, Clock: true,
		})
	}
	read := object(decoded)
	if node := object(read["node"]); node["kind"] == "comment" {
		row := catalog.find("comments", map[string]any{"id": node["id"]})
		changed := "created_at"
		if row != nil && row["edited_at"] != nil {
			changed = "edited_at"
		}
		remember("$.node.made_at", "comments", row, "created_at")
		remember("$.node.changed_at", "comments", row, changed)
	}
	edges, _ := read["edges"].([]any)
	for index, value := range edges {
		edge := object(value)
		node, block := object(edge["node"]), object(edge["block"])
		path := fmt.Sprintf("$.edges[%d]", index)
		if project, _ := node["project"].(string); node["kind"] == "component" {
			id, _ := node["id"].(string)
			row := catalog.find("component_facts", map[string]any{"project_key": project, "id": strings.TrimPrefix(id, project+"/")})
			remember(path+".node.made_at", "component_facts", row, "made_at")
			remember(path+".node.changed_at", "component_facts", row, "changed_at")
		}
		if block == nil {
			continue
		}
		row := catalog.find("comment_blocks", map[string]any{"node_id": block["id"]})
		remember(path+".block.made_at", "comment_blocks", row, "made_at")
		remember(path+".block.changed_at", "comment_blocks", row, "changed_at")
		mention := catalog.find("comment_block_refs", map[string]any{"from_node": block["id"], "kind": edge["kind"], "to_kind": node["kind"], "to_id": node["id"]})
		remember(path+".created_at", "comment_block_refs", mention, "created_at")
	}
}

// r4PreparedArchTitleView is B's observation as H's contract expects it where only the facts
// predicate's input differs: H judges a change on the prepared digest, so a facts row B left at
// its seed because B's raw digest equalled the seeded raw one takes H's change-time update, and a
// row B moved because a title changed only from a lone CR to LF stays where H leaves it.
func r4PreparedArchTitleView(name string, base *r4Observation) *r4Observation {
	view := *base
	view.Tables = map[string][]r4TableRow{}
	for table, rows := range base.Tables {
		for _, row := range rows {
			if table == "component_facts" && row.Key == "id=engine" {
				columns := map[string]any{}
				for column, value := range row.Columns {
					columns[column] = value
				}
				switch {
				case name == "raw-digest" && columns["changed_at"] == "seed":
					columns["changed_at"] = "first-sync"
				case name == "cr-lf-equivalent" && columns["changed_at"] == "second-step":
					columns["changed_at"] = "first-sync"
				}
				row = r4TableRow{Key: row.Key, Columns: columns}
			}
			view.Tables[table] = append(view.Tables[table], row)
		}
	}
	return &view
}

// r4PreparedArchTitleEngineKey is the engine component's row key in components and in
// component_facts, as a window names a changed row.
const r4PreparedArchTitleEngineKey = "project_key=" + r4PreparedArchTitleProject + ",id=engine"

// r4PreparedArchTitleWindowView sets view's windows, B's observation (r4PreparedArchTitleView), as
// H's contract expects them where only the facts predicate's input differs, from factsFound,
// component_facts as each of B's syncs found it. H judges a change on the digest of the component
// it stores, its title prepared (architecture/importer.go displayLineFeeds, applied at :687 at H),
// where B digests the title as parsed (componentDigest; recordComponentFacts at :782 at B d00d0711
// and :776 at H). So in raw-digest the engine's facts row that B's first sync left at its seed,
// because B's digest equalled the seeded one, takes H's change-time update: B's own digest, and
// as its changed_at the moment of the sync's import transaction, which each facts row that
// transaction made holds as made_at (the insert's now(), :879 at B and :872 at H). And in
// cr-lf-equivalent, the update B's second sync made to that row because the engine's title changed
// only from a lone CR to LF, each digest B's own, is one H never makes. Any other row stays as B
// observed it, and a row that is not exactly such a case stays too, for the comparison to judge.
func r4PreparedArchTitleWindowView(name string, view *r4Observation, factsFound map[string]r4PreparedSourceCatalog) error {
	answerName := map[string]string{"raw-digest": "sync-1", "cr-lf-equivalent": "sync-2"}[name]
	if answerName == "" {
		return nil
	}
	answer, ok := view.Answers[answerName]
	if !ok || answer.RequestEffects == nil {
		return fmt.Errorf("B's %s answer holds no window", answerName)
	}
	delta := *answer.RequestEffects
	delta.Tables = maps.Clone(delta.Tables)
	facts := delta.Tables["component_facts"]
	index := slices.IndexFunc(facts, func(row r4TableRow) bool { return row.Key == r4PreparedArchTitleEngineKey })
	switch name {
	case "raw-digest":
		if index >= 0 {
			return nil
		}
		var seeded map[string]any
		for _, row := range factsFound[answerName]["component_facts"] {
			if row["project_key"] == r4PreparedArchTitleProject && row["id"] == "engine" {
				seeded = row
			}
		}
		if seeded == nil {
			return fmt.Errorf("B's engine facts row as its %s found it was not read", answerName)
		}
		component := r4PreparedWindowImage(view, answerName, "components", r4PreparedArchTitleEngineKey, "after")
		if component == nil {
			return fmt.Errorf("B's %s window holds no engine component", answerName)
		}
		digest, err := r4PreparedStoredComponentDigest(component)
		if err != nil {
			return fmt.Errorf("B's engine component after %s: %w", answerName, err)
		}
		var moment any
		for _, row := range facts {
			after, _ := row.Columns["after"].(map[string]any)
			if row.Columns["operation"] != "added" || after == nil {
				continue
			}
			if moment != nil && after["made_at"] != moment {
				return fmt.Errorf("the facts rows B's %s made hold more than one made_at", answerName)
			}
			moment = after["made_at"]
		}
		if moment == nil {
			return fmt.Errorf("B's %s made no facts row to read its import transaction's moment from", answerName)
		}
		updated := maps.Clone(seeded)
		updated["digest"], updated["changed_at"] = digest, moment
		delta.Tables["component_facts"] = append(slices.Clone(facts), r4TableRow{Key: r4PreparedArchTitleEngineKey,
			Columns: map[string]any{"operation": "changed", "before": seeded, "after": updated}})
	case "cr-lf-equivalent":
		if index < 0 {
			return nil
		}
		before := r4PreparedWindowImage(view, answerName, "components", r4PreparedArchTitleEngineKey, "before")
		after := r4PreparedWindowImage(view, answerName, "components", r4PreparedArchTitleEngineKey, "after")
		title, _ := before["title"].(string)
		if before == nil || after == nil || !r4PreparedHoldsLoneCR(title) || after["title"] != r4StringLoneCRToLF(title) {
			return nil
		}
		for _, column := range []string{"prose", "parent", "external", "paths"} {
			if !jsonEqualExact(before[column], after[column]) {
				return nil
			}
		}
		for image, component := range map[string]map[string]any{"before": before, "after": after} {
			stored, _ := facts[index].Columns[image].(map[string]any)
			digest, err := r4PreparedStoredComponentDigest(component)
			if err != nil || stored == nil || stored["digest"] != digest {
				return nil
			}
		}
		if facts = slices.Delete(slices.Clone(facts), index, index+1); len(facts) == 0 {
			delete(delta.Tables, "component_facts")
		} else {
			delta.Tables["component_facts"] = facts
		}
	}
	answer.RequestEffects = &delta
	view.Answers = maps.Clone(view.Answers)
	view.Answers[answerName] = answer
	return nil
}

// r4PreparedWindowImage is the image (before or after) of the row keyed key of table that obs's
// answer's window changed, nil where it changed no such row or the row has no such image.
func r4PreparedWindowImage(obs *r4Observation, answer, table, key, image string) map[string]any {
	effects := obs.Answers[answer].RequestEffects
	if effects == nil {
		return nil
	}
	for _, row := range effects.Tables[table] {
		if row.Key == key {
			columns, _ := row.Columns[image].(map[string]any)
			return columns
		}
	}
	return nil
}

// r4PreparedStoredComponentDigest is componentDigest (architecture/importer.go:874 at W 6cece6d2,
// :909 at B d00d0711 and :902 at H, the same function at all three) of a component as its stored
// row holds it, the component each build digests as it stores it. The case's notes give no
// component a parent, an external flag or a dependency, so a row that holds one is no component of
// the case.
func r4PreparedStoredComponentDigest(component map[string]any) (string, error) {
	title, titled := component["title"].(string)
	prose, prosed := component["prose"].(string)
	if !titled || !prosed {
		return "", fmt.Errorf("the component row holds no title or no prose text")
	}
	if parent := component["parent"]; parent != nil && parent != "" {
		return "", fmt.Errorf("the component row names a parent")
	}
	if external := component["external"]; external != nil && external != false {
		return "", fmt.Errorf("the component row is marked external")
	}
	var paths []string
	if raw, ok := component["paths"].([]any); ok {
		paths = []string{}
		for _, path := range raw {
			text, ok := path.(string)
			if !ok {
				return "", fmt.Errorf("a path of the component row is no text")
			}
			paths = append(paths, text)
		}
	}
	return r4PreparedComponentDigest(title, prose, paths), nil
}

// r4PreparedArchTitleSources is each title B's components rows held: as the case read them at its
// end, and in each image of each row a window changed, since a later sync replaces a title an
// earlier window stored.
func r4PreparedArchTitleSources(obs *r4Observation) []string {
	seen := map[string]bool{}
	add := func(columns map[string]any) {
		if title, ok := columns["title"].(string); ok {
			seen[title] = true
		}
	}
	for _, row := range obs.Tables["components"] {
		add(row.Columns)
	}
	for _, answer := range obs.Answers {
		if answer.RequestEffects == nil {
			continue
		}
		for _, row := range answer.RequestEffects.Tables["components"] {
			for _, image := range []string{"before", "after"} {
				if columns, ok := row.Columns[image].(map[string]any); ok {
					add(columns)
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// r4PreparedArchTitleDigestPermissions permits each component_facts digest in a window of b, B's
// observation as H's contract expects it, whose component's image in the same window holds a
// title with a lone CR (a P13 copy, whose digest each build takes over the title it stores) to
// differ, at that window's row alone: each side's digest must be the digest of that side's own
// component image in the same window and image (r4PreparedStoredComponentDigest), so a digest
// that matches neither recomputation, or only the other side's, fails.
func r4PreparedArchTitleDigestPermissions(b, h *r4Observation) []r4TablePermission {
	var out []r4TablePermission
	for _, answer := range slices.Sorted(maps.Keys(b.Answers)) {
		effects := b.Answers[answer].RequestEffects
		if effects == nil {
			continue
		}
		for _, row := range effects.Tables["component_facts"] {
			key := row.Key
			for _, image := range []string{"before", "after"} {
				if _, ok := row.Columns[image].(map[string]any); !ok {
					continue
				}
				if title, _ := r4PreparedWindowImage(b, answer, "components", key, image)["title"].(string); !r4PreparedHoldsLoneCR(title) {
					continue
				}
				out = append(out, r4TablePermission{
					RuleID:   "P13-title-digest",
					Location: r4PreparedWindowLocation(answer, "component_facts", key, image+".digest"),
					Check: func(left, right any) error {
						for _, side := range []struct {
							name string
							obs  *r4Observation
							got  any
						}{{"B", b, left}, {"H", h, right}} {
							component := r4PreparedWindowImage(side.obs, answer, "components", key, image)
							if component == nil {
								return fmt.Errorf("%s's %s window holds no %s image of components[%s] to derive the digest from", side.name, answer, image, key)
							}
							want, err := r4PreparedStoredComponentDigest(component)
							if err != nil {
								return fmt.Errorf("%s's components[%s] %s image: %w", side.name, key, image, err)
							}
							if side.got != want {
								return fmt.Errorf("%s's digest is not the digest of its own component's %s image", side.name, image)
							}
						}
						return nil
					},
				})
			}
		}
	}
	return out
}

func r4PreparedArchTitle(t *testing.T, h *identifierRefusalsHarness, name string) {
	roles := r4PreparedRolesOf(h)
	raw := r4ExpectsRaw(h)
	gh := r4PreparedNewArchGitHub(t)
	mergedAt := r4PreparedDeliveryTo.Add(-time.Hour)
	engine := r4PreparedArchTitleComponents()[0]

	// run answers each write's own appended event ids beside the observation, which the
	// compatibility list's WB-1 holds B's write_recipients to (identifierWToBFixture), and
	// component_facts as each sync found it (r4PreparedArchTitleWindowView).
	run := func(role r4PreparedRole) (*r4Observation, string, map[string][]int64, map[string]r4PreparedSourceCatalog) {
		obs := r4PreparedNewObservation(role.Name)
		factsFound := map[string]r4PreparedSourceCatalog{}
		gh.setRepo(r4PreparedArchTitleRepo, &r4PreparedArchRepo{
			commit: idRefGitHubCommit, treeSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", files: r4PreparedArchTitleFiles(""),
		})
		// A listener answers the interests read that names the sync event's audience; without one
		// write_recipients reads unknown (api/write_recipients.go, writeRecipients).
		s := r4PreparedStart(t, h, role, r4PreparedStackOptions{GitHubURL: gh.server.URL, Label: "archtitle-" + name, Listener: true})
		defer s.stop(t)
		// The syncs answer this row, and only its insert writes created_at (architecture's
		// SourceColumns; the importer's updates set last_sync_at and the last_* columns).
		sources := r4PreparedArchCatalog(t, s, "architecture_sources")
		seeded := identifierTimeWindow{Start: time.Now()}
		r4PreparedSeedArchSource(t, s, r4PreparedArchTitleProject, r4PreparedArchTitleRepo, nil)
		seeded.End = time.Now()
		r4PreparedArchRememberWrites(t, obs, s, "the source's seed", seeded, sources, r4PreparedArchWatch{
			table: "architecture_sources", selectors: map[string]any{"project_key": r4PreparedArchTitleProject, "repo": r4PreparedArchTitleRepo}, columns: []string{"created_at"},
		})
		if name == "delivery-live" {
			r4PreparedSeedCauseFamily(t, s, githubreads.DeliveryReconcile)
		}
		if name == "null-digest" || name == "raw-digest" {
			var seedDigest *string
			if name == "raw-digest" {
				d := r4PreparedComponentDigest(engine.title, "\n"+r4PreparedArchTitleProse+"\n", engine.paths)
				seedDigest = &d
			}
			if _, err := s.Pool.Exec(context.Background(), `
				insert into component_facts (project_key, id, made_at, changed_at, digest)
				values ($1, 'engine', $2, $2, $3)`, r4PreparedArchTitleProject, r4PreparedArchSeedTime, seedDigest); err != nil {
				t.Fatalf("seed component_facts: %v", err)
			}
		}
		r4PreparedAwaitRankCutover(t, s)
		s.quiesce(t, role.Name+" before the first sync")
		lastEvent := r4PreparedLastEventID(t, s)
		answerEvents := map[string][]int64{}
		// A sync's import stamps component_facts in its own transaction (architecture's
		// recordComponentFacts), inside the request.
		facts := r4PreparedArchWatch{table: "component_facts", selectors: map[string]any{"project_key": r4PreparedArchTitleProject}, columns: []string{"made_at", "changed_at"}}
		factsBefore := r4PreparedArchCatalog(t, s, "component_facts")
		factsFound["sync-1"] = factsBefore
		firstSync := time.Now()
		if ans := r4PreparedObserveCall(t, obs, "sync-1", s, http.MethodPost, r4PreparedArchTitleSyncPath, r4PreparedArchTitleSyncPattern); ans.status != http.StatusOK {
			t.Fatalf("%s architecture title first sync status=%d code=%s", role.Name, ans.status, ans.code())
		}
		r4PreparedArchRememberWrites(t, obs, s, "sync-1", obs.Answers["sync-1"].Window, factsBefore, facts)
		if err := s.Pool.QueryRow(context.Background(), `select last_sync_at from architecture_sources where project_key=$1 and repo=$2`, r4PreparedArchTitleProject, r4PreparedArchTitleRepo).Scan(&firstSync); err != nil {
			t.Fatal(err)
		}
		var secondStep time.Time
		second := func(commit, treeSHA, engineYAML string) {
			gh.setRepo(r4PreparedArchTitleRepo, &r4PreparedArchRepo{commit: commit, treeSHA: treeSHA, files: r4PreparedArchTitleFiles(engineYAML)})
			secondStep = time.Now()
			factsBefore := r4PreparedArchCatalog(t, s, "component_facts")
			factsFound["sync-2"] = factsBefore
			if ans := r4PreparedObserveCall(t, obs, "sync-2", s, http.MethodPost, r4PreparedArchTitleSyncPath, r4PreparedArchTitleSyncPattern); ans.status != http.StatusOK {
				t.Errorf("%s architecture title second sync status=%d code=%s", role.Name, ans.status, ans.code())
			}
			r4PreparedArchRememberWrites(t, obs, s, "sync-2", obs.Answers["sync-2"].Window, factsBefore, facts)
			if err := s.Pool.QueryRow(context.Background(), `select last_sync_at from architecture_sources where project_key=$1 and repo=$2`, r4PreparedArchTitleProject, r4PreparedArchTitleRepo).Scan(&secondStep); err != nil {
				t.Fatal(err)
			}
		}
		switch name {
		case "reprojection":
			second(idRefGitHubRollbackCommit, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", `"R4ATNEW\rTITLE"`)
		case "cr-lf-equivalent":
			second(idRefGitHubRollbackCommit, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", `"R4ATTITLEA\nR4ATTITLEB"`)
		case "same-commit":
			second(idRefGitHubCommit, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "")
		case "same-tree":
			second(idRefGitHubRollbackCommit, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "")
		}
		var head string
		switch name {
		case "api-tree":
			r4PreparedObserveCall(t, obs, "tree v1", s, http.MethodGet, "/api/v1/projects/"+r4PreparedArchTitleProject+"/architecture", "/api/v1/projects/{key}/architecture")
			r4PreparedObserveCall(t, obs, "tree v2", s, http.MethodGet, "/api/v2/projects/"+r4PreparedArchTitleProject+"/architecture", "/api/v2/projects/{key}/architecture")
		case "delivery-live":
			answerEvents["delivery-issue"] = r4PreparedSeedDeliveryIssue(t, obs, s, mergedAt)
			r4PreparedObserveCall(t, obs, "timeline", s, http.MethodGet, "/api/v2/delivery/timeline", "/api/v2/delivery/timeline")
			r4PreparedObserveLiveTimeline(t, obs, s)
		case "reference-head":
			head = r4PreparedObserveReferenceHead(t, obs, s)
		}
		s.quiesce(t, role.Name+" after the syncs")
		r4PreparedObserveArchLog(obs, s)
		r4PreparedObserveArchModel(t, obs, s, lastEvent, firstSync, secondStep)
		r4PreparedEvidence(t, []string{"D22", "D38"}, fmt.Sprintf("role=%s case=%s events=%d", role.Name, name, len(obs.Tables["events"])), "head="+r4PreparedShape(head))
		if name == "exact-paths" && role.Name == roles.Head.Name {
			// The scan reads H's whole output, its shutdown included.
			s.stop(t)
			r4NativeAssertNoLeakOnH(t, "architecture-title/exact-paths/logs", nil, nil, strings.Split(s.Process.Output.String(), "\n"), r4PreparedArchTitlePathTokens(), nil)
		}
		return obs, head, answerEvents, factsFound
	}

	var wObs, bObs *r4Observation
	var bEvents map[string][]int64
	var wFacts, bFacts map[string]r4PreparedSourceCatalog
	if roles.Warning != nil {
		wObs, _, _, wFacts = run(*roles.Warning)
	}
	if roles.Base != nil {
		bObs, _, bEvents, bFacts = run(*roles.Base)
	}
	hObs, hHead, hEvents, _ := run(roles.Head)

	var engineRow, factsRow map[string]any
	for _, row := range hObs.Tables["components"] {
		if row.Key == "id=engine" {
			engineRow = row.Columns
		}
	}
	for _, row := range hObs.Tables["component_facts"] {
		if row.Key == "id=engine" {
			factsRow = row.Columns
		}
	}
	if engineRow == nil || factsRow == nil {
		t.Fatalf("architecture-title/%s: H projected no engine component or facts row", name)
	}
	var paths []string
	for _, p := range engineRow["paths"].([]any) {
		paths = append(paths, fmt.Sprint(p))
	}
	if !slices.Equal(paths, engine.paths) {
		t.Errorf("architecture-title/%s: the exact file, directory and glob selectors changed", name)
	}
	if name == "exact-paths" {
		r4PreparedCheckPathConsumers(t, paths)
	}
	if factsRow["digest_of_stored_fields"] != true {
		t.Errorf("architecture-title/%s: component_facts.digest is not the digest of the stored title, prose and paths", name)
	}
	if name == "reference-head" && (hHead == "" || !strings.HasPrefix(fmt.Sprint(engineRow["title"]), strings.TrimSuffix(hHead, "…"))) {
		t.Errorf("architecture-title/reference-head: the reference head is not derived from the stored title (%s)", r4PreparedShape(hHead))
	}
	if name == "same-commit" || name == "same-tree" {
		synced := 0
		for _, row := range hObs.Tables["events"] {
			if row.Columns["type"] == "architecture.synced" {
				synced++
			}
		}
		if synced != 1 {
			t.Errorf("architecture-title/%s: %d architecture.synced events, want only the first sync's", name, synced)
		}
	}
	if raw {
		var bTitle string
		for _, row := range bObs.Tables["components"] {
			if row.Key == "id=engine" {
				bTitle, _ = row.Columns["title"].(string)
			}
		}
		hTitle, _ := engineRow["title"].(string)
		r4RequireRaw(t, "architecture-title/"+name+": stored engine title", "P13-title", bTitle, hTitle)
	}
	if bObs == nil {
		if title, _ := engineRow["title"].(string); r4PreparedHoldsLoneCR(title) {
			t.Errorf("architecture-title/%s: P stored component title holds a raw lone CR", name)
		}
		if live, ok := hObs.Answers["live timeline"]; ok && r4PreparedJSONHoldsLoneCR(live.Body) {
			t.Errorf("architecture-title/%s: P live timeline frame holds a raw lone CR", name)
		}
	}

	// The head is compared with B, or in production mode, which runs no B, with W.
	left, leftFacts, recipientEvents := bObs, bFacts, bEvents
	if left == nil {
		left, leftFacts, recipientEvents = wObs, wFacts, hEvents
	}
	// The rehearsal head judges a change on B's raw digest, so B's facts rows stand as B left them.
	baseline := left
	if !raw {
		baseline = r4PreparedArchTitleView(name, left)
		if err := r4PreparedArchTitleWindowView(name, baseline, leftFacts); err != nil {
			t.Errorf("architecture-title/%s: %s's windows as H's contract expects them: %v", name, left.Role, err)
		}
	}
	var permitted []r4PermittedTransform
	for _, title := range r4PreparedArchTitleSources(baseline) {
		permitted = append(permitted, r4PreparedPermitCopies("P13-title", baseline, title)...)
	}
	var wToB r4ComparisonConfig
	if wObs != nil {
		wToB = r4PreparedArchTitleWToB(name, recipientEvents)
	}
	bToH := r4ComparisonConfig{Permitted: permitted, TablePermissions: r4PreparedArchTitleDigestPermissions(baseline, hObs)}
	if err := r4PreparedArchTitleDeclare(&bToH, baseline, hObs); err != nil {
		t.Errorf("architecture-title/%s: %s-to-H generated values do not pair: %v", name, left.Role, err)
	}
	if bObs == nil {
		r4PreparedCompareWitnessed(t, "architecture-title/"+name, baseline, nil, nil, hObs, wToB, bToH)
		return
	}
	if wObs != nil {
		if err := r4PreparedArchTitleDeclare(&wToB, wObs, bObs); err != nil {
			t.Errorf("architecture-title/%s: W-to-B generated values do not pair: %v", name, err)
		}
	}
	r4PreparedCompareWitnessedFor(t, h, "architecture-title/"+name, wObs, bObs, baseline, hObs, wToB, bToH)
}

// r4PreparedArchTitleWToB is case name's W-to-B list configuration: each sync's write_recipients
// follow its prediction (r4PreparedArchTitlePredictions), and the delivery issue's create, which no
// window holds, names, by answer, the issue.created events created holds and nobody
// (r4PreparedSeedDeliveryIssue).
func r4PreparedArchTitleWToB(name string, created map[string][]int64) r4ComparisonConfig {
	recipients := map[string]expectedWriteRecipients{}
	for answer, ids := range created {
		recipients[answer] = expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: ids}
	}
	return r4WithWToB(r4ComparisonConfig{}, func(c *identifierWToBObservationCase) {
		c.Fixture.AnswerRecipients = recipients
		c.Fixture.Predicted = r4PreparedArchTitlePredictions(name)
	})
}

// r4PreparedArchTitlePredictions is, by sync answer, the write_recipients case name's syncs make B
// name. The first sync imports the source and appends one architecture.synced event; a second sync
// appends another where it brings a tree the import has not seen (reprojection, cr-lf-equivalent),
// and none where the commit or the tree is the one already imported (same-commit, same-tree). A
// project's event reaches no session.
func r4PreparedArchTitlePredictions(name string) map[string]identifierWToBPrediction {
	synced := wtobPredictEvents(wtobPredictedEventOf("architecture.synced"))
	predicted := map[string]identifierWToBPrediction{"sync-1": synced}
	switch name {
	case "reprojection", "cr-lf-equivalent":
		predicted["sync-2"] = synced
	case "same-commit", "same-tree":
		predicted["sync-2"] = wtobPredictNoEvent()
	}
	return predicted
}

func r4PreparedArchTitleDeclare(cfg *r4ComparisonConfig, left, right *r4Observation) error {
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	commentOf := func(obs *r4Observation) string {
		rows := obs.Tables["reference_comment|comments"]
		if len(rows) != 1 {
			return ""
		}
		id, _ := rows[0].Columns["id"].(string)
		return id
	}
	if leftComment, rightComment := commentOf(left), commentOf(right); leftComment != "" && rightComment != "" && leftComment != rightComment {
		lb, lerr := decodeStrictJSON(left.Answers["references"].Body)
		rb, rerr := decodeStrictJSON(right.Answers["references"].Body)
		if lerr == nil && rerr == nil {
			answerCfg := cfg.AnswerConfigs["references"]
			if answerCfg.IDPaths == nil {
				answerCfg.IDPaths = map[string]string{}
			}
			var walk func(path string, l, r any) error
			walk = func(path string, l, r any) error {
				switch lv := l.(type) {
				case string:
					rv, ok := r.(string)
					if !ok || !strings.Contains(lv, leftComment) || rv != strings.ReplaceAll(lv, leftComment, rightComment) {
						return nil
					}
					answerCfg.IDPaths[path] = "stored reference comment id"
					return cfg.IDBinder.BindPair(lv, rv, "stored reference comment id")
				case map[string]any:
					rv, _ := r.(map[string]any)
					for key, member := range lv {
						if err := walk(path+"."+key, member, rv[key]); err != nil {
							return err
						}
					}
				case []any:
					rv, _ := r.([]any)
					for index := range min(len(lv), len(rv)) {
						if err := walk(fmt.Sprintf("%s[%d]", path, index), lv[index], rv[index]); err != nil {
							return err
						}
					}
				}
				return nil
			}
			if err := walk("$", lb, rb); err != nil {
				return err
			}
			cfg.AnswerConfigs["references"] = answerCfg
		}
	}
	return nil
}

func r4PreparedCheckPathConsumers(t *testing.T, paths []string) {
	t.Helper()
	var note strings.Builder
	note.WriteString("---\ntitle: Selector\nparent: dispatch-server\npaths:\n")
	for _, selector := range paths {
		encoded, err := json.Marshal(selector)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&note, "  - %s\n", encoded)
	}
	note.WriteString("---\nExact selectors.\n")
	repo := fstest.MapFS{
		".dispatch/architecture/dispatch-server.md":   {Data: []byte("---\ntitle: Server\n---\nServer.\n")},
		".dispatch/architecture/dispatch-selector.md": {Data: []byte(note.String())},
		"pkg/R4ATEXACTA\rR4ATEXACTB.go":               {Data: []byte("package selected\n")},
		"pkg/R4ATDIRA\rR4ATDIRB/owned.go":             {Data: []byte("package selected\n")},
		"pkg/R4ATGLOBA\rR4ATGLOBBselected.go":         {Data: []byte("package selected\n")},
	}
	model, err := tables.ReadModules(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, example := range []struct {
		path string
		want string
	}{
		{"pkg/R4ATEXACTA\rR4ATEXACTB.go", "selector"},
		{"pkg/R4ATDIRA\rR4ATDIRB/owned.go", "selector"},
		{"pkg/R4ATGLOBA\rR4ATGLOBBselected.go", "selector"},
		{"pkg/R4ATEXACTA\nR4ATEXACTB.go", ""},
		{"pkg/R4ATDIRA\nR4ATDIRB/owned.go", ""},
		{"pkg/R4ATGLOBA\nR4ATGLOBBselected.go", ""},
		{"pkg/R4ATDIRA\rR4ATDIRB-near/owned.go", ""},
	} {
		got, err := model.ModuleOf(example.path)
		if err != nil || got != example.want {
			t.Errorf("exact path consumer: path_sha256=%s module=%q want=%q err=%v", r4PreparedDigest(example.path), got, example.want, err)
		}
	}
	if _, err := model.ModuleOf("../outside.go"); err == nil {
		t.Error("path consumer accepted a non-repository-relative path")
	}
}

// TestIdentifierR4ArchitectureTitleComparesEachFetch holds architecture-title's windows to every
// GitHub call each program's process made in them: each stack's GitHub front logs the calls the
// case's stand-in answers (r4StartGitHubFront), so B's and H's windows compare their fetches call
// by call, and one tree fetch more on one side fails.
func TestIdentifierR4ArchitectureTitleComparesEachFetch(t *testing.T) {
	capturing := idRefEffectCapture.Load()
	idRefEffectCapture.Store(true)
	t.Cleanup(func() { idRefEffectCapture.Store(capturing) })
	const treeSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	gh := r4PreparedNewArchGitHub(t)
	gh.setRepo(r4PreparedArchTitleRepo, &r4PreparedArchRepo{commit: idRefGitHubCommit, treeSHA: treeSHA, files: r4PreparedArchTitleFiles("")})
	client := &http.Client{Timeout: 10 * time.Second}
	window := func(fetches int) r4Observation {
		probes := &identifierExternalProbes{}
		front := r4StartGitHubFront(t, probes, gh.server.URL)
		before := identifierEffectSnapshot{Probes: map[string]int64{}, Calls: captureIdentifierProbeCalls(probes), At: time.Now()}
		for range fetches {
			resp, err := client.Get(front + "/repos/" + r4PreparedArchTitleRepo + "/git/trees/" + treeSHA + "?recursive=1")
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("tree fetch through the front: status=%d err=%v", resp.StatusCode, err)
			}
		}
		r4PreparedPoll(t, "the GitHub front logging each fetch", 10*time.Second, func() (string, bool) {
			logged := len(probes.GitHubCalls())
			return fmt.Sprintf("logged=%d", logged), logged == fetches
		})
		after := identifierEffectSnapshot{Probes: map[string]int64{}, Calls: captureIdentifierProbeCalls(probes), At: time.Now()}
		endpoint, err := url.Parse(front)
		if err != nil {
			t.Fatal(err)
		}
		delta := &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{}, Window: identifierTimeWindow{Start: before.At}}
		if err := r4WindowFronts(delta, before, after, map[string]string{"github": endpoint.Host}, &identifierEffectConfig{}); err != nil {
			t.Fatal(err)
		}
		var obs r4Observation
		r4ObserveWindow(&obs, "sync-1", delta)
		return obs
	}
	b := window(1)
	if res := compareR4BToH(b, window(1), r4ComparisonConfig{}); !res.Equal {
		t.Fatalf("one tree fetch on each side: %s", strings.Join(res.Differences, "; "))
	}
	res := compareR4BToH(b, window(2), r4ComparisonConfig{})
	if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "effect:github-calls-right[1]") }) {
		t.Fatalf("one tree fetch more on H: equal=%t differences=%s", res.Equal, strings.Join(res.Differences, "; "))
	}
}

// TestPreparedArchTitleSyncsReachTheListWithTheirRequest holds the architecture-title case's syncs
// to reach the compatibility list with the request each was sent as (r4PreparedObserveCallAnswer):
// the personal person's POST on the source's sync route. The list then places a sync whose B answer
// appends write_recipients in the keyed-answer table's object row and gives it WB-1, judged by the
// case's own prediction (r4PreparedArchTitlePredictions) bound to the architecture.synced row each
// sync's window appended; a sync kept without its request has no method, so no shape and no WB-1.
func TestPreparedArchTitleSyncsReachTheListWithTheirRequest(t *testing.T) {
	t.Parallel()
	stack := &r4PreparedStack{identifierRoleStack: &identifierRoleStack{Process: &dispatchProcess{port: 1}}}
	syncs := []string{"sync-1", "sync-2"}
	const synced = `"project":"R4AT","repo":"acme/arch-title","status":"synced"`
	observe := func(role, body string, side int) *r4Observation {
		obs := r4PreparedNewObservation(role)
		for index, name := range syncs {
			ans := httpAnswer{status: http.StatusOK, header: http.Header{"Content-Type": {"application/json"}}, body: []byte(strings.ReplaceAll(body, "EVENT", strconv.Itoa(index+1)))}
			r4PreparedObserveCallAnswer(obs, name, stack, http.MethodPost, r4PreparedArchTitleSyncPath, r4PreparedArchTitleSyncPattern, ans, identifierTimeWindow{}, nil, nil)
			r4ObserveWindow(obs, name, wtobTestDelta(side, map[string][]r4TableRow{"events": {wtobTestEvent(int64(index+1), "architecture.synced", nil)}}, nil))
		}
		return obs
	}
	w := observe("W", "{"+synced+"}\n", 0)
	b := observe("B", "{"+synced+`,"write_recipients":{"known":true,"items":[],"event_ids":[EVENT]}}`+"\n", 1)
	listCase := func(w, b *r4Observation) identifierWToBObservationCase {
		cfg := r4WToBForCase("architecture-title/reprojection", r4PreparedArchTitleWToB("reprojection", nil))
		cfg.Mode = compareWToB
		return identifierWToBObservationCaseOf(cfg, *w, *b)
	}
	// listed reports the answer's keyed-answer table row and whether the list gives it WB-1.
	listed := func(t *testing.T, c identifierWToBObservationCase, name string) (identifierWToBCase, bool) {
		t.Helper()
		answer, ok := identifierWToBObservationAnswer(c, name)
		if !ok {
			t.Fatalf("%s: the list finds the answer on only one side", name)
		}
		if err := identifierWToBClassify(&answer); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		rules, errs := identifierWToBObservationRulesFor(c)
		for _, err := range errs {
			t.Errorf("%s: %s", name, err)
		}
		return answer, slices.ContainsFunc(rules.Answers[name].Answer, func(rule identifierCompatibilityRule) bool { return rule.ID == "WB-1" })
	}
	c, bare := listCase(w, b), listCase(r4PreparedWithoutSent(w), r4PreparedWithoutSent(b))
	for _, name := range syncs {
		answer, wb1 := listed(t, c, name)
		if r := answer.Request; r.Method != http.MethodPost || r.Pattern != r4PreparedArchTitleSyncPattern || r.Path != r4PreparedArchTitleSyncPath || r.Credential != credPersonalPerson {
			t.Errorf("%s reaches the list as %+v, not as the personal person's sync it was sent as", name, r)
		}
		if answer.Shape != wtobShapeObject || !wb1 {
			t.Errorf("%s: shape %v, WB-1 %t; want the object row and WB-1", name, answer.Shape, wb1)
		}
		if answer, wb1 := listed(t, bare, name); answer.Shape != wtobShapeNone || wb1 {
			t.Errorf("%s kept without its request: shape %v, WB-1 %t; want no shape and no WB-1", name, answer.Shape, wb1)
		}
	}
}
