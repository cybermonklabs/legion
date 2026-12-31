package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const keptAsk = "dispatch://INFRA-12/ask/kept"

var (
	importedLaunch = claim.TaskLaunch{Issue: mainPathRoot, Task: "default", Attempt: "30c9fa7b-d4c0-4d4c-bc14-74650fd39aec", Launch: 1}
	launchBrief    = supervise.RequestDeliver{Task: "Do the task default.", TaskLaunch: &importedLaunch}
)

func (r *owingStart) hearsOnce(words ...string) {
	r.t.Helper()
	r.sendsTheCatchUps()
	r.heard()
	heard := strings.Join(append(slices.Clone(r.told), r.sentCatchUps()...), "\n")
	for _, said := range []string{keptAsk, toldCriteria, toldSpec} {
		want := 0
		if slices.Contains(words, said) {
			want = 1
		}
		if times := strings.Count(heard, said); times != want {
			r.t.Errorf("the architect was told %q %d times, want %d, in %q", said, times, want, heard)
		}
	}
	r.wantOwed("once every message was sent")
}

func (r *owingStart) isTakenOverBy(launch supervise.RequestDeliver) {
	r.t.Helper()
	launch.Claim = r.token
	if err := r.machine().AdoptQueuedTaskDelivery(r.ctx, r.machine().Claim().Pending.ID, launch, false); err != nil {
		r.t.Fatalf("take the start over for a task launch: %v", err)
	}
	r.wantOwed("once the launch took the start over", "criteria 7/8", "spec 7/8")
}

func (r *owingStart) doesTheLaunchedTask() {
	r.t.Helper()
	task := r.machine().Claim().Pending.ID
	r.hears(supervise.StreamTurnStart{Claim: r.token, DeliveryID: task})
	r.hears(supervise.StreamTurnEnd{Claim: r.token})
	r.hears(supervise.StreamPromptResult{Claim: r.token, DeliveryID: task, AgentInvoked: true})
	r.dropsTheLaunch()
}

func (r *owingStart) dropsTheLaunch() {
	r.t.Helper()
	if err := r.machine().DropTaskDelivery(r.ctx, importedLaunch); err != nil {
		r.t.Fatalf("drop the launch: %v", err)
	}
	if held := r.machine().Claim().Pending; held != nil {
		r.t.Fatalf("the architect holds %s after its launch was dropped, want no task", held.ID)
	}
}

func (r *owingStart) isOwedAnAnswer() {
	r.t.Helper()
	r.write("keep a person's decision", func(ctx context.Context, tx pgx.Tx) error {
		return r.records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: r.key, Ref: keptAsk, Decision: record.DecisionAskAnswered,
			Actor: "user:alice", At: time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)})
	})
}

func (r *owingStart) holdsAStartThatNamesADecision() {
	r.t.Helper()
	r.isOwedAnAnswer()
	r.admitPass()
	r.finishes(r.runs(r.startRow()))
	if named := string(r.machine().Claim().Pending.Kept); !strings.Contains(named, keptAsk) || !strings.Contains(named, criteriaApproval.Artifact) {
		r.t.Fatalf("the start names %s, want the decision and the criteria's approval", named)
	}
}

func aTaskLaunchThatTookAStartOverTellsNothingKept(t *testing.T) {
	r := newOwingStart(t)
	r.holdsAStartThatNamesADecision()
	r.isTakenOverBy(launchBrief)
	r.bringUp()
	r.hears(supervise.StreamTurnStart{Claim: r.token, DeliveryID: r.machine().Claim().Pending.ID})
	r.wantOwed("once the launch's turn began", "criteria 7/8", "spec 7/8")
	r.hearsOnce(keptAsk, toldCriteria, toldSpec)
}

