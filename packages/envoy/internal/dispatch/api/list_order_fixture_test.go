// list_order_fixture_test.go writes, and then holds the server to, the answers the web Issues
// list's comparator is checked against, in "the server's answers over ties" of
// packages/dispatch/web/src/features/issues-list/list-order.test.ts. The page checks each
// refreshed chain of pages with compareListIssues (list-order.ts), which is sound only while that
// comparator is the order GET /api/v2/issues answers, so the fixture is that route's own answer,
// over a corpus whose board ranks and creation times tie, and whose newest events tie where an
// issue has none, as no API write can make them.
package api

//ci:reads packages/dispatch/web/src/features/issues-list/testdata/list-order-ties.json TestTheListOrderFixtureIsTheServersAnswer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

// listOrderFixturePath is the committed fixture, from this package's directory to the repository
// root and down to the web list's test data, as committedOpenAPIOf reaches the OpenAPI document.
var listOrderFixturePath = filepath.Join("..", "..", "..", "..", "..",
	"packages", "dispatch", "web", "src", "features", "issues-list", "testdata", "list-order-ties.json")

// listOrderFixtureCommand is how the fixture is written again from this server's answers.
const listOrderFixtureCommand = "from packages/envoy, with DISPATCH_TEST_DATABASE_URL set, run " +
	"`UPDATE_LIST_ORDER_FIXTURE=1 go test -run TestTheListOrderFixtureIsTheServersAnswer ./internal/dispatch/api`, " +
	"then run packages/dispatch's web/src/features/issues-list/list-order.test.ts and commit the file with it"

// listOrderFixtureComment is the fixture's _comment: what it holds and how it is made.
const listOrderFixtureComment = "Each list is GET /api/v2/issues read whole with its sort and group, " +
	"as the Dispatch server answered it over the corpus of TestTheListOrderFixtureIsTheServersAnswer " +
	"(packages/envoy/internal/dispatch/api/list_order_fixture_test.go). That test writes this file when " +
	"UPDATE_LIST_ORDER_FIXTURE=1 and fails while the file is not, byte for byte, what the server answers. " +
	"Each row holds the fields compareListIssues reads, each the answer's own JSON value. The corpus sets " +
	"by SQL what no API write can: board ranks and creation times that tie across projects, newest events " +
	"by id, and issues with no event, whose null last_event_id ties, beside every status and priorities " +
	"P0 to P3 and none. list-order.test.ts holds compareListIssues to each list's order."

// The sixteen lists the web Issues list sends (list-declaration.ts, controlSet): each sort with
// each group.
var (
	listOrderSorts  = []string{"rank", "priority", "-updated", "-created"}
	listOrderGroups = []string{"none", "project", "status", "priority"}
)

// listOrderFixture is the fixture file: each list, in listOrderSorts by listOrderGroups order.
type listOrderFixture struct {
	Comment string                 `json:"_comment"`
	Lists   []listOrderFixtureList `json:"lists"`
}

// listOrderFixtureList is one list as the server answered it, every row in the answer's order.
type listOrderFixtureList struct {
	Sort  string                `json:"sort"`
	Group string                `json:"group"`
	Items []listOrderFixtureRow `json:"items"`
}

// listOrderFixtureRow is one row of a list: each field compareListIssues reads (ListPosition in
// list-order.ts), as the answer's own JSON text, so a time keeps the digits the server wrote.
type listOrderFixtureRow struct {
	Key              json.RawMessage `json:"key"`
	Status           json.RawMessage `json:"status"`
	Rank             json.RawMessage `json:"rank"`
	CreatedAt        json.RawMessage `json:"created_at"`
	LastEventID      json.RawMessage `json:"last_event_id"`
	ResolvedPriority json.RawMessage `json:"resolved_priority"`
}

// listOrderProjects are the corpus's projects, in the order they are created, each with the
// number of issues the API creates in it. Their byte order, A10 < A9 < AB < AB1 < ABC, is not a
// numeric collation's, which puts A9 before A10.
var listOrderProjects = []struct {
	key    string
	issues int
}{{"A10", 2}, {"A9", 2}, {"AB", 12}, {"AB1", 2}, {"ABC", 2}}

// listOrderIssue is one issue of the corpus as SQL sets it: every field the lists order by, so no
// value of the fixture depends on the moment the test ran. lastEvent is the id of the issue's one
// event, 0 for an issue left with no event; priority is an int from 0 to 3, or nil for an issue
// with no priority.
type listOrderIssue struct {
	key, rank, status, created string
	lastEvent                  int64
	priority                   any
}

