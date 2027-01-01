package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestALatePauseStopQueuesOnlyItsOwnRecordedStart(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleTester)
	claimA := r.claim(claim.RoleTester, supervise.StateIdle)
	records := record.NewStore()
	laterIssue := podIssueRecord()
	const laterIssueKey = "LEGION-301"
	laterIssue.Key, laterIssue.Tree, laterIssue.Generation = laterIssueKey, laterIssueKey, 2
	putOutboxIssue(t, r.pool, records, laterIssue)
	openTree(t, r.pool, laterIssue.Project, laterIssue.Tree)
	claimB := r.claim(claim.RoleImplementer, supervise.StateIdle)
	claimB.Token = mustClaimToken(t, laterIssue.Key, claim.RoleImplementer)
	claimB.Issue, claimB.Tree, claimB.Role = laterIssue.Key, laterIssue.Tree, claimA.Role
	claimB, err := r.st.AdmitClaim(r.ctx, claimB)
	if err != nil {
		t.Fatalf("admit the second claim for the tester's role on %s: %v", laterIssue.Key, err)
	}
	stopped := r.claim(claim.RoleReviewer, supervise.StateQueued)
	stopped.StoppedStartRow, stopped.LastStartRow = -1, 0
	if _, err := r.st.PutClaim(r.ctx, stopped); err != nil {
		t.Fatalf("seed the claim with a stop mark %s: %v", stopped.Token, err)
	}
	held := r.pauseLegion()

	stop := func(c supervise.Claim) {
		t.Helper()
		c.State = supervise.StateQueued
		if err := r.pauses.launchOwed(r.ctx, c, held.ID, func(ctx context.Context) error {
			_, err := r.st.PutClaim(ctx, c)
			return err
		}); err != nil {
			t.Fatalf("record the stop and owed launch of %s: %v", c.Token, err)
		}
	}
	assertStarts := func(when string, want ...claim.Token) []int64 {
		t.Helper()
		rows, err := r.pool.Query(r.ctx, `select id, issue, payload from outbox
			where kind = 'supervise' and payload->>'op' = 'start' order by id`)
		if err != nil {
			t.Fatalf("read the start rows %s: %v", when, err)
		}
		defer rows.Close()
		var ids []int64
		var got []claim.Token
		for rows.Next() {
			var id int64
			var issue string
			var payload []byte
			if err := rows.Scan(&id, &issue, &payload); err != nil {
				t.Fatalf("scan a start row %s: %v", when, err)
			}
			var start record.SuperviseRequest
			if err := json.Unmarshal(payload, &start); err != nil {
				t.Fatalf("decode start row %d %s: %v", id, when, err)
			}
			token, err := start.ClaimOf(claimA.Project, issue)
			if err != nil {
				t.Fatalf("read the claim of start row %d %s: %v", id, when, err)
			}
			if key, ok := token.IssueKey(); !ok || key != issue {
				t.Fatalf("start row %d %s for %s is keyed by %s, want %s", id, when, token, issue, key)
			}
			ids, got = append(ids, id), append(got, token)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the start rows %s: %v", when, err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("start rows %s name claims %v, want %v", when, got, want)
		}
		return ids
	}

	stop(claimA)
	if stops := r.stopsOf(held.ID, claimA.Token); len(stops) != 1 || stops[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
		t.Fatalf("stops of %s before resume = %+v, want one stopped with a launch owed", claimA.Token, stops)
	}
	assertStarts("before resume")

	r.resume()
	resumed := assertStarts("after resume", claimA.Token)

	stop(claimB)
	late := assertStarts("after the late stop", claimA.Token, claimB.Token)
	if late[0] != resumed[0] {
		t.Fatalf("the late stop replaced start row %d of %s with row %d", resumed[0], claimA.Token, late[0])
	}
	stop(claimB)
	if repeated := assertStarts("after repeating the queued obligation", claimA.Token, claimB.Token); !slices.Equal(repeated, late) {
		t.Fatalf("start row IDs after repeating the queued obligation = %v, want %v", repeated, late)
	}

	sup, rt := r.supervisor()
	onTheClaimsStore(sup, r.st, false)
	clock := newWaveClock()
	sup.deps.Clock, rt.Now, rt.InPod = clock, clock.Now, true
	sup.deps.Log = r.pauses.log
	runner := &outbox{pool: r.pool, records: records, trees: r.st, supervisor: sup, project: claimB.Project,
		dispatchProject: held.Project, now: clock.Now, clock: clock, log: r.pauses.log}
	row := record.OutboxRow{ID: late[1], Issue: claimB.Issue, Kind: record.OutboxKindSupervise}
	if err := runner.runRow(r.ctx, row); err != nil {
		t.Fatalf("run the late start row %d of %s: %v", row.ID, claimB.Token, err)
	}
	machine, found := sup.Machine(claimB.Token)
	if !found {
		t.Fatalf("the late start row %d did not load the machine of %s\n%s", row.ID, claimB.Token, r.logs.String())
	}
	testwait.Returns(t, "the late start to finish launching its kept session", machine.Wait)
	if got := machine.Claim(); got.LastStartRow != row.ID || got.Locator == nil {
		t.Fatalf("after running start row %d, claim %s has last start %d and process %v\n%s", row.ID, claimB.Token, got.LastStartRow, got.Locator, r.logs.String())
	}
	if remaining := assertStarts("after delivering the late start", claimA.Token); !slices.Equal(remaining, resumed) {
		t.Fatalf("start row IDs after delivering the late start = %v, want %v", remaining, resumed)
	}

	claimB.State = supervise.StateQueued
	if err := r.pauses.launchOwed(r.ctx, claimB, held.ID, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("repeat the delivered launch obligation of %s: %v", claimB.Token, err)
	}
	if repeated := assertStarts("after repeating the delivered obligation", claimA.Token); !slices.Equal(repeated, resumed) {
		t.Fatalf("start row IDs after repeating the delivered obligation = %v, want %v", repeated, resumed)
	}
	resumes, spawns := rt.CallsOf("Resume"), rt.CallsOf("Spawn")
	if len(resumes) != 1 || resumes[0].Spec.Claim != claimB.Token || resumes[0].Spec.ResumeSession != claimB.Session || len(spawns) != 0 {
		t.Fatalf("late start made %d fresh launches and resumed %+v, want one Resume of %s on session %q", len(spawns), resumes, claimB.Token, claimB.Session)
	}

	stop(stopped)
	if remaining := assertStarts("after the stop of the claim with a stop mark", claimA.Token); !slices.Equal(remaining, resumed) {
		t.Fatalf("start row IDs after recording the stopped claim's obligation = %v, want %v", remaining, resumed)
	}
}

