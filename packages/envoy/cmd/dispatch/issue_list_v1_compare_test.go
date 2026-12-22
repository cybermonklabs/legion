package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The variables TestEveryChangedV1IssueListFormAnswersTheBaseBytes reads. v1CompareBaseServerEnv
// names an envoy-dispatch built at the base commit, the variable the filters test reads too; this
// file names it itself, so that it builds in a tree of the base commit, beside a copy of
// issuelistseed/, where its base verdict is read. v1CompareCorpusEnv picks the corpus the matrix
// and the refused rows are read over: production, the default, or access-tree, the issue pod's
// stand-in, since a corpus at production's sizes is built in a Job and never in the issue pod.
// v1CompareScaleEnv, set to 1, adds the unpaged listings of Scale(7558) and Scale(75580), which the
// Job's v1-same mode turns on (packages/envoy/loadtest/job/issue-list-run.sh).
const (
	v1CompareBaseServerEnv = "DISPATCH_BASE_SERVER"
	v1CompareCorpusEnv     = "ISSUE_LIST_V1_CORPUS"
	v1CompareScaleEnv      = "ISSUE_LIST_V1_SCALE"
)

// v1CompareStreamBlock is how many rows each fetch of the head's streamed listing reads, the
// stream's default block (api's defaultIssueStreamBlockSize), which no setting changes: a refused
// row at this place or later in the listing's order comes after the stream's first write.
const v1CompareStreamBlock = 500

// v1CompareSigningKey is the DISPATCH_SIGNING_KEY both builds carry: a process whose key a live
// peer does not share refuses to start (processes.Register).
const v1CompareSigningKey = "issue-list-v1-compare-signing-key"

// v1CompareCut is the fixed cut each case is read at beside the present: 150 days after the
// corpus's first issue (issuelistseed.Epoch), when five in six of its issues are made and many of
// them closed.
var v1CompareCut = issuelistseed.Epoch.Add(150 * 24 * time.Hour).UTC().Format(time.RFC3339)

// v1CompareCase is one form of GET /api/v1/issues the comparison reads: its name, which says
// where a corpus holds no row of the size the case names and the case reads the nearest it holds;
// its query, without as_of, since each case is read at the present and at v1CompareCut; and
// whether it is read while the roster's listener is down.
type v1CompareCase struct {
	name       string
	query      string
	rosterDown bool
}

// v1CompareRead is one read sent to both builds: its name (a case's names the case, the moment, the
// trees header and the encoding), its path and query, whether it sends `Dispatch-Trees: 1`,
// whether it asks for gzip, where it otherwise asks for identity, the login it reads as where it is
// not the reader's, and the tag it names in If-None-Match, if any.
type v1CompareRead struct {
	name        string
	path        string
	trees, gzip bool
	login       string
	ifNoneMatch string
}

// reads are the case's eight reads: at the present and at v1CompareCut, each without and with
// `Dispatch-Trees: 1`, each in identity and in gzip.
func (c v1CompareCase) reads() []v1CompareRead {
	return c.readsAt("", v1CompareCut)
}

// readsAt are the case's reads at each of cuts, "" for the present: each without and with
// `Dispatch-Trees: 1`, each in identity and in gzip.
func (c v1CompareCase) readsAt(cuts ...string) []v1CompareRead {
	var reads []v1CompareRead
	for _, cut := range cuts {
		query, when := c.query, "at the present"
		if cut != "" {
			query = strings.TrimPrefix(query+"&as_of="+url.QueryEscape(cut), "&")
			when = "at " + cut
		}
		path := "/api/v1/issues"
		if query != "" {
			path += "?" + query
		}
		for _, trees := range []bool{false, true} {
			for _, gzipped := range []bool{false, true} {
				header, encoding := "without Dispatch-Trees", "identity"
				if trees {
					header = "with Dispatch-Trees: 1"
				}
				if gzipped {
					encoding = "gzip"
				}
				reads = append(reads, v1CompareRead{
					name: c.name + " (" + when + ", " + header + ", " + encoding + ")",
					path: path, trees: trees, gzip: gzipped,
				})
			}
		}
	}
	return reads
}

// v1Query writes pairs, key then value, as a query, each value escaped.
func v1Query(pairs ...string) string {
	parts := make([]string, 0, len(pairs)/2)
	for index := 0; index+1 < len(pairs); index += 2 {
		parts = append(parts, pairs[index]+"="+url.QueryEscape(pairs[index+1]))
	}
	return strings.Join(parts, "&")
}

// v1Moment writes a stored time as a query value, to its microsecond, so a bound on it is that
// boundary exactly.
func v1Moment(moment time.Time) string { return moment.UTC().Format(time.RFC3339Nano) }

// v1Fixture is what the matrix reads besides the corpus Seed answered, read from the seeded
// database: how many issues the corpus holds; the two labels the most issues carry; an
// updated_at in the middle of the issues' and two closed_at at a third and two thirds of the
// closed issues', the boundary times of the time filters; the issue whose children are the most
// open issues with no route among them; and the session ids the issues' `session:` routes name.
type v1Fixture struct {
	corpus                  issuelistseed.Corpus
	issues                  int
	labels                  []string
	updatedAt               time.Time
	closedEarly, closedLate time.Time
	quietParent             string
	quietOpen               int
	sessionRoutes           []string
	priorityAfter           string
}

// readV1Fixture reads the fixture of corpus from database, and fails t where the corpus holds no
// open routed issue, which the rows of the roster that is down need.
func readV1Fixture(t *testing.T, database *store.Store, corpus issuelistseed.Corpus) v1Fixture {
	t.Helper()
	ctx := context.Background()
	f := v1Fixture{corpus: corpus}
	var routedOpen int
	if err := database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where route is not null and closed_at is null) from issues
	`).Scan(&f.issues, &routedOpen); err != nil {
		t.Fatalf("count the corpus's issues: %v", err)
	}
	if routedOpen == 0 {
		t.Fatalf("the corpus %s holds no open issue with a route, so no judged route_status read with the roster down meets the base's 503", corpus.Profile)
	}
	labels, err := database.Pool.Query(ctx, `
		select label from issues, unnest(labels) as label group by label order by count(*) desc, label limit 2
	`)
	if err != nil {
		t.Fatalf("read the corpus's labels: %v", err)
	}
	for labels.Next() {
		var label string
		if err := labels.Scan(&label); err != nil {
			t.Fatalf("scan a label: %v", err)
		}
		f.labels = append(f.labels, label)
	}
	if err := labels.Err(); err != nil {
		t.Fatalf("read the corpus's labels: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		select updated_at from issues order by updated_at, key offset (select count(*) / 2 from issues) limit 1
	`).Scan(&f.updatedAt); err != nil {
		t.Fatalf("read the middle updated_at: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		with closed as (
			select closed_at, row_number() over (order by closed_at, key) as place, count(*) over () as closed
			from issues where closed_at is not null
		)
		select (select closed_at from closed where place = greatest(closed / 3, 1)),
		       (select closed_at from closed where place = greatest(2 * closed / 3, 1))
		from closed limit 1
	`).Scan(&f.closedEarly, &f.closedLate); err != nil {
		t.Fatalf("read two closed_at: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		select parent_key, count(*) filter (where closed_at is null) from issues
		where parent_key is not null
		group by parent_key
		having count(*) filter (where route is not null) = 0 and count(*) filter (where closed_at is null) > 0
		order by 2 desc, 1 limit 1
	`).Scan(&f.quietParent, &f.quietOpen); err != nil {
		t.Fatalf("read an issue whose open children carry no route: %v", err)
	}
	f.sessionRoutes = v1SessionRoutes(t, database)
	return f
}

