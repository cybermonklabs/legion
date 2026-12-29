package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

var releaseDeliveries = []struct {
	name    string
	role    claim.Role
	kept    bool
	payload func(claim.Token) record.OutboxPayload
}{
	{"a role message", claim.RoleImplementer, false, func(token claim.Token) record.OutboxPayload {
		return record.RoleMessage{Role: string(token), Body: "CI settled at the head"}
	}},
	{"a phase-ended message", claim.RoleTester, true, func(claim.Token) record.OutboxPayload { return endedByTheWait }},
	{"a hook prompt", claim.RoleImplementer, true, func(claim.Token) record.OutboxPayload { return firedHook }},
}

type releaseDeliveryRig struct {
	pool      *store.Pool
	st        *store.Store
	records   record.Store
	sup       *supervisor
	runner    *outbox
	publisher *holderPublisher
	clock     *heldClock
}

func newReleaseDeliveryRig(t *testing.T, boot ...supervise.Claim) *releaseDeliveryRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
	rig := &releaseDeliveryRig{pool: pool, st: outboxTreeStore(t, pool), records: records, publisher: &holderPublisher{},
		clock: microClock()}
	rig.boot(t, boot...)
	return rig
}

func (r *releaseDeliveryRig) boot(t *testing.T, claims ...supervise.Claim) {
	t.Helper()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	rt.InPod = true
	sup.deps.Clock = r.clock
	stopped, err := readReleaseStoppedClaims(context.Background(), r.st, "legion", claims, quietLogger())
	if err != nil {
		t.Fatalf("read the claims the project release stopped: %v", err)
	}
	sup.OnDurableState((&workflowRuntime{pool: r.pool, records: r.records, log: quietLogger(), releaseStopped: stopped}).claimDurableState)
	r.sup = sup
	r.runner = &outbox{dispatchProject: "LEGION", pool: r.pool, records: r.records, supervisor: sup, project: "legion",
		notices: r.publisher, log: quietLogger(), now: r.clock.Now, releaseStopped: stopped, trees: r.st}
}

func (r *releaseDeliveryRig) recordEndedRelease(t *testing.T, endedAt time.Time, stopped ...supervise.Claim) {
	t.Helper()
	ctx := context.Background()
	startedAt := endedAt.Add(-time.Hour)
	release, _, err := r.st.StartProjectRelease(ctx, "LEGION", func() time.Time { return startedAt }, 30*time.Minute)
	if err != nil {
		t.Fatalf("record the project release: %v", err)
	}
	result := api.ProjectReleaseResult{Sandboxes: []api.ReleasedSandbox{}, Claims: []api.ReleasedClaim{}}
	for _, c := range stopped {
		result.Claims = append(result.Claims, api.ReleasedClaim{Token: c.Token, Issue: c.Issue, Role: c.Role, Session: c.Session,
			Ended: api.ReleasedClaimStopped, BootStarts: true})
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("encode the release's result: %v", err)
	}
	if err := r.st.FinishProjectRelease(ctx, release.ID, encoded, startedAt.Add(10*time.Minute)); err != nil {
		t.Fatalf("finish the project release: %v", err)
	}
	if _, err := r.st.EndProjectReleasesAtBoot(ctx, "legion", endedAt); err != nil {
		t.Fatalf("end the project release at the boot: %v", err)
	}
}

func stoppedByRelease(t *testing.T, role claim.Role) supervise.Claim {
	t.Helper()
	return supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role), Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: role, Generation: 1, ServingGeneration: 1, State: supervise.StateQueued, ProjectReleaseStopped: true,
		Session: "ses-" + string(role), SessionFile: "/tmp/" + string(role) + ".jsonl"}
}

func (r *releaseDeliveryRig) supervise(t *testing.T, held supervise.Claim) *supervise.Machine {
	t.Helper()
	machine, _, err := createPinnedForTest(t, r.sup, context.Background(), held)
	if err != nil {
		t.Fatalf("supervise %s: %v", held.Token, err)
	}
	return machine
}

func (r *releaseDeliveryRig) enqueue(t *testing.T, payload record.OutboxPayload) {
	t.Helper()
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, "LEGION-208", payload, r.clock.Now()))
}

func (r *releaseDeliveryRig) run(t *testing.T) {
	t.Helper()
	r.runAfter(t, 5*time.Minute)
}

func (r *releaseDeliveryRig) runAfter(t *testing.T, d time.Duration) {
	t.Helper()
	r.clock.advance(d)
	runDue(t, r.runner, r.clock.Now())
}

func (r *releaseDeliveryRig) waits(t *testing.T, when string) {
	t.Helper()
	r.run(t)
	if attempts, delivered := r.publisher.snapshot(); attempts != 0 || len(delivered) != 0 {
		t.Fatalf("%s: publish attempts = %d with %d delivered, want none: the row waits for the claim's start", when, attempts, len(delivered))
	}
	if _, lastError, present := outboxRowState(t, r.pool, "LEGION-208"); !present || !strings.Contains(lastError, "waits for") {
		t.Fatalf("%s: the row is present=%t with %q, want it waiting in the outbox", when, present, lastError)
	}
}

