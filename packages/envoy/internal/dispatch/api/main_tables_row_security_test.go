package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// seedListedProject stores issues of project at fixed times. The last of them never had an event.
func seedListedProject(t *testing.T, database *store.Store, project, visibility string, titles ...string) {
	t.Helper()
	seedExec(t, database, "the listed project "+project,
		`insert into projects (key, name, default_assignee, visibility, owner) values ($1, $1, 'alice', $2, 'alice')`, project, visibility)
	seedExec(t, database, "the listed issues of "+project, `
		insert into issues (key, project_key, number, title, status, rank, created_by, created_at, updated_at)
		select $1 || '-' || n, $1, n, title, case when n % 2 = 0 then 'in_progress' else 'todo' end, lpad(n::text, 4, '0') || lower($1),
			'{"kind":"user","id":"alice"}', '2026-01-01T00:00:00Z', '2026-01-02T00:00:00Z'
		from unnest($2::text[]) with ordinality listed(title, n)`, project, titles)
	seedExec(t, database, "the events of "+project, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select key, 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false, '2026-01-02T00:00:00Z'
		from issues where project_key = $1 and number < $2 order by number`, project, len(titles))
	seedExec(t, database, "the sequences of "+project, `
		update issues set last_seq = 1, last_event_at = '2026-01-02T00:00:00Z', last_event_at_seq = 1
		where project_key = $1 and number < $2`, project, len(titles))
}

func TestAHiddenProjectChangesNoAnswerOfTheV2IssueLists(t *testing.T) {
	t.Parallel()
	serve := func(hidden bool) http.Handler {
		t.Helper()
		handler, database, _ := newTestServer(t, testServerOptions{clock: clocktest.Held(), settle: pastTheRun})
		seedExec(t, database, "make both readers full members", `update people set member_kind = 'full' where email in ('alice', 'bob')`)
		seedListedProject(t, database, "OPEN", "public", "Plan the walk", "Plan a second walk", "Another title", "Plan never opened")
		if hidden {
			seedListedProject(t, database, "SHUT", "private", "Plan the hidden walk", "Plan the second hidden walk", "Plan hidden and never opened")
		}
		return handler
	}
	with, without := serve(true), serve(false)
	for _, target := range []string{
		"/api/v2/issues?q=plan",
		"/api/v2/issues?q=PLAN+THE",
		"/api/v2/issues?q=shut-1",
		"/api/v2/issues?sort=rank",
		"/api/v2/issues?sort=-rank",
		"/api/v2/issues?sort=-status",
		"/api/v2/issues?sort=rank&limit=2&offset=1",
		"/api/v2/issues?roots=true",
		"/api/v2/issues?unread=true",
		"/api/v2/issues?roots=true&unread=true&q=plan",
	} {
		t.Run(target, func(t *testing.T) {
			read := func(handler http.Handler, login string) string {
				t.Helper()
				return wantStatus(t, "list the issues as "+login, dispatchRequest(t, handler, http.MethodGet, target, nil, login), http.StatusOK).Body.String()
			}
			if got, want := read(with, "bob"), read(without, "bob"); got != want {
				t.Errorf("beside a hidden project the outsider reads\n%s\nwant the answer without it\n%s", got, want)
			}
			if member := read(with, "alice"); !strings.Contains(member, `"SHUT-`) {
				t.Errorf("control: the member reads no issue of the hidden project, so the outsider's answer proves nothing: %s", member)
			}
		})
	}
}

