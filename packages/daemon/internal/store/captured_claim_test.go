package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestACapturedClaimAnswersAtALaterGenerationOnlyWhileItStillWorksTheSession(t *testing.T) {
	t.Parallel()
	const session = "ses-captured"
	p := ImportedTaskProcess{Session: session, Generation: 3}
	for _, tc := range []struct {
		name  string
		claim CapturedClaim
		want  CapturedProcessCustody
	}{
		{"the live process of the captured generation", CapturedClaim{Session: session, Generation: 3, Located: true}, CapturedProcessHeld},
		{"a later live process of the session", CapturedClaim{Session: session, Generation: 4, Located: true}, CapturedProcessHeld},
		{"a later launch of the session", CapturedClaim{Session: session, Generation: 4, Launching: true}, CapturedProcessHeld},
		{"a later launch of the session that holds its locator", CapturedClaim{Session: session, Generation: 4, Launching: true,
			Located: true}, CapturedProcessHeld},
		{"a later generation that a refused release restart gave the claim", CapturedClaim{Session: session, Generation: 4,
			Queued: true, ReleaseStopped: true}, CapturedProcessHeld},
		{"another session's live process", CapturedClaim{Session: "ses-replacement", Generation: 4, Located: true}, CapturedProcessMoved},
		{"a live process of an earlier generation", CapturedClaim{Session: session, Generation: 2, Located: true}, CapturedProcessMoved},
		{"a later live process with a release's mark", CapturedClaim{Session: session, Generation: 4, Located: true,
			ReleaseStopped: true}, CapturedProcessMoved},
		{"a later launch with a release's mark", CapturedClaim{Session: session, Generation: 4, Launching: true,
			ReleaseStopped: true}, CapturedProcessMoved},
		{"a later generation with no process and no release's mark", CapturedClaim{Session: session, Generation: 4, Queued: true},
			CapturedProcessMoved},
		{"a later queued generation that still holds a locator", CapturedClaim{Session: session, Generation: 4, Queued: true,
			Located: true}, CapturedProcessMoved},
		{"a later start that a boot or a pause owes the session", CapturedClaimOf(supervise.Claim{Session: session, Generation: 4,
			State: supervise.StateQueued, BootRelaunchOwed: true}), CapturedProcessHeld},
		{"control: a later owed start with a release's mark answers as the generation of a refused release restart",
			CapturedClaimOf(supervise.Claim{Session: session, Generation: 4, State: supervise.StateQueued, BootRelaunchOwed: true,
				ProjectReleaseStopped: true}), CapturedProcessHeld},
		{"control: an owed start at the captured generation", CapturedClaimOf(supervise.Claim{Session: session, Generation: 3,
			State: supervise.StateQueued, BootRelaunchOwed: true}), CapturedProcessHeld},
		{"control: an owed start at an earlier generation", CapturedClaimOf(supervise.Claim{Session: session, Generation: 2,
			State: supervise.StateQueued, BootRelaunchOwed: true}), CapturedProcessMoved},
		{"control: another session's owed start", CapturedClaimOf(supervise.Claim{Session: "ses-replacement", Generation: 4,
			State: supervise.StateQueued, BootRelaunchOwed: true}), CapturedProcessMoved},
		{"a replacement session's launch after the claim gave the captured session up", CapturedClaimOf(supervise.Claim{
			Session: "ses-replacement", Generation: 4, State: supervise.StateLaunching,
			Abandoned: supervise.AbandonedSession{Session: session}}), CapturedProcessHeld},
		{"a replacement session's queued start after the claim gave the captured session up", CapturedClaimOf(supervise.Claim{
			Session: "ses-replacement", Generation: 4, State: supervise.StateQueued,
			Abandoned: supervise.AbandonedSession{Session: session}}), CapturedProcessHeld},
		{"an over claim that gave the captured session up", CapturedClaimOf(supervise.Claim{Session: "ses-replacement",
			Generation: 4, State: supervise.StateQueued, Over: true, Abandoned: supervise.AbandonedSession{Session: session}}),
			CapturedProcessHeld},
		{"control: a replacement session after the claim gave up another session", CapturedClaimOf(supervise.Claim{
			Session: "ses-replacement", Generation: 4, State: supervise.StateLaunching,
			Abandoned: supervise.AbandonedSession{Session: "ses-older"}}), CapturedProcessMoved},
		{"control: a later launch of the captured session that the claim once gave up", CapturedClaimOf(supervise.Claim{
			Session: session, Generation: 4, State: supervise.StateLaunching,
			Abandoned: supervise.AbandonedSession{Session: session}}), CapturedProcessHeld},
		{"a claim at the captured generation that forgot the captured session when it gave it up", CapturedClaimOf(
			supervise.Claim{Generation: 3, State: supervise.StateQueued, Abandoned: supervise.AbandonedSession{Session: session}}),
			CapturedProcessHeld},
		{"a later launch of the captured session with a release's mark, after the claim gave that session up",
			CapturedClaimOf(supervise.Claim{Session: session, Generation: 4, State: supervise.StateLaunching,
				ProjectReleaseStopped: true, Abandoned: supervise.AbandonedSession{Session: session}}), CapturedProcessHeld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.claim.Custody(p, ReleaseEnd{}); got != tc.want {
				t.Fatalf("the custody of a process captured at generation %d on %s, for the claim %+v, = %d, want %d",
					p.Generation, p.Session, tc.claim, got, tc.want)
			}
		})
	}
}

