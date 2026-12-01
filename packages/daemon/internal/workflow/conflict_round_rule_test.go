package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ruledEngineAt is mergingEngineAt under rule (Config.SlotRule): the engine of the conflict tests,
// its clock at now.
func ruledEngineAt(rule record.SlotRule, now time.Time) *Engine {
	return New(record.NewStore(), Config{
		Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		ProductionCheckRole: claim.RoleTester, Clock: func() time.Time { return now }, SlotRule: rule,
	}, nil)
}

// ruledWorkBackEngine is workBackEngine under rule (Config.SlotRule).
func ruledWorkBackEngine(rule record.SlotRule, reviewRoundCap int, hooks ...Hook) *Engine {
	engine := workBackEngine(reviewRoundCap, hooks...)
	cfg := engine.cfg
	cfg.SlotRule = rule
	return New(engine.store, cfg, engine.log)
}

// namedRule is the slot rule a test of this package names: main, the daemon's own (record.MainRule),
// or one of the rules three releases of the daemon ran, as values of the test's own built on
// record.MainRule: legion-v20.42.5 moves a conflicting head back to implementing
// (record.ConflictMovesBack); legion-v19.57.3 keeps a started issue's slot in every phase of the
// workflow until the merger's ready mark, gives no slot back for a wait on another issue and moves
// a conflicting head back by red checks (record.ConflictChecksRed); and legion-v22.14.1 asks the
// implementer to merge the base forward in every phase (record.ConflictImplementerMergesForward).
// Each release came before the line's band by priority, the wait that stops a started parent's
// phase and the acceptance an open child holds, R10's start of a P0 outside the cap, the retro
// after a close and the conflict deferred for the round, so each of those rules makes none of
// those choices.
func namedRule(t *testing.T, name string) record.SlotRule {
	t.Helper()
	rule := record.MainRule
	rule.KeepsSlotIn = slices.Clone(record.MainRule.KeepsSlotIn)
	if name == rule.Name {
		return rule
	}
	rule.Name = name
	switch name {
	case "legion-v20.42.5":
		rule.Commit, rule.Conflict = "958173da0ea4cd03290a1964edf9eb92e6685200", record.ConflictMovesBack
	case "legion-v19.57.3":
		rule.Commit, rule.Conflict, rule.ReleaseAtReady = "9542c6fbbecd184ccee73523ab3defa39d6cf23a", record.ConflictChecksRed, true
		rule.KeepsSlotIn = []phase.Phase{phase.Admitted, phase.AwaitingPerson, phase.Planning, phase.Implementing, phase.Testing,
			phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging, phase.Held}
		rule.LinkWaitGivesBack, rule.ChildrenWaitGivesBack = false, false
	case "legion-v22.14.1":
		rule.Commit, rule.Conflict = "bafd3618eb58722419c77f34174c1b77525c891b", record.ConflictImplementerMergesForward
	default:
		t.Fatalf("no slot rule is named %q", name)
	}
	rule.PriorityFirst, rule.WaitStopsPhase, rule.OpenChildHoldsAcceptance = false, false, false
	rule.StartsNow, rule.RetroAfterClose, rule.ConflictDefersForRound = false, false, false
	return rule
}

// The slot rules of the recorded windows came from releases before cybermonklabs/legion#6233
// (record.SlotRule.ConflictDefersForRound off), which acted on a confirmed conflict in testing and
// reviewing as in any phase before the review: on a base whose ruleset requires a current head, the
// conflict needs the merge there, so legion-v20.42.5 moves the issue back to implementing by its
// trigger, legion-v19.57.3 by red checks, and legion-v22.14.1 keeps the phase and asks the
// implementer to merge the base forward, holding the worker of the phase. Under the daemon's own
// rule the same conflict leaves the tester's and the reviewer's round to go on at the head: nothing
// is asked and nothing moves (classify.ConflictDefersForRound). It fails for a build that lets
// main's deferral reach a recorded rule (classify.ConflictNeedsMergeUnder reading no rule).
func TestARecordedRuleActsOnAConflictInTheRound(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"legion-v20.42.5", "legion-v19.57.3", "legion-v22.14.1", "main"} {
		rule := namedRule(t, name)
		for _, at := range []phase.Phase{phase.Testing, phase.Reviewing} {
			t.Run(name+"/"+string(at), func(t *testing.T) {
				t.Parallel()
				pool := seedConflictIssue(t, at, PhaseStatus(at), settledGreen("lint"))
				applyRefusingNothing(t, pool, ruledEngineAt(rule, firstConflictRead), conflictingRead(requiresCurrent))
				applyRefusingNothing(t, pool, ruledEngineAt(rule, firstConflictRead.Add(conflictConfirmWait)), conflictingRead(requiresCurrent))
				if held := recordedPR(t, pool, "LEGION-208").ConflictingHead; held != conflictHead {
					t.Fatalf("the record holds %q conflicting, want the confirmed conflict at %s", held, conflictHead)
				}
				switch name {
				case "legion-v20.42.5", "legion-v19.57.3":
					if got := issuePhase(t, pool); got != phase.Implementing {
						t.Fatalf("under %s the confirmed conflict in %s left the issue in %s, want it moved back to implementing", name, at, got)
					}
					if messages := mergeForwardMessages(t, pool); len(messages) != 0 {
						t.Fatalf("under %s merge-forward messages %+v, want none: the rule's conflicting head moves back", name, messages)
					}
				case "legion-v22.14.1":
					askedOnce(t, pool, at, PhaseStatus(at), record.ConflictRequiresCurrent, RoleFor(at))
				default:
					if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked != nil {
						t.Fatalf("under main the record's merge forward = %+v, want none asked in %s", asked, at)
					}
					assertNothingActed(t, pool, at)
				}
			})
		}
	}
}

