package record

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start of the work hold's opening (SuperviseRequest.Opening) that a later start takes out keeps
// the opening for the claim it was written for (EnqueueStart, keepOpening). A later start of the
// same role takes the opening on: the start written in its place carries the opening, its task is
// those sentences in front of its own work, and it is marked as a start that took the opening on
// (SuperviseRequest.TookOpening). A later start of another role is written as it is, and the role
// of the opening's start is written a start of the opening that holds no phase beside it: the
// issue left that role's phase, so the claim the opening stopped holds none of it now, and that
// start is the one that ends its hold. Nothing is kept for a later start of the same role that
// carries an opening of its own, which is the newer, or where the claim of the opening's role was
// given the opening's task already (the claim's delivered rows). Each case runs on an issue of its
// own, so one store serves them all.
func TestEnqueueStartKeepsTheOpeningOfTheStartItTakesOut(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const opening = "The work hold stopped your turn. The design gate of the tree opened."
	const newer = "The work hold stopped your turn again. The design gate of the tree opened again."
	start := func(issue string, role claim.Role, at phase.Phase, task, opening string, branch ...*StartAt) OutboxRow {
		t.Helper()
		request := SuperviseRequest{Op: "start", Tree: issue, Role: role, Phase: at, Generation: 1, Task: task,
			Opening: opening, NeedsSlot: true}
		if len(branch) != 0 {
			request.StartAt = branch[0]
		}
		row, err := NewOutboxRow(issue, request, time.Now().UTC())
		if err != nil {
			t.Fatalf("build the start of %s's %s: %v", issue, role, err)
		}
		return row
	}
	// kept is what a case reads of a start the issue holds after the later start: its role, the
	// phase it serves, its opening's sentences, its task and whether it took the opening on.
	type kept struct {
		role    claim.Role
		at      phase.Phase
		opening string
		task    string
		took    bool
		startAt StartAt
	}
	// openingWithNoPhase is the implementer's start of the opening that holds no phase, written
	// out here: the opening's sentences in front of the work of a claim that holds no phase.
	openingWithNoPhase := kept{role: claim.RoleImplementer, opening: opening,
		task: supervise.OpeningTask(opening, "The issue's other roles may ask you questions.")}
	for _, tc := range []struct {
		name, issue string
		later       OutboxRow
		branch      *StartAt
		// given is whether the implementer's claim was given the opening's task before the later
		// start.
		given bool
		// want is every start the issue holds after the later start, in the order they were written.
		want []kept
	}{
		{name: "a later start of the same role", issue: "LEGION-208",
			later: start("LEGION-208", claim.RoleImplementer, phase.Implementing, "Implement it again.", ""),
			want: []kept{{role: claim.RoleImplementer, at: phase.Implementing, opening: opening,
				task: supervise.OpeningTask(opening, "Implement it again."), took: true}}},
		{name: "a start of another role", issue: "LEGION-209",
			later: start("LEGION-209", claim.RoleTester, phase.Testing, "Test it.", ""),
			want:  []kept{{role: claim.RoleTester, at: phase.Testing, task: "Test it."}, openingWithNoPhase}},
		{name: "a start of another role that carries an opening of its own", issue: "LEGION-212",
			later: start("LEGION-212", claim.RoleTester, phase.Testing, supervise.OpeningTask(newer, "Test it."), newer),
			want: []kept{{role: claim.RoleTester, at: phase.Testing, opening: newer, task: supervise.OpeningTask(newer, "Test it.")},
				openingWithNoPhase}},
		{name: "a start of another role, the opening's claim given the opening's task already", issue: "LEGION-213", given: true,
			later: start("LEGION-213", claim.RoleTester, phase.Testing, "Test it.", ""),
			want:  []kept{{role: claim.RoleTester, at: phase.Testing, task: "Test it."}}},
		{name: "a start that carries an opening of its own", issue: "LEGION-210",
			later: start("LEGION-210", claim.RoleImplementer, phase.Implementing, supervise.OpeningTask(newer, "Resume it."), newer),
			want: []kept{{role: claim.RoleImplementer, at: phase.Implementing, opening: newer,
				task: supervise.OpeningTask(newer, "Resume it.")}}},
		{name: "a claim given the opening's task already", issue: "LEGION-211", given: true,
			later: start("LEGION-211", claim.RoleImplementer, phase.Implementing, "Implement it again.", ""),
			want:  []kept{{role: claim.RoleImplementer, at: phase.Implementing, task: "Implement it again."}}},
		{name: "the opening and working copy start both pass to the same role", issue: "LEGION-214",
			branch: &StartAt{Bookmark: "legion/LEGION-214", Base: "main"},
			later:  start("LEGION-214", claim.RoleImplementer, phase.Implementing, "Implement it again.", ""),
			want: []kept{{role: claim.RoleImplementer, at: phase.Implementing, opening: opening,
				task: supervise.OpeningTask(opening, "Implement it again."), took: true,
				startAt: StartAt{Bookmark: "legion/LEGION-214", Base: "main"}}}},
		{name: "another role keeps the working copy start while the opening resumes its own role", issue: "LEGION-215",
			branch: &StartAt{Bookmark: "legion/LEGION-215", Base: "main"},
			later:  start("LEGION-215", claim.RoleTester, phase.Testing, "Test it.", ""),
			want: []kept{{role: claim.RoleTester, at: phase.Testing, task: "Test it.",
				startAt: StartAt{Bookmark: "legion/LEGION-215", Base: "main"}}, openingWithNoPhase}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, st, func(tx pgx.Tx) {
				must(t, records.PutIssue(ctx, tx, issueFixture(tc.issue)))
				must(t, records.Enqueue(ctx, tx, start(tc.issue, claim.RoleImplementer, phase.Implementing,
					supervise.OpeningTask(opening, "Resume the work."), opening, tc.branch)))
				if tc.given {
					if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
						state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, delivered_rows)
						select $1, 'LEGION', $2, $2, $3, 1, 'ses-implementer', '', $4, 0, 0, 0, 0, array[id]
						from outbox where issue = $2 and kind = 'supervise'`,
						"claim-"+tc.issue, tc.issue, string(claim.RoleImplementer), string(supervise.StateReady)); err != nil {
						t.Fatalf("write the claim given the opening's task: %v", err)
					}
				}
				must(t, records.EnqueueStart(ctx, tx, tc.later))
				var payloads []string
				if err := tx.QueryRow(ctx, `select array_agg(payload::text order by id) from outbox where issue = $1 and kind = 'supervise'`,
					tc.issue).Scan(&payloads); err != nil {
					t.Fatalf("read the starts of %s: %v", tc.issue, err)
				}
				var got []kept
				for _, payload := range payloads {
					var request SuperviseRequest
					if err := json.Unmarshal([]byte(payload), &request); err != nil {
						t.Fatalf("decode the start of %s: %v", tc.issue, err)
					}
					var startAt StartAt
					if request.StartAt != nil {
						startAt = *request.StartAt
					}
					got = append(got, kept{role: request.Role, at: request.Phase, opening: request.Opening, task: request.Task,
						took: request.TookOpening, startAt: startAt})
				}
				if len(got) != len(tc.want) {
					t.Fatalf("the starts of %s are %+v, want %+v: the later start in the opening's start's place, and the opening kept for its role",
						tc.issue, got, tc.want)
				}
				for i := range got {
					if got[i] != tc.want[i] {
						t.Fatalf("start %d of %s is %+v, want %+v", i, tc.issue, got[i], tc.want[i])
					}
				}
			})
		})
	}
}