func TestARecordedPauseWakeRetriesAdmissionAfterTheWriteHold(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleTester)
	worker := r.claim(claim.RoleTester, supervise.StateQueued)
	openTree(t, r.pool, worker.Project, worker.Tree)
	held := r.pauseLegion()
	if err := r.pauses.launchOwed(r.ctx, worker, held.ID, func(ctx context.Context) error {
		_, err := r.st.PutClaim(ctx, worker)
		return err
	}); err != nil {
		t.Fatalf("park the worker with a start owed: %v", err)
	}
	r.resume()
	row := record.OutboxRow{Issue: worker.Issue, Kind: record.OutboxKindSupervise}
	if err := r.pool.QueryRow(r.ctx, `select id from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start'`, worker.Issue).Scan(&row.ID); err != nil {
		t.Fatalf("read the recorded pause's start row: %v", err)
	}

	sup, rt := r.supervisor()
	onTheClaimsStore(sup, r.st, false)
	clock := newWaveClock()
	sup.deps.Clock, rt.Now, rt.InPod = clock, clock.Now, true
	sup.deps.Log, sup.deps.Timeouts.Boot = r.pauses.log, time.Minute
	fault := &pauseWakeFailure{
		Store: r.st, admit: true, failed: make(chan claim.Token, 1),
		refusal: &pgconn.PgError{Code: "23514", Message: "the preceding claim write was refused"},
	}
	sup.deps.Store = fault
	var machine *supervise.Machine
	provision := &pauseWakeProvision{Runtime: rt}
	provision.before = func() {
		if machine.Published().LastStartRow != row.ID {
			return
		}
		provision.before = nil
		fault.refuse.Store(true)
		if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: worker.Token}); !errors.Is(err, fault.refusal) {
			t.Fatalf("the launch between StartedBy and provision returned %v, want the write refusal", err)
		}
		if got := machine.Published().State; got != supervise.StateQueued {
			t.Fatalf("the write refusal left state %s, want queued", got)
		}
		fault.armed.Store(true)
	}
	sup.deps.Runtime = provision
	var err error
	machine, _, err = createPinnedForTest(t, sup, r.ctx, worker)
	if err != nil {
		t.Fatalf("load the stopped worker: %v", err)
	}
	runner := &outbox{pool: r.pool, records: record.NewStore(), trees: r.st, supervisor: sup,
		project: worker.Project, dispatchProject: held.Project, now: clock.Now, clock: clock, log: r.pauses.log}
	run := func() {
		t.Helper()
		if err := runner.runRow(r.ctx, row); err != nil {
			t.Fatalf("run pause start row %d: %v", row.ID, err)
		}
		testwait.Returns(t, "the row's worker to finish handling its start", machine.Wait)
	}
	run()
	if provision.before != nil || !fault.armed.Load() {
		t.Fatal("the real outbox start did not pass StartedBy and reach the write hold before admission")
	}
	if remaining := r.count(`select count(*) from outbox where id = $1`, row.ID); remaining != 1 {
		t.Errorf("during the write hold the start row appears %d times, want it still due", remaining)
	}
	for range 4 {
		clock.advance(2 * sup.deps.Timeouts.Probe)
		run()
	}
	if token := testwait.ReceiveWithin(t, pauseWakeWait, "one transient admission failure after the hold", pauseWakeWaitWhy, fault.failed); token != worker.Token {
		t.Fatalf("refused admission for %s, want %s", token, worker.Token)
	}
	assertPauseWakeStartsOnceThroughRestart(t, r, worker, sup, rt)
	if remaining := r.count(`select count(*) from outbox where id = $1`, row.ID); remaining != 0 {
		t.Fatalf("the delivered pause start row remains in the outbox: %d rows, want 0", remaining)
	}
}

