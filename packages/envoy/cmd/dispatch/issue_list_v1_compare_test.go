package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	v1CompareBaseServerEnv  = "DISPATCH_BASE_SERVER"
	v1CompareHeadServerEnv  = "DISPATCH_HEAD_SERVER"
	v1CompareLaterServerEnv = "DISPATCH_LATER_SERVER"
	v1CompareCorpusEnv      = "ISSUE_LIST_V1_CORPUS"
	v1CompareScaleEnv       = "ISSUE_LIST_V1_SCALE"
)

const v1CompareStreamSource = "../../internal/dispatch/api/issue_list_stream.go"

const (
	v1EmptyPriority      = "compare-empty"
	v1ClosedPriority     = "compare-closed"
	v1BlocksPriority     = "compare-blocks"
	v1FirstBlockPriority = "compare-first-block"
	v1BlocksProject      = "BLOCKS"
	v1FirstBlockLabel    = "first-block"
)

const v1RefillingRetryAfter = "7"

var v1RosterClaimant = issuelistseed.ID("roster", 1)

var v1RouteStatuses = []string{"live", "holder_unresponsive", "no_holder", "unknown"}

const v1CompareSigningKey = "issue-list-v1-compare-signing-key"

const v1CompareNow = "2026-12-25T00:00:00Z"

var v1CompareCut = issuelistseed.Epoch.Add(150 * 24 * time.Hour).UTC().Format(time.RFC3339)

type v1CompareCase struct {
	name    string
	query   string
	silent  bool
	derived bool
}

type v1StreamBlocks struct{ first, largest, run int }

func (blocks v1StreamBlocks) fetches(issues int) int {
	if issues < blocks.largest {
		return 1
	}
	of := func(keys int) int { return (keys + blocks.largest - 1) / blocks.largest }
	after := issues - blocks.first
	fetches := 1 + after/blocks.run*of(blocks.run) + of(after%blocks.run)
	if after%blocks.run == 0 {
		fetches++
	}
	return fetches
}

func readV1StreamBlocks(t *testing.T) v1StreamBlocks {
	t.Helper()
	source, err := os.ReadFile(v1CompareStreamSource)
	if err != nil {
		t.Fatalf("read the sizes of the stream's blocks: %v", err)
	}
	stated := func(name string) int {
		t.Helper()
		value := regexp.MustCompile(`(?m)^\s*` + name + `\s*=\s*(\d+)$`).FindSubmatch(source)
		if value == nil {
			t.Fatalf("%s states no %s", v1CompareStreamSource, name)
		}
		rows, err := strconv.Atoi(string(value[1]))
		if err != nil || rows == 0 {
			t.Fatalf("%s states %s = %s: %v", v1CompareStreamSource, name, value[1], err)
		}
		return rows
	}
	return v1StreamBlocks{first: stated("defaultIssueStreamBlockSize"), largest: stated("defaultIssueStreamBlockCap"), run: stated("defaultIssueStreamRun")}
}

type v1CompareRead struct {
	name        string
	path        string
	trees, gzip bool
	login       string
	ifNoneMatch string
}

func (c v1CompareCase) reads() []v1CompareRead {
	if !c.derived {
		return c.readsAt("", v1CompareCut)
	}
	reads := c.plainAndGzip()
	if !strings.Contains(c.query, "order=rank") {
		reads = append(reads, c.readsAt(v1CompareCut)[0])
	}
	return reads
}

func (c v1CompareCase) plainAndGzip() []v1CompareRead {
	reads := c.readsAt("")
	return []v1CompareRead{reads[0], reads[len(reads)-1]}
}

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

func v1Query(pairs ...string) string {
	parts := make([]string, 0, len(pairs)/2)
	for index := 0; index+1 < len(pairs); index += 2 {
		parts = append(parts, pairs[index]+"="+url.QueryEscape(pairs[index+1]))
	}
	return strings.Join(parts, "&")
}

func v1Moment(moment time.Time) string { return moment.UTC().Format(time.RFC3339Nano) }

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

func v1Pick(choices ...string) (key, what string) {
	for index := 0; index+1 < len(choices); index += 2 {
		key, what = choices[index], choices[index+1]
		if key != "" {
			return key, what
		}
	}
	return key, what
}

func v1CompareMatrix(f v1Fixture) []v1CompareCase {
	c := f.corpus
	var cases []v1CompareCase
	add := func(name, query string) { cases = append(cases, v1CompareCase{name: name, query: query}) }
	silent := func(name, query string) {
		cases = append(cases, v1CompareCase{name: name, query: query, silent: true})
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

	const noPriority = "00000000-0000-4000-8000-000000000000"
	priorities := []string{noPriority, noPriority}
	for index := range min(len(c.Priorities), 2) {
		priorities[index] = c.Priorities[index].ID
	}
	openList, openListIs := v1Pick(c.OpenListPriority, "the priority whose open list holds 100 to 600 issues",
		priorities[0], "the largest priority, since the corpus has none whose open list holds 100 to 600 issues")
	add("advances the largest priority", v1Query("advances", priorities[0]))
	add("advances the largest priority, open", v1Query("advances", priorities[0], "open", "true"))
	add("advances a priority that does not exist", v1Query("advances", noPriority))
	add("advances a priority that does not exist, open", v1Query("advances", noPriority, "open", "true"))
	add("advances a priority that no issue advances", v1Query("advances", v1EmptyPriority))
	add("advances a priority that no issue advances, open", v1Query("advances", v1EmptyPriority, "open", "true"))
	add("advances a priority that a closed issue alone advances, open", v1Query("advances", v1ClosedPriority, "open", "true"))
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
	for _, status := range v1RouteStatuses {
		add("route_status "+status+", the roster up", v1Query("route_status", status))
		add("route_status "+status+", the roster up, over no issue", v1Query("route_status", status, "project", "NOPE"))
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
	add("order rank: the largest project", v1Query("project", c.LargestProject, "order", "rank"))
	add("order rank: the second page of 50 in the largest project",
		v1Query("project", c.LargestProject, "order", "rank", "limit", strconv.Itoa(page), "offset", strconv.Itoa(page)))
	add("order rank: the caller's pins", v1Query("pinned", "true", "order", "rank"))
	for _, status := range v1RouteStatuses {
		add("order rank: route_status "+status, v1Query("route_status", status, "order", "rank"))
		add("order rank: route_status "+status+" in the largest project", v1Query("route_status", status, "project", c.LargestProject, "order", "rank"))
		add("order rank: route_status "+status+" of the caller's pins", v1Query("route_status", status, "pinned", "true", "order", "rank"))
	}
	add("order status, the default named", v1Query("order", "status"))
	add("order: a value it does not take", v1Query("order", "nope"))

	for _, listed := range slices.Clone(cases) {
		if v1NamesPageOrOrder(listed.query) {
			continue
		}
		for _, page := range []struct{ name, query string }{
			{"page: 7 from the second of: ", "&limit=7&offset=1"},
			{"page in rank order: 7 from the second of: ", "&order=rank&limit=7&offset=1"},
		} {
			cases = append(cases, v1CompareCase{name: page.name + listed.name, query: strings.TrimPrefix(listed.query+page.query, "&"), derived: true})
		}
	}

	quiet := fmt.Sprintf("the children of %s, %d open issues and none routed", f.quietParent, f.quietOpen)
	for _, status := range v1RouteStatuses {
		silent("route_status "+status+" over a list with a routed issue", v1Query("route_status", status))
		silent("page: route_status "+status+" over a list with a routed issue", v1Query("route_status", status, "limit", "5"))
		silent("route_status "+status+" over "+quiet, v1Query("route_status", status, "parent", f.quietParent))
	}
	return cases
}

func v1NamesPageOrOrder(query string) bool {
	for pair := range strings.SplitSeq(query, "&") {
		name, _, _ := strings.Cut(pair, "=")
		if slices.Contains([]string{"limit", "offset", "after", "order"}, name) {
			return true
		}
	}
	return false
}

type v1SilentListener struct {
	name, code, retryAfter string
	silence                func(roster *v1Roster)
}

var v1SilentListeners = []v1SilentListener{
	{name: "refilling", code: "ENVOY_REFILLING", retryAfter: v1RefillingRetryAfter, silence: func(roster *v1Roster) { roster.refilling.Store(true) }},
	{name: "down", code: "ENVOY_UNAVAILABLE", silence: func(roster *v1Roster) { roster.down.Store(true) }},
}

type v1Roster struct {
	server    *httptest.Server
	sessions  []byte
	holders   []string
	down      atomic.Bool
	refilling atomic.Bool
}

func startV1Roster(t *testing.T, sessionRoutes []string) *v1Roster {
	t.Helper()
	type session struct {
		SessionID    string   `json:"session_id"`
		Title        string   `json:"title"`
		Roles        []string `json:"roles"`
		Capabilities []string `json:"capabilities"`
		State        string   `json:"state"`
		LastSeen     int64    `json:"last_seen,omitempty"`
	}
	sessions := []session{
		{SessionID: issuelistseed.ID("roster", 0), Title: "The implementer", Roles: []string{"implementer"}, Capabilities: []string{}, State: "live"},
		{SessionID: v1RosterClaimant, Title: "The claimant", Roles: []string{}, Capabilities: []string{}, State: "unresponsive", LastSeen: issuelistseed.Epoch.Add(200 * 24 * time.Hour).UnixMilli()},
	}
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
	for _, session := range sessions {
		roster.holders = append(roster.holders, session.SessionID)
	}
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
		if r.refilling.Load() {
			w.Header().Set("Retry-After", v1RefillingRetryAfter)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"the agent list is refilling","code":"refilling"}` + "\n"))
			return
		}
		_, _ = w.Write(r.sessions)
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"this listener answers GET /v1/sessions alone"}` + "\n"))
}