func aStartAndACatchUpWithNoDocumentTellBoth(t *testing.T) {
	r := newOwingStart(t)
	r.write("take the document off both approvals", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update readmitted_approvals set artifact = '' where issue = $1`, r.key)
		return err
	})
	r.turnOfTheStartBegins()
	r.hears(supervise.StreamTurnEnd{Claim: r.token})
	r.hearsOnce(toldCriteria, toldSpec)
}

func aStartThatAnEarlierReleaseGaveToALaunch(t *testing.T) {
	for _, tc := range []struct {
		name      string
		began     bool
		takenBack bool
		owed      []string
		tells     []string
	}{
		{"it waits", false, false, []string{"criteria 7/8", "spec 7/8"}, []string{keptAsk, toldCriteria, toldSpec}},
		{"its turn began, and the daemon takes it back", true, true, []string{"spec 7/8"}, []string{keptAsk, toldSpec}},
		{"its turn began, and the daemon writes it again", true, false, []string{"spec 7/8"}, []string{toldSpec}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			r.holdsAStartThatNamesADecision()
			held := r.machine().Claim()
			task := *held.Pending
			task.Task, task.Generation, task.Entry, task.TaskLaunch = launchBrief.Task, 0, 0, &importedLaunch
			if tc.began {
				task.ConfirmedAt = time.Now().UTC()
			}
			writes := func(what string, claims supervise.Store) {
				t.Helper()
				if _, err := claims.PutClaimAndDelivery(r.ctx, supervise.StoredClaim(held), task); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			writes("write the launch as the release before writes it", keptClaimStore{Store: r.trees})
			if tc.takenBack {
				task.ConfirmedAt = time.Time{}
			}
			writes("write it as this release writes it", r.sup.deps.Store)
			r.wantOwed("once this release wrote the launch", tc.owed...)
			r.sendsTheCatchUps()
			task.ConfirmedAt = time.Now().UTC()
			writes("confirm it", r.sup.deps.Store)
			task.ConfirmedAt = time.Time{}
			writes("take it back", r.sup.deps.Store)
			r.hearsOnce(tc.tells...)
		})
	}
}

func aStartThatAnImportMarkedTellsWhatItHolds(t *testing.T) {
	for _, tc := range []struct {
		name string
		then func(r *owingStart, start string)
	}{
		{"its turn does it", func(r *owingStart, _ string) {
			r.bringUp()
			r.wantOwed("once the start was sent", "criteria 7/8 held", "spec 7/8")
			r.doesTheLaunchedTask()
		}},
		{"a provider error ends its turn", func(r *owingStart, start string) {
			r.bringUp()
			r.hears(supervise.StreamTurnStart{Claim: r.token, DeliveryID: start})
			r.wantOwed("once the start's turn began", "spec 7/8")
			r.turnOfTheStartEndsInAProviderError(start)
			r.wantOwed("after the provider error", "criteria 7/8 held", "spec 7/8")
			r.doesTheLaunchedTask()
		}},
		{"its launch is dropped", func(r *owingStart, _ string) {
			r.dropsTheLaunch()
			r.wantOwed("once the launch was dropped", "criteria 7/8", "spec 7/8")
		}},
		{"its launch takes it over", func(r *owingStart, _ string) {
			launch := launchBrief
			launch.TaskLaunchProof = r.machine().Claim().Pending.TaskLaunchProof
			r.isTakenOverBy(launch)
			r.bringUp()
			r.doesTheLaunchedTask()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			r.admitPass()
			r.finishes(r.runs(r.startRow()))
			r.isImported()
			tc.then(r, r.machine().Claim().Pending.ID)
			r.hearsOnce(toldCriteria, toldSpec)
		})
	}
}

func (r *owingStart) isImported() {
	r.t.Helper()
	const importID = "9d774929-dd26-4dee-b6ea-32ea949b3da7"
	if _, err := r.pool.Exec(r.ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, 'INFRA', $2, 1, '[]', '{}')`, r.key, importID); err != nil {
		r.t.Fatalf("stage the import of the root's tasks: %v", err)
	}
	team, err := store.ReserveImportedTaskTeam(r.ctx, r.pool, r.key)
	if err != nil {
		r.t.Fatalf("reserve the team of the imported task: %v", err)
	}
	held := r.machine().Claim()
	if err := store.CompleteTaskWorkflowImport(r.ctx, r.pool, r.key, importID, json.RawMessage(`{}`), []store.ImportedTaskProcess{{
		TaskLaunch: importedLaunch, TaskLaunchProof: claim.TaskLaunchProof{TeamRun: team, BindingID: "295aa217-de4a-4dcc-b399-bbfec8774b3b"},
		Claim: string(r.token), Session: held.Session, Generation: held.Generation, DeliveryID: held.Pending.ID,
	}}); err != nil {
		r.t.Fatalf("import the root's tasks: %v", err)
	}
	r.restarts()
	if start := r.machine().Claim().Pending; start == nil || start.TaskLaunch == nil || start.Generation == 0 {
		r.t.Fatalf("the architect holds %+v after the import, want its start with the launch and the start's run", start)
	}
}

func aStartThatNoTurnTakesLosesNoApproval(t *testing.T) {
	admittedAgain := func(r *owingStart) {
		r.handBack()
		r.runStarts()
		r.bringUp()
		r.takeTheTask()
	}
	for _, tc := range []struct {
		name string
		ends func(r *owingStart)
	}{
		{"the root is admitted again while the start is queued", func(r *owingStart) {
			r.park()
			admittedAgain(r)
		}},
		{"the root is admitted again while the claim holds the start", func(r *owingStart) {
			r.runStarts()
			r.wantOwed("while the claim holds the start", "criteria 7/8 held", "spec 7/8")
			r.park()
			r.runSuspend()
			admittedAgain(r)
		}},
		{"the start's row ends with no task", func(r *owingStart) {
			r.write("give the root another run with no admission", func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update issues set generation = generation + 1, tree_generation = tree_generation + 1 where key = $1`, r.key)
				return err
			})
			r.finishes(r.runs(r.startRow()))
			r.wantOwed("once the start's row ended", "criteria 7/8", "spec 7/8")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			r.admitPass()
			tc.ends(r)
			r.hearsOnce(toldCriteria, toldSpec)
		})
	}
}