// v1SessionRoutes are the session ids the issues' `session:` routes name, in their order.
func v1SessionRoutes(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select distinct substr(route, length('session:') + 1) from issues where route like 'session:%' order by 1
	`)
	if err != nil {
		t.Fatalf("read the sessions the routes name: %v", err)
	}
	defer rows.Close()
	var sessions []string
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			t.Fatalf("scan a session a route names: %v", err)
		}
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the sessions the routes name: %v", err)
	}
	return sessions
}

// v1NearestProject is the project of projects whose size is nearest size, the first on a tie.
func v1NearestProject(projects []issuelistseed.ProjectSize, size int) issuelistseed.ProjectSize {
	distance := func(p issuelistseed.ProjectSize) int { return max(p.Issues-size, size-p.Issues) }
	var nearest issuelistseed.ProjectSize
	for index, p := range projects {
		if index == 0 || distance(p) < distance(nearest) {
			nearest = p
		}
	}
	return nearest
}

// v1Pick answers the first of choices, pairs of a key and what it is, whose key the corpus holds,
// and the last pair where it holds none of them.
func v1Pick(choices ...string) (key, what string) {
	for index := 0; index+1 < len(choices); index += 2 {
		key, what = choices[index], choices[index+1]
		if key != "" {
			return key, what
		}
	}
	return key, what
}

// v1CompareMatrix is c-v1-same's matrix over f: each project size, every issue across projects,
// parent, status repeated, label repeated, the priority levels and none, advances named, none and
// any with own, open, moved, pinned and each route_status with the roster up; each judged
// route_status with the roster down over a list with a routed issue (the base's 503) and over one
// with none (the base's 200 and []), and route_status=unknown with it down; updated_since,
// closed_since and closed_before on boundary times; pages at the first, a middle, the last and
// a past-end offset; and priority cursor pages with their refusals on other forms and at a cut.
// With no limit, offset or after, the present streams unless it judges route_status or serves one
// priority's stored order. Where the corpus lacks the named size, the case names its substitute.
func v1CompareMatrix(f v1Fixture) []v1CompareCase {
	c := f.corpus
	var cases []v1CompareCase
	add := func(name, query string) { cases = append(cases, v1CompareCase{name: name, query: query}) }
	down := func(name, query string) {
		cases = append(cases, v1CompareCase{name: name, query: query, rosterDown: true})
	}

	add("every issue, across projects", "")
	for _, size := range []int{7558, 2243, 108, 49, 1, 0} {
		project := v1NearestProject(c.Projects, size)
		name := fmt.Sprintf("project of %d issues", size)
		if project.Issues != size {
			name += fmt.Sprintf(", here the nearest the corpus holds, %s of %d", project.Key, project.Issues)
		}
		add(name, v1Query("project", project.Key))
	}
	add("a project that does not exist", v1Query("project", "NOPE"))
	add("open, across projects", v1Query("open", "true"))
	add("open, in the largest project", v1Query("project", c.LargestProject, "open", "true"))

	root, rootIs := v1Pick(c.Subtree869, "the root of the 869-issue subtree",
		c.Root, "the root of the corpus's tree, the nearest it holds to the 869-issue subtree")
	add("parent: "+rootIs, v1Query("parent", root))
	twenty, twentyIs := v1Pick(c.ParentOf20, "an issue of 20 children",
		c.ThreeBelowRoot, "an issue 3 levels below its root, the nearest the corpus holds to one of 20 children")
	add("parent: "+twentyIs, v1Query("parent", twenty))
	add("parent: a leaf, which has no child", v1Query("parent", c.Leaf))

	add("status repeated: todo and in_progress", v1Query("status", "todo", "status", "in_progress"))
	add("status repeated: triage, icebox and backlog", v1Query("status", "triage", "status", "icebox", "status", "backlog"))
	add("status: done, in the largest project", v1Query("project", c.LargestProject, "status", "done"))
	add("status: a blank value, which is every status", v1Query("status", ""))
	add("status: a value no issue stands in, which matches none", v1Query("status", "nope"))

	labels := append(slices.Clone(f.labels), "bug", "perf")
	add("label repeated: the two labels the most issues carry", v1Query("label", labels[0], "label", labels[1]))
	add("label: the label the most issues carry", v1Query("label", labels[0]))
	add("label: that label in capitals", v1Query("label", strings.ToUpper(labels[0])))

	add("priority 0", v1Query("priority", "0"))
	add("priority repeated: 1 and 2", v1Query("priority", "1", "priority", "2"))
	add("priority 3", v1Query("priority", "3"))
	add("priority none", v1Query("priority", "none"))
	add("priority repeated: 0 and none", v1Query("priority", "0", "priority", "none"))

	// An id no priority carries matches no issue rather than refusing, which is what a corpus with
	// fewer priorities than a case names reads.
	const noPriority = "00000000-0000-4000-8000-000000000000"
	priorities := []string{noPriority, noPriority}
	for index := range min(len(c.Priorities), 2) {
		priorities[index] = c.Priorities[index].ID
	}
	openList, openListIs := v1Pick(c.OpenListPriority, "the priority whose open list holds 100 to 600 issues",
		priorities[0], "the largest priority, since the corpus has none whose open list holds 100 to 600 issues")
	add("advances the largest priority", v1Query("advances", priorities[0]))
	add("advances repeated: the two largest priorities", v1Query("advances", priorities[0], "advances", priorities[1]))
	add("advances "+openListIs+", open", v1Query("advances", openList, "open", "true"))
	add("priority page: the first two issues", v1Query("advances", priorities[0], "limit", "2"))
	add("priority page: after the first two issues", v1Query("advances", priorities[0], "limit", "2", "after", f.priorityAfter))
	add("priority page: after alone uses the default limit", v1Query("advances", priorities[0], "after", f.priorityAfter))
	add("priority page: open after the first two issues", v1Query("advances", priorities[0], "open", "true", "limit", "2", "after", f.priorityAfter))
	add("after refused without a priority", v1Query("after", f.priorityAfter))
	add("after refused beside project", v1Query("advances", priorities[0], "project", c.LargestProject, "after", f.priorityAfter))
	add("after refused beside two priorities", v1Query("advances", priorities[0], "advances", priorities[1], "after", f.priorityAfter))
	add("after refused beside an offset", v1Query("advances", priorities[0], "offset", "1", "after", f.priorityAfter))
	add("after refused when malformed", v1Query("advances", priorities[0], "after", "not-a-cursor"))
	add("after refused when repeated", v1Query("advances", priorities[0], "after", f.priorityAfter, "after", f.priorityAfter))
	add("advances none", v1Query("advances", "none"))
	add("advances any", v1Query("advances", "any"))
	add("advances any and own over backlog and icebox, the second fault of GET /api/v1/priorities",
		v1Query("advances", "any", "own", "true", "status", "backlog", "status", "icebox"))
	add("advances the largest priority, own", v1Query("advances", priorities[0], "own", "true"))
	add("own without advances, which filters nothing", v1Query("own", "true"))

	add("moved, over backlog and icebox", v1Query("moved", "true", "status", "backlog", "status", "icebox"))
	add("moved, across projects", v1Query("moved", "true"))
	add("pinned, the caller's pins", v1Query("pinned", "true"))
	for _, status := range []string{"live", "holder_unresponsive", "no_holder", "unknown"} {
		add("route_status "+status+", the roster up", v1Query("route_status", status))
	}

	add("updated_since an issue's updated_at, the boundary", v1Query("updated_since", v1Moment(f.updatedAt)))
	add("updated_since a nanosecond after it, which rounds up to the next microsecond",
		v1Query("updated_since", v1Moment(f.updatedAt.Add(time.Nanosecond))))
	add("updated_since after every update, which matches none", v1Query("updated_since", v1Moment(c.AfterEveryUpdate)))
	add("closed_since an issue's closed_at, the boundary", v1Query("closed_since", v1Moment(f.closedEarly)))
	add("closed_before an issue's closed_at, the boundary", v1Query("closed_before", v1Moment(f.closedEarly)))
	add("closed_before a nanosecond after it, which rounds up to the next microsecond",
		v1Query("closed_before", v1Moment(f.closedEarly.Add(time.Nanosecond))))
	add("closed_since and closed_before, the window between two closed_at",
		v1Query("closed_since", v1Moment(f.closedEarly), "closed_before", v1Moment(f.closedLate)))

	const page = 50
	add("page: the first 50", v1Query("limit", strconv.Itoa(page)))
	add("page: a middle page of 50", v1Query("limit", strconv.Itoa(page), "offset", strconv.Itoa(f.issues/2/page*page)))
	add("page: the last page of 50", v1Query("limit", strconv.Itoa(page), "offset", strconv.Itoa(max(f.issues-1, 0)/page*page)))
	add("page: past the end", v1Query("limit", strconv.Itoa(page), "offset", strconv.Itoa(f.issues+page)))
	add("page: offset alone, at the default limit", v1Query("offset", strconv.Itoa(page)))
	add("page: the second page of 250, the largest limit, in the largest project",
		v1Query("project", c.LargestProject, "limit", "250", "offset", "250"))
	add("page: the second page of 20 of todo in the largest project",
		v1Query("project", c.LargestProject, "status", "todo", "limit", "20", "offset", "20"))
	add("page: route_status no_holder, cut after the roster's read", v1Query("route_status", "no_holder", "limit", "2", "offset", "1"))

	add("order rank, across projects", v1Query("order", "rank"))
	add("order rank: the second page of 50 in the largest project",
		v1Query("project", c.LargestProject, "order", "rank", "limit", strconv.Itoa(page), "offset", strconv.Itoa(page)))
	add("order status, the default named", v1Query("order", "status"))
	add("order: a value it does not take", v1Query("order", "nope"))

	quiet := fmt.Sprintf("the children of %s, %d open issues and none routed", f.quietParent, f.quietOpen)
	for _, status := range []string{"live", "holder_unresponsive", "no_holder"} {
		down("route_status "+status+", the roster down, over a list with a routed issue", v1Query("route_status", status))
		down("route_status "+status+", the roster down, over "+quiet, v1Query("route_status", status, "parent", f.quietParent))
	}
	down("route_status unknown, the roster down", v1Query("route_status", "unknown"))
	down("page: route_status live, the roster down, over a list with a routed issue", v1Query("route_status", "live", "limit", "5"))
	return cases
}

// v1Roster is the Envoy listener both builds read the route roster from (ENVOY_URL), as the
// processes the multiprocess tests start read startFakeListener's: an httptest server that answers
// GET /v1/sessions with one fixed list, so every read of either build judges each route the same
// way, whichever of them fetched the stored roster. Its list holds a live session that holds the
// role implementer, which every `role:implementer` route names, and of the sessions the issues'
// `session:` routes name the first third live and the second third unresponsive; the last third is
// absent, so those routes have no holder. Down, it drops every connection unanswered, as a
// listener that is not there: the roster is then unanswered on both builds once its stored answer
// is older than its five seconds.
type v1Roster struct {
	server   *httptest.Server
	sessions []byte
	down     atomic.Bool
}

// startV1Roster serves the roster for the sessions sessionRoutes names until t ends.
func startV1Roster(t *testing.T, sessionRoutes []string) *v1Roster {
	t.Helper()
	type session struct {
		SessionID    string   `json:"session_id"`
		Title        string   `json:"title"`
		Roles        []string `json:"roles"`
		Capabilities []string `json:"capabilities"`
		State        string   `json:"state"`
	}
	sessions := []session{{SessionID: issuelistseed.ID("roster", 0), Title: "The implementer", Roles: []string{"implementer"}, Capabilities: []string{}, State: "live"}}
	third := len(sessionRoutes) / 3
	for index, id := range sessionRoutes[:2*third] {
		state := "live"
		if index >= third {
			state = "unresponsive"
		}
		sessions = append(sessions, session{SessionID: id, Title: "Session " + id, Roles: []string{}, Capabilities: []string{}, State: state})
	}
	encoded, err := json.Marshal(sessions)
	if err != nil {
		t.Fatalf("encode the roster: %v", err)
	}
	roster := &v1Roster{sessions: encoded}
	roster.server = httptest.NewServer(http.HandlerFunc(roster.serve))
	t.Cleanup(roster.server.Close)
	return roster
}

func (r *v1Roster) serve(w http.ResponseWriter, request *http.Request) {
	if r.down.Load() {
		if connection, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = connection.Close()
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if request.Method == http.MethodGet && request.URL.Path == "/v1/sessions" {
		_, _ = w.Write(r.sessions)
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"this listener answers GET /v1/sessions alone"}` + "\n"))
}