type v1Answer struct {
	status  int
	header  http.Header
	body    []byte
	gzipped bool
	agent   string
	cut     error
}

var v1GoneTakeable = regexp.MustCompile(`"holder_state":"gone","last_seen":null,"takeable_at":"([^"]+)"`)

func (a v1Answer) requireGoneTakeable(t *testing.T, what, want string) {
	t.Helper()
	matches := v1GoneTakeable.FindAllSubmatch(a.body, -1)
	if gone := bytes.Count(a.body, []byte(`"holder_state":"gone"`)); a.cut == nil && gone != len(matches) {
		t.Errorf("%s: %d gone holders, but only %d have null last_seen and a takeable_at timestamp", what, gone, len(matches))
	}
	for _, match := range matches {
		if string(match[1]) != want {
			t.Errorf("%s: a gone holder with null last_seen has takeable_at=%s, want %s", what, match[1], want)
		}
	}
}

type v1Reader struct {
	base  *dispatchProcess
	added v1Added

	// baseIsHead says that a control runs a build of the head on both sides.
	baseIsHead bool
	client     *http.Client
	login      string
	agents     atomic.Int64
}

func newV1Reader(t *testing.T, login string) *v1Reader {
	transport := &http.Transport{DisableCompression: true}
	t.Cleanup(transport.CloseIdleConnections)
	return &v1Reader{client: &http.Client{Transport: transport}, login: login}
}

// v1AddedMembers are the members that #13801 (INFRA-3570) added to issue objects on main after the base. One is
// cut out of the head's bodies; the two others have left /api/v1 again, and no body may hold them.
var v1AddedMembers = []struct {
	name   string
	text   *regexp.Regexp
	absent bool
}{
	{"eligible", regexp.MustCompile(`"eligible":`), true},
	{"unmet_blockers", regexp.MustCompile(`"unmet_blockers":`), true},
	{"cancelled_close_seq", regexp.MustCompile(`,"cancelled_close_seq":[0-9]+`), false},
}

type v1Added struct {
	mu                    sync.Mutex
	read                  int
	bodies, places, wrong [3]int
}

func (r *v1Reader) read(t *testing.T, p *dispatchProcess, read v1CompareRead) v1Answer {
	t.Helper()
	answer := r.readWhole(t, p, read)
	r.added.mu.Lock()
	defer r.added.mu.Unlock()
	if p != r.base || r.baseIsHead {
		r.added.read++
	}
	for at, member := range v1AddedMembers {
		found := len(member.text.FindAllIndex(answer.body, -1))
		switch {
		case found == 0:
		case member.absent:
			r.added.wrong[at]++
			t.Errorf("%s: a body holds %s, which has left /api/v1", read.name, member.name)
		case p == r.base && !r.baseIsHead:
			r.added.wrong[at]++
			t.Errorf("%s: the base's body holds %s", read.name, member.name)
		default:
			r.added.bodies[at]++
			r.added.places[at] += found
			answer.body = member.text.ReplaceAll(answer.body, nil)
		}
	}
	return answer
}

func (r *v1Reader) reportAdded(t *testing.T) {
	r.added.mu.Lock()
	defer r.added.mu.Unlock()
	for at, member := range v1AddedMembers {
		t.Logf("ZA %s: cut %q out of %d of the head's %d bodies, at %d issues; %d bodies held it that may not", t.Name(), member.name, r.added.bodies[at], r.added.read, r.added.places[at], r.added.wrong[at])
	}
}

func (r *v1Reader) readWhole(t *testing.T, p *dispatchProcess, read v1CompareRead) v1Answer {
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

var v1AnswerHeaders = []string{
	"Content-Type", "Content-Encoding", "ETag", "Cache-Control", "Vary", "Link", "Deprecation", "Sunset",
	"Dispatch-As-Of", "Dispatch-As-Of-Absent", "Retry-After",
}

type v1Comparison struct {
	read       v1CompareRead
	head, base v1Answer
}

func (c v1Comparison) completed() bool { return c.head.cut == nil && c.base.cut == nil }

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
	head, base := c.head.body, c.base.body
	if bytes.Equal(head, base) {
		return ""
	}
	at := 0
	for at < min(len(head), len(base)) && head[at] == base[at] {
		at++
	}
	return fmt.Sprintf("%s: the %d bodies first differ at byte %d of the head's %d and the base's %d: head %s, base %s",
		c.read.name, c.head.status, at, len(head), len(base), clip(head, at), clip(base, at))
}

type v1Members map[string]bool

func v1IssueMembers() v1Members {
	members := v1Members{}
	members.declare(reflect.TypeFor[displaymodel.IssueSummary](), "")
	delete(members, "billing_owner_email")
	for _, member := range v1AddedMembers {
		delete(members, member.name)
	}
	return members
}

func (members v1Members) declare(of reflect.Type, at string) {
	for of.Kind() == reflect.Pointer || of.Kind() == reflect.Slice && of.Elem().Kind() == reflect.Struct {
		of = of.Elem()
	}
	if of.Kind() != reflect.Struct || of == reflect.TypeFor[time.Time]() {
		members[at] = false
		return
	}
	for _, field := range reflect.VisibleFields(of) {
		if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); !field.Anonymous && name != "-" {
			members.declare(field.Type, strings.TrimPrefix(at+"."+name, "."))
		}
	}
}

func (members v1Members) note(value any, at string) {
	holds := false
	switch value := value.(type) {
	case map[string]any:
		for name, inner := range value {
			members.note(inner, strings.TrimPrefix(at+"."+name, "."))
		}
		holds = len(value) > 0
	case []any:
		for _, inner := range value {
			members.note(inner, at)
		}
	default:
		holds = value != nil && value != "" && value != false && value != float64(0)
	}
	if _, declared := members[at]; declared && holds {
		members[at] = true
	}
}

func (members v1Members) noteAnswer(answer v1Answer) error {
	if answer.status != http.StatusOK || len(members.empty()) == 0 {
		return nil
	}
	var listed any
	if err := json.Unmarshal(answer.body, &listed); err != nil {
		return err
	}
	if page, paged := listed.(map[string]any); paged {
		listed = page["issues"]
	}
	members.note(listed, "")
	return nil
}

func (members v1Members) empty() []string {
	var empty []string
	for name, holds := range members {
		if !holds {
			empty = append(empty, name)
		}
	}
	slices.Sort(empty)
	return empty
}

type v1Tally struct {
	expected, read, identical int
	identicalBodies           int
	gzippedHead, gzippedBase  int
	goneHead, goneBase        int
	differences               []string
	members                   v1Members
}