func (r *releaseDeliveryRig) endsUndelivered(t *testing.T, when string, attemptsBefore, deliveredBefore int) {
	t.Helper()
	r.run(t)
	if attempts, delivered := r.publisher.snapshot(); attempts != attemptsBefore+1 || len(delivered) != deliveredBefore {
		t.Fatalf("%s: publish attempts = %d with %d delivered, want %d and %d: one refused publish to a role nobody holds",
			when, attempts, len(delivered), attemptsBefore+1, deliveredBefore)
	}
	if left := outboxRows(t, r.pool); left != 0 {
		t.Fatalf("%s: outbox rows left = %d, want the row finished undelivered", when, left)
	}
}

func (r *releaseDeliveryRig) nobodyHolds(t *testing.T, kept, ended bool, when string, attemptsBefore, deliveredBefore int) {
	t.Helper()
	if !kept {
		r.endsUndelivered(t, when, attemptsBefore, deliveredBefore)
		return
	}
	r.run(t)
	published := attemptsBefore + 1
	if ended {
		published = attemptsBefore
	}
	if attempts, delivered := r.publisher.snapshot(); attempts != published || len(delivered) != deliveredBefore {
		t.Fatalf("%s: publish attempts = %d with %d delivered, want %d and %d", when, attempts, len(delivered), published, deliveredBefore)
	}
	var held int
	var lastError string
	if err := r.pool.QueryRow(context.Background(), `select count(*), coalesce(max(last_error), '') from outbox
		where issue = 'LEGION-208' and kind in ('phase_ended', 'hook_prompt')`).Scan(&held, &lastError); err != nil {
		t.Fatalf("%s: read the kept message's row: %v", when, err)
	}
	switch {
	case ended && held != 0:
		t.Fatalf("%s: %d kept message rows left, want the row ended: no session of a failed claim holds the role again", when, held)
	case !ended && (held != 1 || !strings.Contains(lastError, "waits for a session to hold")):
		t.Fatalf("%s: %d kept message rows left with %q, want the row waiting for a session to hold the role", when, held, lastError)
	}
}

func TestADeliveryHeldThroughAProjectReleaseReachesItsClaimAfterItsStart(t *testing.T) {
	t.Parallel()
	for _, tc := range releaseDeliveries {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			stored := stoppedByRelease(t, tc.role)
			rig := newReleaseDeliveryRig(t, stored)
			openTree(t, rig.pool, stored.Project, stored.Tree)
			machine := rig.supervise(t, stored)
			topic := notify.RoleTopicPrefix + string(stored.Token)
			rig.publisher.setAbsent(topic)
			rig.enqueue(t, tc.payload(stored.Token))

			rig.waits(t, "before the boot's start of the claim has run")

			rig.start(t, machine, stored)
			generation := machine.Claim().Generation
			for _, step := range []struct {
				state supervise.ClaimState
				event supervise.Event
			}{
				{supervise.StateLaunching, nil},
				{supervise.StateShimConnected, supervise.StreamHello{Claim: stored.Token, Generation: generation}},
				{supervise.StateRegistered, supervise.RequestRegister{Claim: stored.Token, Generation: generation, Session: stored.Session, SessionFile: stored.SessionFile}},
			} {
				if step.event != nil {
					if err := machine.Handle(ctx, step.event); err != nil {
						t.Fatalf("handle %T: %v", step.event, err)
					}
				}
				if got := machine.Claim().State; got != step.state {
					t.Fatalf("the claim is %s, want %s", got, step.state)
				}
				rig.waits(t, "while the claim is "+string(step.state))
			}

			if err := machine.Handle(ctx, supervise.RequestReady{Claim: stored.Token, Generation: generation, Session: stored.Session}); err != nil {
				t.Fatalf("make the claim ready: %v", err)
			}
			rig.publisher.setAbsent()
			rig.run(t)
			attempts, delivered := rig.publisher.snapshot()
			if attempts != 1 || len(delivered) != 1 || delivered[0].topic != topic {
				t.Fatalf("once the claim is ready: %d publish attempts delivered %+v, want the one publish to %s", attempts, delivered, topic)
			}
			if left := outboxRows(t, rig.pool); left != 0 {
				t.Fatalf("once the claim is ready: outbox rows left = %d, want the row finished", left)
			}

			if err := machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *machine.Claim().Locator, Kind: runtime.Gone}}); err != nil {
				t.Fatalf("report the claim's process gone: %v", err)
			}
			if got := machine.Claim().State; got != supervise.StateLaunching {
				t.Fatalf("after its process died the claim is %s, want it relaunching", got)
			}
			rig.publisher.setAbsent(topic)
			rig.enqueue(t, tc.payload(stored.Token))
			rig.nobodyHolds(t, tc.kept, false, "while the claim that came back relaunches", attempts, len(delivered))
		})
	}
}

func (r *releaseDeliveryRig) start(t *testing.T, machine *supervise.Machine, held supervise.Claim) {
	t.Helper()
	r.sup.deps.Conns.(*fake.Conns).Register(held.Token, fake.NewConn())
	if err := machine.Handle(context.Background(), supervise.RequestSpawn{Claim: held.Token}); err != nil && !wait.OnlyRoutine(err) {
		t.Fatalf("start the claim: %v", err)
	}
}

func (r *releaseDeliveryRig) comeUp(t *testing.T, machine *supervise.Machine, held supervise.Claim) {
	t.Helper()
	r.start(t, machine, held)
	r.register(t, machine, held)
}