// v1Answer is one answer a build gave a read: its status; its headers; its body, decoded where it
// came in gzip; whether it came in gzip; the User-Agent the read sent, which names its request line
// in the server's log; and, where the body ended before its end, why, which is a body cut early, or
// one that does not decode.
type v1Answer struct {
	status  int
	header  http.Header
	body    []byte
	gzipped bool
	agent   string
	cut     error
}

// v1Reader sends the comparison's reads as login, where a read names no login of its own, on a
// transport of its own, so no test server's close beside it closes a connection it reuses, and with
// compression off, so each read asks for the encoding it names and its answer is read as it came.
type v1Reader struct {
	client *http.Client
	login  string
	agents atomic.Int64
}

func newV1Reader(t *testing.T, login string) *v1Reader {
	transport := &http.Transport{DisableCompression: true}
	t.Cleanup(transport.CloseIdleConnections)
	return &v1Reader{client: &http.Client{Transport: transport}, login: login}
}

// read sends read to p and answers what it answered. Each read sends a User-Agent of its own.
func (r *v1Reader) read(t *testing.T, p *dispatchProcess, read v1CompareRead) v1Answer {
	t.Helper()
	answer := v1Answer{agent: "v1-compare/" + strconv.FormatInt(r.agents.Add(1), 10)}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, p.url(read.path), nil)
	if err != nil {
		t.Fatalf("%s: %v", read.name, err)
	}
	login := r.login
	if read.login != "" {
		login = read.login
	}
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set("User-Agent", answer.agent)
	request.Header.Set("Accept-Encoding", "identity")
	if read.gzip {
		request.Header.Set("Accept-Encoding", "gzip")
	}
	if read.trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	if read.ifNoneMatch != "" {
		request.Header.Set("If-None-Match", read.ifNoneMatch)
	}
	response, err := r.client.Do(request)
	if err != nil {
		t.Fatalf("%s: GET %s as %s: %v", read.name, read.path, login, err)
	}
	defer func() { _ = response.Body.Close() }()
	answer.status, answer.header = response.StatusCode, response.Header
	answer.body, answer.cut = io.ReadAll(response.Body)
	answer.gzipped = response.Header.Get("Content-Encoding") == "gzip"
	if !answer.gzipped {
		return answer
	}
	decoder, err := gzip.NewReader(bytes.NewReader(answer.body))
	if err != nil {
		answer.body, answer.cut = nil, errors.Join(answer.cut, fmt.Errorf("decode gzip: %w", err))
		return answer
	}
	decoded, err := io.ReadAll(decoder)
	answer.body = decoded
	if err != nil {
		answer.cut = errors.Join(answer.cut, fmt.Errorf("decode gzip: %w", err))
	}
	return answer
}

