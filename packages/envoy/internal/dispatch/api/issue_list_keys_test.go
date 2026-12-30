package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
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

func signedListSnapshotReader(t *testing.T, database *store.Store, deps Deps) func(string, *issueListSnapshotObservation) *httptest.ResponseRecorder {
	t.Helper()
	seedSnapshotReader(t, database)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	generation, err := sessions.EnsureSession(t.Context(), snapshotReader)
	if err != nil {
		t.Fatalf("establish %s's session: %v", snapshotReader, err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(snapshotReader, generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse %s's session cookie: %v", snapshotReader, err)
	}
	deps.Identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
	handler := http.NewServeMux()
	registerJoined(t, handler, deps)
	return func(path string, observer *issueListSnapshotObservation) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodGet, path, nil, "")
		request.AddCookie(cookie)
		if observer != nil {
			request = request.WithContext(context.WithValue(request.Context(), issueListSnapshotObservationKey{}, observer))
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
}

type issueListSnapshotObservationKey struct{}
type issueListTraceStatementKey struct{}

const issueListSnapshotBegin = "begin isolation level repeatable read read only"

type issueListSnapshotObservation struct {
	t               *testing.T
	visible, hidden string
	revoke          func()
	mu              sync.Mutex
	gate, revoked   *readAttempt
	snapshots       []*issueListSnapshot
}

type issueListSnapshot struct {
	conn              *pgx.Conn
	attempt           *readAttempt
	gateRead          bool
	snapshotGrantRead bool
	outcome           string
	retry             bool
	listReads         int
}

func (o *issueListSnapshotObservation) openOn(conn *pgx.Conn) *issueListSnapshot {
	for _, snapshot := range slices.Backward(o.snapshots) {
		if snapshot.conn == conn && snapshot.outcome == "" {
			return snapshot
		}
	}
	return nil
}

func (o *issueListSnapshotObservation) checkRetry() {
	o.t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, snapshot := range o.snapshots {
		o.t.Logf("snapshot backend=%d outcome=%s gate_read=%t snapshot_grant_read=%t retry=%t list_statements=%d",
			snapshot.conn.PgConn().PID(), snapshot.outcome, snapshot.gateRead, snapshot.snapshotGrantRead, snapshot.retry, snapshot.listReads)
	}
	if o.revoked == nil || len(o.snapshots) < 2 {
		o.t.Errorf("observed revocation after a gate read=%t and %d snapshots, want a rejected snapshot and a fresh answer",
			o.revoked != nil, len(o.snapshots))
		return
	}
	first := o.snapshots[0]
	if first.attempt != o.revoked || !first.gateRead || !first.snapshotGrantRead || !first.retry || first.outcome != "rollback" || first.listReads != 0 {
		o.t.Error("the attempt whose gate read preceded revocation did not roll back before reading the list")
	}
	last := o.snapshots[len(o.snapshots)-1]
	if last.attempt == nil || last.attempt == first.attempt || !last.gateRead || !last.snapshotGrantRead || last.retry || last.outcome != "commit" || last.listReads == 0 {
		o.t.Error("no fresh attempt resolved grants and committed an observed list read")
	}
}

func (o *issueListSnapshotObservation) checkList(ctx context.Context, conn *pgx.Conn, arg any) {
	o.mu.Lock()
	snapshot := o.openOn(conn)
	if snapshot == nil || conn.PgConn().TxStatus() != 'T' || snapshot.attempt != readAttemptOf(ctx) || !snapshot.snapshotGrantRead {
		o.mu.Unlock()
		o.t.Error("the list query did not run in the open transaction that resolved its grants")
		return
	}
	snapshot.listReads++
	o.mu.Unlock()

	probe := context.WithValue(ctx, issueListSnapshotObservationKey{}, (*issueListSnapshotObservation)(nil))
	var role, isolation, person, projects string
	var readOnly, rowSecurity bool
	var keys []string
	err := conn.QueryRow(probe, `select current_user::text, current_setting('transaction_isolation'),
		current_setting('transaction_read_only') = 'on', row_security_active('public.issues'::regclass),
		coalesce(dispatch_viewer_person(), ''), coalesce(current_setting('dispatch.viewer_sees', true), ''),
		array(select key from public.issues where key = any($1::text[]) order by key)`,
		[]string{o.visible, o.hidden}).Scan(&role, &isolation, &readOnly, &rowSecurity, &person, &projects, &keys)
	if err != nil {
		o.t.Errorf("read the list transaction's PostgreSQL state on backend %d: %v", conn.PgConn().PID(), err)
		return
	}
	o.t.Logf("list backend=%d role=%s isolation=%s read_only=%t row_security=%t person=%s projects=%s issue_keys=%v",
		conn.PgConn().PID(), role, isolation, readOnly, rowSecurity, person, projects, keys)
	if role != store.RequestRole || isolation != "repeatable read" || !readOnly || !rowSecurity ||
		person != snapshotReader || projects != brokerTestProject || !slices.Equal(keys, []string{o.visible}) {
		o.t.Errorf("list transaction did not run as %s in a read-only repeatable-read snapshot for %s with only %s and row security admitting only %s",
			store.RequestRole, snapshotReader, brokerTestProject, o.visible)
	}

	raw, ok := arg.([]byte)
	var viewer struct {
		Person string   `json:"person"`
		Sees   []string `json:"sees"`
	}
	if !ok || json.Unmarshal(raw, &viewer) != nil {
		o.t.Error("the list statement did not bind a readable viewer")
		return
	}
	if viewer.Person != snapshotReader || !slices.Equal(viewer.Sees, []string{brokerTestProject}) {
		o.t.Errorf("list statement used person %s and projects %v, want %s with only %s",
			viewer.Person, viewer.Sees, snapshotReader, brokerTestProject)
	}
}

type issueListSnapshotTrace struct{}

func (issueListSnapshotTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	o, _ := ctx.Value(issueListSnapshotObservationKey{}).(*issueListSnapshotObservation)
	if o == nil {
		return ctx
	}
	if len(data.Args) >= 19 && strings.Contains(data.SQL, "$19") {
		o.checkList(ctx, conn, data.Args[18])
	}
	return context.WithValue(ctx, issueListTraceStatementKey{}, data.SQL)
}

func (issueListSnapshotTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	o, _ := ctx.Value(issueListSnapshotObservationKey{}).(*issueListSnapshotObservation)
	if o == nil || data.Err != nil {
		return
	}
	sql, _ := ctx.Value(issueListTraceStatementKey{}).(string)
	attempt := readAttemptOf(ctx)
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case strings.HasPrefix(sql, issueListSnapshotBegin) && conn.PgConn().TxStatus() == 'T':
		o.snapshots = append(o.snapshots, &issueListSnapshot{conn: conn, attempt: attempt, gateRead: attempt != nil && attempt == o.gate})
	case isViewerResolve(sql):
		if snapshot := o.openOn(conn); snapshot != nil {
			snapshot.snapshotGrantRead = true
		} else if attempt != nil {
			o.gate = attempt
			if o.revoked == nil {
				o.revoke()
				o.revoked = attempt
				o.t.Log("revocation committed after the gate read")
			}
		}
	case (sql == "rollback" || sql == "commit") && conn.PgConn().TxStatus() == 'I':
		if snapshot := o.openOn(conn); snapshot != nil {
			snapshot.outcome = strings.ToLower(data.CommandTag.String())
			snapshot.retry = startsAgain(ctx)
		}
	}
}

func TestListSnapshotAfterProjectLoss(t *testing.T) {
	t.Parallel()
	for _, incremental := range []bool{false, true} {
		name := "ordered roots"
		if incremental {
			name = "hidden change before visible change"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateProjectRig(t, testServerOptions{tracer: issueListSnapshotTrace{}})
			read := signedListSnapshotReader(t, rig.database, rig.served.deps)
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
				snapshotIssueListPage
				Through  *int64 `json:"changed_through"`
				Complete *bool  `json:"changed_complete"`
			}
			get := func(path string, observer *issueListSnapshotObservation) (page, string) {
				t.Helper()
				res := read(path, observer)
				requireTaken(t, path, res, http.StatusOK)
				return decodeBody[page](t, res), res.Body.String()
			}
			path := "/api/v2/issues?sort=rank&roots=true&limit=1"
			var firstEvent, visibleEvent int64
			if incremental {
				var hiddenEvent int64
				err := rig.database.Pool.QueryRow(t.Context(), `select a.last_event_id, b.last_event_id, c.last_event_id
					from issue_last_event a, issue_last_event b, issue_last_event c
					where a.key=$1 and b.key=$2 and c.key=$3`, first, hidden, visible).Scan(&firstEvent, &hiddenEvent, &visibleEvent)
				if err != nil || !(firstEvent < hiddenEvent && hiddenEvent < visibleEvent) {
					t.Fatalf("expected ordered events, got %d %d %d (%v)", firstEvent, hiddenEvent, visibleEvent, err)
				}
				path = fmt.Sprintf("/api/v2/issues?changed_after=%d", firstEvent)
				before, body := get(path, nil)
				if len(before.Items) != 2 || before.Items[0].Key != hidden || before.Items[1].Key != visible {
					t.Fatalf("reader did not see both events before losing access: %s", body)
				}
			} else {
				start, body := get(path, nil)
				if start.NextCursor == nil || len(start.Items) != 1 || start.Items[0].Key != first {
					t.Fatalf("expected the first public root and a continuation: %s", body)
				}
				path += "&cursor=" + url.QueryEscape(*start.NextCursor)
				before, body := get(path, nil)
				if len(before.Items) != 1 || before.Items[0].Key != hidden {
					t.Fatalf("cursor did not reach the private parent before losing access: %s", body)
				}
			}
			observer := &issueListSnapshotObservation{t: t, visible: visible, hidden: hidden, revoke: func() {
				takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
			}}
			during, body := get(path, observer)
			keys := during.keys()
			t.Logf("during keys=%v limit=%d offset=%d total=%s next_cursor=%t changed_through=%s changed_complete=%s",
				keys, during.Limit, during.Offset, jsonOf(during.Total), during.NextCursor != nil, jsonOf(during.Through), jsonOf(during.Complete))
			observer.checkRetry()
			after, replay := get(path, nil)
			if len(after.Items) != 1 || after.Items[0].Key != visible || strings.Contains(replay, hidden) {
				t.Fatalf("steady state did not return only the surviving row: %s", replay)
			}
			if strings.Contains(body, hidden) {
				t.Errorf("the page exposes the private parent: %s", body)
			}
			if incremental {
				if during.Through == nil || during.Complete == nil || during.Total != nil || during.NextCursor != nil {
					t.Fatalf("expected the changed-after scan envelope: %s", body)
				}
				if len(keys) == 0 && !*during.Complete && firstEvent < *during.Through && *during.Through < visibleEvent {
					continued, replay := get(fmt.Sprintf("/api/v2/issues?changed_after=%d", *during.Through), nil)
					if !slices.Equal(continued.keys(), []string{visible}) || strings.Contains(replay, hidden) {
						t.Errorf("scan continuation did not return only the surviving change: %s", replay)
					}
					return
				}
				if *during.Through < visibleEvent {
					t.Errorf("the returned change did not advance the cursor through event %d: %s", visibleEvent, body)
				}
			} else if during.Total == nil || *during.Total != 2 || during.NextCursor != nil || during.Through != nil || during.Complete != nil {
				t.Errorf("expected the last of two roots: %s", body)
			}
			if !slices.Equal(keys, []string{visible}) {
				t.Errorf("snapshot skipped the surviving row: %s", body)
			}
		})
	}
}

