package api

import (
	"context"
	"sync"
	"github.com/jackc/pgx/v5"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// Exercise the HTTP decoder and the selection against Postgres, including the boundary
// where a row not visible to the caller sits between two visible rows.
func TestListCursorPagesHoldEachIssueOnce(t *testing.T) {
	t.Parallel()
	handler, db, _ := newTestServer(t, testServerOptions{})
	seedPeople(t, db, "alice", "bob")
	createTestProject(t, handler, "AA", "BB", "CC")
	seedExec(t, db, "private bridge", `update projects set owner='alice', visibility='private' where key='CC'`)
	seedExec(t, db, "ranked tasks", `insert into issues
		(key,project_key,number,title,status,created_by,rank,labels,priority,parent_key,assignee) values
		('AA-1','AA',1,'Launch 5%_','todo','{"kind":"user","id":"alice"}','U1','{other}',1,null,'bob'),
		('BB-1','BB',1,'Launch 50','todo','{"kind":"user","id":"alice"}','U2','{Infra}',0,'AA-1',null),
		('CC-1','CC',1,'Hidden','todo','{"kind":"user","id":"alice"}','U3','{}',2,'AA-1',null),
		('AA-2','AA',2,'Separated','todo','{"kind":"user","id":"alice"}','U4','{}',null,'CC-1',null),
		('BB-2','BB',2,'Child','todo','{"kind":"user","id":"alice"}','U5','{}',null,'BB-1',null)`)
	type item struct {
		Key  string   `json:"key"`
		Path []string `json:"ancestor_path"`
	}
	type result struct {
		Items []item  `json:"items"`
		Total int     `json:"total"`
		Next  *string `json:"next_cursor"`
	}
	read := func(t *testing.T, login, path string) result {
		t.Helper()
		r := dispatchRequest(t, handler, http.MethodGet, path, nil, login)
		var page result
		if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &page) != nil {
			t.Fatalf("%s %s: %d %s", login, path, r.Code, r.Body)
		}
		return page
	}
	const list = "/api/v2/issues?"
	for _, tc := range []struct {
		name, login, query string
		keys               []string
	}{
		{"mine", "bob", "assignee=me", []string{"AA-1"}},
		{"negative label", "bob", "without_label=infra", []string{"AA-1", "AA-2", "BB-2"}},
		{"literal", "bob", "q=5%25_", []string{"AA-1"}},
		{"roots under hidden parent", "bob", "roots=true", []string{"AA-1", "AA-2"}},
		{"hidden parent filter", "bob", "parent=CC-1", nil},
		{"ancestor stops at hidden issue", "bob", "ancestor=AA-1", []string{"BB-1", "BB-2"}},
		{"owner subtree", "alice", "ancestor=AA-1", []string{"BB-1", "CC-1", "AA-2", "BB-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := read(t, tc.login, list+"sort=rank&"+tc.query)
			var got []string
			for _, row := range page.Items {
				got = append(got, row.Key)
				if tc.query == "ancestor=AA-1" && row.Key == "BB-2" && !slices.Equal(row.Path, []string{"BB-1"}) {
					t.Errorf("ancestor path = %v", row.Path)
				}
			}
			if !slices.Equal(got, tc.keys) || page.Total != len(tc.keys) {
				t.Errorf("got %v total %d, want %v", got, page.Total, tc.keys)
			}
		})
	}
	for _, order := range []string{"rank", "priority", "-updated", "-created", "-rank", "status"} {
		for _, group := range []string{"none", "project", "priority", "status"} {
			path := list + "sort=" + order + "&group=" + group
			whole := read(t, "bob", path)
			if whole.Total != 4 || len(whole.Items) != 4 {
				t.Fatalf("%s: %+v", path, whole)
			}
			if order == "priority" && group == "none" && whole.Items[0].Key != "BB-1" {
				t.Fatal("expected P0 first")
			}
			after := ""
			for index, row := range whole.Items {
				page := read(t, "bob", path+"&limit=1"+after)
				if page.Total != whole.Total || len(page.Items) != 1 || page.Items[0].Key != row.Key || (page.Next != nil) != (index < whole.Total-1) {
					t.Fatalf("%s page %d: %+v, expected %s", path, index, page, row.Key)
				}
				if page.Next != nil {
					after = "&cursor=" + url.QueryEscape(*page.Next)
				}
			}
		}
	}
	if p := read(t, "bob", "/api/v2/projects/BB/issues?sort=created&limit=1"); p.Next == nil || p.Total != 2 {
		t.Fatalf("project page: %+v", p)
	}
	for _, query := range []string{"cursor=x", "sort=rank&cursor=x", "sort=rank&cursor=x&offset=1", "roots=true&parent=AA-1", "ancestor=BB-1&roots=true", "ancestor=AA-1&parent=BB-1", "assignee=absent@example.com"} {
		response := dispatchRequest(t, handler, http.MethodGet, list+query, nil, "bob")
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", query, response.Code, response.Body)
		}
	}
}