func (r *releaseDeliveryRig) register(t *testing.T, machine *supervise.Machine, held supervise.Claim) {
	t.Helper()
	generation := machine.Claim().Generation
	for _, event := range []supervise.Event{
		supervise.StreamHello{Claim: held.Token, Generation: generation},
		supervise.RequestRegister{Claim: held.Token, Generation: generation, Session: held.Session, SessionFile: held.SessionFile},
	} {
		if err := machine.Handle(context.Background(), event); err != nil {
			t.Fatalf("handle %T: %v", event, err)
		}
	}
	if got := machine.Claim().State; got != supervise.StateRegistered {
		t.Fatalf("the claim is %s, want it registered", got)
	}
}

func (r *releaseDeliveryRig) ready(t *testing.T, machine *supervise.Machine, held supervise.Claim) {
	t.Helper()
	if err := machine.Handle(context.Background(), supervise.RequestReady{Claim: held.Token, Generation: machine.Claim().Generation, Session: held.Session}); err != nil {
		t.Fatalf("make the claim ready: %v", err)
	}
}

func TestADeliveryHeldThroughAProjectReleaseWaitsForTheRoleAfterTheClaimIsReady(t *testing.T) {
	t.Parallel()
	for _, tc := range releaseDeliveries {
		t.Run(tc.name, func(t *testing.T) {
			stored := stoppedByRelease(t, tc.role)
			rig := newReleaseDeliveryRig(t, stored)
			machine := rig.supervise(t, stored)
			topic := notify.RoleTopicPrefix + string(stored.Token)
			rig.publisher.setAbsent(topic)
			rig.comeUp(t, machine, stored)
			rig.ready(t, machine, stored)
			roleBy := machine.Claim().LastReady.Add(config.ClaimFirstTurnBound + roleTakenMargin)
			rig.enqueue(t, tc.payload(stored.Token))

			rig.runAfter(t, 5*time.Second)
			if attempts, _ := rig.publisher.snapshot(); attempts != 0 {
				t.Fatalf("5 s after the ready: %d publish attempts, want none: the session has not taken its role yet", attempts)
			}
			row, present := readHeldRow(t, rig.pool, "LEGION-208")
			if !present || !row.nextAt.Equal(roleBy) || !strings.Contains(row.lastError, "waits for") {
				t.Fatalf("5 s after the ready the row is present=%t with %s, want it waiting until %s, the first-turn bound and its margin after the ready",
					present, row, roleBy.Format(time.RFC3339Nano))
			}
			if !strings.Contains(row.lastError, "after the start the daemon's boot gives a claim the project release stopped") ||
				strings.Contains(row.lastError, "released pod") {
				t.Fatalf("5 s after the ready the row waits with %q, want the wait for the start the boot gives after the project release", row.lastError)
			}

			rig.clock.advance(15 * time.Second)
			rig.publisher.setAbsent()
			rig.runAfter(t, roleBy.Sub(rig.clock.Now()))
			attempts, delivered := rig.publisher.snapshot()
			if attempts != 1 || len(delivered) != 1 || delivered[0].topic != topic {
				t.Fatalf("at the first-turn bound's end: %d publish attempts delivered %+v, want the one publish to %s", attempts, delivered, topic)
			}
			if left := outboxRows(t, rig.pool); left != 0 {
				t.Fatalf("at the first-turn bound's end: outbox rows left = %d, want the row finished", left)
			}
		})
	}
}

func TestAMergeQueueRemovalHeldThroughAProjectReleaseWaitsForTheBootsStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stored := stoppedByRelease(t, claim.RoleMerger)
	rig := newReleaseDeliveryRig(t, stored)
	openTree(t, rig.pool, stored.Project, stored.Tree)
	issue := readIssue(t, rig.pool, "LEGION-208")
	issue.Phase, issue.Status = phase.Merging, "retro"
	putOutboxIssue(t, rig.pool, rig.records, *issue)
	pull := record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "acme/widgets",
		Number: 86, Branch: "legion/LEGION-208", HeadSHA: "sha-1", HeadUpdatedAt: rig.clock.Now(), Failing: []string{},
		CheckRuns: []record.AttemptRun{}, Base: "main"}
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.PutPullRequest(ctx, tx, pull)
	}); err != nil {
		t.Fatalf("seed the pull request: %v", err)
	}
	removal := record.MergeQueueRemoval{Number: 86, Head: "sha-1"}
	machine := rig.supervise(t, stored)
	topic := notify.RoleTopicPrefix + string(stored.Token)
	rig.publisher.setAbsent(topic)
	rig.enqueue(t, removal)
	id := noticeRowID(t, rig.pool)
	key := publishKey(t, rig.pool, id)

	rig.waits(t, "before the boot's start of the claim has run")
	rig.start(t, machine, stored)
	rig.waits(t, "while the claim launches")
	rig.register(t, machine, stored)
	rig.waits(t, "while the claim is registered")

	rig.ready(t, machine, stored)
	rig.publisher.setAbsent()
	rig.publisher.holdBy(func() string { return machine.View().Claim.Session })
	rig.run(t)
	attempts, delivered := rig.publisher.snapshot()
	event := removal.Message(issue.Key, pull.Repo)
	if attempts != 1 || len(delivered) != 1 || delivered[0].topic != topic || delivered[0].keep ||
		delivered[0].key != key || !strings.HasPrefix(delivered[0].message, event+"\n\n") {
		t.Fatalf("once the claim holds its role: %d publish attempts delivered %+v, want one removal notice to %s under its row's key, unkept",
			attempts, delivered, topic)
	}
	if left := outboxRows(t, rig.pool); left != 0 {
		t.Fatalf("once the claim holds its role: outbox rows left = %d, want the row finished", left)
	}
}

