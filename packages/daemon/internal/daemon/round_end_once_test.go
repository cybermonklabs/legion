package daemon

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const roundEndAddedReason = "image legion-worker:v19.50.0, now legion-worker:v19.51.0"

var (
	roundEndRestated = recordedReasons(podUpdateDrift, roundEndAddedReason)
	errDaemonStopped = fmt.Errorf("the daemon stopped before this claim write: %w", context.Canceled)
)

type roundEndHeldStore struct {
	supervise.Store
	armed   atomic.Bool
	stopped chan struct{}
	mu      sync.Mutex
	held    map[claim.Token]bool
}

func newRoundEndHeldStore() *roundEndHeldStore {
	return &roundEndHeldStore{stopped: make(chan struct{}), held: map[claim.Token]bool{}}
}

func (s *roundEndHeldStore) hold(ctx context.Context, c supervise.Claim) error {
	select {
	case <-s.stopped:
		return errDaemonStopped
	default:
	}
	if !s.armed.Load() || c.Issue != podUpdateIssue || c.UpdateRound == podUpdateRound {
		return nil
	}
	s.mu.Lock()
	s.held[c.Token] = true
	s.mu.Unlock()
	select {
	case <-s.stopped:
	case <-ctx.Done():
	}
	return errDaemonStopped
}

func (s *roundEndHeldStore) holding() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.held)
}

func (s *roundEndHeldStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if err := s.hold(ctx, c); err != nil {
		return false, err
	}
	return s.Store.PutClaim(ctx, c)
}

func (s *roundEndHeldStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	if err := s.hold(ctx, c); err != nil {
		return false, err
	}
	return s.Store.PutClaimAndDelivery(ctx, c, d)
}

func (s *roundEndHeldStore) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) (bool, error) {
	if err := s.hold(ctx, c); err != nil {
		return false, err
	}
	return s.Store.RetireDelivery(ctx, c, deliveryID)
}

type roundEndStop int

const (
	stopBeforeTheFinishCommits roundEndStop = iota
	stopBeforeAnyMemberSavesTheEnd
	stopAfterEveryMemberSavedTheEnd
)

const settledAtBootLine = "supervise: the replacement of this update round's pod is finished, and claims of the round have not taken its end; they leave the round with the reasons the round ended with, and nobody is told again"

var goneRoundEndLines = []string{podWentOverLine, podNotThereOverLine}

func (r *podUpdateRig) replacementRows(where string) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(pg.ForConcurrentWorker(r.ctx), `select count(*) from pod_replacements where `+where).Scan(&n); err != nil {
		r.t.Fatalf("count the rows of pod replacements where %s: %v", where, err)
	}
	return n
}

func replacedThenStopped(t *testing.T, stop roundEndStop) (*podUpdateRig, int) {
	t.Helper()
	held := newRoundEndHeldStore()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
		held.Store = st
		return held
	}}, onRecord(readyWorker(claim.RoleImplementer)), onRecord(readyWorker(claim.RoleTester)))
	rig.s.podUpdateBootMu.Lock()
	rig.s.podUpdateRestated = map[string]string{podUpdateRound: roundEndRestated}
	rig.s.podUpdateBootMu.Unlock()
	rig.signal(claim.RoleTester)
	rig.settleAll()
	var lift func()
	switch stop {
	case stopBeforeTheFinishCommits:
		lift = rig.refuseReplacementFinish()
	case stopBeforeAnyMemberSavesTheEnd:
		held.armed.Store(true)
	}
	rig.clockAt(podUpdateBound)
	rig.awaitReplacement(1, "at the bound, with the implementer unanswered")

	switch stop {
	case stopBeforeTheFinishCommits:
		if rows := rig.replacementRows(`record->'finished' is null`); rows != 1 {
			t.Fatalf("before the stop the store holds %d standing records, want the round's one: the finish has not committed", rows)
		}
	case stopBeforeAnyMemberSavesTheEnd:
		testwait.Eventually(t, "each member to reach its save of the round's end", func() bool { return held.holding() == 2 })
	case stopAfterEveryMemberSavedTheEnd:
		testwait.Eventually(t, "each member to save the round's end", func() bool { return !recordsRound(rig.snapshot(), podUpdateRound) })
	}
	if stop != stopAfterEveryMemberSavedTheEnd {
		for _, c := range rig.snapshot() {
			if c.UpdateRound != podUpdateRound {
				t.Fatalf("before the stop the store holds %s in round %q, want every member still in %s: no member saved the round's end", c.Token, c.UpdateRound, podUpdateRound)
			}
		}
	}

	close(held.stopped)
	next := rig.restart()
	next.s.log = rig.log
	from := len(rig.logs.String())
	if lift != nil {
		lift()
	}
	next.podGone()
	next.rt.ScriptSuspendedOver(podUpdatePod)
	testwait.Eventually(t, "the boot to leave no stored claim in the round", func() bool {
		next.tick()
		return !recordsRound(next.snapshot(), podUpdateRound)
	})
	for range roundSweeps {
		next.tick()
	}
	return next, from
}