// v1AnswerHeaders are the headers that carry an answer, which a comparison requires the same in
// both builds' answers: the media type and the encoding, the tag and what a cache may do with it,
// what the answer varies on, the successor Link, Deprecation and Sunset every /api/v1 answer
// carries, and the cut an as_of read answers at with the members it leaves out.
var v1AnswerHeaders = []string{
	"Content-Type", "Content-Encoding", "ETag", "Cache-Control", "Vary", "Link", "Deprecation", "Sunset",
	"Dispatch-As-Of", "Dispatch-As-Of-Absent",
}

// v1Comparison is one read from both builds.
type v1Comparison struct {
	read       v1CompareRead
	head, base v1Answer
}

// completed is whether both builds' bodies came whole.
func (c v1Comparison) completed() bool { return c.head.cut == nil && c.base.cut == nil }

// difference names the read and says how the two answers differ: a body that ended early, two
// statuses, one of v1AnswerHeaders, or the first byte at which the bodies differ, with the bytes
// around it in each; "" where both builds answered whole bodies of the same status, the same
// v1AnswerHeaders and the same bytes.
func (c v1Comparison) difference() string {
	clip := func(body []byte, at int) string {
		return strconv.Quote(string(body[max(at-60, 0):min(at+60, len(body))]))
	}
	switch {
	case !c.completed():
		return fmt.Sprintf("%s: a body ended early: the head's %d after %d bytes (%v), the base's %d after %d bytes (%v)",
			c.read.name, c.head.status, len(c.head.body), c.head.cut, c.base.status, len(c.base.body), c.base.cut)
	case c.head.status != c.base.status:
		return fmt.Sprintf("%s: the head answered %d and the base %d: head %s, base %s",
			c.read.name, c.head.status, c.base.status, clip(c.head.body, 0), clip(c.base.body, 0))
	}
	for _, name := range v1AnswerHeaders {
		if inHead, inBase := strings.Join(c.head.header.Values(name), ", "), strings.Join(c.base.header.Values(name), ", "); inHead != inBase {
			return fmt.Sprintf("%s: %s: the head sent %q and the base %q", c.read.name, name, inHead, inBase)
		}
	}
	if bytes.Equal(c.head.body, c.base.body) {
		return ""
	}
	at := 0
	for at < min(len(c.head.body), len(c.base.body)) && c.head.body[at] == c.base.body[at] {
		at++
	}
	return fmt.Sprintf("%s: the %d bodies first differ at byte %d of the head's %d and the base's %d: head %s, base %s",
		c.read.name, c.head.status, at, len(c.head.body), len(c.base.body), clip(c.head.body, at), clip(c.base.body, at))
}

// v1Tally counts a run of comparisons: how many it plans, how many came whole from both builds,
// how many were identical, how many answers of each build came in gzip, and what differed in each
// comparison that was not identical, in the order read.
type v1Tally struct {
	expected, read, identical int
	gzippedHead, gzippedBase  int
	differences               []string
}

func (tally *v1Tally) add(c v1Comparison) {
	if c.completed() {
		tally.read++
	}
	if c.head.gzipped {
		tally.gzippedHead++
	}
	if c.base.gzipped {
		tally.gzippedBase++
	}
	if difference := c.difference(); difference == "" {
		tally.identical++
	} else {
		tally.differences = append(tally.differences, difference)
	}
}

// report logs the tally's counts and fails t on any read that was not identical, naming the first
// read and how it differs.
func (tally *v1Tally) report(t *testing.T, what string) {
	t.Helper()
	t.Logf("%s: %d comparisons expected, %d read whole from both builds, %d identical (%d of the head's answers and %d of the base's came in gzip)",
		what, tally.expected, tally.read, tally.identical, tally.gzippedHead, tally.gzippedBase)
	if len(tally.differences) == 0 {
		return
	}
	t.Errorf("%s: %d of %d comparisons differ; the first: %s", what, len(tally.differences), tally.expected, tally.differences[0])
	for _, difference := range tally.differences[1:min(len(tally.differences), 20)] {
		t.Logf("%s: also: %s", what, difference)
	}
}

// v1Pair is a process of each build on one database: the head's, which booted first, and the
// base's.
type v1Pair struct {
	head, base *dispatchProcess
	reader     *v1Reader
}

// startV1Pair starts this tree's envoy-dispatch on databaseURL, then baseServer, a build before this
// tree's whose lines can be slog's text (EarlierBuild), on the same database, both reading roster,
// and reads both as login.
func startV1Pair(t *testing.T, databaseURL, baseServer string, roster *v1Roster, login string) *v1Pair {
	t.Helper()
	options := dispatchOptions{SigningKey: v1CompareSigningKey, Env: map[string]string{"ENVOY_URL": roster.server.URL}}
	pair := &v1Pair{head: startDispatchProcessWith(t, databaseURL, options), reader: newV1Reader(t, login)}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\nthe head's:\n%s", dispatchOutputHeading, pair.head.Output.String())
		}
	})
	pair.head.waitHealthy(t)
	options.Binary, options.EarlierBuild = baseServer, true
	pair.base = startDispatchProcessWith(t, databaseURL, options)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\nthe base's:\n%s", dispatchOutputHeading, pair.base.Output.String())
		}
	})
	pair.base.waitHealthy(t)
	return pair
}

// compare reads read from the head, runs between with its answer where it is given, and reads it
// from the base.
func (pair *v1Pair) compare(t *testing.T, read v1CompareRead, between func(head v1Answer)) v1Comparison {
	t.Helper()
	c := v1Comparison{read: read, head: pair.reader.read(t, pair.head, read)}
	if between != nil {
		between(c.head)
	}
	c.base = pair.reader.read(t, pair.base, read)
	return c
}

// compareAll reads each of cases' reads from both builds into tally.
func (pair *v1Pair) compareAll(t *testing.T, cases []v1CompareCase, tally *v1Tally) {
	t.Helper()
	for _, c := range cases {
		reads := c.reads()
		tally.expected += len(reads)
		for _, read := range reads {
			tally.add(pair.compare(t, read, nil))
		}
	}
}

// v1Listed is the key and title of each issue of a listing's body.
func v1Listed(t *testing.T, what string, body []byte) []struct{ Key, Title string } {
	t.Helper()
	var listed []struct{ Key, Title string }
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatalf("decode %s: %v: %.300s", what, err, body)
	}
	return listed
}