func TestADeliveryHeldThroughAProjectReleaseWaitsOutThePacingOfItsStart(t *testing.T) {
	t.Parallel()
	for _, tc := range releaseDeliveries {
		t.Run(tc.name, func(t *testing.T) {
			stored := stoppedByRelease(t, tc.role)
			rig := newReleaseDeliveryRig(t, stored)
			rig.sup.deps.WakePace = parkedFor(rig.clock, parkedTurn)
			machine := rig.supervise(t, stored)
			rig.publisher.setAbsent(notify.RoleTopicPrefix + string(stored.Token))
			rig.start(t, machine, stored)
			if held := machine.View(); held.State != supervise.StateLaunching || held.Locator != nil ||
				held.WakeWaiting == nil || held.WakeWaiting.Kind != supervise.WakeLaunch {
				t.Fatalf("after the boot's start the claim is %s recording %+v with wake %+v, want it launching with no process under the start the pacing parked",
					held.State, held.Locator, held.WakeWaiting)
			}
			rig.enqueue(t, tc.payload(stored.Token))

			rig.waits(t, "while the wake pacing holds the claim's start")
			row, present := readHeldRow(t, rig.pool, "LEGION-208")
			if due := rig.clock.Now().Add(parkedWakeBound); !present || !row.nextAt.Equal(due) ||
				!strings.Contains(row.lastError, "launch, which the wake pacing holds until") {
				t.Fatalf("while the wake pacing holds the claim's start the row is present=%t with %s, want it waiting for the parked launch until %s, parkedWakeBound on",
					present, row, due.Format(time.RFC3339Nano))
			}
		})
	}
}

func TestADeliveryHeldThroughAProjectReleaseWaitsForItsClaimAcrossARestart(t *testing.T) {
	t.Parallel()
	for _, tc := range releaseDeliveries {
		t.Run(tc.name, func(t *testing.T) {
			stored := stoppedByRelease(t, tc.role)
			rig := newReleaseDeliveryRig(t)
			rig.recordEndedRelease(t, rig.clock.Now(), stored)
			rig.boot(t, stored)
			machine := rig.supervise(t, stored)
			topic := notify.RoleTopicPrefix + string(stored.Token)
			rig.publisher.setAbsent(topic)
			rig.enqueue(t, tc.payload(stored.Token))

			rig.start(t, machine, stored)
			if got := machine.Claim().State; got != supervise.StateLaunching {
				t.Fatalf("after the first boot's start the claim is %s, want it launching", got)
			}
			rig.waits(t, "in the first boot, while the claim it started is launching")

			launching := machine.Claim()
			rig.boot(t, launching)
			machine = rig.supervise(t, launching)
			rig.waits(t, "in the second boot, while the claim the first boot started is launching")
			rig.sup.deps.Conns.(*fake.Conns).Register(stored.Token, fake.NewConn())
			rig.register(t, machine, stored)
			rig.waits(t, "in the second boot, while the claim the first boot started is registered")

			rig.ready(t, machine, stored)
			rig.publisher.setAbsent()
			rig.run(t)
			attempts, delivered := rig.publisher.snapshot()
			if attempts != 1 || len(delivered) != 1 || delivered[0].topic != topic {
				t.Fatalf("once the session holds its role: %d publish attempts delivered %+v, want the one publish to %s", attempts, delivered, topic)
			}
			if left := outboxRows(t, rig.pool); left != 0 {
				t.Fatalf("once the session holds its role: outbox rows left = %d, want the row finished", left)
			}
		})
	}
}

func TestADeliveryForAClaimThatHeldItsRoleSinceTheReleaseEndsAfterARestart(t *testing.T) {
	t.Parallel()
	for _, tc := range releaseDeliveries {
		for _, since := range []struct {
			name        string
			state       supervise.ClaimState
			turn, ready time.Duration
		}{
			{"had a turn and relaunches", supervise.StateLaunching, 2 * time.Minute, time.Minute},
			{"stood ready past the first-turn bound", supervise.StateReady, 0, time.Minute},
		} {
			t.Run(tc.name+" for a claim that "+since.name, func(t *testing.T) {
				held := stoppedByRelease(t, tc.role)
				rig := newReleaseDeliveryRig(t)
				endedAt := rig.clock.Now().Add(-10 * time.Minute)
				rig.recordEndedRelease(t, endedAt, held)
				held.State, held.ProjectReleaseStopped = since.state, false
				if since.turn > 0 {
					held.LastTurnStart = endedAt.Add(since.turn)
				}
				held.LastReady = endedAt.Add(since.ready)
				rig.boot(t, held)
				rig.supervise(t, held)
				rig.publisher.setAbsent(notify.RoleTopicPrefix + string(held.Token))
				rig.enqueue(t, tc.payload(held.Token))

				rig.nobodyHolds(t, tc.kept, false, "for a claim that "+since.name, 0, 0)
			})
		}
	}
}