func TestTheChangedAfterWalksKeepTheirIndexesUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	titles := make([]string, 600)
	for at := range titles {
		titles[at] = fmt.Sprintf("Walked issue %d", at+1)
	}
	seedListedProject(t, database, "SHUT", "private", titles...)
	seedListedProject(t, database, "WALK", "public", titles...)
	seedExec(t, database, "the statistics of the walked tables", `analyze issues, events, issue_last_event`)
	rig := newV2IssueScanRig(t, database, testServerOptions{clock: clocktest.Held(), settle: pastTheRun}, false)
	seedExec(t, database, "make the reader a full member", `update people set member_kind = 'full' where email = 'bob'`)
	request := storetest.Request(t, database)
	viewer := store.Viewer{Person: "bob", Sees: []string{"WALK"}, Open: true}
	planWithout := func(t *testing.T, index string, statement speedStatement) json.RawMessage {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `drop index `+index); err != nil {
			t.Fatal(err)
		}
		if err := store.SetViewer(ctx, tx, viewer); err != nil {
			t.Fatal(err)
		}
		return explaintest.AnalyzedPlanUnder(t, ctx, tx, statement.sql, []string{`set local role ` + store.RequestRole}, statement.arguments...)
	}
	for _, walk := range []struct{ target, index string }{
		{"/api/v2/issues?changed_after=0&limit=20", "issue_last_event_last_event_id"},
		{"/api/v2/projects/WALK/issues?changed_after=0&limit=20", "issue_last_event_project_last_event_id"},
	} {
		t.Run(walk.index, func(t *testing.T) {
			response, statements := rig.sendRequest(t, newDispatchRequest(t, http.MethodGet, walk.target, nil, "bob"))
			if page := decodeChangedAfterPage(t, response); len(page.Items) != 20 {
				t.Fatalf("%s answers %d issues, want the 20 of its page", walk.target, len(page.Items))
			}
			var walks []speedStatement
			for _, statement := range statements {
				if strings.Contains(statement.sql, "changed_candidates") {
					walks = append(walks, statement)
				}
			}
			if len(walks) == 0 {
				t.Fatalf("%s sent no walk of issue_last_event", walk.target)
			}
			for at, statement := range walks {
				subject := fmt.Sprintf("walk %d of %s as %s", at+1, walk.target, store.RequestRole)
				plan := explaintest.AnalyzedPlanUnder(t, store.WithViewer(ctx, viewer), request.Pool, statement.sql, nil, statement.arguments...)
				keepsItsIndex := func(scans []issueScanRecord) func(testing.TB) {
					return func(t testing.TB) {
						t.Helper()
						reads := 0
						for _, scan := range scans {
							if scan.Relation != lastEventTable || scan.CTE != "changed_candidates" {
								continue
							}
							reads++
							if scan.Node.Index != walk.index || !strings.Contains(scan.Node.IndexCond, "last_event_id") {
								t.Errorf("%s reads %s, want the range of %s", subject, scan, walk.index)
							}
						}
						if reads < 2 {
							t.Errorf("%s reads issue_last_event %d times, want its first step and its next ones", subject, reads)
						}
					}
				}
				keepsItsIndex(collectIssueScans(t, "custom", at+1, statement.sql, plan))(t)
				control := planWithout(t, walk.index, statement)
				explaintest.RequireControlFails(t, subject, "without "+walk.index, "a walk that lost its index", control,
					keepsItsIndex(collectIssueScans(t, "custom", at+1, statement.sql, control)))
			}
		})
	}
}

func TestAWriteBelowAHiddenParentStoresTheParentsNewestEvent(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	parent := rig.issue(t, privateTestProject, "Hidden parent", nil)
	child := rig.issue(t, brokerTestProject, "Visible child", map[string]any{"parent": parent})
	rig.makePrivate(t)
	last := func() (stored, newest int64, kind string) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `select l.last_event_id, e.id, e.type
			from issue_last_event l
			join lateral (select id, type from events where issue_key = l.key order by id desc limit 1) e on true
			where l.key = $1`, parent).Scan(&stored, &newest, &kind); err != nil {
			t.Fatal(err)
		}
		return stored, newest, kind
	}
	before, _, _ := last()
	wantStatus(t, "read the parent as the outsider", dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+parent, nil, "bob"), http.StatusNotFound)
	wantStatus(t, "move the child as the outsider",
		dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "todo"}, "bob"), http.StatusOK)
	stored, newest, kind := last()
	if newest <= before || kind != "child.status" {
		t.Fatalf("the parent's newest event is %d %s after %d, want the child's status event", newest, kind, before)
	}
	if stored != newest {
		t.Errorf("the parent's stored last event is %d, want its newest %d", stored, newest)
	}
}

