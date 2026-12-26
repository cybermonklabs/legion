package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestPodReplacementPreparationSurvivesDeletionOfItsNoticeRecord(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.deliveredInATurn(worker, "outbox:42", "push work 2")
	rig.clockAt(podUpdateBound)
	rig.awaitReplacement(1, "at the bound")
	rig.awaitClaim(worker, "the successful replacement to finish its round", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	standing, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(standing) != 0 {
		t.Fatalf("successful replacement left notice records %+v, %v; want none", standing, err)
	}
	next := rig.restart()
	next.rt.ScriptSuspendedOver(podUpdatePod)
	next.s.reconcilePodReplacementHolds(next.ctx, next.snapshot())
	next.dyingTurnEnds(worker, "outbox:42")
	if p := next.claimOf(worker).Pending; p == nil || p.ID != "outbox:42" || p.ConfirmedAt.IsZero() {
		t.Fatalf("restart after notice deletion lost the task: %+v", p)
	}
	next.wantRelaunchedWith(worker, "push work 2")
}

var errPreparationAck = errors.New("the preparation write's acknowledgement was lost")

type preparationAckStore struct {
	supervise.Store
	mu                          sync.Mutex
	prepare, release, committed bool
}

func (s *preparationAckStore) HoldPodReplacement(ctx context.Context, token claim.Token, round string, opened time.Time, hold supervise.PodReplacementHold) (bool, error) {
	s.mu.Lock()
	fail := s.prepare && strings.HasSuffix(string(token), "-tester")
	if fail {
		s.prepare = false
	}
	s.mu.Unlock()
	if fail && !s.committed {
		return false, errPreparationAck
	}
	held, err := s.Store.HoldPodReplacement(ctx, token, round, opened, hold)
	if err == nil && fail {
		return false, errPreparationAck
	}
	return held, err
}

func (s *preparationAckStore) ReleasePodReplacement(ctx context.Context, token claim.Token, hold supervise.PodReplacementHold) error {
	s.mu.Lock()
	fail := s.release
	s.release = false
	s.mu.Unlock()
	if fail && !s.committed {
		return errPreparationAck
	}
	err := s.Store.ReleasePodReplacement(ctx, token, hold)
	if err == nil && fail {
		return errPreparationAck
	}
	return err
}

func TestPodReplacementPartialPreparationReleasesTheAttemptWithAnUnknownAcknowledgement(t *testing.T) {
	t.Parallel()
	for _, committed := range []bool{false, true} {
		name := "not committed"
		if committed {
			name = "committed acknowledgement lost"
		}
		t.Run(name, func(t *testing.T) {
			fault := &preparationAckStore{prepare: true, committed: committed}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
				fault.Store = st
				return fault
			}}, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.drifts(podUpdateDrift)
			rig.tick()
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				rig.awaitRound(role, podUpdateRound)
			}
			group := []supervise.Claim{rig.claimOf(claim.RoleImplementer), rig.claimOf(claim.RoleTester)}
			err := rig.s.holdRoundMembers(rig.ctx, podUpdateRound, "replacement-1", group)
			if !errors.Is(err, errReplacementNotDue) || !errors.Is(err, errPreparationAck) {
				t.Fatalf("partial preparation returned %v, want suspension refused", err)
			}
			rig.settleAll()
			for _, c := range rig.snapshot() {
				if c.PodReplacement != (supervise.PodReplacementHold{}) {
					t.Fatalf("partial preparation stranded %s's durable hold: %+v", c.Role, c.PodReplacement)
				}
			}
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				rig.deliveredInATurn(role, "outbox:"+string(role), "continue "+string(role))
			}
		})
	}
}