func (tally *v1Tally) add(c v1Comparison) {
	if c.completed() {
		tally.read++
		if tally.members != nil && c.read.trees && !c.read.gzip {
			if err := tally.members.noteAnswer(c.base); err != nil {
				tally.differences = append(tally.differences, fmt.Sprintf("%s: decode the base's body: %v", c.read.name, err))
			}
		}
	}
	if c.completed() && bytes.Equal(c.head.body, c.base.body) {
		tally.identicalBodies++
	}
	if c.head.gzipped {
		tally.gzippedHead++
	}
	if c.base.gzipped {
		tally.gzippedBase++
	}
	tally.goneHead += len(v1GoneTakeable.FindAllIndex(c.head.body, -1))
	tally.goneBase += len(v1GoneTakeable.FindAllIndex(c.base.body, -1))
	if difference := c.difference(); difference == "" {
		tally.identical++
	} else {
		tally.differences = append(tally.differences, difference)
	}
}

func (tally *v1Tally) report(t *testing.T, what string) {
	t.Helper()
	t.Logf("%s: %d comparisons expected, %d read whole from both builds, %d raw-identical decoded bodies, %d matching status/header/body comparisons (%d of the head's answers and %d of the base's came in gzip; %d head and %d base gone-holder timestamps observed)",
		what, tally.expected, tally.read, tally.identicalBodies, tally.identical, tally.gzippedHead, tally.gzippedBase, tally.goneHead, tally.goneBase)
	if len(tally.differences) == 0 {
		return
	}
	t.Errorf("%s: %d of %d comparisons differ; the first: %s", what, len(tally.differences), tally.expected, tally.differences[0])
	for _, difference := range tally.differences[1:min(len(tally.differences), 20)] {
		t.Logf("%s: also: %s", what, difference)
	}
}

type v1Pair struct {
	head, base *dispatchProcess
	reader     *v1Reader
	blocks     v1StreamBlocks
}

func startV1Pair(t *testing.T, databaseURL, baseServer string, roster *v1Roster, login string) *v1Pair {
	t.Helper()
	return startV1PairWithHead(t, databaseURL, "", baseServer, roster, login)
}

func startV1ListPair(t *testing.T, databaseURL, baseServer string, roster *v1Roster, login string) *v1Pair {
	t.Helper()
	headServer := os.Getenv(v1CompareHeadServerEnv)
	if headServer == "" {
		t.Fatalf("%s must name the head's evidence build with the same clock-input overlay as %s", v1CompareHeadServerEnv, v1CompareBaseServerEnv)
	}
	blocks := readV1StreamBlocks(t)
	pair := startV1PairWithHead(t, databaseURL, headServer, baseServer, roster, login)
	pair.blocks = blocks
	return pair
}

func startV1PairWithHead(t *testing.T, databaseURL, headServer, baseServer string, roster *v1Roster, login string) *v1Pair {
	t.Helper()
	options := dispatchOptions{Binary: headServer, SigningKey: v1CompareSigningKey, Env: map[string]string{"ENVOY_URL": roster.server.URL}}
	pair := &v1Pair{head: startDispatchProcessWith(t, databaseURL, options), reader: newV1Reader(t, login)}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\nthe head's:\n%s", dispatchOutputHeading, pair.head.Output.String())
		}
	})
	pair.head.waitHealthy(t)
	options.Binary = baseServer
	pair.base = startDispatchProcessWith(t, databaseURL, options)
	pair.reader.base, pair.reader.baseIsHead = pair.base, baseServer != os.Getenv(v1CompareBaseServerEnv)
	t.Cleanup(func() { pair.reader.reportAdded(t) })
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\nthe base's:\n%s", dispatchOutputHeading, pair.base.Output.String())
		}
	})
	pair.base.waitHealthy(t)
	return pair
}

func (pair *v1Pair) compare(t *testing.T, read v1CompareRead, between func(head v1Answer)) v1Comparison {
	t.Helper()
	c := v1Comparison{read: read, head: pair.reader.read(t, pair.head, read)}
	if between != nil {
		between(c.head)
	}
	c.base = pair.reader.read(t, pair.base, read)
	return c
}

func (pair *v1Pair) compareList(t *testing.T, read v1CompareRead, between func(head v1Answer)) v1Comparison {
	t.Helper()
	c := pair.compare(t, read, between)
	c.head.requireGoneTakeable(t, read.name+" (head)", v1CompareNow)
	c.base.requireGoneTakeable(t, read.name+" (base)", v1CompareNow)
	return c
}

func (pair *v1Pair) compareAllLists(t *testing.T, cases []v1CompareCase, tally *v1Tally) {
	t.Helper()
	for _, c := range cases {
		reads := c.reads()
		tally.expected += len(reads)
		for _, read := range reads {
			tally.add(pair.compareList(t, read, nil))
		}
	}
}

func v1Listed(t *testing.T, what string, body []byte) []struct{ Key, Title string } {
	t.Helper()
	var listed []struct{ Key, Title string }
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatalf("decode %s: %v: %.300s", what, err, body)
	}
	return listed
}

func TestTheV1RawByteComparisonRejectsAOneNanosecondClockChange(t *testing.T) {
	t.Parallel()
	baseServer, laterServer := os.Getenv(v1CompareBaseServerEnv), os.Getenv(v1CompareLaterServerEnv)
	if baseServer == "" && os.Getenv(v1CompareHeadServerEnv) == "" && laterServer == "" {
		t.Skip("the v1 evidence binaries are unset; issue-list-run.sh v1-same builds them before this small HTTP proof")
	}
	if baseServer == "" || os.Getenv(v1CompareHeadServerEnv) == "" || laterServer == "" {
		t.Fatalf("%s, %s and %s must name the base, head and head-plus-1ns evidence builds", v1CompareBaseServerEnv, v1CompareHeadServerEnv, v1CompareLaterServerEnv)
	}
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(t.Context(), database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed the small HTTP proof: %v", err)
	}
	roster := startV1Roster(t, v1SessionRoutes(t, database))
	var knownGone string
	if err := database.Pool.QueryRow(t.Context(), `
		select key from issues
		where project_key = $1 and claimed_by->>'kind' = 'session'
		  and not (claimed_by->>'id' = any($2::text[]))
		order by key collate "C" limit 1
	`, corpus.LargestProject, roster.holders).Scan(&knownGone); err != nil {
		t.Fatalf("find a known claimed session omitted from the roster: %v", err)
	}
	reads := v1CompareCase{name: "the small HTTP clock proof", query: v1Query("project", corpus.LargestProject)}.readsAt("")
	fixed, err := time.Parse(time.RFC3339Nano, v1CompareNow)
	if err != nil {
		t.Fatal(err)
	}
	later := fixed.Add(time.Nanosecond).Format(time.RFC3339Nano)
	requireKnownGone := func(t *testing.T, what string, answer v1Answer, want string) {
		t.Helper()
		if answer.status != http.StatusOK || answer.cut != nil {
			t.Fatalf("%s: status=%d cut=%v body=%.300s", what, answer.status, answer.cut, answer.body)
		}
		var listed []struct {
			Key      string
			Liveness struct {
				HolderState string  `json:"holder_state"`
				LastSeen    *string `json:"last_seen"`
				TakeableAt  string  `json:"takeable_at"`
			} `json:"claim_liveness"`
		}
		if err := json.Unmarshal(answer.body, &listed); err != nil {
			t.Fatalf("%s: decode the response: %v", what, err)
		}
		for _, issue := range listed {
			if issue.Key == knownGone {
				live := issue.Liveness
				if live.HolderState != "gone" || live.LastSeen != nil || live.TakeableAt != want {
					t.Fatalf("%s: known gone holder at %s: %+v, want gone, null last_seen and takeable_at=%s", what, knownGone, live, want)
				}
				return
			}
		}
		t.Fatalf("%s: the response omitted known gone-holder issue %s", what, knownGone)
	}
	equal := func(t *testing.T, titleControl bool) {
		t.Helper()
		pair := startV1ListPair(t, database.Pool.Config().ConnString(), baseServer, roster, corpus.PinnedBy)
		var tally v1Tally
		tally.expected = len(reads)
		for _, read := range reads {
			comparison := pair.compareList(t, read, nil)
			requireKnownGone(t, read.name+" (head)", comparison.head, v1CompareNow)
			requireKnownGone(t, read.name+" (base)", comparison.base, v1CompareNow)
			tally.add(comparison)
		}
		tally.report(t, "small HTTP proof with equal clock inputs")
		if titleControl {
			v1NegativeControl(t, pair, database, corpus)
		}
	}
	if !t.Run("equal clocks and title mutation", func(t *testing.T) { equal(t, true) }) {
		return
	}
	if !t.Run("one-sided clock advanced 1ns", func(t *testing.T) {
		pair := startV1ListPair(t, database.Pool.Config().ConnString(), laterServer, roster, corpus.PinnedBy)
		for _, read := range reads {
			comparison := pair.compare(t, read, nil)
			requireKnownGone(t, read.name+" (fixed head)", comparison.head, v1CompareNow)
			requireKnownGone(t, read.name+" (head plus 1ns)", comparison.base, later)
			comparison.head.requireGoneTakeable(t, read.name+" (fixed head)", v1CompareNow)
			comparison.base.requireGoneTakeable(t, read.name+" (head plus 1ns)", later)
			difference := comparison.difference()
			for _, want := range []string{read.name, "takeable_at", v1CompareNow, later} {
				if !strings.Contains(difference, want) {
					t.Fatalf("the raw comparator did not identify %q after a one-sided 1ns clock change: %s", want, difference)
				}
			}
			t.Logf("the raw comparator rejected the one-sided 1ns timestamp change: %s", difference)
		}
	}) {
		return
	}
	t.Run("equal clocks restored for acceptance", func(t *testing.T) { equal(t, false) })
	t.Logf("small HTTP proof: %d corpus projects, %d seeded issues, known gone-holder issue %s, fixed Now %s and control Now %s",
		len(corpus.Projects), corpus.Issues, knownGone, v1CompareNow, later)
}

