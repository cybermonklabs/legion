package workflow

import (
	"cmp"
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The old controller path left verifying parks with no stop. Seed that stored
// state because a controller's park now always records one.
func (r *waitRig) legacyPark(key, status string, seq int64) {
	r.t.Helper()
	onStored(r.t, r.pool, r.engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		if err := r.engine.store.DropStatusWrites(ctx, tx, key); err != nil {
			return err
		}
		if err := r.engine.store.EndFlowRun(ctx, tx, issue, r.now, status); err != nil {
			return err
		}
		issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = status, status, seq
		return r.engine.WriteIssue(ctx, tx, issue)
	})
	if got := r.issue(key); !record.VerificationParked(got) || got.Status != status || got.StoppedBy != "" {
		r.t.Fatalf("%s: want legacy verifying/%s with no stop, got %s/%s stopped by %q", key, status, got.Phase, got.Status, got.StoppedBy)
	}
}

// resumeWakeReason is the reason of the wake a release before SAMI-1 named at a resume for a look
// its park dropped. The daemon names no such wake now.
const resumeWakeReason = "the issue resumed after a park that dropped this wake"

func resumeWakes(t *testing.T, pool *pgxpool.Pool, issue string) []outboxRow {
	t.Helper()
	var named []outboxRow
	for _, row := range checkWakeRows(t, pool, issue) {
		if decodeWake(t, row).Reason == resumeWakeReason {
			named = append(named, row)
		}
	}
	return named
}