func TestListCursorHoldsTheSnapshotViewer(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{tracer: issueListSnapshotTrace{}})
	read := signedListSnapshotReader(t, rig.database, rig.served.deps)
	first := rig.issue(t, brokerTestProject, "First public root", nil)
	hidden := rig.issue(t, privateTestProject, "Private after the gate", map[string]any{"priority": 1})
	child := rig.issue(t, brokerTestProject, "Still visible", map[string]any{"parent": hidden})
	setBoardRank(t, rig.database, first, "a")
	setBoardRank(t, rig.database, hidden, "b")
	setBoardRank(t, rig.database, child, "c")
	get := func(path, want string, observer *issueListSnapshotObservation) snapshotIssueListPage {
		t.Helper()
		res := read(path, observer)
		requireTaken(t, path, res, http.StatusOK)
		p := decodeBody[snapshotIssueListPage](t, res)
		if observer != nil {
			t.Logf("during keys=%v limit=%d offset=%d total=%s next_cursor=%t",
				p.keys(), p.Limit, p.Offset, jsonOf(p.Total), p.NextCursor != nil)
		}
		if p.Total == nil || *p.Total != 2 || len(p.Items) != 1 || p.Items[0].Key != want {
			t.Fatalf("expected %s of two roots, got %s", want, res.Body)
		}
		if want == child {
			row := p.Items[0]
			if p.NextCursor != nil || row.Parent != nil || row.PriorityFrom != nil || strings.Contains(res.Body.String(), hidden) ||
				row.ResolvedPriority == nil || *row.ResolvedPriority != 1 {
				t.Fatalf("expected the child alone with inherited priority and no private keys: %s", res.Body)
			}
		}
		return p
	}
	path := "/api/v2/issues?sort=rank&roots=true&limit=1"
	start := get(path, first, nil)
	if start.NextCursor == nil {
		t.Fatal("missing continuation for the second root")
	}
	path += "&cursor=" + url.QueryEscape(*start.NextCursor)
	get(path, hidden, nil)
	observer := &issueListSnapshotObservation{t: t, visible: child, hidden: hidden, revoke: func() {
		takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
	}}
	get(path, child, observer)
	observer.checkRetry()
	get(path, child, nil)
}