// TestEveryChangedV1IssueListFormAnswersTheBaseBytes reads the issue list of /api/v1 from two
// servers on one seeded database. DISPATCH_HEAD_SERVER and DISPATCH_BASE_SERVER name builds of
// their respective source revisions with the identical evidence-only clock-input overlay at
// routes.mountOn, after listener construction, and the head boots first on its own migrations. Each
// read must have matching status, v1AnswerHeaders and unchanged response bytes after gzip decoding.
// Production is the default corpus; ISSUE_LIST_V1_CORPUS=access-tree selects AccessTree.
//
// The reads are: every case of v1CompareMatrix, with and without Dispatch-Trees: 1, in identity and
// in gzip, at the present and at a cut, refusals at the cut included; a page of each of its lists in
// both orders, plain and in gzip, and in the default order once at the cut; listings whose rows fill
// the stream's blocks exactly (compareV1Blocks); and the lists with route_status that need the
// listener or do not (v1RosterNeeds), while it answers, while it refills and while it is down. Every
// member that an issue of the listing declares must hold a value in at least one compared body, and
// the test names each that is empty in all of them. Each build's first list response must carry a
// unique cold reason tree on the final row of a verified nonempty final block. Gone-holder
// takeable_at values must equal the fixed input v1CompareNow, without replacing any output.
//
// Then it writes in the database each stored state the listing refuses while it resolves a row,
// a parent chain past refs.IssueDepthCap and a claim that does not decode as an actor, once with
// the row in the first block of the unpaged listing and once after it (v1RefusedRows): in the
// first block the head answers the base's 500 with the same bytes; after it, the one difference the
// run allows, the head's 200 body ends early and its request line reads aborted=true and
// stream_end=database, while the base answers 500 or, where it streams the listing too, cuts its own
// body in the same way. A listing that is one block of the head's has no write before that row, so the
// head answers 500 there too.
//
// Such a claim on an issue with a live route is refused by the list and the page of
// route_status=live. The list and the page of route_status=no_holder leave the issue out: they answer
// what the base does once the claim is repaired, where the base, which resolves every row before it
// filters, may refuse.
//
// A reader who does not see one project reads the lists and a page of each beside the base, and no
// answer names an issue of that project as a parent or as the source of a priority.
//
// It has two negative controls. One changes the title of an issue a present case lists between the
// two reads, and requires the comparison to name that case and the changed title. The other takes
// every due date away, and requires equal bodies and the member check to name due_date alone.
// Where ISSUE_LIST_V1_SCALE=1, the Job's v1-same mode, it reads the unpaged listings of Scale(7558)
// and Scale(75580) from two builds on a database of each.
//
// It skips, naming the build of the base, where DISPATCH_BASE_SERVER is unset, as CI leaves it.
func TestEveryChangedV1IssueListFormAnswersTheBaseBytes(t *testing.T) {
	t.Parallel()
	baseServer := os.Getenv(v1CompareBaseServerEnv)
	if baseServer == "" {
		t.Skip(v1CompareBaseServerEnv + " is unset: it must name the base's evidence build; " +
			"packages/envoy/loadtest/job/issue-list-run.sh v1-same builds both revisions with the identical clock-input overlay; CI leaves it unset")
	}
	profile := issuelistseed.Production
	switch corpus := os.Getenv(v1CompareCorpusEnv); corpus {
	case "", issuelistseed.Production.String():
	case issuelistseed.AccessTree.String():
		profile = issuelistseed.AccessTree
	default:
		t.Fatalf("%s=%q names no corpus: %s or %s", v1CompareCorpusEnv, corpus, issuelistseed.Production, issuelistseed.AccessTree)
	}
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

func compareV1Corpus(t *testing.T, baseServer string, profile issuelistseed.Profile) {
	ctx := context.Background()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, profile)
	if err != nil {
		t.Fatalf("seed %s: %v", profile, err)
	}
	fillV1IssueFields(t, database)
	finalKey, finalReason := writeV1NoneComponents(t, database, corpus.LargestProject)
	writeV1Priority(t, database, v1EmptyPriority)
	writeV1Priority(t, database, v1ClosedPriority, v1ClosedLeaf(t, database))
	writeV1RosterNeeds(t, database, corpus.PinnedBy)
	var cancelled string
	if err := database.Pool.QueryRow(ctx, `
		update events e set payload = e.payload || '{"close": {"disposition": "cancelled"}}'::jsonb
		where e.id = (
			select c.id from issues i join events c on c.issue_key = i.key and c.type = 'issue.closed' and c.seq <= i.last_seq
			where i.project_key = $1 and i.status = 'done' order by i.key, c.seq desc limit 1)
		returning e.issue_key`, corpus.LargestProject).Scan(&cancelled); err != nil {
		t.Fatalf("cancel one close: %v", err)
	}
	t.Logf("ZA the close of %s is cancelled", cancelled)
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	f := readV1Fixture(t, database, corpus)
	roster := startV1Roster(t, f.sessionRoutes)
	pair := startV1ListPair(t, database.Pool.Config().ConnString(), baseServer, roster, corpus.PinnedBy)
	tally := v1Tally{members: v1IssueMembers()}
	requireV1ReasonTrees(t, pair, database, corpus.LargestProject, finalKey, finalReason, &tally)
	f.priorityAfter = v1PriorityCursor(t, pair.reader, pair.head, corpus.Priorities[0].ID)
	if baseAfter := v1PriorityCursor(t, pair.reader, pair.base, corpus.Priorities[0].ID); baseAfter != f.priorityAfter {
		t.Fatalf("the first priority pages answered different cursors: head=%q base=%q", f.priorityAfter, baseAfter)
	}
	cases := v1CompareMatrix(f)
	var up, silent []v1CompareCase
	for _, c := range cases {
		if c.silent {
			silent = append(silent, c)
		} else {
			up = append(up, c)
		}
	}
	t.Logf("%s: %d corpus projects, %d issues; head evidence binary %s, base evidence binary %s, fixed Now %s; %d named cases, %d of them with no answer from the listener, each read 4 ways at the present and 4 at %s, a page of another case's list 2 ways and at most once there; the head streams %d issues and then up to %d a block",
		profile, len(corpus.Projects), f.issues, os.Getenv(v1CompareHeadServerEnv), baseServer, v1CompareNow, len(cases), len(silent), v1CompareCut, pair.blocks.first, pair.blocks.largest)

	pair.compareAllLists(t, up, &tally)
	streamed := v1StreamedAnswers(pair.head)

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

	before := v1StreamedAnswers(pair.head)
	t.Run("listings that fill the stream's blocks", func(t *testing.T) { compareV1Blocks(t, pair, database, corpus.LargestProject, &tally) })
	t.Run("route_status with a listener that answers", func(t *testing.T) { compareV1RosterNeeds(t, pair, nil, &tally) })
	t.Run("a claim that does not decode as an actor, beside a route_status", func(t *testing.T) { compareV1RefusedByRouteStatus(t, pair, database) })
	for _, listener := range v1SilentListeners {
		t.Run("route_status while the listener is "+listener.name, func(t *testing.T) {
			listener.silence(roster)
			judged := v1CompareRead{name: "route_status live while the listener is " + listener.name, path: "/api/v1/issues?route_status=live"}
			testwait.Until(t, "the head to answer a judged route_status "+listener.code, func() (string, bool) {
				answer := pair.reader.read(t, pair.head, judged)
				return fmt.Sprintf("%d %.200s", answer.status, answer.body), bytes.Contains(answer.body, []byte(listener.code))
			})
			named := slices.Clone(silent)
			for index := range named {
				named[index].name += ", the listener " + listener.name
			}
			pair.compareAllLists(t, named, &tally)
			compareV1RosterNeeds(t, pair, &listener, &tally)
		})
	}
	t.Run("listings that fill the stream's blocks with no listener", func(t *testing.T) {
		pair.compareRoutedBlocks(t, database, "unknown", "role:nobody", &tally)
	})
	t.Run("a reader who does not see every project", func(t *testing.T) { compareV1HiddenProject(t, pair, database, corpus, &tally) })
	t.Logf("%s: the head streamed %d of its comparison answers (their request lines carry stream_fetches)", profile, streamed+v1StreamedAnswers(pair.head)-before)
	tally.report(t, "the issue list of /api/v1 over "+profile.String())
	if empty := tally.members.empty(); len(empty) > 0 {
		t.Fatalf("no compared body holds a value of these members of an issue: %s", strings.Join(empty, ", "))
	}
	t.Run("the negative control: no issue has a due date", func(t *testing.T) {
		v1NoDueDateControl(t, pair, database, tally.members)
	})
}