func signedListSnapshotReader(t *testing.T, rig *privateProjectRig) cookieRequest {
	t.Helper()
	return signedRoleReader(t, rig.database)
}

func TestListSnapshotAfterProjectLoss(t *testing.T) {
	for _, incremental := range []bool{false, true} {
		name := "ordered roots"
		if incremental {
			name = "hidden change before visible change"
		}
		t.Run(name, func(t *testing.T) {
			hook := &w7VisibilityTrace{afterTheViewerRead:&afterTheViewerRead{},t:t,installed:make(map[*pgx.Conn][2]string)}
			rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
			seedSnapshotReader(t, rig.database)
			read := signedListSnapshotReader(t, rig)
			first := rig.issue(t, brokerTestProject, "First public root", nil)
			hidden := rig.issue(t, privateTestProject, "Private after the gate", map[string]any{"priority": 1})
			var fields map[string]any
			if !incremental {
				fields = map[string]any{"parent": hidden}
			}
			visible := rig.issue(t, brokerTestProject, "Still visible", fields)
			setBoardRank(t, rig.database, first, "a")
			setBoardRank(t, rig.database, hidden, "b")
			setBoardRank(t, rig.database, visible, "c")
			awaitSafeHorizon(t, rig.served)
			type page struct {
				Items []struct {
					Key string `json:"key"`
				} `json:"items"`
				Total *int `json:"total"`
				Next *string `json:"next_cursor"`
				Through int64 `json:"changed_through"`
				Complete bool `json:"changed_complete"`
			}
			get := func(path string) (page, string) {
				t.Helper()
				res := read(http.MethodGet, path, nil)
				if res.Code != http.StatusOK {
					t.Fatalf("%s returned %d %s", path, res.Code, res.Body)
				}
				return decodeBody[page](t, res), res.Body.String()
			}
			path := "/api/v2/issues?sort=rank&roots=true&limit=1"
			var visibleEvent int64
			if incremental {
				var firstEvent, hiddenEvent int64
				err := rig.database.Pool.QueryRow(t.Context(), `select a.last_event_id, b.last_event_id, c.last_event_id
					from issue_last_event a, issue_last_event b, issue_last_event c
					where a.key=$1 and b.key=$2 and c.key=$3`, first, hidden, visible).Scan(&firstEvent, &hiddenEvent, &visibleEvent)
				if err != nil || !(firstEvent < hiddenEvent && hiddenEvent < visibleEvent) {
					t.Fatalf("expected ordered events, got %d %d %d (%v)", firstEvent, hiddenEvent, visibleEvent, err)
				}
				path = fmt.Sprintf("/api/v2/issues?changed_after=%d", firstEvent)
				t.Logf("after %d, hidden %s at %d precedes visible %s at %d", firstEvent, hidden, hiddenEvent, visible, visibleEvent)
				before, body := get(path)
				if len(before.Items) != 2 || before.Items[0].Key != hidden || before.Items[1].Key != visible {
					t.Fatalf("reader did not see both events before losing access: %s", body)
				}
			} else {
				start, body := get(path)
				if start.Next == nil || len(start.Items) != 1 || start.Items[0].Key != first {
					t.Fatalf("expected the first public root and a continuation: %s", body)
				}
				path += "&cursor=" + url.QueryEscape(*start.Next)
				before, body := get(path)
				if len(before.Items) != 1 || before.Items[0].Key != hidden {
					t.Fatalf("cursor did not reach the private parent before losing access: %s", body)
				}
			}
			hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject) }
			baseline := hook.reads.Load()
			hook.mu.Lock()
			hook.armedForList = true
			hook.mu.Unlock()
			hook.armed.Store(true)
			during, body := get(path)
			reads := hook.reads.Load() - baseline
			hook.mu.Lock()
			hook.armedForList = false
			if hook.compared == 0 { t.Error("UNKNOWN: no list statement matched the snapshot viewer") }
			hook.mu.Unlock()
			if !hook.ran.Load() {
				t.Fatal("the viewer hook did not revoke access")
			}
			after, replay := get(path)
			t.Logf("%s viewer reads=%d during=%s replay=%s", snapshotReader, reads, body, replay)
			if len(after.Items) != 1 || after.Items[0].Key != visible || strings.Contains(replay, hidden) {
				t.Fatalf("steady state did not return only the surviving row: %s", replay)
			}
			if strings.Contains(body, hidden) {
				t.Errorf("the page exposes the private parent: %s", body)
			}
			if incremental && len(during.Items) == 0 && !during.Complete && during.Through < visibleEvent {
				return
			}
			if len(during.Items) != 1 || during.Items[0].Key != visible {
				t.Errorf("snapshot skipped the surviving row: %s", body)
			}
			if !incremental && (reads < 2 || during.Total == nil || *during.Total != 2 || during.Next != nil) {
				t.Errorf("expected a second viewer read and the last of two roots: %s", body)
			}
		})
	}
}

