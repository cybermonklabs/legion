package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheRosterOwesTheOriginalConversationTheRetainedTextOfItsEarlierRelease(t *testing.T) {
	t.Parallel()
	const (
		issue    = "LEGION-91"
		token    = "legion-legion-legion-91-tester"
		session  = "ses_tester_3_04946F"
		attempt  = "15af09da-1d43-5442-9f1f-f8b686e341d7"
		delivery = "outbox:102"
	)
	ctx := context.Background()
	original := supervise.Claim{Token: token, Issue: issue, Role: claim.RoleTester, Session: session, Generation: 3,
		EndedWork: supervise.EndedWork{Cause: `the process died: "gone"`, Died: true, Turn: true, TaskTurn: true, Generation: 1}}
	for _, tc := range []struct {
		name   string
		sealed string
		change func(*supervise.Claim)
		want   bool
	}{
		{name: "the relaunch of the earlier release's ended process", want: true},
		{name: "a process of this daemon ended since", change: func(c *supervise.Claim) { c.EndedWork.Generation = 3 }},
		{name: "what the process left is told", change: func(c *supervise.Claim) { c.EndedWork.Told = true }},
		{name: "a message on the claim", change: func(c *supervise.Claim) { c.Pending = &supervise.Delivery{ID: "relaunch:A"} }},
		{name: "a fresh session", change: func(c *supervise.Claim) { c.Session = "ses_fresh_1_1B65BF" }},
		{name: "another claim", change: func(c *supervise.Claim) { c.Token = "legion-legion-legion-91-implementer" }},
		{name: "an attempt with its report", sealed: `"current": true, "report": {"id": "report"}`},
		{name: "an attempt no longer current", sealed: `"current": false`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			sealed := tc.sealed
			if sealed == "" {
				sealed = `"current": true`
			}
			queuedAt := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
			legacy := fmt.Sprintf(`{"runs":[{"generation":1,"task":"a","kind":"step","place":2,"starts":1,"entry":2,"claim":%q,`+
				`"role":"tester","run":"open","record":{"id":%q}}],`+
				`"claims":[{"token":%q,"role":"tester","state":"suspended","generation":2,"session":%q,"ended_generation":1}],`+
				`"deliveries":[{"claim_token":%q,"delivery_id":%q,"generation":1,"entry":2,"role":"tester","plan_task":"a","queued_at":%q}]}`,
				token, attempt, token, session, token, delivery, queuedAt)
			payload := fmt.Sprintf(`{"attempts":[{"id":%q,"task":"a","launches":[{"number":1,"session":%q}],%s}]}`, attempt, session, sealed)
			execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ('LEGION-91', 'LEGION-91', 'LEGION', 'Paused with a relaunch in flight', 'testing', 1, 'in_progress', 'A', 1)`)
			if _, err := st.Pool().Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, imported_at)
				values ($1, 'LEGION', gen_random_uuid(), 1, '[]', $2::jsonb, $3::jsonb, now())`, issue, legacy, payload); err != nil {
				t.Fatal(err)
			}
			c := original
			if tc.change != nil {
				tc.change(&c)
			}
			owed, err := st.RetainsImportedTaskText(ctx, c)
			if err != nil || owed != tc.want {
				t.Fatalf("the roster owes the retained text = %t, %v; want %t", owed, err, tc.want)
			}
			if held, err := st.HoldsImportedTaskDelivery(ctx, c); err != nil || held {
				t.Fatalf("the roster holds an imported start of an attempt with a launch = %t, %v; want none", held, err)
			}
		})
	}
}

func TestAStoppedStepOfTheEarlierReleaseGetsNoLaunchFromWhatTheRosterRetains(t *testing.T) {
	t.Parallel()
	const (
		issue    = "LEGION-92"
		token    = "legion-legion-legion-92-planner"
		session  = "ses_planner_1_5D0E21"
		attempt  = "3b0c2f4e-6a1d-5e8f-9b7c-2d4e6f8a0b1c"
		delivery = "outbox:77"
	)
	ctx := context.Background()
	for _, tc := range []struct {
		name          string
		task, step    string
		sealed        bool
		held, retains bool
	}{
		{name: "an open step before the import", held: true, retains: true},
		{name: "an open step after the import", sealed: true, held: true, retains: true},
		{name: "a step whose task the earlier release stopped", task: "stopped"},
		{name: "a step whose task the earlier release stopped, after the import", task: "stopped", sealed: true},
		{name: "a step the import stages as stopped", step: `, "stopped": true`},
		{name: "a step the import stages as stopped, after the import", step: `, "stopped": true`, sealed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			state := tc.task
			if state == "" {
				state = "running"
			}
			queuedAt := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
			legacy := fmt.Sprintf(`{"tasks":[{"task":"plan","generation":1,"state":%q,"running_kind":"step","position":1}],`+
				`"runs":[{"generation":1,"task":"plan","kind":"step","place":1,"starts":1,"entry":1,"claim":%q,`+
				`"role":"planner","run":"open","record":{"id":%q}}],`+
				`"claims":[{"token":%q,"role":"planner","state":"suspended","generation":1,"session":%q}],`+
				`"deliveries":[{"claim_token":%q,"delivery_id":%q,"generation":1,"entry":1,"role":"planner","plan_task":"plan","queued_at":%q}]}`,
				state, token, attempt, token, session, token, delivery, queuedAt)
			steps := fmt.Sprintf(`[{"id":"plan","role":"planner","generation":1,"legacy_task":"plan","legacy_place":1%s}]`, tc.step)
			var payload any
			if tc.sealed {
				payload = fmt.Sprintf(`{"attempts":[{"id":%q,"task":"plan","current":true}]}`, attempt)
			}
			execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ('LEGION-92', 'LEGION-92', 'LEGION', 'Waits for its children', 'planning', 1, 'in_progress', 'A', 1)`)
			if _, err := st.Pool().Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, imported_at)
				values ($1, 'LEGION', gen_random_uuid(), 1, $2::jsonb, $3::jsonb, $4::jsonb, case when $4::jsonb is null then null else now() end)`,
				issue, steps, legacy, payload); err != nil {
				t.Fatal(err)
			}
			c := supervise.Claim{Token: token, Issue: issue, Role: claim.RolePlanner, Session: session, Generation: 2,
				EndedWork: supervise.EndedWork{Cause: "the daemon paused", Generation: 1}}
			queued := c
			queued.Pending = &supervise.Delivery{ID: delivery, Role: claim.RolePlanner, Generation: 1, Entry: 1, PlanTask: "plan"}
			if held, err := st.HoldsImportedTaskDelivery(ctx, queued); err != nil || held != tc.held {
				t.Fatalf("the roster holds the earlier release's start = %t, %v; want %t", held, err, tc.held)
			}
			if owed, err := st.RetainsImportedTaskText(ctx, c); err != nil || owed != tc.retains {
				t.Fatalf("the roster owes the earlier release's text = %t, %v; want %t", owed, err, tc.retains)
			}
		})
	}
}