func compareV1HiddenProject(t *testing.T, pair *v1Pair, database *store.Store, corpus issuelistseed.Corpus, tally *v1Tally) {
	t.Helper()
	ctx := context.Background()
	private, login := corpus.PrivateProject, corpus.Outsider
	if private == "" {
		login = issuelistseed.Login(1)
		if err := database.Pool.QueryRow(ctx, `
			select above.project_key from issues i join issues above on above.key = i.parent_key
			where above.project_key not in (i.project_key, $1) group by 1 order by count(*) desc, 1 limit 1`, corpus.LargestProject).Scan(&private); err != nil {
			t.Fatalf("find a project with children in another one: %v", err)
		}
		execV1(t, database, "make "+private+" private", `update projects set visibility = 'private' where key = $1`, private)
	}
	var parents, sources int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where above.project_key = $1), count(*) filter (where source.project_key = $1)
		from issues i join issue_resolved r on r.issue_key = i.key
		left join issues above on above.key = i.parent_key left join issues source on source.key = r.priority_source
		where i.project_key <> $1`, private).Scan(&parents, &sources); err != nil {
		t.Fatalf("count what %s gives the issues of other projects: %v", private, err)
	}
	if parents == 0 || sources == 0 {
		t.Fatalf("%s holds the parent of %d issues of other projects and the priority of %d, want some of each", private, parents, sources)
	}
	priority := v1Query("advances", corpus.Priorities[0].ID)
	for _, query := range []string{
		"", "order=rank", "open=true", v1Query("project", corpus.LargestProject), v1Query("parent", corpus.ParentOf20),
		priority, priority + "&open=true", "advances=any", "limit=250", "order=rank&limit=250", priority + "&limit=250",
	} {
		c := v1CompareCase{name: "a reader who does not see " + private + ": " + cmp.Or(query, "every issue"), query: query, derived: true}
		for _, read := range c.reads() {
			read.login = login
			tally.expected++
			compared := pair.compareList(t, read, nil)
			tally.add(compared)
			for _, member := range []string{"parent", "priority_from"} {
				if named := []byte(`"` + member + `":"` + private + `-`); bytes.Contains(compared.head.body, named) {
					t.Errorf("%s as %s: the head names an issue of %s as %s", read.name, login, private, member)
				}
			}
		}
	}
	t.Logf("%s reads without %s, which holds the parent of %d issues of other projects and the priority of %d", login, private, parents, sources)
}

type v1RosterNeed struct {
	project, holds string
	needed         bool
}

var v1RosterNeeds = []v1RosterNeed{
	{project: "NEEDROUTE", holds: "one open issue with a route and no session's claim", needed: true},
	{project: "NEEDCLAIM", holds: "one open issue with a session's claim and no route", needed: true},
	{project: "NEEDNONE", holds: "an open issue with a person's claim and a closed one with a route"},
}

func (need v1RosterNeed) label() string { return strings.ToLower(need.project) }

func writeV1RosterNeeds(t *testing.T, database *store.Store, pinnedBy string) {
	t.Helper()
	execV1(t, database, "write the projects of v1RosterNeeds", `
		insert into projects (key, name, default_assignee, next_number)
		select key, 'Project ' || key, 'person-0', 3 from unnest(array['NEEDROUTE', 'NEEDCLAIM', 'NEEDNONE']) key`)
	execV1(t, database, "write the issues of v1RosterNeeds", `
		insert into issues (key, project_key, number, title, status, labels, route, claimed_by, claimed_at, created_by, rank, created_at, closed_at)
		select i.project || '-' || i.number, i.project, i.number, 'Issue ' || i.number || ' of ' || i.project, i.status, array[lower(i.project)],
		       i.route, i.claim::jsonb, case when i.claim is not null then $1::timestamptz end,
		       '{"kind":"user","id":"person-0"}'::jsonb, 'n' || i.number, $1, case when i.status = 'done' then $1::timestamptz end
		from (values
			('NEEDROUTE', 1, 'todo', null, null),
			('NEEDROUTE', 2, 'todo', 'role:implementer', null),
			('NEEDCLAIM', 1, 'todo', null, null),
			('NEEDCLAIM', 2, 'todo', null, '{"kind":"session","id":"a-claimant"}'),
			('NEEDNONE', 1, 'todo', null, '{"kind":"user","id":"person-1"}'),
			('NEEDNONE', 2, 'done', 'role:implementer', null)
		) i (project, number, status, route, claim)`, issuelistseed.Epoch)
	execV1(t, database, "pin the issues of v1RosterNeeds", `
		insert into user_issue_state (login, issue_key, pinned) select $1, key, true from issues where project_key like 'NEED%'`, pinnedBy)
}

func compareV1RosterNeeds(t *testing.T, pair *v1Pair, listener *v1SilentListener, tally *v1Tally) {
	t.Helper()
	for _, need := range v1RosterNeeds {
		for _, filter := range []struct{ name, query string }{
			{"its project", v1Query("project", need.project)},
			{"its project in rank order", v1Query("project", need.project, "order", "rank")},
			{"its label across projects", v1Query("label", need.label())},
			{"its label across projects in rank order", v1Query("label", need.label(), "order", "rank")},
			{"its label among the caller's pins", v1Query("label", need.label(), "pinned", "true")},
		} {
			for _, status := range v1RouteStatuses {
				answers, code, retryAfter := http.StatusOK, "", ""
				if listener != nil && need.needed && status != "unknown" {
					answers, code, retryAfter = http.StatusServiceUnavailable, listener.code, listener.retryAfter
				}
				lists := need.project == "NEEDROUTE" && (listener == nil && status == "live" || listener != nil && status == "unknown")
				for _, paged := range []string{"", "&limit=5"} {
					query := filter.query + "&" + v1Query("route_status", status) + paged
					read := v1CompareCase{name: query + ", over " + need.holds + ", by " + filter.name, query: query}.readsAt("")[0]
					c := pair.compareList(t, read, nil)
					tally.expected++
					tally.add(c)
					if c.base.status != answers || !bytes.Contains(c.base.body, []byte(code)) || c.base.header.Get("Retry-After") != retryAfter {
						t.Errorf("UNKNOWN: %s: the base answered %d with Retry-After %q, want %d %s with %q: %.300s",
							read.name, c.base.status, c.base.header.Get("Retry-After"), answers, code, retryAfter, c.base.body)
					}
					if holds := bytes.Contains(c.base.body, []byte(`"key":`)); holds != lists {
						t.Errorf("UNKNOWN: %s: the base lists an issue: %v, want %v: %.300s", read.name, holds, lists, c.base.body)
					}
				}
			}
		}
	}
}

