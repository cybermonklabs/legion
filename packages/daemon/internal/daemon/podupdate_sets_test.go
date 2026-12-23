package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type roundMembership int

const (
	inBoth roundMembership = iota + 1
	inNeither
	answeredIt
)

type roundShape struct {
	name  string
	claim supervise.Claim
	want  roundMembership
}

// One predicate gives the claims a pod update round asks and the claims it waits for
// (waitingClaims), so a claim is in both sets or in neither (dispatch://INFRA-4109 R2). A claim
// in the wait set and not in the ask set holds the pod until the round's bound for an answer
// nobody asked for: that is how a claim the daemon suspended held BET-1182's, OSSV-300's and
// OSSV-313's pods to their bounds.
//
// Each row is one shape of claim, with the membership the rule gives it, read at the round's
// clock. The ask side is roundAsks: a claim the round asks,
// or asks once its agent is ready (askRound reads it through unaskedClaims and SaidReady). The
// wait side is the readings that hold the replacement for a claim before the bound:
// waitingClaims and readRoundEnd's holding. Each reading is taken
// over the claim alone, and again beside a worker that answered and records a process in the
// round's pod, so the two group shapes must agree. For a claim that answered, the wait side is
// read once more with the answer cleared, so both sides of that row are compared.
//
// The last check walks supervise.States(). A state
// added to supervise without a row here fails it.
func TestEveryClaimShapeIsInBothRoundSetsOrNeither(t *testing.T) {
	t.Parallel()
	const round = podUpdateRound
	opened := podUpdateStart
	now := opened.Add(time.Minute)
	answeredAt := opened.Add(30 * time.Second)
	token := mustClaimToken(t, podUpdateIssue, claim.RoleImplementer)

	member := func(state supervise.ClaimState, change ...func(*supervise.Claim)) supervise.Claim {
		c := supervise.Claim{Token: token, Project: podUpdateProject, Tree: podUpdateIssue, Issue: podUpdateIssue,
			Role: claim.RoleImplementer, State: state, Session: "ses-implementer",
			UpdateRound: round, UpdateReasons: podUpdateDrift, UpdateOpenedAt: &opened}
		for _, set := range change {
			set(&c)
		}
		return c
	}
	rows := []roundShape{
		{name: "queued", claim: member(supervise.StateQueued), want: inBoth},
		{name: "launching", claim: member(supervise.StateLaunching), want: inBoth},
		{name: "shim_connected", claim: member(supervise.StateShimConnected), want: inBoth},
		{name: "registered", claim: member(supervise.StateRegistered), want: inBoth},
		{name: "ready", claim: member(supervise.StateReady), want: inBoth},
		{name: "working", claim: member(supervise.StateWorking), want: inBoth},
		{name: "idle", claim: member(supervise.StateIdle), want: inBoth},
		{name: "failed", claim: member(supervise.StateFailed), want: inNeither},
		{name: "queued after a launch, its session ended", claim: member(supervise.StateQueued, func(c *supervise.Claim) {
			c.Generation = 1
		}), want: inNeither},
		{name: "queued by the project release's stop", claim: member(supervise.StateQueued, func(c *supervise.Claim) {
			c.Generation, c.ProjectReleaseStopped = 1, true
		}), want: inNeither},
		{name: "no session", claim: member(supervise.StateQueued, func(c *supervise.Claim) { c.Session = "" }), want: inNeither},
		{name: "left the round's pod", claim: member(supervise.StateReady, func(c *supervise.Claim) { c.UpdateLeftRound = round }), want: inNeither},
		{name: "answered", claim: member(supervise.StateReady, func(c *supervise.Claim) {
			c.UpdateTaskedAt, c.UpdateSignalledAt = &opened, &answeredAt
		}), want: answeredIt},
		{name: "records another round", claim: member(supervise.StateReady, func(c *supervise.Claim) {
			c.UpdateRound = supervise.PodRound(podUpdatePreviousPod)
		}), want: inBoth},
		{name: "records no round", claim: member(supervise.StateReady, func(c *supervise.Claim) {
			c.UpdateRound, c.UpdateReasons, c.UpdateOpenedAt = "", "", nil
		}), want: inBoth},
	}

	testerToken := mustClaimToken(t, podUpdateIssue, claim.RoleTester)
	answeredWorker := supervise.Claim{Token: testerToken, Project: podUpdateProject, Tree: podUpdateIssue, Issue: podUpdateIssue,
		Role: claim.RoleTester, State: supervise.StateReady, Session: "ses-tester",
		Locator:     podUpdateLocator(testerToken, podUpdateIssue, podUpdatePod),
		UpdateRound: round, UpdateReasons: podUpdateDrift, UpdateOpenedAt: &opened,
		UpdateTaskedAt: &opened, UpdateSignalledAt: &answeredAt}

	waitsFor := func(t *testing.T, c supervise.Claim, clock roundClock) bool {
		t.Helper()
		var read []bool
		for _, group := range [][]supervise.Claim{{c}, {c, answeredWorker}} {
			named := func(claims []supervise.Claim) bool {
				return slices.ContainsFunc(claims, func(of supervise.Claim) bool { return of.Token == c.Token })
			}
			unanswered, _, _ := readRoundEnd(group, round, clock).holding()
			waiting, holding := named(waitingClaims(group, round, clock)), named(unanswered)
			t.Logf("over %d claims: waitingClaims %t, holding %t", len(group), waiting, holding)
			read = append(read, waiting || holding)
		}
		if read[0] != read[1] {
			t.Errorf("the wait side over the claim alone is %t, and beside an answered worker in the pod %t; want one answer", read[0], read[1])
		}
		return read[0]
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			clock := roundClock{now: now, grace: podUpdateGrace}
			asks, waits := roundAsks(row.claim, round, clock), waitsFor(t, row.claim, clock)
			switch row.want {
			case inBoth:
				if !asks || !waits {
					t.Errorf("asked %t, waited for %t; want the claim in both sets", asks, waits)
				}
			case inNeither:
				if asks || waits {
					t.Errorf("asked %t, waited for %t; want the claim in neither set", asks, waits)
				}
			case answeredIt:
				if !asks || waits {
					t.Errorf("asked %t, waited for %t; want the answered claim asked and not waited for", asks, waits)
				}
				unanswered := row.claim
				unanswered.UpdateSignalledAt = nil
				if !waitsFor(t, unanswered, clock) {
					t.Errorf("with its answer cleared, the claim is not waited for; want it waited for, as the round asks it")
				}
			default:
				t.Fatalf("the row gives no membership")
			}
		})
	}

	for _, state := range supervise.States() {
		if !slices.ContainsFunc(rows, func(row roundShape) bool { return row.claim.State == state && row.claim.Session != "" }) {
			t.Errorf("no row holds a claim with a session in state %s: add a row for the state", state)
		}
	}
}