// An ask of the implementer that stands at a conflicting head when the issue moves into reviewing
// is withdrawn there under the daemon's own rule, which defers the conflict for the round
// (workflow's mergeForwardOnEntry, withdrawUnowed): the record keeps the ask marked withdrawn and
// the reviewer is held by nothing. Under legion-v22.14.1, whose release came before
// cybermonklabs/legion#6233, the ask stands into reviewing as into any phase where the implementer
// still owes it, and the reviewer the move starts is told to hold while the merge runs. The ask is
// the tester's round's (legacyRoundAsk), and the tester's pass naming no head moves the issue into
// reviewing. It fails for a build whose withdrawal on entry reads no rule.
func TestARecordedRuleKeepsTheImplementersAskIntoTheRound(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"legion-v22.14.1", "main"} {
		rule := namedRule(t, name)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
			confirmsConflict(t, pool, requiresCurrent)
			legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictRequiresCurrent)
			result := applyFacts(t, pool, ruledEngineAt(rule, firstConflictRead.Add(4*time.Minute)))("naming no head", intake.HandoffComplete{
				Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: "tester-claim", Summary: "tested", Verdict: "pass",
				HandoffRecord: "handoff-1", HandoffVersion: 1})
			if result.Refusal != nil {
				t.Fatalf("the tester's completion naming no head was refused %+v, want it recorded", result.Refusal)
			}
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after the tester's pass the issue is in %s, want reviewing", got)
			}
			mf := recordedPR(t, pool, "LEGION-208").MergeForward
			if mf == nil || mf.Asked() != claim.RoleImplementer || mf.Landed != "" {
				t.Fatalf("the record's merge forward = %+v, want the tester's round's ask of the implementer, not landed", mf)
			}
			held := false
			for _, message := range mergeForwardMessages(t, pool) {
				if message.Role == claim.RoleReviewer && message.Step == record.MergeForwardHold {
					held = true
				}
			}
			if rule.ConflictDefersForRound {
				if !mf.Withdrawn || held {
					t.Fatalf("under main the ask is withdrawn %t and the reviewer held %t, want the ask withdrawn on the move into reviewing and the reviewer held by nothing",
						mf.Withdrawn, held)
				}
				return
			}
			if mf.Withdrawn || !held {
				t.Fatalf("under %s the ask is withdrawn %t and the reviewer held %t, want the ask standing into reviewing and the reviewer held while the merge runs",
					name, mf.Withdrawn, held)
			}
		})
	}
}

// A recorded rule's release excused a move made at a head the record holds in a confirmed conflict
// (classify.ConflictRound) from the pair's count, its hooks and review_round_cap, whether or not a
// merge forward was asked; the daemon since cybermonklabs/legion#6233 excuses only a move with an
// open ask of a merge forward (workflow's excusedByConflict, openMergeForHead). The record holds
// the conflict confirmed from implementing with no ask (marksConflicting), then the tester fails
// the head and, at it again, the review App requests changes. Under legion-v20.42.5 and
// legion-v19.57.3, whose conflicting head moves back with no ask, the tester's fail counts no pair
// and fires no hook, and the request for changes is a conflict round that posts no cap notice at a
// cap of one. Under main the fail counts its pair and fires the hook, and the round counts toward
// the cap, which tells the architect once. It fails for a build whose exemption reads no rule.
func TestARecordedRuleExcusesAMoveAtAConflictingHead(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"legion-v20.42.5", "legion-v19.57.3", "main"} {
		rule := namedRule(t, name)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := ruledWorkBackEngine(rule, 1, Hook{Name: "work-back", On: HookEventWorkBack, Every: 1,
				Roles: []claim.Role{claim.RoleImplementer}, Prompt: "Read the testing result."})
			seedWorkBackIssue(t, pool, headOne)
			marksConflicting(t, pool, engine, headOne)
			if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != headOne || pr.MergeForward != nil {
				t.Fatalf("the record must hold a confirmed conflict at %s with no merge forward asked: %+v", headOne, pr)
			}
			testerFails(t, pool, engine, "conflicting-head")
			if got := issuePhase(t, pool); got != phase.Implementing {
				t.Fatalf("after the tester's fail the issue is in %s, want implementing", got)
			}
			pairs, prompts := backwardMoves(t, pool)["testing-implementing"], len(hookPrompts(t, pool))
			reviewerRequestsChanges(t, pool, engine, "conflicting-head", headOne)
			if got := issuePhase(t, pool); got != phase.Implementing {
				t.Fatalf("after the request for changes the issue is in %s, want implementing", got)
			}
			conflicts, told := implementerConflictRounds(t, pool), capNotices(t, pool, "pr-blocked")
			if rule.ConflictDefersForRound {
				if pairs != 1 || prompts != 1 || conflicts != 0 || told != 1 {
					t.Fatalf("under main testing-implementing = %d, hook prompts %d, excused rounds %d, pr-blocked notices %d; want 1, 1, 0 and 1",
						pairs, prompts, conflicts, told)
				}
				return
			}
			if pairs != 0 || prompts != 0 || conflicts != 1 || told != 0 {
				t.Fatalf("under %s testing-implementing = %d, hook prompts %d, excused rounds %d, pr-blocked notices %d; want 0, 0, 1 and 0",
					name, pairs, prompts, conflicts, told)
			}
		})
	}
}