func writeV1Blocks(t *testing.T, database *store.Store, blocks v1StreamBlocks, like string) {
	t.Helper()
	every := blocks.first + blocks.largest
	seedV1(t, database, "write the project of whole blocks", func(ctx context.Context, tx pgx.Tx) error {
		for _, step := range []struct {
			what, statement string
			arguments       []any
		}{
			{"the project", `
				insert into projects (key, name, default_assignee, next_number)
				values ($1, 'Listings of whole blocks', 'person-0', $2::int + 1)`, []any{v1BlocksProject, every}},
			{"the pause of the triggers that resolve one issue at a time", `
				alter table issues disable trigger issues_issue_resolved_insert, disable trigger issues_priority_members_insert`, nil},
			{"the issues", `
				insert into issues (key, project_key, number, title, status, labels, parent_key, priority, assignee, repo, due_date,
				                    created_by, claimed_by, claimed_at, rank, created_at)
				select $1 || '-' || n, $1, n, model.title, 'todo',
				       model.labels || case when n <= $2::int then array[$4::text] else '{}'::text[] end,
				       case when n = 1 or n = $2 + 1 then null when n <= $2 then $1 || '-1' else $1 || '-' || ($2 + 1) end,
				       model.priority, model.assignee, model.repo, model.due_date, model.created_by, model.claimed_by, model.claimed_at,
				       'b' || lpad(n::text, 6, '0'), $5::timestamptz + n * interval '1 second'
				from generate_series(1, $3::int) n
				join (
					select i.*, row_number() over (order by i.number) - 1 as place, count(*) over () as models
					from issues i where i.project_key = $6
				) model on model.place = n % model.models
				order by n`, []any{v1BlocksProject, blocks.first, every, v1FirstBlockLabel, issuelistseed.Epoch, like}},
			{"the deferred triggers", `set constraints all immediate`, nil},
			{"the end of the pause", `
				alter table issues enable trigger issues_issue_resolved_insert, enable trigger issues_priority_members_insert`, nil},
			{"the resolved values", `
				select public.issue_resolved_recompute(array(select key from issues where project_key = $1), false)`, []any{v1BlocksProject}},
		} {
			if _, err := tx.Exec(ctx, step.statement, step.arguments...); err != nil {
				return fmt.Errorf("%s: %w", step.what, err)
			}
		}
		return nil
	})
	first, second := v1BlocksProject+"-1", v1BlocksProject+"-"+strconv.Itoa(blocks.first+1)
	writeV1Priority(t, database, v1BlocksPriority, first, second)
	writeV1Priority(t, database, v1FirstBlockPriority, first)
	execV1(t, database, "analyze", `analyze`)
}

func compareV1Blocks(t *testing.T, pair *v1Pair, database *store.Store, like string, tally *v1Tally) {
	t.Helper()
	blocks := pair.blocks
	every := blocks.first + blocks.largest
	writeV1Blocks(t, database, blocks, like)

	project := v1Query("project", v1BlocksProject)
	pair.compareBlocks(t, "a first block and a largest one, both full", project, every, tally)
	pair.compareBlocks(t, "a first block and a largest one, both full, in rank order", project+"&order=rank", every, tally)
	pair.compareBlocks(t, "one first block, full", project+"&"+v1Query("label", v1FirstBlockLabel), blocks.first, tally)
	for _, open := range []string{"", "&open=true"} {
		pair.compareBlocks(t, "one priority over a first block and a largest one, both full", v1Query("advances", v1BlocksPriority)+open, every, tally)
		pair.compareBlocks(t, "one priority over one first block, full", v1Query("advances", v1FirstBlockPriority)+open, blocks.first, tally)
	}
	pair.compareRoutedBlocks(t, database, "live", "role:implementer", tally)
	pair.compareRoutedBlocks(t, database, "holder_unresponsive", "session:"+v1RosterClaimant, tally)
	pair.compareRoutedBlocks(t, database, "no_holder", "role:nobody", tally)
}

func (pair *v1Pair) compareRoutedBlocks(t *testing.T, database *store.Store, status, route string, tally *v1Tally) {
	t.Helper()
	blocks := pair.blocks
	query := v1Query("project", v1BlocksProject, "route_status", status)
	routeV1Blocks(t, database, 0, route)
	pair.compareBlocks(t, "every issue "+status, query, blocks.first+blocks.largest, tally)
	routeV1Blocks(t, database, blocks.largest, route)
	pair.compareBlocks(t, "a largest block of issues without a route before one first block "+status, query, blocks.first, tally)
}

func routeV1Blocks(t *testing.T, database *store.Store, after int, route string) {
	t.Helper()
	execV1(t, database, "route the issues of whole blocks",
		`update issues set route = case when number > $2 then $3 end where project_key = $1`, v1BlocksProject, after, route)
}

func (pair *v1Pair) compareBlocks(t *testing.T, name, query string, issues int, tally *v1Tally) {
	t.Helper()
	fetches := strconv.Itoa(pair.blocks.fetches(issues))
	for _, read := range (v1CompareCase{name: name + ": " + query, query: query}).plainAndGzip() {
		c := pair.compareList(t, read, nil)
		tally.expected++
		tally.add(c)
		if listed := v1WholeIssues(c.base.body); listed != issues {
			t.Errorf("UNKNOWN: %s: the base lists %d issues, want %d", read.name, listed, issues)
		}
		if line := v1RequestLine(t, pair.head, c.head.agent); accesslogtest.Field(line, "stream_fetches") != fetches {
			t.Errorf("%s: the head's request line does not read stream_fetches=%s: %s", read.name, fetches, line)
		}
	}
}

func seedV1(t *testing.T, database *store.Store, what string, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
			return err
		}
		return write(ctx, tx)
	}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func execV1(t *testing.T, database *store.Store, what, statement string, arguments ...any) (rows int64) {
	t.Helper()
	seedV1(t, database, what, func(ctx context.Context, tx pgx.Tx) error {
		written, err := tx.Exec(ctx, statement, arguments...)
		rows = written.RowsAffected()
		return err
	})
	return rows
}

func writeV1Priority(t *testing.T, database *store.Store, id string, advancedBy ...string) {
	t.Helper()
	execV1(t, database, "write the priority "+id, `
		insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('priority', $1, 'priority', 'project', 'live', jsonb_build_object('title', $1::text, 'owner', 'person-0', 'rank', $1::text, 'description', ''),
		        $2, '{"kind":"user","id":"person-0"}'::jsonb, 0)`, id, issuelistseed.Epoch)
	execV1(t, database, "write the state of "+id+" and the issues that advance it", `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select from_kind, from_id, kind, to_kind, to_id, $2::timestamptz, '{"kind":"user","id":"person-0"}'::jsonb, 0
		from (
			select 'priority' as from_kind, $1::text as from_id, 'state' as kind, 'value' as to_kind, 'live' as to_id
			union all
			select 'issue', key, 'advances', 'priority', $1 from unnest($3::text[]) key
		) stated`, id, issuelistseed.Epoch, advancedBy)
}

func v1ClosedLeaf(t *testing.T, database *store.Store) string {
	t.Helper()
	var key string
	if err := database.Pool.QueryRow(context.Background(), `
		select key from issues i
		where closed_at is not null and not exists (select 1 from issues child where child.parent_key = i.key)
		order by key limit 1`).Scan(&key); err != nil {
		t.Fatalf("read a closed issue with no child: %v", err)
	}
	return key
}