// listOrderCorpus is every issue the API creates in listOrderProjects, with what SQL sets on it.
var listOrderCorpus = []listOrderIssue{
	// Seven issues of five projects at one board rank and one creation time, with no event, so
	// the key alone orders them. AB-2, AB-11 and AB-12 stand beside AB1-1, keys that differ around
	// the project's `-`: their byte order puts every AB key first, and a collation that weighs
	// punctuation last compares AB2 with AB11 and puts AB1-1 before AB-2 and AB-12.
	{"A10-1", "M", "todo", "2026-03-01T09:00:00Z", 0, 2},
	{"A9-1", "M", "todo", "2026-03-01T09:00:00Z", 0, nil},
	{"AB-2", "M", "todo", "2026-03-01T09:00:00Z", 0, 2},
	{"AB-11", "M", "todo", "2026-03-01T09:00:00Z", 0, 2},
	{"AB-12", "M", "todo", "2026-03-01T09:00:00Z", 0, 2},
	{"AB1-1", "M", "todo", "2026-03-01T09:00:00Z", 0, 2},
	{"ABC-1", "M", "done", "2026-03-01T09:00:00Z", 0, 1},
	// Three more at that rank, created a microsecond before the seven, a microsecond after them and
	// half a second after them, so creation time orders them against their keys. As text,
	// 09:00:00.5Z and 09:00:00.000001Z sort before 09:00:00Z, the earlier instant. Their newest
	// events run against both their keys and their creation times.
	{"AB-1", "M", "todo", "2026-03-01T09:00:00.5Z", 1_000_005, 2},
	{"AB-3", "M", "triage", "2026-03-01T08:59:59.999999Z", 1_000_003, nil},
	{"AB-4", "M", "todo", "2026-03-01T09:00:00.000001Z", 1_000_004, 3},
	// The other ranks, in byte order 0 < U < Z < a < z, which a collation that folds case does not
	// keep. At 0 and at U creation time orders two issues against their keys; at Z and at a two
	// issues share a creation time too, AB-8 and AB1-2 of them keys around the `-` again.
	{"AB-5", "0", "done", "2026-02-01T12:00:00Z", 1_000_010, 0},
	{"A10-2", "0", "triage", "2026-02-10T00:00:00Z", 1_000_002, 2},
	{"ABC-2", "U", "retro", "2026-01-15T08:30:00.123456Z", 1_000_020, nil},
	{"AB-9", "U", "needs_review", "2026-04-01T00:00:00.25Z", 1_000_001, 1},
	{"AB-6", "Z", "backlog", "2026-02-01T12:00:00Z", 1_000_007, 1},
	{"A9-2", "Z", "testing", "2026-02-01T12:00:00Z", 1_000_015, 0},
	{"AB-7", "a", "in_progress", "2026-01-15T08:30:00.123456Z", 1_000_012, 3},
	{"AB-8", "a", "todo", "2026-02-01T12:00:00Z", 1_000_008, 3},
	{"AB1-2", "a", "todo", "2026-02-01T12:00:00Z", 1_000_009, 3},
	{"AB-10", "z", "icebox", "2026-01-15T08:30:00.123456Z", 1_000_011, nil},
}