// TestAPauseOwedStartAtALaterGenerationHoldsTheCapturedProcess ends a pause that owes the start of a claim that runs the
// captured session at a later generation. The claim's issue has no row in issues, so the resume records the start on
// the claim itself, and the import reads the claim as the session about to work again.
func TestAPauseOwedStartAtALaterGenerationHoldsTheCapturedProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		owes bool
		want CapturedProcessCustody
	}{
		{"a start the pause owes a claim whose issue the daemon does not record", true, CapturedProcessHeld},
		{"control: no owed start", false, CapturedProcessMoved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			token, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			worker := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
				Generation: 4, State: supervise.StateQueued, Session: "ses-captured"}
			if _, err := st.PutClaim(ctx, worker); err != nil {
				t.Fatal(err)
			}
			pause, _ := pauseLegion(t, st, pausedAt)
			if tc.owes {
				inTx(t, st, func(tx pgx.Tx) error {
					owed, err := OwePauseLaunchTx(ctx, tx, pause, PauseStopClaim{Claim: token, Tree: worker.Tree, Issue: worker.Issue,
						Role: worker.Role, Generation: worker.Generation}, pausedAt.Add(time.Minute))
					if err == nil && !owed {
						t.Error("the premise: the pause records no start it owes the worker")
					}
					return err
				})
			}
			if _, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator}, At: pausedAt.Add(time.Hour),
				OwedStart: func(Pause, PauseLaunch) (PauseRow, error) {
					return PauseRow{}, errors.New("the resume builds a start row only for an issue the daemon records")
				}}); err != nil {
				t.Fatalf("resume LEGION: %v", err)
			}
			stored, found, err := st.ReadClaim(ctx, token)
			if err != nil || !found || stored.BootRelaunchOwed != tc.owes || stored.Generation != worker.Generation ||
				stored.State != supervise.StateQueued || stored.Locator != nil || stored.ProjectReleaseStopped {
				t.Fatalf("the premise: the resume leaves the worker queued at generation %d, owed a start %t: %+v (found %t, %v)",
					worker.Generation, tc.owes, stored, found, err)
			}
			p := ImportedTaskProcess{Claim: string(token), Session: worker.Session, Generation: worker.Generation - 1}
			p.Issue = worker.Issue
			inTx(t, st, func(tx pgx.Tx) error {
				custody, _, err := capturedProcessCustody(ctx, tx, p)
				if err == nil && custody != tc.want {
					t.Errorf("the custody of a process captured at generation %d, for a claim queued at generation %d with an owed start %t, "+
						"= %d, want %d", p.Generation, worker.Generation, tc.owes, custody, tc.want)
				}
				return err
			})
		})
	}
}