func fillV1IssueFields(t *testing.T, database *store.Store) {
	t.Helper()
	actor := `{"kind":"session","id":"` + v1RosterClaimant + `","origin":{"host":"work-host","machine":"work-machine","cwd":"/work","tmux":"tmux-1","pane":"%1","session_title":"holds it"},
		"owner":"person-0","service":"legion","project":"P01","act":{"session":"act-session","session_proven":true,"token_id":"token-1","token_name":"a token","scopes":["issues:write"],"agent":"tester","run":"run-1"},"proven":true}`
	for _, statement := range []string{
		`update issues set due_date = date '2026-11-20' + number % 60 where number % 7 = 2`,
		`update issues set tasks_total = 2 + number % 9, tasks_done = 1 where number % 5 = 1`,
		`insert into artifacts (id, project_key, issue_key, slug, name, kind, is_primary, created_by, created_at)
			select md5('compare spec/' || key)::uuid, project_key, key, 'spec', 'spec.md', 'doc', true, created_by, created_at
			from issues where number % 6 = 3`,
		`insert into asks (issue_key, author, question, state, created_at)
			select key, created_by, 'Which way?', 'open', created_at from issues where number % 40 = 7`,
		`insert into delivery_rank_issue_revisions (issue_key, revision) select key, 1 + number % 5 from issues where number % 3 = 0
			on conflict (issue_key) do update set revision = excluded.revision`,
		`insert into issue_component_members (issue_key, project_key, component_id)
			select i.key, i.project_key, 'retired-part' from issues i join issue_components c on c.issue_key = i.key and c.mode = 'explicit'
			where i.number % 2 = 0`,
		`update issues set created_by = '` + actor + `' where number % 11 = 1`,
		`update issues set claimed_by = '` + actor + `', claimed_at = updated_at where closed_at is null and number % 13 = 0`,
		`update events set actor = '` + actor + `' where type = 'issue.updated' and payload->'changed' @> '"status"'::jsonb and id % 3 = 0`,
	} {
		if execV1(t, database, fmt.Sprintf("fill the fields of the compared issues: %.120s", statement), statement) == 0 {
			t.Fatalf("UNKNOWN: this statement filled no field of a compared issue: %.120s", statement)
		}
	}
}

func v1NoDueDateControl(t *testing.T, pair *v1Pair, database *store.Store, members v1Members) {
	execV1(t, database, "take every due date away", `update issues set due_date = null where due_date is not null`)
	control := v1Tally{members: maps.Clone(members)}
	control.members["due_date"] = false
	control.expected++
	control.add(pair.compareList(t, v1CompareCase{name: "the listing of every issue, none with a due date"}.readsAt("")[2], nil))
	control.report(t, "every issue, none with a due date")
	if empty := control.members.empty(); !slices.Equal(empty, []string{"due_date"}) {
		t.Fatalf("with no due date in the corpus, the member check names %v, want due_date alone", empty)
	}
	t.Logf("the negative control: no issue has a due date, the two bodies are equal, and the member check names due_date")
}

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

func v1StreamedAnswers(p *dispatchProcess) int {
	streamed := 0
	for _, line := range accesslogtest.Lines(p.Output.String()) {
		if strings.HasPrefix(accesslogtest.Field(line, "user_agent"), "v1-compare/") && accesslogtest.Field(line, "stream_fetches") != "" {
			streamed++
		}
	}
	return streamed
}

func v1NegativeControl(t *testing.T, pair *v1Pair, database *store.Store, corpus issuelistseed.Corpus) {
	ctx := context.Background()
	const changed = " (changed between the two reads)"
	read := v1CompareCase{name: "the negative control, project " + corpus.LargestProject, query: v1Query("project", corpus.LargestProject)}.readsAt("")[0]
	var key, title string
	comparison := pair.compareList(t, read, func(head v1Answer) {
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

type v1RefusedRow struct {
	name  string
	write func(t *testing.T, database *store.Store, anchor string, first bool) (row string, repair func())
}

var v1RefusedRows = []v1RefusedRow{
	{name: "a parent chain past the depth cap", write: writeV1Chain},
	{name: "a claim that does not decode as an actor", write: writeV1BrokenClaim},
}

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

func compareV1Refused(t *testing.T, pair *v1Pair, database *store.Store, row v1RefusedRow, first bool) {
	every := v1CompareCase{name: row.name, query: ""}
	whole := pair.reader.read(t, pair.head, every.readsAt("")[0])
	if whole.status != http.StatusOK || whole.cut != nil {
		t.Fatalf("the head's listing of every issue, read for its order: %d (%v): %.300s", whole.status, whole.cut, whole.body)
	}
	listed := v1Listed(t, "the listing of every issue", whole.body)
	blocks := pair.blocks
	if len(listed) <= blocks.first {
		t.Fatalf("the listing of every issue holds %d issues, no more than the stream's first block of %d, so no row of it comes after the first write", len(listed), blocks.first)
	}
	anchor := listed[blocks.first].Key
	if first {
		anchor = listed[0].Key
	}
	refused, repair := row.write(t, database, anchor, first)
	var repairOnce sync.Once
	defer repairOnce.Do(repair)

	inFirstBlock := false
	for offset := 0; offset < blocks.first; offset += 250 {
		limit := min(250, blocks.first-offset)
		read := v1CompareRead{name: fmt.Sprintf("the head's page of %d at %d", limit, offset), path: fmt.Sprintf("/api/v1/issues?limit=%d&offset=%d", limit, offset)}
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
			c := pair.compareList(t, read, nil)
			tally.add(c)
			if c.base.status != http.StatusInternalServerError {
				t.Errorf("%s: the base answered %d, want its 500 for the row %s", read.name, c.base.status, refused)
			}
		}
		tally.report(t, fmt.Sprintf("%s at %s, in the first block of %d rows", row.name, refused, blocks.first))
		return
	}

	cutInStream := func(p *dispatchProcess, answer v1Answer) bool {
		line := v1RequestLine(t, p, answer.agent)
		return answer.status == http.StatusOK && answer.cut != nil && accesslogtest.Field(line, "aborted") == "true" && accesslogtest.Field(line, "stream_end") == "database"
	}
	inOneBlock := len(listed) < blocks.largest
	var cuts []v1Comparison
	for _, read := range reads {
		c := pair.compareList(t, read, nil)
		if refuses := c.base.status == http.StatusInternalServerError && c.base.cut == nil; !refuses && !cutInStream(pair.base, c.base) {
			t.Errorf("%s: the base answered %d (%v), want its 500 for the row %s or, from a base that streams the listing, a 200 cut early: %s",
				read.name, c.base.status, c.base.cut, refused, v1RequestLine(t, pair.base, c.base.agent))
		}
		if inOneBlock {
			if c.head.status != http.StatusInternalServerError || c.head.cut != nil {
				t.Errorf("%s: the head answered %d (%v), want a whole 500 for the row %s of a listing of one block, %d rows", read.name, c.head.status, c.head.cut, refused, len(listed))
			}
			continue
		}
		if !cutInStream(pair.head, c.head) {
			t.Errorf("%s: the head answered %d with a body that ended %v, want a 200 whose body ends early at the row %s after its first write and whose request line reads aborted=true and stream_end=database: %s",
				read.name, c.head.status, c.head.cut, refused, v1RequestLine(t, pair.head, c.head.agent))
			continue
		}
		cuts = append(cuts, c)
	}
	repairOnce.Do(repair)
	for _, c := range cuts {
		repaired := pair.reader.read(t, pair.base, c.read)
		rows := v1WholeIssues(c.head.body)
		repaired.requireGoneTakeable(t, c.read.name+" (repaired base)", v1CompareNow)
		head, base := c.head.body, repaired.body
		if repaired.status != http.StatusOK || repaired.cut != nil || !bytes.HasPrefix(base, head) || rows != blocks.first {
			at := 0
			for at < min(len(head), len(base)) && head[at] == base[at] {
				at++
			}
			t.Errorf("%s: the head's cut body of %d bytes and %d whole issues is not the first block of the base's listing once %s is repaired (%d, %d bytes, %v): they first differ at byte %d: head %q, base %q",
				c.read.name, len(c.head.body), rows, refused, repaired.status, len(repaired.body), repaired.cut,
				at, head[max(at-60, 0):min(at+60, len(head))], base[max(at-60, 0):min(at+60, len(base))])
			continue
		}
		t.Logf("the one difference the run allows, %s at %s after the first block: %s: the head's 200 body ends after %d bytes and %d whole issues (%v), its request line reads aborted=true and stream_end=database, and the base answers %d (%v) after %d bytes",
			row.name, refused, c.read.name, len(c.head.body), rows, c.head.cut, c.base.status, c.base.cut, len(c.base.body))
	}
}

func compareV1RefusedByRouteStatus(t *testing.T, pair *v1Pair, database *store.Store) {
	reads := func(status string) []v1CompareRead {
		path := "/api/v1/issues?route_status=" + status
		return []v1CompareRead{{name: "route_status=" + status, path: path}, {name: "a page of route_status=" + status, path: path + "&limit=50"}}
	}
	matches := func(status string) []struct{ Key, Title string } {
		t.Helper()
		read := reads(status)[0]
		answer := pair.reader.read(t, pair.head, read)
		if answer.status != http.StatusOK || answer.cut != nil {
			t.Fatalf("%s: the head answered %d (%v): %.300s", read.name, answer.status, answer.cut, answer.body)
		}
		listed := v1Listed(t, read.name, answer.body)
		if len(listed) == 0 {
			t.Fatalf("%s lists no issue, so it shows nothing of a refused one", read.name)
		}
		return listed
	}
	routed := matches("live")[0].Key
	matches("no_holder")
	refused, repair := writeV1BrokenClaim(t, database, routed, true)
	var repairOnce sync.Once
	defer repairOnce.Do(repair)

	for _, read := range reads("live") {
		if answer := pair.reader.read(t, pair.head, read); answer.status != http.StatusInternalServerError || answer.cut != nil {
			t.Errorf("%s: the head answered %d (%v), want 500: the filter keeps %s, whose claim does not decode", read.name, answer.status, answer.cut, refused)
		}
	}
	var leavesOut []v1Comparison
	for _, read := range reads("no_holder") {
		leavesOut = append(leavesOut, v1Comparison{read: read, head: pair.reader.read(t, pair.head, read)})
		t.Logf("%s, beside %s whose claim does not decode: the base answered %d", read.name, refused, pair.reader.read(t, pair.base, read).status)
	}
	repairOnce.Do(repair)
	for _, c := range leavesOut {
		c.base = pair.reader.read(t, pair.base, c.read)
		if difference := c.difference(); difference != "" || c.head.status != http.StatusOK {
			t.Errorf("the filter leaves %s out, and the head's %d is not the base's answer once its claim is repaired: %s", refused, c.head.status, difference)
		}
	}
}

func v1RequestLine(t *testing.T, p *dispatchProcess, agent string) string {
	t.Helper()
	return testwait.Until(t, "the request line of "+agent, func() (string, bool) {
		for _, line := range accesslogtest.Lines(p.Output.String()) {
			if accesslogtest.Field(line, "user_agent") == agent {
				return line, true
			}
		}
		return "no line yet", false
	})
}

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

func compareV1Scale(t *testing.T, baseServer string, issues int) {
	ctx := context.Background()
	profile := issuelistseed.Scale(issues)
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, profile)
	if err != nil {
		t.Fatalf("seed %s: %v", profile, err)
	}
	finalKey, finalReason := writeV1NoneComponents(t, database, corpus.LargestProject)
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `alter database `+pgx.Identifier{database.Pool.Config().ConnConfig.Database}.Sanitize()+` set enable_material = off`); err != nil {
		t.Fatalf("let a base whose read at a cut would materialize a join end within its statement limit: %v", err)
	}
	pair := startV1ListPair(t, database.Pool.Config().ConnString(), baseServer, startV1Roster(t, v1SessionRoutes(t, database)), corpus.PinnedBy)
	var tally v1Tally
	requireV1ReasonTrees(t, pair, database, corpus.LargestProject, finalKey, finalReason, &tally)
	pair.compareAllLists(t, []v1CompareCase{
		{name: profile.String() + ": every issue", query: ""},
		{name: profile.String() + ": project " + corpus.LargestProject, query: v1Query("project", corpus.LargestProject)},
	}, &tally)
	t.Logf("%s: %d corpus projects, %d seeded issues, 2 named cases and the cold-final-reason read, fixed Now %s",
		profile, len(corpus.Projects), corpus.Issues, v1CompareNow)
	t.Logf("%s: the head streamed %d of its answers (their request lines carry stream_fetches)", profile, v1StreamedAnswers(pair.head))
	tally.report(t, "the issue list of /api/v1 over "+profile.String())
}

