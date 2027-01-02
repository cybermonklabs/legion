package daemon

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

var controlPark = rootStep{status: "backlog", session: "ses_controller", role: "controller"}

func TestAPersonsTodoResumesARootThatTheControllerParkedAtItsCheck(t *testing.T) {
	t.Parallel()
	for name, read := range map[string]func(*historyRig){
		"by its events": func(h *historyRig) {
			h.deliver(h.store(controlPark))
			h.deliver(h.store(todoRoot))
		},
		"by a listing after each": func(h *historyRig) {
			h.store(controlPark)
			h.list(false)
			h.store(todoRoot)
			h.list(false)
		},
		"by one listing": func(h *historyRig) {
			h.store(controlPark)
			h.store(todoRoot)
			h.list(false)
		},
		"after a restart": func(h *historyRig) {
			h.store(controlPark)
			h.store(todoRoot)
			h.restart()
		},
		"after a restart of a daemon that knows the park": func(h *historyRig) {
			h.deliver(h.store(controlPark))
			h.store(todoRoot)
			h.restart()
		},
		"by the todo alone": func(h *historyRig) {
			h.store(controlPark)
			h.deliver(h.store(todoRoot))
		},
		"by the todo and then the park": func(h *historyRig) {
			park := h.store(controlPark)
			h.deliver(h.store(todoRoot), park)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			verifying := recordtest.Seed(t, h.pool, h.issue(), phase.Verifying)
			check := openCheck(verifying, "merge")
			check.Generation, check.OpenedGeneration = verifying.Generation, verifying.Generation
			putProductionCheck(t, h.pool, record.NewStore(), check)
			h.keepARetroAndAResult()
			kept := h.keptAtTheCheck()

			read(h)
			h.admit()
			got := h.issue()
			todo := h.board.revision(xpRoot)
			if got.Phase != phase.Verifying || got.Status != workflow.PhaseStatus(phase.Verifying) || got.StoppedBy != "" ||
				got.Generation != verifying.Generation || got.ReadmittedSeq != verifying.ReadmittedSeq || got.LastDispatchSeq != todo {
				t.Fatalf("after the todo at %d the root stands at %+v, want it at its check in run %d", todo, h.end(), verifying.Generation)
			}
			if now := h.keptAtTheCheck(); now != kept {
				t.Fatalf("after the todo the retro and the held result are\n%s\nwant them as they were\n%s", now, kept)
			}

			h.asksItsClose()
			h.deliver(h.store(provenClose))
			if got := h.end(); got.Phase != string(phase.Done) || !got.ClosedOnChecks || got.Failing != "" {
				t.Fatalf("a close with proof after the resume leaves the root at %+v, want it done", got)
			}
		})
	}
}

func TestAListingAloneResumesAParkWrittenBeforeStopsWereRecorded(t *testing.T) {
	t.Parallel()
	for parent, edit := range map[string]rootEdit{
		"a root with no parent": renameOfAFreeRoot,
		"a linked root":         {name: "a rename of a linked root", field: "title", before: liveParent, after: liveParent},
	} {
		for name, read := range map[string]func(*historyRig){
			"read by a listing":    func(h *historyRig) { h.list(false) },
			"read after a restart": func(h *historyRig) { h.restart() },
		} {
			t.Run(parent+", "+name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, edit)
				verifying := recordtest.Seed(t, h.pool, h.issue(), phase.Verifying)
				h.deliver(h.store(controlPark))
				h.exec(`update issues set stopped_by = '' where key = $1`, xpRoot)
				if parked := h.issue(); !record.VerificationParked(parked) || parked.StoppedBy != "" {
					t.Fatalf("premise: the root reads %+v, want it parked at its check with no stop recorded", parked)
				}
				h.store(todoRoot)
				read(h)
				h.admit()
				if got := h.issue(); got.Phase != phase.Verifying || got.Status != workflow.PhaseStatus(phase.Verifying) || got.Generation != verifying.Generation {
					t.Fatalf("after the todo the root stands at %+v, want it at its check in run %d", h.end(), verifying.Generation)
				}
			})
		}
	}
}