// An issue that leaves its park by a person's or a session's move closes its open check as not run
// and starts no look; a move that leaves it parked keeps the check.
func TestAParkedChecksIssueThatLeavesItsParkClosesTheCheck(t *testing.T) {
	t.Parallel()
	pendingParkedIn := func(parkedIn string) func(rig *waitRig) {
		return func(rig *waitRig) {
			rig.waitAsAnEarlierRelease(waitChild, rig.now.Add(3*time.Hour))
			rig.legacyPark(waitChild, parkedIn, 2)
			if check := rig.check(waitChild); check.WakeAt == nil {
				rig.t.Fatalf("the legacy park lost %s's pending check wake", waitChild)
			}
		}
	}
	pendingParked := pendingParkedIn("backlog")
	for _, tc := range []struct {
		name, kind, status                   string
		session, standsAfter                 string
		claimed, daemon, unattributed, stops bool
		parks                                func(rig *waitRig)
	}{
		{name: "look 1 pending, then a person's done", kind: "issue.closed", status: "done", parks: pendingParked},
		{name: "look 1 pending, then Dispatch confirmed the daemon's close", kind: "issue.closed", status: "done", daemon: true,
			parks: pendingParked},
		{name: "look 1 pending, then a person's triage", kind: "issue.updated", status: "triage", parks: pendingParked, stops: true},
		{name: "look 1 pending, then a person's icebox", kind: "issue.updated", status: "icebox", parks: pendingParked, stops: true},
		{name: "look 1 pending parked in icebox, then a person's backlog", kind: "issue.updated", status: "backlog", parks: pendingParkedIn("icebox"), stops: true},
		{name: "look 1 pending, then an unattributed done", kind: "issue.closed", status: "done", parks: pendingParked, unattributed: true},
		{name: "look 1 pending, then an unattributed triage", kind: "issue.updated", status: "triage", parks: pendingParked, unattributed: true},
		{name: "look 1 pending, then an unattributed icebox", kind: "issue.updated", status: "icebox", parks: pendingParked, unattributed: true},
		{name: "look 1 pending parked in icebox, then an unattributed backlog", kind: "issue.updated", status: "backlog", parks: pendingParkedIn("icebox"), unattributed: true},
		{name: "look 1 pending, then a person's in_progress", kind: "issue.updated", status: "in_progress", parks: pendingParked},
		{name: "look 1 pending, then a person's testing", kind: "issue.updated", status: "testing", parks: pendingParked},
		{name: "look 1 pending, then a person's needs_review", kind: "issue.updated", status: "needs_review", parks: pendingParked},
		{name: "look 1 pending, then a person's retro", kind: "issue.updated", status: "retro", parks: pendingParked},
		{name: "look 1 pending, then a person's todo, which stands in Dispatch", kind: "issue.updated", status: "todo", standsAfter: PhaseStatus(phase.Verifying),
			parks: pendingParked},
		{name: "look 1 pending, then an in_progress of a session that claims no tree", kind: "issue.updated", status: "in_progress", session: "ses-outside",
			parks: pendingParked},
		{name: "look 1 pending, then a retro of a session that claims no tree", kind: "issue.updated", status: "retro", session: "ses-outside",
			parks: pendingParked},
		{name: "look 1 pending, then a todo of a session that claims no tree, which stands in Dispatch", kind: "issue.updated", status: "todo", session: "ses-outside",
			standsAfter: PhaseStatus(phase.Verifying), parks: pendingParked},
		{name: "control: look 1 pending, then an in_progress of a session that claims the tree", kind: "issue.updated", status: "in_progress",
			session: "ses-claimed", claimed: true, parks: pendingParked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			tc.parks(rig)
			if tc.claimed {
				token, err := claim.NewToken("legion", waitRoot, claim.RoleArchitect)
				if err != nil {
					t.Fatal(err)
				}
				seedClaimSessionAs(t, rig.pool, token, claim.RoleArchitect, tc.session)
			}
			parked := rig.issue(waitChild)
			if got := rig.check(waitChild); !got.Open() || got.LookOpen {
				t.Fatalf("the parked check of %s = %+v, want it open with no look", waitChild, got)
			}
			looks, statusRows := len(rig.lookStarts(waitChild)), rig.rows(waitChild, "dispatch_status")
			change := intake.DispatchIssue{Key: waitChild, Seq: 3, Type: tc.kind, Status: tc.status, Title: waitChild, Parent: waitRoot, Rank: "V",
				ActorSession: tc.session, DaemonActor: tc.daemon, StatusChanged: true}
			if !tc.daemon && !tc.unattributed && tc.session == "" {
				change.PersonActor = "a-person"
			}
			if tc.daemon {
				rig.fact(change)
			} else {
				rig.observe(change)
			}
			left := rig.issue(waitChild)
			if got := rig.statusWrites(waitChild, PhaseStatus(phase.Verifying)); got != 0 {
				t.Fatalf("status writes for %s after %s = %d, want no reassertion", waitChild, tc.name, got)
			}
			if got := len(rig.lookStarts(waitChild)); got != looks || len(resumeWakes(t, rig.pool, waitChild)) != 0 {
				t.Fatalf("after %s, %s has %d look starts (want %d) and %d resume wakes (want none): the daemon starts no production look",
					tc.name, waitChild, got, looks, len(resumeWakes(t, rig.pool, waitChild)))
			}
			if tc.claimed {
				if !record.VerificationParked(left) || left.Status != parked.Status || !rig.check(waitChild).Open() {
					t.Fatalf("%s after %s stands at %s with status %s and check %+v, want it still parked in %s with its check open",
						waitChild, tc.name, left.Phase, left.Status, rig.check(waitChild), parked.Status)
				}
				if got := rig.rows(waitChild, "dispatch_status"); got != statusRows {
					t.Fatalf("%s status rows after %s = %d, want %d", waitChild, tc.name, got, statusRows)
				}
				return
			}
			stands := cmp.Or(tc.standsAfter, tc.status)
			if left.Status != stands || record.VerificationParked(left) {
				t.Fatalf("%s after %s stands at %s with status %s, want status %s, out of its park", waitChild, tc.name, left.Phase, left.Status, stands)
			}
			if tc.stops {
				if left.StoppedBy != waitChild {
					t.Fatalf("after %s, %s is stopped by %q; want its own stop", tc.name, waitChild, left.StoppedBy)
				}
				return
			}
			if tc.status != record.DoneStatus {
				if got := rig.rows(waitChild, "dispatch_status"); got != statusRows {
					t.Fatalf("%s status rows after %s = %d, want %d: the daemon writes no status over the person's or session's write",
						waitChild, tc.name, got, statusRows)
				}
			}
			if got := rig.check(waitChild); got.Open() || got.Outcome != record.CheckNotRun {
				t.Fatalf("the check of %s after %s = %+v, want it closed as not run: an issue out of its park holds no production check",
					waitChild, tc.name, got)
			}
		})
	}
}