func writeV1NoneComponents(t *testing.T, database *store.Store, project string) (key, reason string) {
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
	if err := database.Pool.QueryRow(context.Background(), `
		with final_leaf as (
			select i.key from issues i
			where i.project_key = $1
			  and not exists (select 1 from issues child where child.parent_key = i.key and child.project_key = i.project_key)
			  and not exists (select 1 from issue_components own where own.issue_key = i.key and own.mode = 'explicit')
			order by i.rank desc, i.created_at desc, i.key collate "C" desc limit 1
		)
		update issues i set rank = (select max(rank) || 'z' from issues where project_key = $1)
		from final_leaf where i.key = final_leaf.key returning i.key
	`, project).Scan(&key); err != nil {
		t.Fatalf("place a leaf last by rank in %s: %v", project, err)
	}
	reason = "The cold final-block reason for " + key + ": it touches no **component**."
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issue_components (issue_key, mode, reason) values ($1, 'none', $2)
		on conflict (issue_key) do update set mode = excluded.mode, reason = excluded.reason
	`, key, reason); err != nil {
		t.Fatalf("write the final reason of %s: %v", key, err)
	}
	return key, reason
}

func requireV1ReasonTrees(t *testing.T, pair *v1Pair, database *store.Store, project, key, reason string, tally *v1Tally) {
	t.Helper()
	var stored bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from text_trees where sum = sha256(convert_to($1, 'UTF8')))
	`, reason).Scan(&stored); err != nil {
		t.Fatalf("check the cold reason of %s: %v", key, err)
	}
	if stored {
		t.Fatalf("the reason of %s already has a stored tree before either build's first list read", key)
	}
	read := v1CompareRead{
		name: "the cold final-block reason of project " + project + " (at the present, with Dispatch-Trees: 1, gzip)",
		path: "/api/v1/issues?" + v1Query("project", project, "order", "rank"), trees: true, gzip: true,
	}
	comparison := pair.compareList(t, read, nil)
	tally.expected++
	tally.add(comparison)
	for _, build := range []struct {
		name   string
		answer v1Answer
	}{{"head", comparison.head}, {"base", comparison.base}} {
		answer := build.answer
		if answer.status != http.StatusOK || answer.cut != nil || !answer.gzipped {
			t.Fatalf("%s: the %s answered status=%d cut=%v gzip=%v: %.300s", read.name, build.name, answer.status, answer.cut, answer.gzipped, answer.body)
		}
		var listed []struct {
			Key        string
			Components struct {
				Mode          string
				Reason        string
				InheritedFrom *string `json:"inherited_from"`
			}
			ReasonTree json.RawMessage `json:"components_reason_tree"`
		}
		if err := json.Unmarshal(answer.body, &listed); err != nil {
			t.Fatalf("%s: decode the %s's answer: %v", read.name, build.name, err)
		}
		blocks := pair.blocks
		if len(listed) <= blocks.first {
			t.Fatalf("%s: the %s listed %d issues, want more than the first block of %d", read.name, build.name, len(listed), blocks.first)
		}
		if (len(listed)-blocks.first)%blocks.run == 0 {
			t.Fatalf("%s: the %s's final block holds no issue", read.name, build.name)
		}
		finalStart := blocks.first + (len(listed)-blocks.first-1)/blocks.largest*blocks.largest
		final := listed[len(listed)-1]
		if final.Key != key || final.Components.Mode != "none" || final.Components.Reason != reason || final.Components.InheritedFrom != nil {
			t.Fatalf("%s: the %s's last row is %+v, want %s with its own reason %q", read.name, build.name, final, key, reason)
		}
		if tree := bytes.TrimSpace(final.ReasonTree); len(tree) == 0 || tree[0] != '{' || !bytes.Contains(tree, []byte(`"type"`)) {
			t.Fatalf("%s: the %s's final row %s carries no components_reason_tree object: %s", read.name, build.name, key, final.ReasonTree)
		}
		for index, issue := range listed[:len(listed)-1] {
			if issue.Components.Reason == reason {
				t.Fatalf("%s: the %s's row %d (%s) could prime %s's reason before the final row", read.name, build.name, index, issue.Key, key)
			}
		}
		t.Logf("%s: the %s's unique reason tree is at row %d in the final block [%d,%d)", read.name, build.name, len(listed)-1, finalStart, len(listed))
		if build.name == "head" {
			fetches := blocks.fetches(len(listed))
			line := v1RequestLine(t, pair.head, answer.agent)
			if accesslogtest.Field(line, "stream_fetches") != strconv.Itoa(fetches) {
				t.Fatalf("%s: want %d streamed fetches: %s", read.name, fetches, line)
			}
		}
	}
}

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