func TestABootStartOfAStoppedPhaseOwnerStartsItAfterItsIssueLeftThePhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		role    claim.Role
		marked  bool
		start   record.SuperviseRequest
		entry   int64
		started bool
	}{
		{"a start of a phase the issue has left", claim.RoleTester, true,
			record.SuperviseRequest{Phase: phase.Testing, Task: "carry the testing phase on", ResumeTask: true}, 0, true},
		{"a start of an entry its role has left", claim.RoleImplementer, true,
			record.SuperviseRequest{Phase: phase.Implementing, Entry: 1, Task: "the work of entry 1"}, 2, true},
		{"a start of a phase the issue has left, for a claim whose session the daemon ended", claim.RoleTester, false,
			record.SuperviseRequest{Phase: phase.Testing, Task: "carry the testing phase on", ResumeTask: true}, 0, false},
		{"a start queued for news alone of a phase the issue has left", claim.RoleTester, true,
			record.SuperviseRequest{Phase: phase.Testing, News: true}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			stored := stoppedByRelease(t, tc.role)
			stored.ProjectReleaseStopped = tc.marked
			rig := newReleaseDeliveryRig(t, stored)
			machine := rig.supervise(t, stored)
			rig.sup.deps.Conns.(*fake.Conns).Register(stored.Token, fake.NewConn())
			if tc.entry > 0 {
				if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := recordtest.SeedEntry(ctx, tx, rig.records, "LEGION-208", tc.role,
						record.RunEntry{Entry: tc.entry, Task: "the work of entry 2"}, rig.clock.Now())
					return err
				}); err != nil {
					t.Fatalf("move the role's run to entry %d: %v", tc.entry, err)
				}
			}
			start := tc.start
			start.Op, start.Tree, start.Role, start.Generation = "start", "LEGION-208", tc.role, 1
			start.RuleResume = !start.News
			rig.enqueue(t, start)

			rig.run(t)
			if left := outboxRows(t, rig.pool); left != 0 {
				t.Fatalf("outbox rows left = %d, want the start finished", left)
			}
			held := machine.Claim()
			if !tc.started {
				if held.State != supervise.StateQueued || held.ProjectReleaseStopped != tc.marked {
					t.Fatalf("the claim is %s (release mark %t), want it left queued with the mark %t: the fence finishes this start",
						held.State, held.ProjectReleaseStopped, tc.marked)
				}
				return
			}
			if held.State != supervise.StateLaunching {
				t.Fatalf("the claim is %s, want it started and launching", held.State)
			}
			if held.Pending != nil {
				t.Fatalf("the started claim holds the task %q, want none: the start of a phase or entry the issue has left carries no task", held.Pending.Task)
			}
		})
	}
}

func TestAStartTakenOutByAnotherRolesStartStillStartsTheClaimTheProjectReleaseStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stored := stoppedByRelease(t, claim.RoleTester)
	rig := newReleaseDeliveryRig(t, stored)
	machine := rig.supervise(t, stored)
	rig.sup.deps.Conns.(*fake.Conns).Register(stored.Token, fake.NewConn())
	if _, err := rig.st.PutClaim(ctx, stored); err != nil {
		t.Fatalf("store the tester's claim as the release left it: %v", err)
	}
	for _, start := range []record.SuperviseRequest{
		{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1, Phase: phase.Testing,
			Task: "Test the change at its head.", Entry: 1},
		{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing,
			Task: "Fix what the tester found.", Entry: 2},
	} {
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			return workflow.StartOrOwe(ctx, tx, rig.records, "LEGION-208", start, rig.clock.Now())
		}); err != nil {
			t.Fatalf("write the %s's start: %v", start.Role, err)
		}
	}

	rig.run(t)
	held := machine.Claim()
	if held.State != supervise.StateLaunching {
		t.Fatalf("the tester's claim is %s, want it started and launching: the start the implementer's took out was its one start", held.State)
	}
	if held.Pending != nil {
		t.Fatalf("the started tester holds the task %q, want none: the issue has left testing", held.Pending.Task)
	}
	rows, err := rig.pool.Query(ctx, `select payload->>'role' || ': ' || coalesce(payload->>'task', '') from outbox where issue = 'LEGION-208' order by id`)
	if err != nil {
		t.Fatalf("list the rows left: %v", err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the rows left: %v", err)
	}
	if want := []string{"implementer: Fix what the tester found."}; !slices.Equal(left, want) {
		t.Fatalf("the rows left = %q, want %q: the implementer's start waits for the issue's slot", left, want)
	}
}

func TestADeliveryForAClaimNoReleaseStoppedEndsWhenNobodyHoldsItsRole(t *testing.T) {
	t.Parallel()
	for _, tc := range releaseDeliveries {
		for _, state := range []supervise.ClaimState{supervise.StateLaunching, supervise.StateRegistered} {
			t.Run(tc.name+" for a claim that is "+string(state), func(t *testing.T) {
				held := stoppedByRelease(t, tc.role)
				held.State, held.ProjectReleaseStopped = state, false
				rig := newReleaseDeliveryRig(t, held)
				rig.supervise(t, held)
				rig.publisher.setAbsent(notify.RoleTopicPrefix + string(held.Token))
				rig.enqueue(t, tc.payload(held.Token))

				rig.nobodyHolds(t, tc.kept, false, "for a claim no release stopped", 0, 0)
			})
		}
	}
}