func (r *podUpdateRig) bootLines(from int, lines ...string) []map[string]any {
	r.t.Helper()
	var found []map[string]any
	for _, line := range lines {
		for _, fields := range loggedLines(r.t, r.logs.String()[from:], line) {
			if fields["msg"] == line && fields["round"] == podUpdateRound {
				found = append(found, fields)
			}
		}
	}
	return found
}

func (r *podUpdateRig) wantNoRoundLeft() {
	r.t.Helper()
	if recordsRound(r.snapshot(), podUpdateRound) {
		r.t.Errorf("(c) a stored claim holds the round %s after the boot", podUpdateRound)
	}
	if rows := r.replacementRows(`true`); rows != 0 {
		r.t.Errorf("(d) the store holds %d rows of pod replacements once no claim holds the round, want none", rows)
	}
}

func TestARoundsReplacementEndsItOnceWithItsRestatedReasonsAcrossARestart(t *testing.T) {
	t.Parallel()

	t.Run("a_stop_after_the_finish_commits_and_before_any_member_saves_the_end", func(t *testing.T) {
		t.Parallel()
		next, from := replacedThenStopped(t, stopBeforeAnyMemberSavesTheEnd)
		if gone := next.bootLines(from, goneRoundEndLines...); len(gone) != 0 {
			t.Errorf("(a) the boot ended the round again as a gone pod with %+v, want no second end: the finish decided the round before the stop", gone)
		}
		settled := next.bootLines(from, settledAtBootLine)
		if len(settled) != 1 || settled[0]["reasons"] != roundEndRestated {
			t.Errorf("(b) the boot ended the members' round with %+v, want one line naming the reasons %q, the restated ones with the added reason", settled, roundEndRestated)
		}
		next.wantNoRoundLeft()
	})

	t.Run("control:_a_stop_before_the_finish_commits", func(t *testing.T) {
		t.Parallel()
		next, from := replacedThenStopped(t, stopBeforeTheFinishCommits)
		if gone := next.bootLines(from, goneRoundEndLines...); len(gone) != 0 {
			t.Errorf("the boot ended the round as a gone pod with %+v, want it ended once, by the finish of its standing record", gone)
		}
		next.wantNoRoundLeft()
	})

	t.Run("control:_a_stop_after_every_member_saved_the_end", func(t *testing.T) {
		t.Parallel()
		next, from := replacedThenStopped(t, stopAfterEveryMemberSavedTheEnd)
		if ends := next.bootLines(from, append([]string{settledAtBootLine}, goneRoundEndLines...)...); len(ends) != 0 {
			t.Errorf("the boot ended the round again with %+v, want nothing more: every member had saved its end", ends)
		}
		next.wantNoRoundLeft()
	})
}

const roundEndToLateMembersLine = "supervise: the replacement of this update round's pod is finished and the round is over, and claims of the round saved it after its end; each is sent the end again"