func TestPodReplacementRefusalsNameTheClaim(t *testing.T) {
	t.Parallel()
	t.Run("no machine", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleTester))
		missing := roundMember(t, claim.RoleImplementer, podUpdatePod)
		err := rig.s.holdRoundMembers(rig.ctx, podUpdateRound, "replacement-1", []supervise.Claim{missing})
		want := string(missing.Role) + " " + string(missing.Token)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal = %v, want claim %s", err, want)
		}
	})
	t.Run("hold refused", func(t *testing.T) {
		fault := &preparationAckStore{prepare: true}
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
			fault.Store = st
			return fault
		}}, readyWorker(claim.RoleTester))
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitRound(claim.RoleTester, podUpdateRound)
		current := rig.claimOf(claim.RoleTester)
		err := rig.s.holdRoundMembers(rig.ctx, podUpdateRound, "replacement-1", []supervise.Claim{current})
		want := string(current.Role) + " " + string(current.Token)
		if !errors.Is(err, errPreparationAck) || !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal = %v, want claim %s and the failed hold", err, want)
		}
	})
	t.Run("machine deciding", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleTester))
		current := rig.claimOf(claim.RoleTester)
		release := rig.holdInDecision(claim.RoleTester)
		defer release()
		clock, err := rig.s.clockWithHoldsNow(rig.ctx, current.Issue, []supervise.Claim{current})
		if err != nil {
			t.Fatalf("read the round's clock: %v", err)
		}
		err = issuePodKept([]supervise.Claim{current}, podUpdateRound, clock)
		want := string(current.Role) + " " + string(current.Token)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal = %v, want claim %s", err, want)
		}
	})
}

func TestPodReplacementReleaseAcknowledgementPrecedesRetirementAndCanBeRecovered(t *testing.T) {
	t.Parallel()
	for _, committed := range []bool{false, true} {
		name := "not committed"
		if committed {
			name = "committed acknowledgement lost"
		}
		t.Run(name, func(t *testing.T) {
			fault := &preparationAckStore{release: true, committed: committed}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
				fault.Store = st
				return fault
			}}, readyWorker(claim.RoleImplementer))
			worker := claim.RoleImplementer
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitRound(worker, podUpdateRound)
			rig.deliveredInATurn(worker, "outbox:42", "push work 2")
			group := []supervise.Claim{rig.claimOf(worker)}
			if err := rig.s.holdRoundMembers(rig.ctx, podUpdateRound, "replacement-1", group); err != nil {
				t.Fatal(err)
			}
			hold := rig.claimOf(worker).PodReplacement
			rig.dyingTurnEnds(worker, "outbox:42")
			if err := rig.s.releasePodReplacementHold(rig.ctx, rig.tokens[worker], hold); !errors.Is(err, errPreparationAck) {
				t.Fatalf("release = %v, want lost acknowledgement", err)
			}
			rig.settleAll()
			rig.wantHeld(worker, "outbox:42", rig.workers[worker])
			rig.s.reconcilePodReplacementHolds(rig.ctx, rig.snapshot())
			rig.awaitClaim(worker, "the acknowledged recovery to settle the finished turn", func(c supervise.Claim) bool { return c.Pending == nil })
			if c, found, err := rig.st.ReadClaim(rig.ctx, rig.tokens[worker]); err != nil || !found || c.PodReplacement != (supervise.PodReplacementHold{}) {
				t.Fatalf("recovery left the durable preparation %+v, found=%v, %v", c.PodReplacement, found, err)
			}
		})
	}
}

func TestARecoveredReplacementReadsItsRecordedSandboxBeforeTellingTheArchitect(t *testing.T) {
	t.Parallel()
	rig := openTaskRound(t)
	c := rig.claimOf(taskRoundRole)
	held, err := roundRecordOf(podUpdateIssue, podUpdateKeyedPod, workspaceRead{
		round: c.UpdateRound, sandbox: c.UpdateSandbox, at: podUpdateStart, work: roundUnpushed,
	}, roundBreakingDrift)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.st.RecordPodReplacement(rig.ctx, podUpdateProject, held, false); err != nil {
		t.Fatal(err)
	}
	rig.s.runtime = &perPodReadsRuntime{Runtime: rig.rt, task: keyedSandboxOf(t), namedActs: true}
	if _, err := rig.s.finishReplacements(rig.ctx, rig.snapshot()); err != nil {
		t.Fatal(err)
	}
	rig.settleAll()
	if notices := rig.architectNotices(record.WorkspaceTakenNotice); len(notices) != 0 {
		t.Errorf("recovery told the architect the replacement took the task pod although that pod is still running: %+v", notices)
	}
	if got := rig.claimOf(taskRoundRole).UpdateRound; got != c.UpdateRound {
		t.Errorf("recovery left round %q; want %q to decide again over its still-running pod", got, c.UpdateRound)
	}
	if got := rig.replacementRecords(); got != 0 {
		t.Errorf("recovery left %d replacement records; want the unmade act forgotten", got)
	}
}