// TestAReleaseRestartAPauseOwesAtALaterGenerationHoldsTheCapturedProcess ends a pause that owes the start of a claim
// that runs the captured session at a later generation. The daemon records the claim's issue, so the resume queues the
// start as a release restart in the outbox, and the import reads the claim as the session about to work again while the
// outbox will still deliver that restart: until the row is gone. The outbox keeps a row it retries, with its error, and
// deletes a row it finishes or refuses for good (daemon/outbox.go settle). The test builds the restart as
// pause.OwedStartRow does.
func TestAReleaseRestartAPauseOwesAtALaterGenerationHoldsTheCapturedProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		owed     claim.Role
		after    string
		launches bool
		want     CapturedProcessCustody
	}{
		{name: "a release restart that no attempt has started", owed: claim.RoleImplementer, want: CapturedProcessHeld},
		{name: "a release restart that an attempt holds before the claim launches", owed: claim.RoleImplementer,
			after: `update outbox set lease_token = 'attempt', lease_until = now() + interval '1 hour' where id = $1`,
			want:  CapturedProcessHeld},
		{name: "a release restart that the outbox retries after a failed attempt", owed: claim.RoleImplementer,
			after: `update outbox set attempts = 1, last_error = 'the launch failed', next_at = now() + interval '1 minute'
				where id = $1`,
			want: CapturedProcessHeld},
		{name: "the restart launches the claim after the import held, and the next import holds through the launch",
			owed: claim.RoleImplementer, launches: true, want: CapturedProcessHeld},
		{name: "control: the outbox finished the release restart or refused it for good, which both delete the row",
			owed: claim.RoleImplementer, after: `delete from outbox where id = $1`, want: CapturedProcessMoved},
		{name: "control: another claim's release restart", owed: claim.RoleTester, want: CapturedProcessMoved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
				('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`)
			claims := map[claim.Role]supervise.Claim{}
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				token, err := claim.NewToken("legion", "LEGION-208", role)
				if err != nil {
					t.Fatal(err)
				}
				claims[role] = supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: role,
					Generation: 4, State: supervise.StateQueued, Session: "ses-" + string(role)}
				if _, err := st.PutClaim(ctx, claims[role]); err != nil {
					t.Fatal(err)
				}
			}
			worker, owed := claims[claim.RoleImplementer], claims[tc.owed]
			pause, _ := pauseLegion(t, st, pausedAt)
			inTx(t, st, func(tx pgx.Tx) error {
				added, err := OwePauseLaunchTx(ctx, tx, pause, PauseStopClaim{Claim: owed.Token, Tree: owed.Tree, Issue: owed.Issue,
					Role: owed.Role, Generation: owed.Generation}, pausedAt.Add(time.Minute))
				if err == nil && !added {
					t.Errorf("the premise: the pause records no start it owes the %s", owed.Role)
				}
				return err
			})
			if _, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator}, At: pausedAt.Add(time.Hour),
				OwedStart: owedReleaseRestartRow}); err != nil {
				t.Fatalf("resume LEGION: %v", err)
			}
			var row int64
			if err := st.Pool().QueryRow(ctx, `select id from outbox where kind = 'supervise' and issue = 'LEGION-208'
				and payload->>'op' = 'start' and payload->>'ruleResume' = 'true' and payload->>'role' = $1`, string(owed.Role)).
				Scan(&row); err != nil {
				t.Fatalf("the premise: the resume queues one release restart of the %s: %v", owed.Role, err)
			}
			if tc.after != "" {
				if _, err := st.Pool().Exec(ctx, tc.after, row); err != nil {
					t.Fatal(err)
				}
			}
			stored, found, err := st.ReadClaim(ctx, worker.Token)
			if err != nil || !found || stored.BootRelaunchOwed || stored.Generation != worker.Generation ||
				stored.State != supervise.StateQueued || stored.Locator != nil || stored.ProjectReleaseStopped {
				t.Fatalf("the premise: the worker stays queued at generation %d, with no owed start on its row: %+v (found %t, %v)",
					worker.Generation, stored, found, err)
			}
			p := ImportedTaskProcess{Claim: string(worker.Token), Session: worker.Session, Generation: worker.Generation - 1}
			p.Issue = worker.Issue
			custodyOf := func(when string, generation uint64) {
				inTx(t, st, func(tx pgx.Tx) error {
					custody, _, err := capturedProcessCustody(ctx, tx, p)
					if err == nil && custody != tc.want {
						t.Errorf("%s: the custody of a process captured at generation %d, for a claim at generation %d, = %d, want %d",
							when, p.Generation, generation, custody, tc.want)
					}
					return err
				})
			}
			custodyOf("the claim queued", worker.Generation)
			if !tc.launches {
				return
			}
			launching := worker
			launching.State, launching.Generation = supervise.StateLaunching, worker.Generation+1
			if _, err := st.PutClaim(ctx, launching); err != nil {
				t.Fatalf("the restart launches the claim: %v", err)
			}
			if _, err := st.Pool().Exec(ctx, `delete from outbox where id = $1`, row); err != nil {
				t.Fatal(err)
			}
			custodyOf("the restart launched the claim and finished its row", launching.Generation)
		})
	}
}

func owedReleaseRestartRow(ended Pause, owed PauseLaunch) (PauseRow, error) {
	project, err := claim.ProjectToken(ended.Project)
	if err != nil {
		return PauseRow{}, err
	}
	named, err := record.SuperviseClaimNamed(project, owed.Issue, owed.Role, owed.Claim)
	if err != nil {
		return PauseRow{}, err
	}
	row, err := record.NewOutboxRow(owed.Issue, record.ReleaseRestart(owed.Issue, owed.Tree, owed.Role, named, owed.Generation,
		owed.ReleaseGeneration), ended.EndedAt)
	if err != nil {
		return PauseRow{}, err
	}
	return PauseRow{Issue: row.Issue, Kind: string(row.Kind), Payload: row.Payload}, nil
}