// TestTheListOrderFixtureIsTheServersAnswer: each of the sixteen lists the web Issues list sends,
// read whole from GET /api/v2/issues over listOrderCorpus, is the committed fixture
// (listOrderFixturePath) byte for byte, so a change of the server's order fails here until the
// fixture is written again and list-order.test.ts holds compareListIssues to the new order. The
// projects and issues are API writes; board ranks, times, statuses, priorities and each issue's
// one event (or none) are set by SQL in the test's own database, as TestRankAcrossProjects sets
// them. With UPDATE_LIST_ORDER_FIXTURE=1 it writes the file from the server's answers instead.
func TestTheListOrderFixtureIsTheServersAnswer(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	var created []string
	for _, project := range listOrderProjects {
		created = append(created, createListedIssues(t, handler, project.key, project.issues)...)
	}
	keys := make([]string, len(listOrderCorpus))
	for index, issue := range listOrderCorpus {
		keys[index] = issue.key
	}
	slices.Sort(created)
	slices.Sort(keys)
	if !slices.Equal(created, keys) {
		t.Fatalf("the API created the issues %v, and the corpus sets %v", created, keys)
	}
	// What the creates left running ends first, so no event appended later moves a newest event.
	settle()
	// Each issue's events are replaced by the one event its corpus row names, at an id far past the
	// sequence, so no id depends on the writes the API made; the triggers of 20261203094525 keep
	// issue_last_event, which then holds no row for an issue left with no event.
	seedExec(t, database, "list order fixture events", `delete from events where issue_key = any($1::text[])`, keys)
	for _, issue := range listOrderCorpus {
		var closed any
		if issue.status == "done" {
			closed = parseTimestamp(t, issue.created)
		}
		seedExec(t, database, "list order fixture "+issue.key, `update issues
			set rank = $2, created_at = $3, status = $4, closed_at = $5, priority = $6
			where key = $1`, issue.key, issue.rank, parseTimestamp(t, issue.created), issue.status, closed, issue.priority)
		if issue.lastEvent != 0 {
			seedExec(t, database, "list order fixture event of "+issue.key, `insert into events (id, issue_key, seq, type, actor, payload, notify)
				values ($1, $2, (select last_seq from issues where key = $2) + 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)`,
				issue.lastEvent, issue.key)
		}
	}

	got := listOrderFixture{Comment: listOrderFixtureComment}
	for _, sort := range listOrderSorts {
		for _, group := range listOrderGroups {
			rows := readListOrder(t, handler, sort, group)
			requireListOrderCorpus(t, sort, group, rows)
			got.Lists = append(got.Lists, listOrderFixtureList{Sort: sort, Group: group, Items: rows})
		}
	}
	encoded, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	encoded = append(encoded, '\n')
	if os.Getenv("UPDATE_LIST_ORDER_FIXTURE") == "1" {
		if err := os.WriteFile(listOrderFixturePath, encoded, 0o644); err != nil {
			t.Fatalf("write %s: %v", listOrderFixturePath, err)
		}
	}
	committed, err := os.ReadFile(listOrderFixturePath)
	if err != nil {
		t.Fatalf("read %s: %v; %s", listOrderFixturePath, err, listOrderFixtureCommand)
	}
	if !bytes.Equal(committed, encoded) {
		t.Fatalf("%s is not what this server answers: %s; %s", listOrderFixturePath, listOrderFixtureDifference(committed, got), listOrderFixtureCommand)
	}
}

// readListOrder reads the list of sort and group whole, a page at a time by offset, each row as
// the fixture holds it: the answer's own JSON value of each field compareListIssues reads.
func readListOrder(t *testing.T, handler http.Handler, sort, group string) []listOrderFixtureRow {
	t.Helper()
	var rows []listOrderFixtureRow
	for {
		target := "/api/v2/issues?" + url.Values{
			"sort": {sort}, "group": {group}, "limit": {"100"}, "offset": {strconv.Itoa(len(rows))},
		}.Encode()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
		answer := decodeBody[page[map[string]json.RawMessage]](t, response)
		for _, item := range answer.Items {
			field := func(name string) json.RawMessage {
				value, ok := item[name]
				if !ok {
					t.Fatalf("GET %s answered a row with no %s: %s", target, name, response.Body.String())
				}
				return value
			}
			rows = append(rows, listOrderFixtureRow{
				Key: field("key"), Status: field("status"), Rank: field("rank"),
				CreatedAt: field("created_at"), LastEventID: field("last_event_id"), ResolvedPriority: field("resolved_priority"),
			})
		}
		if len(answer.Items) == 0 || len(rows) >= answer.Total {
			if len(rows) != answer.Total {
				t.Fatalf("GET %s: the pages hold %d rows, and the answer's total is %d", target, len(rows), answer.Total)
			}
			return rows
		}
	}
}