func TestARoundsFinishedRecordIsForgottenAtTheFirstSweepAfterItsMembersLeftTheRound(t *testing.T) {
	t.Parallel()
	held, release := make(chan struct{}), make(chan struct{})
	var holding atomic.Bool
	var let sync.Once
	letGo := func() { let.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{beforeDecision: func(token claim.Token, ev supervise.Event) {
		open, ok := ev.(supervise.PodUpdateOpen)
		if !ok || open.Restate || open.Round != podUpdateRound || !strings.HasSuffix(string(token), "-"+string(claim.RoleTester)) || !holding.CompareAndSwap(false, true) {
			return
		}
		close(held)
		<-release
	}}, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	testwait.Receive(t, "the tester's open of the round to wait before its decision", held)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.clockAt(podUpdateBound)
	rig.awaitReplacement(1, "at the bound, with the tester's open of the round not yet decided")
	letGo()
	rig.settleAll()
	var late []string
	for _, c := range rig.snapshot() {
		if c.UpdateRound == podUpdateRound {
			late = append(late, string(c.Role))
		}
	}
	if len(late) != 1 || late[0] != string(claim.RoleTester) {
		t.Fatalf("once the tester decided its open of the round after the replacement read the claims, the members that record the round are %v, want the tester alone: the tester did not join the round late", late)
	}
	if kept := rig.replacementRows(`record->'finished' is not null`); kept != 1 {
		t.Errorf("once the round's pod is replaced and before the next sweep, the store holds %d finished records, want the round's one: the finish keeps it until a sweep reads that no claim holds the round", kept)
	}

	rig.tick()
	rig.settleAll()
	for _, c := range rig.snapshot() {
		if c.UpdateRound == podUpdateRound {
			t.Errorf("after the first sweep since the round's pod was replaced, the %s still records the round, want every member out of it: a member that saved the round after its end is sent the end again", c.Role)
		}
	}
	rig.tick()
	rig.settleAll()
	if rows := rig.replacementRows(`true`); rows != 0 {
		t.Errorf("after the second sweep since the replacement, the store holds %d rows of pod replacements, want none: a running daemon forgets the finished record once no claim holds the round", rows)
	}
	if ended, messages := loggedLines(t, rig.logs.String(), podUpdateReplacedLine), rig.messages(); len(ended) != 1 || len(messages) != 0 {
		t.Errorf("the round's end was logged %d time(s) and the issue was written on %d time(s), want one end of the round and nothing written", len(ended), len(messages))
	}
	sent := 0
	for _, fields := range loggedLines(t, rig.logs.String(), roundEndToLateMembersLine) {
		claims, _ := fields["claims"].([]any)
		for _, c := range claims {
			if fields["msg"] == roundEndToLateMembersLine && strings.HasPrefix(fmt.Sprint(c), string(claim.RoleTester)+" ") {
				sent++
			}
		}
	}
	if sent < 1 {
		t.Errorf("the sweeps after the replacement logged the end of the round for late members naming the tester %d times, want at least once: the tester saved the round after its end", sent)
	}
	t.Logf("after the replacement, the sweeps sent the tester the round's end %d more time(s)", sent)
}

func TestANewRoundOfTheIssueRunsBesideAnEarlierRoundsFinishedRecord(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	const earlier, earlierPod = "earlier-round", "pod-replaced-earlier"
	if err := rig.st.RecordPodReplacement(rig.ctx, podUpdateProject, store.PodReplacement{Operation: earlier, Issue: podUpdateIssue,
		PodUID: earlierPod, Act: runtime.PodAct(earlierPod),
		Record: []byte(`{"round": "pod:` + earlierPod + `", "reasons": "` + podUpdateDrift + `"}`)}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`update pod_replacements set record = record || jsonb_build_object('finished', now()) where operation = '` + earlier + `'`,
		`create function keep_finished_rows() returns trigger language plpgsql as $$
			begin
				if old.record ? 'finished' then
					raise exception 'this test keeps every finished row';
				end if;
				return old;
			end $$`,
		`create trigger keep_finished_rows before delete on pod_replacements for each row execute function keep_finished_rows()`,
	} {
		if _, err := rig.pool.Exec(rig.ctx, statement); err != nil {
			t.Fatalf("set up the earlier round's finished record: %v", err)
		}
	}
	var before string
	if err := rig.pool.QueryRow(rig.ctx, `select record::text from pod_replacements where operation = $1`, earlier).Scan(&before); err != nil {
		t.Fatal(err)
	}

	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.clockAt(podUpdateBound)
	calls := rig.awaitReplacement(1, "at the bound, beside the earlier round's finished record")
	rig.settleAll()
	rig.tick()
	for range roundSweeps {
		rig.tick()
	}

	if len(calls) != 1 || podOf(calls[0].Pod.Locator) != podUpdatePod {
		t.Errorf("the sweeps replaced %+v, want the new round's pod %s once", calls, podUpdatePod)
	}
	var after string
	if err := rig.pool.QueryRow(rig.ctx, `select record::text from pod_replacements where operation = $1`, earlier).Scan(&after); err != nil || after != before {
		t.Errorf("the earlier round's record reads %q (%v) after the new round, want it as it was, %q: no finish or end of the new round takes it", after, err, before)
	}
	if standing := rig.replacementRows(`record->'finished' is null`); standing != 0 {
		t.Errorf("the store holds %d records that stand after the new round ended, want none", standing)
	}
	if ends := rig.bootLines(0, append([]string{settledAtBootLine}, goneRoundEndLines...)...); len(ends) != 0 {
		t.Errorf("a sweep ended the new round again: %+v", ends)
	}
}