// TestAContinuationHoldsTheCapturedLaunchOfASessionItsClaimGaveUp continues an imported attempt whose captured process
// ran a session its claim later gave up. The continuation writes the row the first import writes for such a launch:
// open, with no process, so the roster can end it as a lost session and bind the next launch to the claim's next
// process. It never binds the captured session's launch to a process of the claim, even at the captured generation. A
// claim that gives a session up forgets it (supervise's forgetStored) and records the next one only at a later
// generation, so at the captured generation it records no session; the replacement at the captured generation covers a
// claim that the store holds in another shape. The control runs the captured session at the captured generation, whose
// launch keeps its process.
func TestAContinuationHoldsTheCapturedLaunchOfASessionItsClaimGaveUp(t *testing.T) {
	t.Parallel()
	const captured = "ses-captured"
	for _, tc := range []struct {
		name       string
		session    string
		generation uint64
		gaveUp     bool
		bound      bool
	}{
		{name: "a replacement at a later generation", session: "ses-replacement", generation: 4, gaveUp: true},
		{name: "a replacement at the captured generation", session: "ses-replacement", generation: 3, gaveUp: true},
		{name: "a claim that forgot the given-up session at the captured generation", session: "", generation: 3, gaveUp: true},
		{name: "control: the captured session at the captured generation", session: captured, generation: 3, bound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := migratedStore(t)
			seedTaskCustodyIssue(t, st)
			take, err := st.ReserveTaskTake(ctx, "LEGION-209", "work", 1)
			if err != nil {
				t.Fatal(err)
			}
			worker := tmuxClaim("legion-legion-legion-209-implementer")
			worker.Session, worker.Generation = tc.session, tc.generation
			if tc.gaveUp {
				worker.Abandoned = supervise.AbandonedSession{Session: captured, Why: "the boot relaunch lost the session",
					At: time.Now().Add(-time.Minute)}
			}
			if _, err := st.PutClaim(ctx, worker); err != nil {
				t.Fatal(err)
			}
			run := uuid.NewString()
			execAll(t, st,
				`insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, imported_at)
				 values ('LEGION-209', 'LEGION', gen_random_uuid(), 1, '[]', '{"claims":[]}', '{}', now())`,
				`insert into task_workflow_continuations (issue, run, legacy)
				 select issue, '`+run+`', legacy from task_workflow_imports where issue = 'LEGION-209'`)
			stage, err := ReadTaskWorkflowImport(ctx, st.Pool(), "LEGION-209")
			if err != nil || stage.PendingRun != run {
				t.Fatalf("read the staged continuation: %+v, %v", stage, err)
			}
			if stage.PendingRequest, err = KeepTaskContinuation(ctx, st.Pool(), "LEGION-209", stage, []byte(`{}`)); err != nil {
				t.Fatal(err)
			}
			launch := claim.TaskLaunch{Issue: "LEGION-209", Task: take.Task, Attempt: run, Launch: 3}
			proof := claim.TaskLaunchProof{TeamRun: take.TeamRun, BindingID: uuid.NewString()}
			p := ImportedTaskProcess{TaskLaunch: launch, TaskLaunchProof: proof, Claim: string(worker.Token), Session: captured,
				Generation: 3}
			custody, err := CompleteTaskContinuation(ctx, st.Pool(), "LEGION-209", stage, &p, []byte(`{}`))
			if err != nil || custody != CapturedProcessHeld {
				t.Fatalf("the continuation's custody of the captured process = %d, %v; want held (%d)", custody, err, CapturedProcessHeld)
			}
			kept, err := st.ReadTaskLaunch(ctx, p.TaskLaunch, take.TeamRun)
			if err != nil || kept.Claim != worker.Token || kept.Session != captured || kept.EndedAt != nil {
				t.Fatalf("the continuation must keep the captured launch open for the claim: %+v, %v", kept, err)
			}
			if tc.bound {
				if kept.ProcessGeneration != 3 || kept.ProcessLocator == nil ||
					kept.ProcessLocator.Incarnation != worker.Locator.Incarnation {
					t.Fatalf("the launch of the process the claim still runs must stay bound to it: %+v", kept)
				}
				return
			}
			if kept.ProcessGeneration != 0 || kept.ProcessLocator != nil {
				t.Fatalf("the captured launch of a session the claim gave up must hold no process, as the first import "+
					"writes it; it is bound to the replacement's process %d %+v", kept.ProcessGeneration, kept.ProcessLocator)
			}
		})
	}
}
