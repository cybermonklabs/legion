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
		{name: "answered before the ask reached it", claim: member(supervise.StateReady, func(c *supervise.Claim) {
			c.UpdateSignalledAt = &answeredAt
		}), want: inBoth},
		{name: "answered before the ask reached it, and is not ready to be asked", claim: member(supervise.StateLaunching, func(c *supervise.Claim) {
			c.UpdateSignalledAt = &answeredAt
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

func TestPodUpdateAnAnswerOfAClaimWithNoMachineCountsWithNoAsk(t *testing.T) {
	t.Parallel()
	const implementer, tester = claim.RoleImplementer, claim.RoleTester
	rig := newPodUpdateRig(t, readyWorker(implementer))
	clock := roundClock{now: podUpdateStart.Add(time.Minute), grace: podUpdateGrace}
	unasked := roundMember(t, tester, podUpdatePod)
	unasked.State, unasked.UpdateTaskedAt = supervise.StateReady, nil
	if waiting := waitingClaims([]supervise.Claim{unasked}, podUpdateRound, clock); len(waiting) != 1 {
		t.Fatalf("over an answer that no ask came before, the round waits for %d claims, want the one still to be asked", len(waiting))
	}
	read, _ := rig.s.roundGroup([]supervise.Claim{unasked})
	if waiting := waitingClaims(read, podUpdateRound, clock); len(waiting) != 0 {
		t.Errorf("the round waits for %v, a claim this daemon has no machine for and so never asks; want its answer to count", namesOf(waiting))
	}
}