// TestEveryChangedV1IssueListFormAnswersTheBaseBytes is c-v1-same, and c-stream's fourth term: on
// one seeded database a process of this tree's envoy-dispatch, which boots first, and one of the
// envoy-dispatch built at the base commit that DISPATCH_BASE_SERVER names, booted second on the
// same database, answer each read of the matrix (v1CompareMatrix) with the same status, the same
// headers that carry the answer (v1AnswerHeaders) and the same bytes, gzip answers compared once
// decoded: each case without and with `Dispatch-Trees: 1`, in identity and in gzip, at the present
// and at the fixed cut v1CompareCut, where the base's refusal of pinned and route_status at a cut
// is compared as a body. The corpus is issuelistseed.Production, or AccessTree where
// ISSUE_LIST_V1_CORPUS=access-tree, as the issue pod runs it, with components of mode none on
// some issues (writeV1NoneComponents), so the reads at the present with the header compare the
// tree of each reason; storetest.Open migrates it with this tree's migrations, so the base serves
// the head's schema. Both builds read their route roster from v1Roster, which is down for the
// cases that read a judged route_status with no roster. It logs the comparisons it expected, those
// it read and those that were identical, and fails naming the first case and the header or byte
// that differ.
//
// Then it writes in the database each stored state the listing refuses while it resolves a row,
// a parent chain past refs.IssueDepthCap and a claim that does not decode as an actor, once with
// the row in the first block of the unpaged listing and once after it (v1RefusedRows): in the
// first block the head answers the base's 500 with the same bytes; after it, R3's one exception
// and the one difference the run expects, the head's 200 body ends early, its request line reads
// aborted=true and stream_end=database, and the base answers 500. Its negative control changes the
// title of an issue a present case lists between the two reads, and requires the comparison to
// name that case and the changed title. Where ISSUE_LIST_V1_SCALE=1, the Job's v1-same mode, it
// reads the unpaged listings of Scale(7558) and Scale(75580) from two builds on a database of
// each.
//
// It skips, naming the build of the base, where DISPATCH_BASE_SERVER is unset, as CI leaves it.
//
// Base verdict: with the base build as both servers, the byte cases and the two refused rows in
// the first block pass (the same bytes and the base's own 500; the negative control still finds
// the changed title), and the two refused rows after the first block fail (the base answers two
// whole 500s where they want the head's cut body), so those two are the head's alone.
func TestEveryChangedV1IssueListFormAnswersTheBaseBytes(t *testing.T) {
	t.Parallel()
	baseServer := os.Getenv(v1CompareBaseServerEnv)
	if baseServer == "" {
		t.Skip(v1CompareBaseServerEnv + " is unset: it must name an envoy-dispatch built at the base commit, as " +
			`b=$(mktemp -d) && git archive <base commit> packages/envoy | tar -x -C "$b" && go -C "$b/packages/envoy" build -o "$b/envoy-dispatch" ./cmd/dispatch ` +
			"builds one and packages/envoy/loadtest/job/issue-list-run.sh v1-same runs it; CI never sets it")
	}
	profile := issuelistseed.Production
	switch corpus := os.Getenv(v1CompareCorpusEnv); corpus {
	case "", issuelistseed.Production.String():
	case issuelistseed.AccessTree.String():
		profile = issuelistseed.AccessTree
	default:
		t.Fatalf("%s=%q names no corpus: %s or %s", v1CompareCorpusEnv, corpus, issuelistseed.Production, issuelistseed.AccessTree)
	}
	// The two builds serve at once.
	dispatchSlots.reserve(t, 2)
	t.Run(profile.String(), func(t *testing.T) { compareV1Corpus(t, baseServer, profile) })
	if os.Getenv(v1CompareScaleEnv) != "1" {
		t.Logf("%s is not 1, so the unpaged listings of Scale(7558) and Scale(75580) are not read here: they are the Job's v1-same mode's", v1CompareScaleEnv)
		return
	}
	for _, issues := range []int{7558, 75580} {
		t.Run(issuelistseed.Scale(issues).String(), func(t *testing.T) { compareV1Scale(t, baseServer, issues) })
	}
}

// compareV1Corpus seeds profile on a database of its own, starts the two builds on it and reads
// the matrix, the negative control and the refused rows from both.
func compareV1Corpus(t *testing.T, baseServer string, profile issuelistseed.Profile) {
	ctx := context.Background()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, profile)
	if err != nil {
		t.Fatalf("seed %s: %v", profile, err)
	}
	writeV1NoneComponents(t, database)
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	f := readV1Fixture(t, database, corpus)
	roster := startV1Roster(t, f.sessionRoutes)
	pair := startV1Pair(t, database.Pool.Config().ConnString(), baseServer, roster, corpus.PinnedBy)
	f.priorityAfter = v1PriorityCursor(t, pair.reader, pair.head, corpus.Priorities[0].ID)
	if baseAfter := v1PriorityCursor(t, pair.reader, pair.base, corpus.Priorities[0].ID); baseAfter != f.priorityAfter {
		t.Fatalf("the first priority pages answered different cursors: head=%q base=%q", f.priorityAfter, baseAfter)
	}
	cases := v1CompareMatrix(f)
	var up, down []v1CompareCase
	for _, c := range cases {
		if c.rosterDown {
			down = append(down, c)
		} else {
			up = append(up, c)
		}
	}
	t.Logf("%s: %d issues; the head is this tree's build, the base %s; %d cases, %d with the roster down, each read 8 ways at the present and at %s",
		profile, f.issues, baseServer, len(cases), len(down), v1CompareCut)

	var tally v1Tally
	pair.compareAll(t, up, &tally)
	streamed := v1StreamedAnswers(pair.head)
	requireV1ReasonTrees(t, pair, corpus.LargestProject)

	t.Run("the negative control: a title changed between the two reads", func(t *testing.T) {
		v1NegativeControl(t, pair, database, corpus)
	})
	for _, row := range v1RefusedRows {
		for _, first := range []bool{true, false} {
			place := "after the first block"
			if first {
				place = "in the first block"
			}
			t.Run(row.name+", "+place, func(t *testing.T) { compareV1Refused(t, pair, database, row, first) })
		}
	}

	// The stored roster answers every read for five seconds: the head's judged read answers the
	// base's 503 once a fetch since the listener went down has failed.
	roster.down.Store(true)
	judged := v1CompareRead{name: "route_status live with the roster down", path: "/api/v1/issues?route_status=live"}
	testwait.Until(t, "the head to answer a judged route_status 503 with the roster down", func() (string, bool) {
		answer := pair.reader.read(t, pair.head, judged)
		return fmt.Sprintf("%d %.200s", answer.status, answer.body), answer.status == http.StatusServiceUnavailable
	})
	before := v1StreamedAnswers(pair.head)
	pair.compareAll(t, down, &tally)
	roster.down.Store(false)
	t.Logf("%s: the head streamed %d of its answers to the matrix (their request lines carry stream_fetches)", profile, streamed+v1StreamedAnswers(pair.head)-before)
	tally.report(t, "c-v1-same over "+profile.String())
}