func TestAnEditAfterTheResumeStartsNothingUntilTheNextTodo(t *testing.T) {
	t.Parallel()
	for parent, edit := range map[string]rootEdit{
		"a root with no parent": renameOfAFreeRoot,
		"a linked root":         {name: "a rename of a linked root", field: "title", before: liveParent, after: liveParent},
	} {
		for name, read := range map[string]func(*historyRig, intake.IssueHint){
			"read by its event":    func(h *historyRig, change intake.IssueHint) { h.deliver(change) },
			"read by a listing":    func(h *historyRig, _ intake.IssueHint) { h.list(false) },
			"read after a restart": func(h *historyRig, _ intake.IssueHint) { h.restart() },
		} {
			t.Run(parent+", "+name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, edit)
				verifying := recordtest.Seed(t, h.pool, h.issue(), phase.Verifying)
				h.deliver(h.store(controlPark))
				h.deliver(h.store(todoRoot))
				h.admit()
				for range 2 {
					read(h, h.store(editRoot))
					h.list(false)
					h.admit()
					if got := h.issue(); got.Phase != phase.Verifying || got.Generation != verifying.Generation || got.StoppedBy != "" || got.Status != workflow.PhaseStatus(phase.Verifying) {
						t.Fatalf("after an edit at %d the root stands at %+v, want it at its check in run %d", h.board.revision(xpRoot), h.end(), verifying.Generation)
					}
				}
				h.store(begunByPerson)
				read(h, h.store(todoRoot))
				h.list(false)
				h.admit()
				if got := h.end(); got.Ends != "runs" || got.Generation != verifying.Generation+1 || got.Failing != "" {
					t.Fatalf("after the next todo the root stands at %+v, want it in run %d", got, verifying.Generation+1)
				}
			})
		}
	}
}

func TestAPersonsTodoStartsANewRunWhereAnotherParkEndedTheCheck(t *testing.T) {
	t.Parallel()
	for name, parks := range map[string][]rootStep{
		"a person parks the root":                          {parkRoot},
		"a session parks the root":                         {sessionPark},
		"the controller and then a person parks the root":  {controlPark, {status: "icebox"}},
		"the controller and then a session parks the root": {controlPark, {status: "icebox", session: "ses_other"}},
		"a person parks the root after its todo":           {controlPark, todoRoot, {status: "icebox"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, renameOfAFreeRoot)
			verifying := recordtest.Seed(t, h.pool, h.issue(), phase.Verifying)
			check := openCheck(verifying, "merge")
			check.Generation, check.OpenedGeneration = verifying.Generation, verifying.Generation
			putProductionCheck(t, h.pool, record.NewStore(), check)
			for _, park := range parks {
				h.deliver(h.store(park))
			}
			h.deliver(h.store(todoRoot))
			h.admit()
			if got := h.end(); got.Ends != "runs" || got.Generation != verifying.Generation+1 || got.Failing != "" {
				t.Fatalf("after the todo the root stands at %+v, want it in run %d", got, verifying.Generation+1)
			}
		})
	}
}

func (h *historyRig) keepARetroAndAResult() {
	h.t.Helper()
	retro := string(mustClaimToken(h.t, xpRoot, claim.RoleRetro))
	entered := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	wait, err := json.Marshal(record.StoredWait{Entered: entered, EnteredGeneration: h.issue().Generation,
		Checks: []record.WaitCheck{{ID: "c-held", When: "merge", Answer: "no result", Since: entered}}})
	if err != nil {
		h.t.Fatal(err)
	}
	h.exec(`update issues set close_wait_since = $2, close_wait = $3 where key = $1`, xpRoot, entered, wait)
	h.exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, locator)
		values ($1, 'legion', $2, $2, $3, 1, 'ses-retro', '/sessions/retro.jsonl', 'idle', 0, 0, 0, 0, $4::jsonb)`, retro, xpRoot, string(claim.RoleRetro),
		fmt.Sprintf(`{"runtime":"tmux","claim":%q,"incarnation":"1:2"}`, retro))
}

func (h *historyRig) keptAtTheCheck() (kept string) {
	h.t.Helper()
	if err := h.pool.QueryRow(h.t.Context(), `select jsonb_build_object(
		'result', (select close_wait from issues where key = $1),
		'retro', (select jsonb_build_array(session, generation, state) from claims where issue = $1 and role = 'retro'))::text`, xpRoot).Scan(&kept); err != nil {
		h.t.Fatal(err)
	}
	return kept
}

func (h *historyRig) asksItsClose() {
	h.t.Helper()
	snapshot, err := h.w.taskIssues.workflowSnapshot(h.t.Context(), xpRoot)
	if err != nil {
		h.t.Fatal(err)
	}
	delivered := deliveredSnapshot(xpRoot, nil)
	snapshot.Plan, snapshot.Tasks, snapshot.Attempts = delivered.Plan, delivered.Tasks, delivered.Attempts
	snapshot.PullRequests, snapshot.Checks = delivered.PullRequests, delivered.Checks
	before := statusRowsOf(h.t, h.pool, xpRoot)
	if err := h.w.closeDelivered(h.t.Context(), snapshot); err != nil {
		h.t.Fatal(err)
	}
	if got := statusRowsOf(h.t, h.pool, xpRoot) - before; got != 1 {
		h.t.Fatalf("the resumed root with its work delivered and its checks passed asks for %d closes, want 1", got)
	}
}
