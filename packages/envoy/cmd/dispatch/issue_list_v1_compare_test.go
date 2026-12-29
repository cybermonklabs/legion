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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/testwait"
)

const v1CompareBaseServerEnv = "DISPATCH_BASE_SERVER"

var v1RosterClaimant = issuelistseed.ID("roster", 1)

const v1CompareSigningKey = "issue-list-v1-compare-signing-key"

var v1CompareCut = issuelistseed.Epoch.Add(150 * 24 * time.Hour).UTC().Format(time.RFC3339)

type v1CompareCase struct {
	name  string
	query string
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

type v1Fixture struct {
	corpus        issuelistseed.Corpus
	priorityAfter string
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

func v1CompareMatrix(f v1Fixture) []v1CompareCase {
	c := f.corpus
	var cases []v1CompareCase
	add := func(name, query string) { cases = append(cases, v1CompareCase{name: name, query: query}) }
	const noPriority = "00000000-0000-4000-8000-000000000000"
	priorities := []string{noPriority, noPriority}
	for index := range min(len(c.Priorities), 2) {
		priorities[index] = c.Priorities[index].ID
	}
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
	return cases
}

type v1Roster struct {
	server   *httptest.Server
	sessions []byte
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