func TestADeliveryStopsWaitingForAStoppedClaimThatWillNotComeBack(t *testing.T) {
	t.Parallel()
	for _, tc := range releaseDeliveries {
		for _, now := range []struct {
			name  string
			state supervise.ClaimState
		}{
			{"has failed", supervise.StateFailed},
			{"another stop ended, its release mark cleared", supervise.StateQueued},
		} {
			t.Run(tc.name+" for a stopped claim that "+now.name, func(t *testing.T) {
				stored := stoppedByRelease(t, tc.role)
				rig := newReleaseDeliveryRig(t, stored)
				held := stored
				held.State, held.ProjectReleaseStopped = now.state, false
				rig.supervise(t, held)
				rig.publisher.setAbsent(notify.RoleTopicPrefix + string(held.Token))
				rig.enqueue(t, tc.payload(held.Token))

				ended := now.state == supervise.StateFailed
				rig.nobodyHolds(t, tc.kept, ended, "for a stopped claim that "+now.name, 0, 0)
			})
		}
	}
}

func TestADeliveryForAStoppedClaimOfAClosedIssueWaitsWhileTheBootStartsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		role claim.Role
		runs func(t *testing.T, rig *releaseDeliveryRig, closed record.Issue, token claim.Token) (end func())
	}{
		{name: "the agent of an open retro after the close", role: claim.RoleImplementer,
			runs: func(t *testing.T, rig *releaseDeliveryRig, closed record.Issue, token claim.Token) func() {
				retros := retroRecordsOf(t, rig.pool, rig.records)
				run := retros.openRetroAfterClose(closed, token)
				return func() { retros.endRetroAfterClose(closed, run, record.RetroOutcomePassed, record.RetroEndReport) }
			}},
		{name: "the role of an open production check look", role: claim.RoleTester,
			runs: func(t *testing.T, rig *releaseDeliveryRig, closed record.Issue, _ claim.Token) func() {
				check := openCheck(closed, "a1b2c3d4")
				check.Role = claim.RoleTester
				putProductionCheck(t, rig.pool, rig.records, check)
				return func() {
					check.LookOpen = false
					putProductionCheck(t, rig.pool, rig.records, check)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := stoppedByRelease(t, tc.role)
			rig := newReleaseDeliveryRig(t, stored)
			closed := checkRoot()
			putOutboxIssue(t, rig.pool, rig.records, closed)
			end := tc.runs(t, rig, closed, stored.Token)
			rig.supervise(t, stored)
			rig.publisher.setAbsent(notify.RoleTopicPrefix + string(stored.Token))
			rig.enqueue(t, record.RoleMessage{Role: string(stored.Token), Body: "a finding of the retro"})

			rig.waits(t, "while the boot starts the claim of the closed issue")

			end()
			rig.endsUndelivered(t, "once the closed issue runs the claim no more", 0, 0)
		})
	}
}

type heldRow struct {
	attempts  int
	nextAt    time.Time
	lastError string
	leased    bool
}

func (r heldRow) String() string {
	return fmt.Sprintf("%d attempts, leased=%t, due at %s, last error %q", r.attempts, r.leased, r.nextAt.UTC().Format(time.RFC3339Nano), r.lastError)
}

func readHeldRow(t *testing.T, pool *store.Pool, issue string) (heldRow, bool) {
	t.Helper()
	var row heldRow
	err := pool.QueryRow(context.Background(), `select attempts, next_at, last_error, lease_token <> '' or lease_until is not null
		from outbox where issue = $1`, issue).Scan(&row.attempts, &row.nextAt, &row.lastError, &row.leased)
	if errors.Is(err, pgx.ErrNoRows) {
		return heldRow{}, false
	}
	if err != nil {
		t.Fatalf("read the outbox row of %s: %v", issue, err)
	}
	return row, true
}