// requireListOrderCorpus holds the rows of the list of sort and group to the corpus: each issue
// once, each with the fields SQL set on it, so no value of the fixture comes from a write other
// than the corpus's.
func requireListOrderCorpus(t *testing.T, sort, group string, rows []listOrderFixtureRow) {
	t.Helper()
	corpus := make(map[string]listOrderIssue, len(listOrderCorpus))
	for _, issue := range listOrderCorpus {
		corpus[issue.key] = issue
	}
	decode := func(raw json.RawMessage, into any) {
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatalf("sort=%s group=%s: read %s: %v", sort, group, raw, err)
		}
	}
	sameInstant := func(raw json.RawMessage, want string) bool {
		var text string
		decode(raw, &text)
		answered, err := time.Parse(time.RFC3339Nano, text)
		return err == nil && answered.Equal(parseTimestamp(t, want))
	}
	seen := make(map[string]bool, len(rows))
	for index, row := range rows {
		var key, status, rank string
		var priority, lastEvent *int
		decode(row.Key, &key)
		decode(row.Status, &status)
		decode(row.Rank, &rank)
		decode(row.ResolvedPriority, &priority)
		decode(row.LastEventID, &lastEvent)
		issue, ok := corpus[key]
		if !ok || seen[key] {
			t.Fatalf("sort=%s group=%s, row %d: %s is no issue of the corpus, or a second row of it", sort, group, index, key)
		}
		seen[key] = true
		wantPriority, prioritized := issue.priority.(int)
		samePriority := (priority == nil && !prioritized) || (priority != nil && prioritized && *priority == wantPriority)
		sameEvent := (lastEvent == nil && issue.lastEvent == 0) || (lastEvent != nil && int64(*lastEvent) == issue.lastEvent)
		if status != issue.status || rank != issue.rank || !samePriority || !sameEvent || !sameInstant(row.CreatedAt, issue.created) {
			t.Fatalf("sort=%s group=%s, row %d: %s answers status %s, rank %s, resolved_priority %s, created_at %s, last_event_id %s; the corpus set %+v",
				sort, group, index, key, status, rank, row.ResolvedPriority, row.CreatedAt, row.LastEventID, issue)
		}
	}
	if len(seen) != len(corpus) {
		t.Fatalf("sort=%s group=%s holds %d of the corpus's %d issues", sort, group, len(seen), len(corpus))
	}
}

// listOrderFixtureDifference names the first place where committed, the file, is not got, the
// server's answers: a list whose sort or group, row or length differs, or, where the file holds
// the same answers, that its bytes or its comment differ.
func listOrderFixtureDifference(committed []byte, got listOrderFixture) string {
	var held listOrderFixture
	if err := json.Unmarshal(committed, &held); err != nil {
		return fmt.Sprintf("the file holds no fixture (%v)", err)
	}
	for index, list := range got.Lists {
		if index >= len(held.Lists) {
			return fmt.Sprintf("the file holds %d lists and ends before sort=%s group=%s", len(held.Lists), list.Sort, list.Group)
		}
		file := held.Lists[index]
		if file.Sort != list.Sort || file.Group != list.Group {
			return fmt.Sprintf("list %d is sort=%s group=%s in the file and sort=%s group=%s from the server", index, file.Sort, file.Group, list.Sort, list.Group)
		}
		for row, answered := range list.Items {
			if row >= len(file.Items) {
				return fmt.Sprintf("sort=%s group=%s: the file holds %d rows, the server answers %d", list.Sort, list.Group, len(file.Items), len(list.Items))
			}
			if written := file.Items[row]; !sameListOrderRow(written, answered) {
				return fmt.Sprintf("sort=%s group=%s, row %d: the file holds %s, the server answers %s", list.Sort, list.Group, row, listOrderRowText(written), listOrderRowText(answered))
			}
		}
		if len(file.Items) != len(list.Items) {
			return fmt.Sprintf("sort=%s group=%s: the file holds %d rows, the server answers %d", list.Sort, list.Group, len(file.Items), len(list.Items))
		}
	}
	if len(held.Lists) != len(got.Lists) {
		return fmt.Sprintf("the file holds %d lists, the server answers %d", len(held.Lists), len(got.Lists))
	}
	if held.Comment != got.Comment {
		return "the file's _comment is not this test's"
	}
	return "the file holds the server's answers in other bytes"
}

// sameListOrderRow reports whether two rows hold the same JSON text in each field.
func sameListOrderRow(a, b listOrderFixtureRow) bool {
	return bytes.Equal(a.Key, b.Key) && bytes.Equal(a.Status, b.Status) && bytes.Equal(a.Rank, b.Rank) &&
		bytes.Equal(a.CreatedAt, b.CreatedAt) && bytes.Equal(a.LastEventID, b.LastEventID) &&
		bytes.Equal(a.ResolvedPriority, b.ResolvedPriority)
}

// listOrderRowText is row as one line of JSON.
func listOrderRowText(row listOrderFixtureRow) string {
	encoded, err := json.Marshal(row)
	if err != nil {
		return fmt.Sprintf("%+v", row)
	}
	return string(encoded)
}