func TestTheRunRoutesAnswerAHiddenIssueAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, privateTestProject, "Hidden run", nil)
	returned := rig.issue(t, privateTestProject, "Hidden returned run", nil)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	const canary = "hidden-run-canary"
	held := seedStepReportRead(t, rig.brokerTokenRig, issue, brokerTestPerson, `{"summary":"`+canary+`"}`)
	daemonOf := func(project string) tourCaller {
		caller := newBrokerCaller(t)
		token := "run-routes-daemon-of-" + project
		rig.broker.Says(token, liveDaemonTokenOf(caller.jkt, project))
		return tourCaller{Token: token, Broker: caller}
	}
	send := func(as tourCaller, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(as.Broker.presenting(t, method, path, as.Token, body))
	}
	tables := []string{"workflow_run_launches", "workflow_run_launch_seals", "workflow_run_reports"}
	rows := func() string {
		t.Helper()
		var stored strings.Builder
		for _, table := range tables {
			var row string
			if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(to_jsonb(t)::text, ' ' order by to_jsonb(t)::text), '') from `+table+` t`).Scan(&row); err != nil {
				t.Fatal(err)
			}
			stored.WriteString(table + ": " + row + "\n")
		}
		return stored.String()
	}

	const absent = privateTestProject + "-1999999999"
	run := func(key string) string { return "/api/v2/issues/" + key + "/runs/" + held.Run }
	daemon := daemonOf(privateTestProject)
	wantStatus(t, "seal a launch as its project's daemon", send(daemon, http.MethodDelete, run(issue)+"/launches/9?downgrade=true", nil), http.StatusOK)
	before := rows()
	for name, outsider := range map[string]tourCaller{
		"worker": newReportReadWorker(t, rig.brokerTokenRig, brokerTestProject, "bob"),
		"daemon": daemonOf(brokerTestProject),
	} {
		for _, route := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPut, "/launches/2", report.Binding{Session: held.Session, Start: 1, BindingID: uuid.NewString()}},
			{http.MethodDelete, "/launches/1", nil},
			{http.MethodPut, "/report", report.Submission{Launch: 1, BindingID: uuid.NewString(), Facts: held.Facts}},
			{http.MethodGet, "/report", nil},
			{http.MethodGet, "/reports/" + held.ID, nil},
			{http.MethodPut, "/report-returns/" + held.ID, runReportReturnInput{Reason: "Not theirs to return"}},
			{http.MethodPut, "/report-applications/" + held.ID, nil},
		} {
			hidden, missing := send(outsider, route.method, run(issue)+route.path, route.body), send(outsider, route.method, run(absent)+route.path, route.body)
			if hidden.Code < http.StatusBadRequest || hidden.Code != missing.Code ||
				strings.ReplaceAll(hidden.Body.String(), issue, absent) != missing.Body.String() {
				t.Errorf("%s %s as another project's %s: the hidden issue answers %d %s, a missing one %d %s, want one refusal",
					route.method, route.path, name, hidden.Code, hidden.Body, missing.Code, missing.Body)
			}
			if strings.Contains(hidden.Body.String(), canary) || strings.Contains(hidden.Body.String(), held.Session) {
				t.Errorf("%s %s as another project's %s names the hidden run: %s", route.method, route.path, name, hidden.Body)
			}
		}
	}
	if after := rows(); after != before {
		t.Errorf("the refused requests changed the stored runs to\n%s\nwant\n%s", after, before)
	}
	for _, table := range tables {
		count := `select count(*) from ` + table
		if stored := countRows(t, rig.database, count); stored != 1 {
			t.Fatalf("control: the owner reads %d rows of %s, want the 1 of the hidden run", stored, table)
		}
		if seen := metadataRowCount(t, rig.database, store.Viewer{Person: "bob", Sees: []string{brokerTestProject}, Open: true}, count); seen != 0 {
			t.Errorf("the outsider reads %d rows of %s, want none", seen, table)
		}
	}

	for _, path := range held.paths() {
		held.requireReceipt(t, path, send(held.worker, http.MethodGet, path, nil))
	}
	applied := decodeBody[report.Receipt](t, wantStatus(t, "apply the report as its project's daemon",
		send(daemon, http.MethodPut, run(issue)+"/report-applications/"+held.ID, nil), http.StatusOK))
	if applied.ID != held.ID || applied.Status != report.Applied {
		t.Errorf("the applied report is %+v, want %s applied", applied, held.ID)
	}
	second := seedStepReportRead(t, rig.brokerTokenRig, returned, brokerTestPerson, `{"summary":"`+canary+`"}`)
	secondRun := "/api/v2/issues/" + returned + "/runs/" + second.Run
	const reason = "The commit is no longer current"
	refused := decodeBody[report.Receipt](t, wantStatus(t, "return the second report as its project's daemon",
		send(daemon, http.MethodPut, secondRun+"/report-returns/"+second.ID, runReportReturnInput{Reason: reason}), http.StatusOK))
	if refused.ID != second.ID || refused.Status != report.Returned || refused.Reason != reason {
		t.Errorf("the returned report is %+v, want %s returned with its reason", refused, second.ID)
	}
	wantStatus(t, "retire the second launch as its project's daemon", send(daemon, http.MethodDelete, secondRun+"/launches/1", nil), http.StatusOK)
	if retired := countRows(t, rig.database, `select count(*) from workflow_run_launches where issue_key = $1 and retired`, returned); retired != 1 {
		t.Errorf("%d launches of the second run are retired, want 1", retired)
	}
}