// Compare the request role and SQL predicate on the same database connection.
type w7VisibilityTrace struct {
	*afterTheViewerRead
	t *testing.T
	mu sync.Mutex
	armedForList bool
	installed map[*pgx.Conn][2]string
	compared int
}

func (h *w7VisibilityTrace) capture(c *pgx.Conn, sql string, args []any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.armedForList {
		return
	}
	if strings.Contains(sql, "set_config('dispatch.viewer_sees'") && len(args) == 5 && (args[1] == "bob" || args[1] == snapshotReader) {
		h.installed[c] = [2]string{fmt.Sprint(args[1]),fmt.Sprint(args[0])}
	}
	if len(args) < 19 || !strings.Contains(sql, "$19") {
		return
	}
	arg, ok := args[18].([]byte)
	if !ok { return }
	var v struct {
		Person string `json:"person"`
		Sees []string `json:"sees"`
	}
	if json.Unmarshal(arg, &v) != nil || (v.Person != "bob" && v.Person != snapshotReader) { return }
	installed, seen := h.installed[c]
	h.t.Logf("pid=%d viewer=%s role projects=%s list $19 projects=%v role observed=%v", c.PgConn().PID(), v.Person, installed[1], v.Sees, seen)
	if !seen { return }
	h.compared++
	if v.Person != installed[0] || strings.Join(v.Sees, ",") != installed[1] {
		h.t.Errorf("the grants of the snapshot and the list differ: role=%v, list=%v", installed, v.Sees)
	}
}

func (h *w7VisibilityTrace) TraceQueryStart(ctx context.Context, c *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.capture(c, data.SQL, data.Args)
	return h.afterTheViewerRead.TraceQueryStart(ctx, c, data)
}

func (h *w7VisibilityTrace) TraceBatchStart(ctx context.Context, c *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, q := range data.Batch.QueuedQueries {
		h.capture(c, q.SQL, q.Arguments)
	}
	return h.afterTheViewerRead.TraceBatchStart(ctx, c, data)
}

func TestListCursorHoldsTheSnapshotViewer(t *testing.T) {
	hook := &afterTheViewerRead{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
	seedSnapshotReader(t, rig.database)
	read := signedListSnapshotReader(t, rig)
	first := rig.issue(t, brokerTestProject, "First public root", nil)
	hidden := rig.issue(t, privateTestProject, "Private after the gate", map[string]any{"priority": 1})
	child := rig.issue(t, brokerTestProject, "Still visible", map[string]any{"parent": hidden})
	setBoardRank(t, rig.database, first, "a")
	setBoardRank(t, rig.database, hidden, "b")
	setBoardRank(t, rig.database, child, "c")
	type page struct {
		Items []struct {
			Key          string  `json:"key"`
			Parent       *string `json:"parent"`
			Priority     *int    `json:"resolved_priority"`
			PriorityFrom *string `json:"priority_from"`
		} `json:"items"`
		Total *int    `json:"total"`
		Next  *string `json:"next_cursor"`
	}
	get := func(path, want string) page {
		t.Helper()
		res := read(http.MethodGet, path, nil)
		if res.Code != http.StatusOK {
			t.Fatalf("%s returned %d %s", path, res.Code, res.Body)
		}
		p := decodeBody[page](t, res)
		if p.Total == nil || *p.Total != 2 || len(p.Items) != 1 || p.Items[0].Key != want {
			t.Fatalf("expected %s of two roots, got %s", want, res.Body)
		}
		if want == child {
			row := p.Items[0]
			if p.Next != nil || row.Parent != nil || row.PriorityFrom != nil || strings.Contains(res.Body.String(), hidden) ||
				row.Priority == nil || *row.Priority != 1 {
				t.Fatalf("expected the child alone with inherited priority and no private keys: %s", res.Body)
			}
		}
		return p
	}
	path := "/api/v2/issues?sort=rank&roots=true&limit=1"
	start := get(path, first)
	if start.Next == nil {
		t.Fatal("missing continuation for the second root")
	}
	path += "&cursor=" + url.QueryEscape(*start.Next)
	get(path, hidden)
	hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject) }
	before := hook.reads.Load()
	hook.armed.Store(true)
	get(path, child)
	if !hook.ran.Load() || hook.reads.Load()-before != 4 {
		t.Fatal("expected the gate and snapshot grant reads on both the discarded and the surviving request")
	}
	get(path, child)
}
