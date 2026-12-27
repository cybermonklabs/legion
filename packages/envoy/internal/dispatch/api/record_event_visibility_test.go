package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// eventAfter is the first event of eventType past the event head.
func eventAfter(t *testing.T, database *store.Store, head int64, eventType string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `select id from events where id > $1 and type = $2 order by id limit 1`, head, eventType).Scan(&id); err != nil {
		t.Fatalf("read the event %s that the write made: %v", eventType, err)
	}
	return id
}

// TestStepAndPlanRecordedEventsFollowTheirIssue: each kind of writer that the route of a step or of a plan admits writes
// one event of an issue, whose project then turns private. Only a reader of the issue reads it. The routes refuse an
// agent that is no daemon, and the plan's route also a person. In the control the event has no issue to follow, so the
// writer's own place decides, and a reader outside gets the events of two writers.
func TestStepAndPlanRecordedEventsFollowTheirIssue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	runTable := func(t *testing.T, controlWithoutParent bool) {
		t.Helper()
		rig := newPrivateProjectRig(t, testServerOptions{})
		privateIssue := rig.issue(t, privateTestProject, "Private workflow record subject", map[string]any{"assignee": brokerTestPerson})
		seedMember(t, rig.database, rig.deps, "bob", "full", "")

		if controlWithoutParent {
			classes := maps.Clone(store.RowSecurityClasses)
			eventsTable := classes["events"]
			eventsTable.Parents = slices.DeleteFunc(slices.Clone(eventsTable.Parents), func(edge store.RowSecurityParent) bool {
				return strings.Contains(edge.On, "step.recorded")
			})
			classes["events"] = eventsTable
			rendered, err := store.RowSecuritySQL(classes, []string{"events"})
			if err != nil {
				t.Fatalf("render control events stamp: %v", err)
			}
			const startMarker = "create or replace function public.events_row_security_stamp() returns trigger"
			const endMarker = "revoke all on function public.events_row_security_stamp() from public;"
			_, afterStart, ok := strings.Cut(rendered, startMarker)
			if !ok {
				t.Fatal("control renderer did not produce events_row_security_stamp")
			}
			body, _, ok := strings.Cut(afterStart, endMarker)
			if !ok {
				t.Fatal("control renderer did not produce events_row_security_stamp revoke boundary")
			}
			seedExec(t, rig.database, "install control events_row_security_stamp without record issue parent",
				startMarker+body+endMarker)
		}

		const ownDaemon, otherDaemon = "a-token-of-the-issues-daemon", "a-token-of-another-projects-daemon"
		rig.broker.Says(ownDaemon, liveDaemonTokenOf(rig.caller.jkt, privateTestProject))
		rig.broker.Says(otherDaemon, liveDaemonTokenOf(rig.caller.jkt, brokerTestProject))
		type put func(path string, body map[string]any) *httptest.ResponseRecorder
		under := func(token string) put {
			return func(path string, body map[string]any) *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPut, path, body)
			}
		}
		withoutProject := func(path string, body map[string]any) *httptest.ResponseRecorder {
			return sessionRequest(t, rig.handler, http.MethodPut, path, body)
		}
		person := func(path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.asPerson(t, http.MethodPut, path, body)
		}
		step := func(actor map[string]any) map[string]any {
			return map[string]any{"actor": actor, "task": "default", "step": 1, "kind": "step", "role": "implementer", "generation": 1}
		}
		agent := map[string]any{"kind": "session", "id": brokerTestSession}

		after := eventHead(t, rig.database)
		type written struct {
			name string
			id   int64
			// byWriter is the project that the control stores for a writer whom it takes out of the issue's project.
			byWriter *string
		}
		var events []written
		for _, write := range []struct {
			name, records string
			put           put
			body          map[string]any
			refused       bool
			byWriter      *string
		}{
			{name: "a step of an agent without a project", records: "steps", put: withoutProject, body: step(daemonSessionOf(privateTestProject))},
			{name: "a plan of an agent without a project", records: "plans", put: withoutProject, body: defaultPlanBody(daemonSessionOf(privateTestProject), 1)},
			{name: "a step of the issue's daemon", records: "steps", put: under(ownDaemon), body: step(daemonSessionOf(privateTestProject))},
			{name: "a plan of the issue's daemon", records: "plans", put: under(ownDaemon), body: defaultPlanBody(daemonSessionOf(privateTestProject), 1)},
			{name: "a step of another project's daemon", records: "steps", put: under(otherDaemon), body: step(daemonSessionOf(brokerTestProject)), byWriter: new(brokerTestProject)},
			{name: "a plan of another project's daemon", records: "plans", put: under(otherDaemon), body: defaultPlanBody(daemonSessionOf(brokerTestProject), 1), byWriter: new(brokerTestProject)},
			{name: "the assignee's acceptance", records: "steps", put: person, body: acceptanceBody(), byWriter: new("")},
			{name: "a plan of a person", records: "plans", put: person, body: defaultPlanBody(nil, 1), refused: true},
			{name: "a step of an agent that is no daemon", records: "steps", put: under(namingToken), body: step(agent), refused: true},
			{name: "a plan of an agent that is no daemon", records: "plans", put: under(namingToken), body: defaultPlanBody(agent, 1), refused: true},
		} {
			head := eventHead(t, rig.database)
			response := write.put("/api/v1/issues/"+privateIssue+"/"+write.records+"/"+uuid.NewString(), write.body)
			if write.refused {
				recorded := countRows(t, rig.database, `select count(*) from events where id > $1 and type like '%.recorded'`, head)
				if response.Code != http.StatusForbidden || responseCode(t, response) != apicode.StepWriter.V1Name() || recorded != 0 {
					t.Errorf("%s: %d %s with %d events, want 403 %s and none", write.name, response.Code, response.Body, recorded, apicode.StepWriter.V1Name())
				}
				continue
			}
			requireTaken(t, write.name, response, http.StatusOK)
			eventType := model.StepRecordedEventType
			if write.records == "plans" {
				eventType = model.PlanRecordedEventType
			}
			events = append(events, written{write.name, eventAfter(t, rig.database, head, eventType), write.byWriter})
		}
		head := eventHead(t, rig.database)
		requireTaken(t, "edit the issue", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+privateIssue,
			map[string]any{"title": "Private workflow record subject, edited"}), http.StatusOK)
		events = append(events, written{name: "an edit of the issue", id: eventAfter(t, rig.database, head, "issue.updated")})

		rig.makePrivate(t)
		settleServed(t, rig.served)

		logged := func(login string) map[int64]bool {
			t.Helper()
			response := dispatchRequest(t, rig.handler, http.MethodGet, fmt.Sprintf("/api/v1/events/log?after=%d&limit=1000", after), nil, login)
			requireTaken(t, "read the event log as "+login, response, http.StatusOK)
			seen := map[int64]bool{}
			for _, row := range decodeBody[[]eventLogRow](t, response) {
				seen[row.ID] = true
			}
			return seen
		}
		outsiderHTTP, ownerHTTP := logged("bob"), logged(brokerTestPerson)

		ids := make([]int64, len(events))
		for index, event := range events {
			ids[index] = event.id
		}
		outsiderSQL := map[int64]bool{}
		if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				return err
			}
			if err := store.SetViewer(ctx, tx, store.Viewer{Sees: []string{brokerTestProject}, Person: "bob", Open: true}); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `select id from events where id = any($1::bigint[])`, ids)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					return err
				}
				outsiderSQL[id] = true
			}
			return rows.Err()
		}); err != nil {
			t.Fatalf("read events as dispatch_app outsider: %v", err)
		}

		for _, event := range events {
			var stored string
			if err := rig.database.Pool.QueryRow(ctx, `select coalesce(subject_project, '') from events where id = $1`, event.id).Scan(&stored); err != nil {
				t.Fatalf("read the project of %s: %v", event.name, err)
			}
			// The log also asks for the issue that a record names, so the lost parent shows in SQL alone.
			if outsiderHTTP[event.id] {
				t.Errorf("%s: a reader outside gets the event in /api/v1/events/log", event.name)
			}
			if !ownerHTTP[event.id] {
				t.Errorf("%s: the project's owner does not get the event", event.name)
			}
			want, outside := privateTestProject, false
			if controlWithoutParent {
				if event.byWriter == nil {
					continue
				}
				want, outside = *event.byWriter, true
			}
			if stored != want || outsiderSQL[event.id] != outside {
				t.Errorf("%s: stored in project %q, and a reader outside reads it by SQL: %t; want %q and %t", event.name, stored, outsiderSQL[event.id], want, outside)
			}
		}
	}

	t.Run("with_issue_parent", func(t *testing.T) {
		t.Parallel()
		runTable(t, false)
	})

	t.Run("control_without_issue_parent", func(t *testing.T) {
		t.Parallel()
		runTable(t, true)
	})
}

func TestStepRecordedBlanksUnreadablePullRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newPrivateProjectRig(t, testServerOptions{})
	publicIssue := rig.issue(t, brokerTestProject, "Visible issue with step pull requests", nil)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")

	seedExec(t, rig.database, "stored pull request 42", `
		insert into delivery_pull_requests (repo, number, title, url, author, created_at)
		values ('acme/widgets', 42, 'Visible PR', 'https://github.com/acme/widgets/pull/42', 'alice', now())
	`)

	after := eventHead(t, rig.database)
	recordStep := func(t *testing.T, repo string, pullRequest int) int64 {
		t.Helper()
		body := map[string]any{"actor": daemonSessionOf(brokerTestProject), "task": "default", "step": 1, "kind": "step", "role": "implementer", "generation": 1}
		if repo != "" {
			body["repo"], body["pull_request"] = repo, pullRequest
		}
		head := eventHead(t, rig.database)
		requireTaken(t, "record a step", sessionRequest(t, rig.handler, http.MethodPut,
			"/api/v1/issues/"+publicIssue+"/steps/"+uuid.NewString(), body), http.StatusOK)
		return eventAfter(t, rig.database, head, model.StepRecordedEventType)
	}

	storedPRID := recordStep(t, "acme/widgets", 42)
	mixedCasePRID := recordStep(t, "ACME/Widgets", 42)
	unstoredPRID := recordStep(t, "acme/widgets", 99)
	noPRID := recordStep(t, "", 0)
	settleServed(t, rig.served)

	readStepFields := func(t *testing.T, login string) map[int64]map[string]any {
		t.Helper()
		resp := dispatchRequest(t, rig.handler, http.MethodGet, fmt.Sprintf("/api/v1/events/log?after=%d&limit=1000", after), nil, login)
		requireTaken(t, "read events log as "+login, resp, http.StatusOK)
		rows := decodeBody[[]struct {
			ID      int64           `json:"id"`
			Payload json.RawMessage `json:"payload"`
		}](t, resp)
		out := map[int64]map[string]any{}
		for _, row := range rows {
			var fields map[string]any
			if err := json.Unmarshal(row.Payload, &fields); err != nil {
				t.Fatalf("decode payload of %d: %v", row.ID, err)
			}
			out[row.ID] = fields
		}
		return out
	}

	allPublicFields := readStepFields(t, "bob")
	if got := allPublicFields[unstoredPRID]; got["repo"] != "acme/widgets" || got["pull_request"] != float64(99) {
		t.Errorf("everyRow reader before private project = repo:%v pr:%v, want acme/widgets / 99", got["repo"], got["pull_request"])
	}

	rig.makePrivate(t)
	settleServed(t, rig.served)

	bobFields := readStepFields(t, "bob")
	if got := bobFields[storedPRID]; got["repo"] != "acme/widgets" || got["pull_request"] != float64(42) {
		t.Errorf("stored PR for non-everyRow reader = repo:%v pr:%v, want acme/widgets / 42", got["repo"], got["pull_request"])
	}
	if got := bobFields[mixedCasePRID]; got["repo"] != "ACME/Widgets" || got["pull_request"] != float64(42) {
		t.Errorf("mixed-case stored PR for non-everyRow reader = repo:%v pr:%v, want ACME/Widgets / 42", got["repo"], got["pull_request"])
	}
	if got := bobFields[unstoredPRID]; got["repo"] != "acme/widgets" || got["pull_request"] != nil {
		t.Errorf("unstored PR for non-everyRow reader = repo:%v pr:%v, want acme/widgets / nil", got["repo"], got["pull_request"])
	}
	if got := bobFields[noPRID]; got["repo"] != nil || got["pull_request"] != nil {
		t.Errorf("step with no PR = repo:%v pr:%v, want nil / nil", got["repo"], got["pull_request"])
	}

	var storedNumber int
	if err := rig.database.Pool.QueryRow(ctx, `select (payload->>'pull_request')::int from events where id = $1`, unstoredPRID).Scan(&storedNumber); err != nil || storedNumber != 99 {
		t.Fatalf("stored pull_request mutated to %d (%v), want 99", storedNumber, err)
	}

	seedExec(t, rig.database, "stored pull request 99 control", `
		insert into delivery_pull_requests (repo, number, title, url, author, created_at)
		values ('acme/widgets', 99, 'Now visible PR', 'https://github.com/acme/widgets/pull/99', 'alice', now())
	`)
	bobAfter := readStepFields(t, "bob")
	if got := bobAfter[unstoredPRID]; got["repo"] != "acme/widgets" || got["pull_request"] != float64(99) {
		t.Errorf("control: PR #99 after insertion = repo:%v pr:%v, want acme/widgets / 99", got["repo"], got["pull_request"])
	}
}