type pauseWakeProvision struct {
	*fake.Runtime
	before func()
}

func (r *pauseWakeProvision) ProvisionsWorkspaces() bool {
	if r.before != nil {
		r.before()
	}
	return r.Runtime.ProvisionsWorkspaces()
}

func assertPauseWakeStartsOnceThroughRestart(t *testing.T, r *pauseRig, worker supervise.Claim, sup *supervisor, rt *fake.Runtime) {
	t.Helper()
	w := parkedPauseWake{rig: r, worker: worker}
	spawns, resumes := rt.CallsOf("Spawn"), rt.CallsOf("Resume")
	if got := len(spawns) + len(resumes); got != 1 {
		t.Fatalf("after deferred admission failed, the live supervisor made %d replacement launches (%d resume, %d spawn), want 1\n%s",
			got, len(resumes), len(spawns), r.logs.String())
	}
	generation := worker.Generation + 1
	if len(resumes) != 1 || resumes[0].Spec.Claim != worker.Token || resumes[0].Spec.ResumeSession != worker.Session ||
		resumes[0].Spec.Generation != generation {
		t.Fatalf("recorded resume requests %+v, want one for %s keeping %q at generation %d", resumes, worker.Token, worker.Session, generation)
	}
	replacement := w.claimIn(r.st)
	if replacement.Generation != generation || replacement.Locator == nil || replacement.Locator.Claim != worker.Token {
		t.Fatalf("the start recorded claim generation %d and process %+v, want generation %d and a process for %s",
			replacement.Generation, replacement.Locator, generation, worker.Token)
	}
	sup.stop()
	reopened, err := testpg.OpenStore(r.ctx, r.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("reopen the store after the start: %v", err)
	}
	t.Cleanup(reopened.Close)
	restored, after := newOutboxSupervisor(t, worker.Project, t.TempDir())
	onTheClaimsStore(restored, reopened, false)
	restored.deps.PluginContract = api.DaemonAPIVersion()
	live, err := restored.LiveClaims(r.ctx)
	if err != nil {
		t.Fatalf("read live claims at restart: %v", err)
	}
	if len(live) != 1 || live[0].Token != worker.Token {
		t.Fatalf("the restart read live claims %+v, want %s alone", live, worker.Token)
	}
	unfinished, err := restored.restore(r.ctx, live)
	if err != nil {
		t.Fatalf("restore live claims: %v", err)
	}
	boot := &supervision{log: restored.log, supervisor: restored, runtime: after, refreshGate: restored.deps.RefreshGate}
	if refused := boot.launchUnfinished(r.ctx, waitingLaunches(unfinished)); len(refused) != 0 {
		t.Fatalf("the restart refused unfinished launches %v", refused)
	}
	if got := len(after.CallsOf("Spawn")) + len(after.CallsOf("Resume")); got != 0 {
		t.Fatalf("the restart made %d duplicate launches, want 0", got)
	}
	if c := w.claimIn(reopened); c.Generation != generation || c.Locator == nil || c.Locator.Incarnation != replacement.Locator.Incarnation {
		t.Fatalf("the restart recorded generation %d and process %+v, want generation %d and process %+v",
			c.Generation, c.Locator, generation, replacement.Locator)
	}
}