func TestARowTheProjectReleaseHoldsSpendsNoAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, issue)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "acme/widgets",
			Number: 86, Branch: "legion/LEGION-208", HeadSHA: "sha-1", HeadUpdatedAt: time.Now(), Failing: []string{},
			CheckRuns: []record.AttemptRun{}, Base: "main"})
	}); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	reads := 0
	var logged bytes.Buffer
	runner := func(release *projectRelease) *outbox {
		return &outbox{pool: pool, dispatchProject: "LEGION", records: records, project: "legion", release: release,
			log: slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})),
			now: func() time.Time { return at },
			readPullRequest: func(context.Context, record.PullRequest) (githubrest.Client, githubPullRequest, error) {
				reads++
				return githubrest.Client{}, githubPullRequest{}, errors.New("GitHub answered 502")
			},
			applyMergeability: func(context.Context, record.PullRequest, githubPullRequest, time.Time, string) (intake.PullRequestMergeability, error) {
				return intake.PullRequestMergeability{}, errors.New("a failed read applies no mergeability")
			},
			mergeStateWait: func() time.Duration { return time.Second }}
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.MergeQueueRead{Number: 86, Head: "sha-1"}, at))

	released := runner(releasedMark(t))
	const holds = mergeStateLadderReads + 1
	for hold := 1; hold <= holds; hold++ {
		if ran := runDue(t, released, at); ran != 1 {
			t.Fatalf("hold %d: rows due = %d, want the held row due again", hold, ran)
		}
		row, present := readHeldRow(t, pool, issue.Key)
		if !present || row.attempts != 0 || row.leased || !row.nextAt.Equal(at.Add(releaseHoldSpacing)) ||
			!strings.Contains(row.lastError, api.ProjectReleaseHeldSentence) {
			t.Fatalf("hold %d: the row is present=%t with %s; want it unleased with no attempt, due at %s on the release's wait",
				hold, present, row, at.Add(releaseHoldSpacing).Format(time.RFC3339Nano))
		}
		at = row.nextAt
	}
	if reads != 0 {
		t.Fatalf("reads of GitHub while released = %d, want none", reads)
	}
	var levels []string
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var entry struct{ Level, Msg string }
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		if entry.Msg == "outbox row waits" {
			levels = append(levels, entry.Level)
		}
	}
	if want := append([]string{"INFO"}, slices.Repeat([]string{"DEBUG"}, holds-1)...); !slices.Equal(levels, want) {
		t.Fatalf("the held row's wait was logged at %v, want %v", levels, want)
	}

	if ran := runDue(t, runner(&projectRelease{}), at); ran != 1 {
		t.Fatalf("rows run by the next process = %d, want the read", ran)
	}
	row, present := readHeldRow(t, pool, issue.Key)
	if reads != 1 || !present || row.attempts != 1 ||
		!strings.Contains(row.lastError, fmt.Sprintf("after the read of attempt 1 of %d failed", mergeStateLadderReads)) {
		t.Fatalf("after the next process's first failed read: %d reads, the row present=%t with %s; want one read and the row waiting to read again as attempt 1 of %d",
			reads, present, row, mergeStateLadderReads)
	}
}

func TestTheBootMakesDueTheStartsTheProjectReleaseHeldAndNoOtherHeldRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	starting := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	messaged := starting
	messaged.Key, messaged.Tree, messaged.Rank = "LEGION-209", "LEGION-209", "V"
	putOutboxIssue(t, pool, records, starting)
	putOutboxIssue(t, pool, records, messaged)
	at := time.Now().UTC().Truncate(time.Microsecond)
	runner := func(release *projectRelease) *outbox {
		return &outbox{pool: pool, dispatchProject: "LEGION", records: records, project: "legion", release: release,
			log: slog.New(slog.DiscardHandler), now: func() time.Time { return at }}
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, starting.Key, record.SuperviseRequest{Op: "start", Tree: starting.Tree, Role: claim.RoleImplementer,
		Generation: 1, Phase: phase.Implementing}, at))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, messaged.Key, record.RoleMessage{Role: string(mustClaimToken(t, messaged.Key, claim.RoleImplementer)),
		Body: "CI settled at head"}, at))
	if ran := runDue(t, runner(releasedMark(t)), at); ran != 2 {
		t.Fatalf("rows due under the release = %d, want the start and the role message", ran)
	}
	held := at.Add(releaseHoldSpacing)
	for _, key := range []string{starting.Key, messaged.Key} {
		if row, present := readHeldRow(t, pool, key); !present || row.attempts != 0 || !row.nextAt.Equal(held) ||
			!strings.Contains(row.lastError, api.ProjectReleaseHeldSentence) {
			t.Fatalf("under the release the row of %s is present=%t with %s; want it held with no attempt until %s",
				key, present, row, held.Format(time.RFC3339Nano))
		}
	}
	boot := func(lanes func(record.OutboxLane) bool) {
		booting, cancel := context.WithCancel(ctx)
		defer cancel()
		r := runner(nil)
		r.runs, r.refreshPause = lanes, func(context.Context) error { cancel(); return nil }
		r.Run(booting)
	}
	boot(gatewayClassLaneOnly)
	if row, _ := readHeldRow(t, pool, starting.Key); !row.nextAt.Equal(held) {
		t.Errorf("after the gateway-class runner's boot the start the release held is %s; want it to keep its due time %s", row, held.Format(time.RFC3339Nano))
	}
	boot(everyLaneButGatewayClass)
	if row, _ := readHeldRow(t, pool, starting.Key); !row.nextAt.Equal(at) {
		t.Errorf("after the main runner's boot the start the release held is %s; want it due at %s", row, at.Format(time.RFC3339Nano))
	}
	if row, _ := readHeldRow(t, pool, messaged.Key); !row.nextAt.Equal(held) {
		t.Errorf("after the main runner's boot the role message the release held is %s; want it to keep its due time %s", row, held.Format(time.RFC3339Nano))
	}
}

