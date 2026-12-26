package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestStepAndPlanRecordedEventsFollowTheirIssue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	type rowCase struct {
		name              string
		eventType         string
		writer            store.Viewer
		actor             model.Actor
		wantStoredProject string
		wantOutsiderSees  bool
		controlProject    string
		controlOutsider   bool
	}

	runTable := func(t *testing.T, controlWithoutParent bool) {
		t.Helper()
		rig := newPrivateProjectRig(t, testServerOptions{})
		privateIssue := rig.issue(t, privateTestProject, "Private workflow record subject", nil)
		seedMember(t, rig.database, rig.deps, "bob", "full", "")

		seedExec(t, rig.database, "agent sessions for record writers", `
			insert into agent_sessions (id, project_key, placed_by_broker)
			values ('private-session', $1, true),
			       ('other-session', $2, true),
			       ('projectless-session', null, false)
		`, privateTestProject, brokerTestProject)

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

		after := eventHead(t, rig.database)

		cases := []rowCase{
			{
				name:              "step_private_credential",
				eventType:         model.StepRecordedEventType,
				writer:            store.Viewer{Sees: []string{privateTestProject}, HeldTo: privateTestProject, Session: "private-session", Open: true},
				actor:             model.Actor{Kind: "session", ID: "private-session", Project: new(privateTestProject)},
				wantStoredProject: privateTestProject,
				wantOutsiderSees:  false,
				controlProject:    privateTestProject,
				controlOutsider:   false,
			},
			{
				name:              "plan_private_credential",
				eventType:         model.PlanRecordedEventType,
				writer:            store.Viewer{Sees: []string{privateTestProject}, HeldTo: privateTestProject, Session: "private-session", Open: true},
				actor:             model.Actor{Kind: "session", ID: "private-session", Project: new(privateTestProject)},
				wantStoredProject: privateTestProject,
				wantOutsiderSees:  false,
				controlProject:    privateTestProject,
				controlOutsider:   false,
			},
			{
				name:              "step_other_project_credential",
				eventType:         model.StepRecordedEventType,
				writer:            store.Viewer{Sees: []string{brokerTestProject}, HeldTo: brokerTestProject, Session: "other-session", Open: true},
				actor:             model.Actor{Kind: "session", ID: "other-session", Project: new(brokerTestProject)},
				wantStoredProject: privateTestProject,
				wantOutsiderSees:  false,
				controlProject:    brokerTestProject,
				controlOutsider:   true,
			},
			{
				name:              "plan_other_project_credential",
				eventType:         model.PlanRecordedEventType,
				writer:            store.Viewer{Sees: []string{brokerTestProject}, HeldTo: brokerTestProject, Session: "other-session", Open: true},
				actor:             model.Actor{Kind: "session", ID: "other-session", Project: new(brokerTestProject)},
				wantStoredProject: privateTestProject,
				wantOutsiderSees:  false,
				controlProject:    brokerTestProject,
				controlOutsider:   true,
			},
			{
				name:              "step_projectless_agent",
				eventType:         model.StepRecordedEventType,
				writer:            store.Viewer{Sees: []string{brokerTestProject, privateTestProject}, Session: "projectless-session", Open: true},
				actor:             model.Actor{Kind: "session", ID: "projectless-session"},
				wantStoredProject: privateTestProject,
				wantOutsiderSees:  false,
				controlProject:    "",
				controlOutsider:   true,
			},
			{
				name:              "plan_projectless_agent",
				eventType:         model.PlanRecordedEventType,
				writer:            store.Viewer{Sees: []string{brokerTestProject, privateTestProject}, Session: "projectless-session", Open: true},
				actor:             model.Actor{Kind: "session", ID: "projectless-session"},
				wantStoredProject: privateTestProject,
				wantOutsiderSees:  false,
				controlProject:    "",
				controlOutsider:   true,
			},
			{
				name:              "step_person",
				eventType:         model.StepRecordedEventType,
				writer:            store.Viewer{Sees: []string{brokerTestProject, privateTestProject}, Person: brokerTestPerson, Open: true},
				actor:             model.BrowserActor(brokerTestPerson),
				wantStoredProject: privateTestProject,
				wantOutsiderSees:  false,
				controlProject:    "",
				controlOutsider:   true,
			},
			{
				name:              "plan_person",
				eventType:         model.PlanRecordedEventType,
				writer:            store.Viewer{Sees: []string{brokerTestProject, privateTestProject}, Person: brokerTestPerson, Open: true},
				actor:             model.BrowserActor(brokerTestPerson),
				wantStoredProject: privateTestProject,
				wantOutsiderSees:  false,
				controlProject:    "",
				controlOutsider:   true,
			},
			{
				name:              "issue_updated_comparison",
				eventType:         "issue.updated",
				writer:            store.Viewer{Sees: []string{brokerTestProject, privateTestProject}, Person: brokerTestPerson, Open: true},
				actor:             model.BrowserActor(brokerTestPerson),
				wantStoredProject: privateTestProject,
				wantOutsiderSees:  false,
				controlProject:    privateTestProject,
				controlOutsider:   false,
			},
		}

		ids := make([]int64, len(cases))
		for index, tc := range cases {
			var payload any
			var issueKey *string
			switch tc.eventType {
			case model.StepRecordedEventType:
				payload = model.StepRecordedEventPayload{
					StepRecord: model.StepRecord{
						ID:         uuid.NewString(),
						Issue:      privateIssue,
						Task:       "default",
						Step:       1,
						Kind:       "step",
						Role:       "implementer",
						Agent:      "legion-" + strings.ToLower(privateIssue) + "-implementer",
						Session:    tc.actor.ID,
						Generation: 1,
						Attempt:    1,
					},
					Changed: []string{"issue", "role"},
				}
			case model.PlanRecordedEventType:
				payload = model.PlanRecordedEventPayload{
					PlanRecord: model.PlanRecord{
						ID:         uuid.NewString(),
						Issue:      privateIssue,
						Generation: 1,
						Source:     "default",
					},
					Changed: []string{"issue", "generation", "source"},
				}
			default:
				issueKey = &privateIssue
				payload = map[string]any{"key": privateIssue, "title": "Private workflow record subject"}
			}

			var written model.Event
			err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
				if err := store.SetViewer(ctx, tx, tc.writer); err != nil {
					return err
				}
				var appendErr error
				written, appendErr = rig.deps.Events.Append(ctx, tx, model.Event{
					IssueKey: issueKey,
					Type:     tc.eventType,
					Actor:    tc.actor,
					Payload:  payload,
				})
				return appendErr
			})
			if err != nil {
				t.Fatalf("append %s: %v", tc.name, err)
			}
			ids[index] = written.ID
		}

		rig.makePrivate(t)
		settleServed(t, rig.served)

		outsiderResp := dispatchRequest(t, rig.handler, http.MethodGet, fmt.Sprintf("/api/v1/events/log?after=%d&limit=1000", after), nil, "bob")
		requireTaken(t, "read events log as full outsider", outsiderResp, http.StatusOK)
		outsiderHTTP := map[int64]bool{}
		for _, row := range decodeBody[[]eventLogRow](t, outsiderResp) {
			outsiderHTTP[row.ID] = true
		}

		ownerResp := rig.asPerson(t, http.MethodGet, fmt.Sprintf("/api/v1/events/log?after=%d&limit=1000", after), nil)
		requireTaken(t, "read events log as project owner", ownerResp, http.StatusOK)
		ownerHTTP := map[int64]bool{}
		for _, row := range decodeBody[[]eventLogRow](t, ownerResp) {
			ownerHTTP[row.ID] = true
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

		for index, tc := range cases {
			id := ids[index]
			var storedProject *string
			if err := rig.database.Pool.QueryRow(ctx, `select subject_project from events where id = $1`, id).Scan(&storedProject); err != nil {
				t.Fatalf("read subject_project of %s (%d): %v", tc.name, id, err)
			}
			gotProject := ""
			if storedProject != nil {
				gotProject = *storedProject
			}
			wantProject := tc.wantStoredProject
			wantOutsider := tc.wantOutsiderSees
			if controlWithoutParent {
				wantProject = tc.controlProject
				wantOutsider = tc.controlOutsider
			}
			if gotProject != wantProject {
				t.Errorf("%s: subject_project = %q, want %q", tc.name, gotProject, wantProject)
			}
			if outsiderHTTP[id] != wantOutsider {
				t.Errorf("%s: /api/v1/events/log outsider visible = %t, want %t", tc.name, outsiderHTTP[id], wantOutsider)
			}
			if outsiderSQL[id] != wantOutsider {
				t.Errorf("%s: dispatch_app SQL outsider visible = %t, want %t", tc.name, outsiderSQL[id], wantOutsider)
			}
			if !ownerHTTP[id] {
				t.Errorf("%s: project owner lost visibility of %d", tc.name, id)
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
	appendStep := func(t *testing.T, repo *string, pr *int) int64 {
		t.Helper()
		var written model.Event
		err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
			var appendErr error
			written, appendErr = rig.deps.Events.Append(ctx, tx, model.Event{
				Type:  model.StepRecordedEventType,
				Actor: model.Actor{Kind: "session", ID: legionDaemonSessionOf(publicIssue)},
				Payload: model.StepRecordedEventPayload{
					StepRecord: model.StepRecord{
						ID:          uuid.NewString(),
						Issue:       publicIssue,
						Task:        "default",
						Step:        1,
						Kind:        "step",
						Role:        "implementer",
						Generation:  1,
						Attempt:     1,
						Repo:        repo,
						PullRequest: pr,
					},
					Changed: []string{"issue", "repo", "pull_request"},
				},
			})
			return appendErr
		})
		if err != nil {
			t.Fatalf("append step.recorded: %v", err)
		}
		return written.ID
	}

	storedPRID := appendStep(t, new("acme/widgets"), new(42))
	mixedCasePRID := appendStep(t, new("ACME/Widgets"), new(42))
	unstoredPRID := appendStep(t, new("acme/widgets"), new(99))
	noPRID := appendStep(t, nil, nil)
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

	// While no project is private, bob is an everyRow viewer (Open && !AnyPrivate) and keeps both repo and pull_request.
	allPublicFields := readStepFields(t, "bob")
	if got := allPublicFields[unstoredPRID]; got["repo"] != "acme/widgets" || got["pull_request"] != float64(99) {
		t.Errorf("everyRow reader before private project = repo:%v pr:%v, want acme/widgets / 99", got["repo"], got["pull_request"])
	}

	// Once a project is private, viewerSeesEveryRow is false and step.recorded blanks unreadable pull requests to null.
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

	// Control: once PR #99 is present in delivery_pull_requests (readable by dispatch_app), bob sees pull_request = 99.
	seedExec(t, rig.database, "stored pull request 99 control", `
		insert into delivery_pull_requests (repo, number, title, url, author, created_at)
		values ('acme/widgets', 99, 'Now visible PR', 'https://github.com/acme/widgets/pull/99', 'alice', now())
	`)
	bobAfter := readStepFields(t, "bob")
	if got := bobAfter[unstoredPRID]; got["repo"] != "acme/widgets" || got["pull_request"] != float64(99) {
		t.Errorf("control: PR #99 after insertion = repo:%v pr:%v, want acme/widgets / 99", got["repo"], got["pull_request"])
	}
}