func TestARecordedParkedRootResumesOnlyOnItsOwnPersonTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, session, person string
		requester                     claim.Role
		changed, resumes, skipBacklog bool
	}{
		{name: "session in progress", status: "in_progress", session: "ses-outside", changed: true},
		{name: "session todo", status: "todo", session: "ses-outside", changed: true},
		{name: "controller todo", status: "todo", requester: claim.RoleController, changed: true},
		{name: "person testing", status: "testing", person: "a-person", changed: true},
		{name: "person edits the title while a session's unseen todo stands", status: "todo", person: "a-person"},
		{name: "controller todo after an unobserved backlog", status: "todo", requester: claim.RoleController, changed: true, skipBacklog: true},
		{name: "person todo", status: "todo", person: "a-person", changed: true, resumes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWaitRig(t, claim.RoleTester)
			rig.seedRoot(phase.Merging, "retro")
			takeMergeAndOpenCheck(t, rig, waitRoot, waitRootNumber, waitRootMerge, headOne)
			if _, err := rig.pool.Exec(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
				values ('LEGION', $1, $2, 'admission')`, waitRoot, rig.now.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U",
				DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: 2, StatusChanged: true})
			rig.stands(waitRoot, phase.Verifying, "backlog")
			looks := len(rig.lookStarts(waitRoot))
			if looks == 0 || !rig.check(waitRoot).Open() {
				t.Fatal("the parked root did not retain an open production check")
			}
			assertObserved := func(seq int64, local, remote string, resumed int) {
				t.Helper()
				got := rig.issue(waitRoot)
				if got.Phase != phase.Verifying || got.Status != local || got.DispatchStatus != remote || got.LastDispatchSeq != seq {
					t.Errorf("sequence %d has phase %s, local status %q, Dispatch status %q, saved sequence %d; want verifying, %q, %q, %d",
						seq, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, local, remote, seq)
				}
				var open, resumes int
				if err := rig.pool.QueryRow(t.Context(), `select count(*), count(*) filter (where began_by = 'resume')
					from flow_runs where project = 'LEGION' and issue = $1 and ended_at is null`, waitRoot).Scan(&open, &resumes); err != nil {
					t.Fatal(err)
				}
				if open != resumed || resumes != resumed {
					t.Errorf("sequence %d has %d open flow runs (%d resumed), want %d of each", seq, open, resumes, resumed)
				}
				if named := len(resumeWakes(t, rig.pool, waitRoot)); named != 0 || len(rig.lookStarts(waitRoot)) != looks {
					t.Errorf("sequence %d named %d resume wakes and has %d look starts, want none and %d: the daemon starts no production look",
						seq, named, len(rig.lookStarts(waitRoot)), looks)
				}
				if check := rig.check(waitRoot); resumed != 0 && (check.Open() || check.Outcome != record.CheckNotRun) {
					t.Errorf("sequence %d resumed %s with its check %+v, want it closed as not run", seq, waitRoot, check)
				}
			}
			apply := func(seq int64, status, session, person string, requester claim.Role, changed bool) {
				t.Helper()
				mustTake(t, "the Dispatch status observation", rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: seq,
					Type: "issue.updated", Status: status, Title: "root", Rank: "U", ActorSession: session, PersonActor: person,
					Requester: requester, DaemonActor: requester == claim.RoleController, StatusChanged: changed}))
			}
			apply(3, tc.status, tc.session, tc.person, tc.requester, tc.changed)
			if tc.resumes {
				assertObserved(3, "in_progress", "todo", 1) // R47: only the architect uses testing/needs_review
			} else {
				assertObserved(3, "backlog", tc.status, 0)
				if !rig.check(waitRoot).Open() {
					t.Errorf("the check of %s after %s = %+v, want it still open: that move is no resume", waitRoot, tc.name, rig.check(waitRoot))
				}
				restarted := newWaitRigOn(t, rig.pool, claim.RoleTester)
				restarted.now, restarted.facts = rig.now, rig.facts
				rig = restarted
				rig.fact(intake.DaemonBooted{Boot: 2})
				assertObserved(3, "backlog", tc.status, 0)
				if !tc.skipBacklog {
					apply(4, "backlog", "", "a-person", "", true)
					assertObserved(4, "backlog", "backlog", 0)
				}
				apply(5, "todo", "", "a-person", "", true)
				assertObserved(5, "in_progress", "todo", 1) // R47: only the architect uses testing/needs_review
			}
		})
	}
}

func TestALegacyParkedRootsCheckStaysOpenUntilAPersonsTodo(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			rig.seedRoot(phase.Merging, "retro")
			takeMergeAndOpenCheck(t, rig, waitRoot, waitRootNumber, waitRootMerge, headOne)
			rig.legacyPark(waitRoot, status, 2)
			looks := len(rig.lookStarts(waitRoot))
			if !rig.check(waitRoot).Open() {
				t.Fatalf("premise: the parked check of %s = %+v, want it open", waitRoot, rig.check(waitRoot))
			}
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: "in_progress", Title: "root", Rank: "U",
				ActorSession: "ses-outside", StatusChanged: true})
			if issue, check := rig.issue(waitRoot), rig.check(waitRoot); issue.Status != status || issue.DispatchStatus != "in_progress" || !check.Open() {
				t.Fatalf("an outside session's in_progress moved the legacy %s park to %s (Dispatch %s), check open=%t; want the park and open check retained",
					status, issue.Status, issue.DispatchStatus, check.Open())
			}
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 4, Type: "issue.updated", Status: "todo", Title: "root", Rank: "U",
				PersonActor: "a-person", StatusChanged: true})
			rig.stands(waitRoot, phase.Verifying, "in_progress")
			if got := rig.check(waitRoot); got.Open() || got.Outcome != record.CheckNotRun || len(rig.lookStarts(waitRoot)) != looks {
				t.Fatalf("the check of %s after the person's todo = %+v with %d look starts, want it closed as not run and %d look starts",
					waitRoot, got, len(rig.lookStarts(waitRoot)), looks)
			}
		})
	}
}

func TestAStatusAPersonGaveAVerifyingIssueOutOfItsParkStands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		todoFirst bool
	}{
		{name: "a person's needs_review out of the park"},
		{name: "a todo out of the park, then a person's needs_review", todoFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			rig.legacyPark(waitChild, "backlog", 2)
			seq := int64(3)
			move := func(status string) {
				rig.observe(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: status, Title: waitChild,
					Parent: waitRoot, Rank: "V", PersonActor: "a-person", StatusChanged: true})
			}
			if tc.todoFirst {
				move("todo")
				rig.stands(waitChild, phase.Verifying, PhaseStatus(phase.Verifying))
				seq++
			}
			move("needs_review")
			rig.stands(waitChild, phase.Verifying, "needs_review")
			if got := rig.statusWrites(waitChild, PhaseStatus(phase.Verifying)); got != 0 {
				t.Fatalf("status writes for %s after %s = %d, want no reassertion", waitChild, tc.name, got)
			}
			rig.ranOut(waitChild, "dispatch_status")
			rig.fact(intake.ControllerTick{})
			if got := rig.statusWrites(waitChild, PhaseStatus(phase.Verifying)); got != 0 || rig.issue(waitChild).Status != "needs_review" {
				t.Fatalf("after the controller tick %s stands with status %s and %d writes of %s, want the person's needs_review standing and none",
					waitChild, rig.issue(waitChild).Status, got, PhaseStatus(phase.Verifying))
			}
			rig.fact(intake.DaemonBooted{Boot: 2})
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: seq + 1, Status: "needs_review", Title: waitChild, Parent: waitRoot, Rank: "V", Observed: true})
			if got := rig.statusWrites(waitChild, PhaseStatus(phase.Verifying)); got != 0 || rig.issue(waitChild).Status != "needs_review" {
				t.Fatalf("after a restart and the issue reconcile's read %s stands with status %s and %d writes of %s, want the person's needs_review standing and none",
					waitChild, rig.issue(waitChild).Status, got, PhaseStatus(phase.Verifying))
			}
		})
	}
}

func checkerClaimFails(rig *waitRig, _ record.ProductionCheck) {
	rig.fact(intake.ClaimFailed{Issue: waitChild, Role: claim.RoleTester, Reason: "the pod was evicted"})
}

func checkerStartHeld(rig *waitRig, check record.ProductionCheck) {
	rig.fact(intake.CheckLookEnded{Issue: waitChild, Look: check.Looks, Cause: "the pod cannot start.", OpenedAt: check.OpenedAt})
}

func (r *waitRig) workerDied() string {
	r.t.Helper()
	notices := noticesOfKind(r.t, r.pool, waitChild, "worker-died")
	if len(notices) == 0 {
		return ""
	}
	return notices[len(notices)-1].Reason
}