// v1PriorityCursor waits for process to serve priority's first two-issue page from its stored
// order, because only that page answers next_after, and answers that cursor.
func v1PriorityCursor(t *testing.T, reader *v1Reader, process *dispatchProcess, priority string) string {
	t.Helper()
	read := v1CompareRead{name: "the first stored priority page", path: "/api/v1/issues?" + v1Query("advances", priority, "limit", "2")}
	return testwait.Until(t, "the priority page to answer its continuation cursor after the fills finish", func() (string, bool) {
		answer := reader.read(t, process, read)
		if answer.cut != nil || answer.status != http.StatusOK {
			t.Fatalf("the first priority page: status=%d cut=%v body=%.300s", answer.status, answer.cut, answer.body)
		}
		var page struct {
			Issues    []json.RawMessage `json:"issues"`
			NextAfter string            `json:"next_after"`
		}
		if err := json.Unmarshal(answer.body, &page); err != nil {
			t.Fatalf("decode the first priority page: %v", err)
		}
		if len(page.Issues) != 2 {
			t.Fatalf("the first priority page holds %d issues, want 2", len(page.Issues))
		}
		return page.NextAfter, page.NextAfter != ""
	})
}

// v1StreamedAnswers is how many of the comparison's reads p has logged as streamed answers so far:
// request lines of its User-Agents that carry stream_fetches, which only a streamed answer's line
// carries (accesslog's streamAttrs).
func v1StreamedAnswers(p *dispatchProcess) int {
	return len(p.logLines(logLine(accesslog.Message).where("a v1-compare/ User-Agent and stream_fetches", func(line logtest.Line) bool {
		agent, _ := line.Field("user_agent")
		_, streamed := line.Field("stream_fetches")
		return strings.HasPrefix(agent, "v1-compare/") && streamed
	})))
}

// v1NegativeControl reads the unpaged listing of the corpus's largest project from the head,
// changes the title of the first issue it lists, reads it from the base, and requires the
// comparison to differ and its difference to name the case and the changed title. It puts the
// title back.
func v1NegativeControl(t *testing.T, pair *v1Pair, database *store.Store, corpus issuelistseed.Corpus) {
	ctx := context.Background()
	const changed = " (changed between the two reads)"
	read := v1CompareCase{name: "the negative control, project " + corpus.LargestProject, query: v1Query("project", corpus.LargestProject)}.readsAt("")[0]
	var key, title string
	comparison := pair.compare(t, read, func(head v1Answer) {
		listed := v1Listed(t, "the head's answer to "+read.name, head.body)
		if len(listed) == 0 {
			t.Fatalf("%s listed no issue", read.name)
		}
		key, title = listed[0].Key, listed[0].Title
		if _, err := database.Pool.Exec(ctx, `update issues set title = title || $2 where key = $1`, key, changed); err != nil {
			t.Fatalf("change the title of %s: %v", key, err)
		}
	})
	if _, err := database.Pool.Exec(ctx, `update issues set title = $2 where key = $1`, key, title); err != nil {
		t.Fatalf("put back the title of %s: %v", key, err)
	}
	difference := comparison.difference()
	if difference == "" {
		t.Fatalf("%s: the two answers are identical although the title of %s changed between the reads", read.name, key)
	}
	if !strings.Contains(difference, read.name) || !strings.Contains(difference, changed) {
		t.Fatalf("the comparison does not name the case %q and the title of %s it changed: %s", read.name, key, difference)
	}
	t.Logf("the negative control: the title of %s changed between the reads, and the comparison names it: %s", key, difference)
}

// v1RefusedRow is a stored state the listing refuses while it resolves its row: write writes it at
// anchor, the first or the last issue of the unpaged listing, so its row comes first (first) or
// last, and answers the row's key and what puts it right again.
type v1RefusedRow struct {
	name  string
	write func(t *testing.T, database *store.Store, anchor string, first bool) (row string, repair func())
}

// v1RefusedRows are the two states the base answers 500 for before it writes (spec R3): a parent
// chain past refs.IssueDepthCap and a claim that does not decode as an actor. No write of this
// release makes either, so each is written in the database directly.
var v1RefusedRows = []v1RefusedRow{
	{name: "a parent chain past the depth cap", write: writeV1Chain},
	{name: "a claim that does not decode as an actor", write: writeV1BrokenClaim},
}

// writeV1Chain writes a chain of refs.IssueDepthCap+2 issues in anchor's project, each the child
// of the one before, as D/api/issue_repo_test.go writes one, so its last issue is IssueDepthCap+1
// links below the first and its repository walk cannot finish: the listing refuses that row. Every
// issue of the chain stands in anchor's status at anchor's rank and closed_at, so its place in the
// listing's order (issueListOrder: status, rank, created_at, key) is set by its created_at: where
// first, the chain is made before anchor, so it comes before it; otherwise its last issue is made
// an hour after anchor and the others an hour after that, so the refused row comes right after
// anchor and no issue of the chain before it, whose children the repair changes. The repair makes
// the last issue a root, which leaves a chain the walk finishes.
func writeV1Chain(t *testing.T, database *store.Store, anchor string, first bool) (string, func()) {
	t.Helper()
	ctx := context.Background()
	var project string
	var next int
	if err := database.Pool.QueryRow(ctx, `
		select i.project_key, p.next_number from issues i join projects p on p.key = i.project_key where i.key = $1
	`, anchor).Scan(&project, &next); err != nil {
		t.Fatalf("read the project of %s: %v", anchor, err)
	}
	shift := time.Hour
	if first {
		shift = -shift
	}
	links := refs.IssueDepthCap + 1
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, rank, closed_at, created_at)
		select $1 || '-' || ($2::int + n), $1, $2::int + n, 'A link of a chain past the depth cap ' || n, a.status,
		       case when n = 0 then null else $1 || '-' || ($2::int + n - 1) end,
		       '{"kind":"user","id":"person-0"}'::jsonb, a.rank, a.closed_at,
		       a.created_at + make_interval(secs => $4::int * case when n = $3::int then 1 else 2 end)
		from issues a, generate_series(0, $3::int) as n
		where a.key = $5
		order by n
	`, project, next, links, int(shift/time.Second), anchor); err != nil {
		t.Fatalf("write a chain of %d links in %s: %v", links, project, err)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set next_number = $2 where key = $1`, project, next+links+1); err != nil {
		t.Fatalf("move %s's next_number past the chain: %v", project, err)
	}
	row := project + "-" + strconv.Itoa(next+links)
	return row, func() {
		if _, err := database.Pool.Exec(ctx, `update issues set parent_key = null where key = $1`, row); err != nil {
			t.Errorf("cut the chain above %s: %v", row, err)
		}
	}
}