func TestTheBootMakesDueAHeldStartReplacedWhileItsWriteWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, issue)
	at := time.Now().UTC().Truncate(time.Microsecond)
	runner := func(release *projectRelease) *outbox {
		return &outbox{pool: pool, dispatchProject: "LEGION", records: records, project: "legion", release: release,
			log: slog.New(slog.DiscardHandler), now: func() time.Time { return at }}
	}
	start := func(task string) record.OutboxRow {
		return mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
			Generation: 1, Phase: phase.Implementing, Task: task}, at)
	}
	enqueueOutbox(t, pool, records, start("Build the first version."))
	if ran := runDue(t, runner(releasedMark(t)), at); ran != 1 {
		t.Fatalf("rows due under the release = %d, want the start", ran)
	}
	var heldID int64
	if err := pool.QueryRow(ctx, `select id from outbox where issue = $1`, issue.Key).Scan(&heldID); err != nil {
		t.Fatalf("read the held start's row: %v", err)
	}
	// Outside the pool's fact gate, as another process's write: the boot's write then waits in PostgreSQL, where pg_locks shows it.
	replacing := testpg.Held(t, pg.Worker(ctx, pg.ClassFacts))
	replacement, err := pool.BeginTx(replacing, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatalf("begin the replacement's transaction: %v", err)
	}
	defer func() { _ = replacement.Rollback(replacing) }()
	if err := treelock.Take(replacing, replacement, treelock.ForTrees(issue.Tree)); err != nil {
		t.Fatalf("take the replacement's tree barrier: %v", err)
	}
	if err := records.EnqueueStart(replacing, replacement, start("Build the second version.")); err != nil {
		t.Fatalf("replace the held start: %v", err)
	}
	var pid int32
	if err := replacement.QueryRow(replacing, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the replacement's backend: %v", err)
	}
	booted := make(chan struct{})
	go func() {
		defer close(booted)
		runner(nil).expediteReleaseHeldStarts(ctx)
	}()
	testwait.Eventually(t, "the boot's write to wait on the uncommitted replacement", func() bool {
		select {
		case <-booted:
			t.Fatal("the boot's write ended while the replacement was uncommitted")
		default:
		}
		var waiting bool
		if err := pool.QueryRow(ctx, `select exists (select from pg_locks where not granted and $1::int = any(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatalf("read whether the boot's write waits on the replacement: %v", err)
		}
		return waiting
	})
	if err := replacement.Commit(replacing); err != nil {
		t.Fatalf("commit the replacement: %v", err)
	}
	testwait.Receive(t, "the boot's write to end once the replacement committed", booted)
	var copyID int64
	if err := pool.QueryRow(ctx, `select id from outbox where issue = $1`, issue.Key).Scan(&copyID); err != nil {
		t.Fatalf("read the replaced start's row: %v", err)
	}
	if copyID == heldID {
		t.Fatalf("the start is still row %d; want the replacement's copy of it", heldID)
	}
	if row, _ := readHeldRow(t, pool, issue.Key); !row.nextAt.Equal(at) {
		t.Errorf("after the boot the replacement's copy of the held start is %s; want it due at %s", row, at.Format(time.RFC3339Nano))
	}
}

func TestSuperviseStartKeyedClaimStartsItsOwnClaim(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	keyed, err := claim.AgentToken("legion", issue, claim.Agent("worker-a"))
	if err != nil {
		t.Fatal(err)
	}
	own := mustClaimToken(t, issue, claim.RoleTester)

	for _, tc := range []struct {
		name  string
		start record.SuperviseRequest
	}{
		{
			name:  "direct release-stopped start of a keyed claim",
			start: record.ReleaseStoppedStart(issue, claim.RoleTester, keyed, 1),
		},
		{
			name: "fenced start of a phase the issue left rewrites to a start of the keyed claim",
			start: record.SuperviseRequest{
				Op: "start", Tree: issue, Role: claim.RoleTester, Claim: keyed, Generation: 1,
				Phase: phase.Testing, Task: "carry testing on", ResumeTask: true, RuleResume: true,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := supervise.Claim{
				Token: keyed, Project: "legion", Tree: issue, Issue: issue,
				Role: claim.RoleImplementer, Generation: 1, ServingGeneration: 1,
				State: supervise.StateQueued, ProjectReleaseStopped: true,
				Session: "ses-worker-a", SessionFile: "/tmp/worker-a.jsonl",
			}
			rig := newReleaseDeliveryRig(t, stored)
			machine := rig.supervise(t, stored)
			rig.sup.deps.Conns.(*fake.Conns).Register(keyed, fake.NewConn())
			rig.enqueue(t, tc.start)
			rig.run(t)

			if left := outboxRows(t, rig.pool); left != 0 {
				t.Fatalf("outbox rows left = %d, want the start finished", left)
			}
			if held := machine.Claim(); held.State != supervise.StateLaunching {
				t.Fatalf("keyed claim %s is %s, want launching", keyed, held.State)
			}
			if _, createdOwn := rig.sup.Machine(own); createdOwn {
				t.Fatalf("supervise start created or touched the role's own claim %s instead of keyed %s", own, keyed)
			}
		})
	}

	t.Run("a start naming no claim acts on the role's own token", func(t *testing.T) {
		t.Parallel()
		stored := stoppedByRelease(t, claim.RoleTester)
		rig := newReleaseDeliveryRig(t, stored)
		machine := rig.supervise(t, stored)
		rig.sup.deps.Conns.(*fake.Conns).Register(own, fake.NewConn())
		rig.enqueue(t, record.ReleaseStoppedStart(issue, claim.RoleTester, "", 1))
		rig.run(t)

		if held := machine.Claim(); held.State != supervise.StateLaunching {
			t.Fatalf("role's own claim %s is %s, want launching", own, held.State)
		}
	})
}

const parkedTurn = 2 * time.Hour
