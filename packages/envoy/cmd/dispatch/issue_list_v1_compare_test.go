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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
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

const v1CompareStreamBlock = 500
const v1CompareStreamCap = 1000

const v1CompareSigningKey = "issue-list-v1-compare-signing-key"

const v1CompareNow = "2026-12-25T00:00:00Z"

var v1CompareCut = issuelistseed.Epoch.Add(150 * 24 * time.Hour).UTC().Format(time.RFC3339)

type v1CompareCase struct {
	name       string
	query      string
	rosterDown bool
}

type v1CompareRead struct {
	name        string
	path        string
	trees, gzip bool
	login       string
	ifNoneMatch string
}

func (c v1CompareCase) reads() []v1CompareRead {
	return c.readsAt("", v1CompareCut)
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

type v1Roster struct {
	server   *httptest.Server
	sessions []byte
	holders  []string
	down     atomic.Bool
}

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
	client *http.Client
	login  string
	agents atomic.Int64
}

func newV1Reader(t *testing.T, login string) *v1Reader {
	transport := &http.Transport{DisableCompression: true}
	t.Cleanup(transport.CloseIdleConnections)
	return &v1Reader{client: &http.Client{Transport: transport}, login: login}
}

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

var v1AnswerHeaders = []string{
	"Content-Type", "Content-Encoding", "ETag", "Cache-Control", "Vary", "Link", "Deprecation", "Sunset",
	"Dispatch-As-Of", "Dispatch-As-Of-Absent",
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

type v1Tally struct {
	expected, read, identical int
	identicalBodies           int
	gzippedHead, gzippedBase  int
	goneHead, goneBase        int
	differences               []string
}

func (tally *v1Tally) add(c v1Comparison) {
	if c.completed() {
		tally.read++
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
	return startV1PairWithHead(t, databaseURL, headServer, baseServer, roster, login)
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

// TestEveryChangedV1IssueListFormAnswersTheBaseBytes is c-v1-same, and c-stream's fourth term.
// DISPATCH_HEAD_SERVER and DISPATCH_BASE_SERVER name builds of their respective source revisions
// with the identical evidence-only clock-input overlay at routes.mount, after listener construction.
// Both serve one seeded database, with the head booting first on its own migrations. Each read of
// v1CompareMatrix must have matching status, v1AnswerHeaders and unchanged response bytes after
// gzip decoding: trees/no-trees, identity/gzip, present/cut, including refusals at the cut.
// Production is the default corpus; ISSUE_LIST_V1_CORPUS=access-tree selects AccessTree.
// Each build's first list response must carry a unique cold reason tree on the final row of a
// verified nonempty final block. v1Roster preserves live, unresponsive and omitted holders and
// becomes unavailable for the roster-down cases. Gone-holder takeable_at values must equal the
// fixed input v1CompareNow, without replacing any output.
//
// A base that still runs the priority_members and issue_resolved fills reads the record of each
// again only a second after its last read, and its clock stands still, so the test records the four
// as done before the base starts. The corpus is seeded after the migrations, whose triggers wrote
// every row the fills cover.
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
	finalKey, finalReason := writeV1NoneComponents(t, database, corpus.LargestProject)
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	f := readV1Fixture(t, database, corpus)
	roster := startV1Roster(t, f.sessionRoutes)
	recordV1BaseFills(t, database)
	pair := startV1ListPair(t, database.Pool.Config().ConnString(), baseServer, roster, corpus.PinnedBy)
	var tally v1Tally
	requireV1ReasonTrees(t, pair, database, corpus.LargestProject, finalKey, finalReason, &tally)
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
	t.Logf("%s: %d corpus projects, %d issues; head evidence binary %s, base evidence binary %s, fixed Now %s; %d named cases, %d with the roster down, each read 8 ways at the present and at %s",
		profile, len(corpus.Projects), f.issues, os.Getenv(v1CompareHeadServerEnv), baseServer, v1CompareNow, len(cases), len(down), v1CompareCut)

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

	roster.down.Store(true)
	judged := v1CompareRead{name: "route_status live with the roster down", path: "/api/v1/issues?route_status=live"}
	testwait.Until(t, "the head to answer a judged route_status 503 with the roster down", func() (string, bool) {
		answer := pair.reader.read(t, pair.head, judged)
		return fmt.Sprintf("%d %.200s", answer.status, answer.body), answer.status == http.StatusServiceUnavailable
	})
	before := v1StreamedAnswers(pair.head)
	pair.compareAllLists(t, down, &tally)
	roster.down.Store(false)
	t.Logf("%s: the head streamed %d of its comparison answers (their request lines carry stream_fetches)", profile, streamed+v1StreamedAnswers(pair.head)-before)
	tally.report(t, "c-v1-same over "+profile.String())
}

func recordV1BaseFills(t *testing.T, database *store.Store) {
	t.Helper()
	for _, record := range []string{
		`update priority_members_fill set done = true, completed_at = now()`,
		`update priority_members_fields_fill set done = true, completed_at = now()`,
		`update priority_members_order_fill set done = true, completed_at = now()`,
		`update issue_resolved_fill set done = true, completed_at = now()`,
	} {
		written, err := database.Pool.Exec(t.Context(), record)
		if err != nil {
			t.Fatalf("record a fill of the base as done: %s: %v", record, err)
		}
		if written.RowsAffected() != 1 {
			t.Fatalf("record a fill of the base as done: %s: %d rows, want 1", record, written.RowsAffected())
		}
	}
}

func v1PriorityCursor(t *testing.T, reader *v1Reader, process *dispatchProcess, priority string) string {
	t.Helper()
	read := v1CompareRead{name: "the first stored priority page", path: "/api/v1/issues?" + v1Query("advances", priority, "limit", "2")}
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
	if page.NextAfter == "" {
		t.Fatalf("the first priority page answers no continuation cursor: a build that still runs the fills gives none until its record of each reads done")
	}
	return page.NextAfter
}

func v1StreamedAnswers(p *dispatchProcess) int {
	return len(p.logLines(`msg="dispatch: request"`, " user_agent=v1-compare/", " stream_fetches="))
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
			c := pair.compareList(t, read, nil)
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
		c := pair.compareList(t, read, nil)
		if c.base.status != http.StatusInternalServerError || c.base.cut != nil {
			t.Errorf("%s: the base answered %d (%v), want its 500 for the row %s", read.name, c.base.status, c.base.cut, refused)
		}
		if c.head.status != http.StatusOK || c.head.cut == nil {
			t.Errorf("%s: the head answered %d with a body that ended %v, want a 200 whose body ends early at the row %s after its first write (R3's one exception): %.200s",
				read.name, c.head.status, c.head.cut, refused, c.head.body)
			continue
		}
		line := v1RequestLine(t, pair.head, c.head.agent)
		if !strings.Contains(line, " aborted=true") || !strings.Contains(line, " stream_end=database") {
			t.Errorf("%s: the head's request line does not read aborted=true and stream_end=database: %s", read.name, line)
		}
		cuts = append(cuts, c)
	}
	repairOnce.Do(repair)
	for _, c := range cuts {
		repaired := pair.reader.read(t, pair.base, c.read)
		rows := v1WholeIssues(c.head.body)
		repaired.requireGoneTakeable(t, c.read.name+" (repaired base)", v1CompareNow)
		head, base := c.head.body, repaired.body
		if repaired.status != http.StatusOK || repaired.cut != nil || !bytes.HasPrefix(base, head) || rows < v1CompareStreamBlock {
			at := 0
			for at < min(len(head), len(base)) && head[at] == base[at] {
				at++
			}
			t.Errorf("%s: the head's cut body of %d bytes and %d whole issues is no prefix of at least one block of the base's listing once %s is repaired (%d, %d bytes, %v): they first differ at byte %d: head %q, base %q",
				c.read.name, len(c.head.body), rows, refused, repaired.status, len(repaired.body), repaired.cut,
				at, head[max(at-60, 0):min(at+60, len(head))], base[max(at-60, 0):min(at+60, len(base))])
			continue
		}
		t.Logf("R3's one exception, %s at %s after the first block: %s: the head's 200 body ends after %d bytes and %d whole issues (%v), its request line reads aborted=true and stream_end=database, and the base answers %d: %.200s",
			row.name, refused, c.read.name, len(c.head.body), rows, c.head.cut, c.base.status, c.base.body)
	}
}

func v1RequestLine(t *testing.T, p *dispatchProcess, agent string) string {
	t.Helper()
	return testwait.Until(t, "the request line of "+agent, func() (string, bool) {
		if lines := p.logLines(`msg="dispatch: request"`, " user_agent="+agent+" "); len(lines) > 0 {
			return lines[0], true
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
	tally.report(t, "c-v1-same over "+profile.String())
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
		if len(listed) <= v1CompareStreamBlock {
			t.Fatalf("%s: the %s listed %d issues, want more than the first block of %d", read.name, build.name, len(listed), v1CompareStreamBlock)
		}
		finalStart := v1CompareStreamBlock + (len(listed)-v1CompareStreamBlock)/v1CompareStreamCap*v1CompareStreamCap
		if finalStart == len(listed) {
			t.Fatalf("%s: the %s's final fetch holds no issue", read.name, build.name)
		}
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
			fetches := 2 + (len(listed)-v1CompareStreamBlock)/v1CompareStreamCap
			line := v1RequestLine(t, pair.head, answer.agent)
			if !slices.Contains(strings.Fields(line), "stream_fetches="+strconv.Itoa(fetches)) {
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