// writeV1BrokenClaim stores `[]` as anchor's claim actor beside a claimed_at, a claim that does
// not decode as an actor, which the listing refuses for anchor's row. The repair puts back anchor's
// own claim.
func writeV1BrokenClaim(t *testing.T, database *store.Store, anchor string, _ bool) (string, func()) {
	t.Helper()
	ctx := context.Background()
	var claimedBy *string
	var claimedAt *time.Time
	if err := database.Pool.QueryRow(ctx, `select claimed_by::text, claimed_at from issues where key = $1`, anchor).Scan(&claimedBy, &claimedAt); err != nil {
		t.Fatalf("read the claim of %s: %v", anchor, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update issues set claimed_by = '[]'::jsonb, claimed_at = coalesce(claimed_at, now()) where key = $1
	`, anchor); err != nil {
		t.Fatalf("store a claim of %s that does not decode: %v", anchor, err)
	}
	return anchor, func() {
		if _, err := database.Pool.Exec(ctx, `update issues set claimed_by = $2::jsonb, claimed_at = $3 where key = $1`, anchor, claimedBy, claimedAt); err != nil {
			t.Errorf("put back the claim of %s: %v", anchor, err)
		}
	}
}

// compareV1Refused writes row's state with its row in the first block of the unpaged listing of
// every issue (first) or after it, reads that listing without and with `Dispatch-Trees: 1`, in
// identity and in gzip, from both builds, and repairs the state. In the first block the head must
// answer the base's 500 with the same bytes. After it the base must answer 500, and the head a 200
// whose body ends early, with a request line that reads aborted=true and stream_end=database: R3's
// one exception. Once the state is repaired, the base's whole listing must begin with the head's
// cut body, which holds at least one whole block.
func compareV1Refused(t *testing.T, pair *v1Pair, database *store.Store, row v1RefusedRow, first bool) {
	every := v1CompareCase{name: row.name, query: ""}
	whole := pair.reader.read(t, pair.head, every.readsAt("")[0])
	if whole.status != http.StatusOK || whole.cut != nil {
		t.Fatalf("the head's listing of every issue, read for its order: %d (%v): %.300s", whole.status, whole.cut, whole.body)
	}
	listed := v1Listed(t, "the listing of every issue", whole.body)
	if len(listed) <= v1CompareStreamBlock {
		t.Fatalf("the listing of every issue holds %d issues, no more than the stream's block of %d, so no row of it comes after the first write", len(listed), v1CompareStreamBlock)
	}
	anchor := listed[len(listed)-1].Key
	if first {
		anchor = listed[0].Key
	}
	refused, repair := row.write(t, database, anchor, first)
	var repairOnce sync.Once
	defer repairOnce.Do(repair)

	// A page resolves only its own rows (scanIssuePage), so the head's two pages of the first block
	// show whether the refused row is in it.
	inFirstBlock := false
	for offset := 0; offset < v1CompareStreamBlock; offset += 250 {
		read := v1CompareRead{name: fmt.Sprintf("the head's page of 250 at %d", offset), path: fmt.Sprintf("/api/v1/issues?limit=250&offset=%d", offset)}
		switch page := pair.reader.read(t, pair.head, read); page.status {
		case http.StatusOK:
		case http.StatusInternalServerError:
			inFirstBlock = true
		default:
			t.Fatalf("%s: %d: %.300s", read.name, page.status, page.body)
		}
	}
	if inFirstBlock != first {
		t.Fatalf("%s at %s: the head's pages of the first block hold it: %v, want %v", row.name, refused, inFirstBlock, first)
	}

	reads := every.readsAt("")
	if first {
		var tally v1Tally
		tally.expected = len(reads)
		for _, read := range reads {
			c := pair.compare(t, read, nil)
			tally.add(c)
			if c.base.status != http.StatusInternalServerError {
				t.Errorf("%s: the base answered %d, want its 500 for the row %s", read.name, c.base.status, refused)
			}
		}
		tally.report(t, fmt.Sprintf("%s at %s, in the first block of %d rows", row.name, refused, v1CompareStreamBlock))
		return
	}

	var cuts []v1Comparison
	for _, read := range reads {
		c := pair.compare(t, read, nil)
		if c.base.status != http.StatusInternalServerError || c.base.cut != nil {
			t.Errorf("%s: the base answered %d (%v), want its 500 for the row %s", read.name, c.base.status, c.base.cut, refused)
		}
		if c.head.status != http.StatusOK || c.head.cut == nil {
			t.Errorf("%s: the head answered %d with a body that ended %v, want a 200 whose body ends early at the row %s after its first write (R3's one exception): %.200s",
				read.name, c.head.status, c.head.cut, refused, c.head.body)
			continue
		}
		line := v1RequestLine(t, pair.head, c.head.agent)
		if !logLine(accesslog.Message, "aborted", "true", "stream_end", "database").holds(line) {
			t.Errorf("%s: the head's request line does not read aborted=true and stream_end=database: %s", read.name, line.Raw)
		}
		cuts = append(cuts, c)
	}
	repairOnce.Do(repair)
	for _, c := range cuts {
		repaired := pair.reader.read(t, pair.base, c.read)
		rows := v1WholeIssues(c.head.body)
		if repaired.status != http.StatusOK || repaired.cut != nil || !bytes.HasPrefix(repaired.body, c.head.body) || rows < v1CompareStreamBlock {
			t.Errorf("%s: the head's cut body of %d bytes and %d whole issues is no prefix of at least one block of the base's listing once %s is repaired (%d, %d bytes, %v)",
				c.read.name, len(c.head.body), rows, refused, repaired.status, len(repaired.body), repaired.cut)
			continue
		}
		t.Logf("R3's one exception, %s at %s after the first block: %s: the head's 200 body ends after %d bytes and %d whole issues (%v), its request line reads aborted=true and stream_end=database, and the base answers %d: %.200s",
			row.name, refused, c.read.name, len(c.head.body), rows, c.head.cut, c.base.status, c.base.body)
	}
}

// v1RequestLine waits for the line of the request whose User-Agent was agent in p's log.
func v1RequestLine(t *testing.T, p *dispatchProcess, agent string) logtest.Line {
	t.Helper()
	want := logLine(accesslog.Message, "user_agent", agent)
	return testwait.Until(t, "the request line of "+agent, func() (logtest.Line, bool) {
		lines := p.logLines(want)
		if len(lines) == 0 {
			return logtest.Line{}, false
		}
		return lines[0], true
	})
}

// v1WholeIssues is how many whole issues an array body, or the start of one, holds.
func v1WholeIssues(body []byte) int {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
		return 0
	}
	issues := 0
	for decoder.More() {
		var issue json.RawMessage
		if err := decoder.Decode(&issue); err != nil {
			break
		}
		issues++
	}
	return issues
}

// compareV1Scale seeds Scale(issues) on a database of its own, starts the two builds on it, and
// reads its unpaged listings, of every issue and of its one project, from both: c-stream's fourth
// term at 7,558 and 75,580 issues.
func compareV1Scale(t *testing.T, baseServer string, issues int) {
	ctx := context.Background()
	profile := issuelistseed.Scale(issues)
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, profile)
	if err != nil {
		t.Fatalf("seed %s: %v", profile, err)
	}
	writeV1NoneComponents(t, database)
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	pair := startV1Pair(t, database.Pool.Config().ConnString(), baseServer, startV1Roster(t, v1SessionRoutes(t, database)), corpus.PinnedBy)
	var tally v1Tally
	pair.compareAll(t, []v1CompareCase{
		{name: profile.String() + ": every issue", query: ""},
		{name: profile.String() + ": project " + corpus.LargestProject, query: v1Query("project", corpus.LargestProject)},
	}, &tally)
	t.Logf("%s: the head streamed %d of its answers (their request lines carry stream_fetches)", profile, v1StreamedAnswers(pair.head))
	requireV1ReasonTrees(t, pair, corpus.LargestProject)
	tally.report(t, "c-v1-same over "+profile.String())
}

// writeV1NoneComponents gives every issue whose number is 4 modulo 9 and that holds no components
// row of its own a row of mode none with a reason in Markdown, which the seed writes for no issue:
// both builds then read the tree of each such reason (components_reason_tree) from one database.
// The rows are written with no event, so a read at a cut sees none of them.
func writeV1NoneComponents(t *testing.T, database *store.Store) {
	t.Helper()
	written, err := database.Pool.Exec(context.Background(), `
		insert into issue_components (issue_key, mode, reason)
		select i.key, 'none', 'It touches no **component**: ' || i.title || ' changes a read alone.'
		from issues i
		where i.number % 9 = 4 and not exists (select 1 from issue_components own where own.issue_key = i.key)`)
	if err != nil {
		t.Fatalf("write the components of mode none: %v", err)
	}
	if written.RowsAffected() == 0 {
		t.Fatal("UNKNOWN: no issue took components of mode none, so no read compares a components_reason_tree")
	}
}

// requireV1ReasonTrees fails where the head's listing of project under `Dispatch-Trees: 1` holds
// no components_reason_tree, so the reads with the header would compare no tree.
func requireV1ReasonTrees(t *testing.T, pair *v1Pair, project string) {
	t.Helper()
	read := v1CompareRead{name: "the listing of " + project + " with Dispatch-Trees: 1", path: "/api/v1/issues?" + v1Query("project", project), trees: true}
	if answer := pair.reader.read(t, pair.head, read); answer.status != http.StatusOK || !bytes.Contains(answer.body, []byte(`"components_reason_tree"`)) {
		t.Fatalf("UNKNOWN: the head answered %s %d with no components_reason_tree, so the reads with the header compare no tree", read.name, answer.status)
	}
}

// issueListQueryKeys are the query keys issueListQuery declares, as the /api/v1 OpenAPI document
// that api.RenderOpenAPI renders from GET /api/v1/issues's shape (Params: issueListQuery{}) lists
// them, less `session`, the one parameter every operation carries, which no route's shape names
// (openapi.go's openAPISessionParameter).
func issueListQueryKeys(t *testing.T) []string {
	t.Helper()
	files, err := api.RenderOpenAPI()
	if err != nil {
		t.Fatalf("render the OpenAPI documents: %v", err)
	}
	for _, file := range files {
		if file.Version != 1 {
			continue
		}
		var document struct {
			Paths map[string]map[string]json.RawMessage `json:"paths"`
		}
		if err := json.Unmarshal(file.Bytes, &document); err != nil {
			t.Fatalf("decode the /api/v1 document: %v", err)
		}
		var operation struct {
			Parameters []struct {
				Name string `json:"name"`
				In   string `json:"in"`
			} `json:"parameters"`
		}
		get := document.Paths["/api/v1/issues"]["get"]
		if err := json.Unmarshal(get, &operation); err != nil {
			t.Fatalf("decode the operation GET /api/v1/issues: %v: %.200s", err, get)
		}
		var keys []string
		for _, parameter := range operation.Parameters {
			if parameter.In == "query" && parameter.Name != "session" {
				keys = append(keys, parameter.Name)
			}
		}
		if len(keys) == 0 {
			t.Fatal("the /api/v1 document lists no query key of GET /api/v1/issues")
		}
		return keys
	}
	t.Fatal("api.RenderOpenAPI rendered no /api/v1 document")
	return nil
}

// TestTheV1CompareMatrixCoversEveryIssueListQueryKey is c-v1-same's inventory: every query key
// that issueListQuery declares (issueListQueryKeys) is read by at least one case of the matrix
// (v1CompareMatrix, each case with its reads at the present and at the cut), the matrix reads no
// key it does not declare, and it holds at least the 30 named cases c-v1-same reads, no two of one
// name. It fails naming each key no case reads. It needs no database and no base build: the
// matrix's keys do not depend on the corpus, so it is built over an empty fixture.
//
// Base verdict: passes at the base commit, whose issueListQuery declares the same keys.
func TestTheV1CompareMatrixCoversEveryIssueListQueryKey(t *testing.T) {
	t.Parallel()
	declared := issueListQueryKeys(t)
	cases := v1CompareMatrix(v1Fixture{})
	named := map[string]bool{}
	covered := map[string]int{}
	for _, c := range cases {
		if named[c.name] {
			t.Errorf("two cases of the matrix are named %q", c.name)
		}
		named[c.name] = true
		for _, read := range c.reads() {
			parsed, err := url.Parse(read.path)
			if err != nil {
				t.Fatalf("%s: %v", read.name, err)
			}
			for key := range parsed.Query() {
				covered[key]++
			}
		}
	}
	if len(cases) < 30 {
		t.Errorf("the matrix holds %d cases, fewer than the 30 c-v1-same reads", len(cases))
	}
	for _, key := range declared {
		if covered[key] == 0 {
			t.Errorf("issueListQuery declares the query key %q, which no case of the c-v1-same matrix reads", key)
		}
	}
	for key := range covered {
		if !slices.Contains(declared, key) {
			t.Errorf("the c-v1-same matrix reads the query key %q, which issueListQuery does not declare", key)
		}
	}
	t.Logf("%d cases read the %d query keys issueListQuery declares: %s", len(cases), len(declared), strings.Join(declared, ", "))
}

// TestTheV1CompareMatrixResumesAStoredPriorityPage reads the matrix's after rows from one built
// server: the page after the cursor holds the rows after the first two, and each refusal, and
// every after at a cut, answers 400 INVALID_QUERY.
func TestTheV1CompareMatrixResumesAStoredPriorityPage(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(t.Context(), database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatal(err)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{})
	process.waitHealthy(t)
	reader := newV1Reader(t, corpus.PinnedBy)
	priority := corpus.Priorities[0].ID
	after := v1PriorityCursor(t, reader, process, priority)
	firstFour := reader.read(t, process, v1CompareRead{
		name: "the first four priority issues",
		path: "/api/v1/issues?" + v1Query("advances", priority, "limit", "4"),
	})
	var first struct {
		Issues []struct{ Key string } `json:"issues"`
	}
	if err := json.Unmarshal(firstFour.body, &first); err != nil || len(first.Issues) != 4 {
		t.Fatalf("the first four priority issues: status=%d body=%.300s err=%v", firstFour.status, firstFour.body, err)
	}
	for _, row := range v1CompareMatrix(v1Fixture{corpus: corpus, priorityAfter: after}) {
		if !strings.HasPrefix(row.name, "priority page:") && !strings.HasPrefix(row.name, "after refused") {
			continue
		}
		for _, read := range row.reads() {
			t.Run(read.name, func(t *testing.T) {
				answer := reader.read(t, process, read)
				parsed, err := url.Parse(read.path)
				if err != nil {
					t.Fatal(err)
				}
				wantStatus := http.StatusOK
				if strings.HasPrefix(row.name, "after refused") || (parsed.Query().Has("after") && parsed.Query().Has("as_of")) {
					wantStatus = http.StatusBadRequest
				}
				if answer.cut != nil || answer.status != wantStatus {
					t.Fatalf("status=%d cut=%v body=%.300s, want %d", answer.status, answer.cut, answer.body, wantStatus)
				}
				if wantStatus == http.StatusBadRequest {
					var refusal struct{ Code string }
					if err := json.Unmarshal(answer.body, &refusal); err != nil || refusal.Code != "INVALID_QUERY" {
						t.Fatalf("body=%.300s err=%v, want INVALID_QUERY", answer.body, err)
					}
				} else if row.name == "priority page: after the first two issues" {
					var resumed struct {
						Issues []struct{ Key string } `json:"issues"`
					}
					if err := json.Unmarshal(answer.body, &resumed); err != nil || !slices.Equal(resumed.Issues, first.Issues[2:]) {
						t.Fatalf("the resumed page=%v err=%v, want %v", resumed.Issues, err, first.Issues[2:])
					}
				}
			})
		}
	}
}
