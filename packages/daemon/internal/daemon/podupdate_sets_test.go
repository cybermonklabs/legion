package daemon

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	holds podHolds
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
	suspendedBy := func(source supervise.SuspendSource) supervise.Claim {
		return member(supervise.StateSuspended, func(c *supervise.Claim) { c.SuspendedBy = source })
	}
	pauseHold := func(change ...func(*store.PausePodHold)) podHolds {
		hold := store.PausePodHold{ID: 1, Pause: 1, Project: "LEGION", Issue: podUpdateIssue, HeldAt: opened.Add(-time.Hour)}
		for _, set := range change {
			set(&hold)
		}
		return podHolds{hold}
	}
	resumed := func(hold *store.PausePodHold) {
		hold.EndedAt, hold.End = opened.Add(-time.Minute), store.PausePodHoldResumed
	}
	letOutBeforeTheOpening := func(hold *store.PausePodHold) {
		hold.LetOut = hold.EndedAt
	}
	owingTheClaim := func(hold *store.PausePodHold) {
		hold.Owed = []claim.Role{claim.RoleImplementer}
	}

	rows := []roundShape{
		{name: "queued", claim: member(supervise.StateQueued), want: inBoth},
		{name: "launch_uncertain", claim: member(supervise.StateLaunchUncertain), want: inBoth},
		{name: "launching", claim: member(supervise.StateLaunching), want: inBoth},
		{name: "shim_connected", claim: member(supervise.StateShimConnected), want: inBoth},
		{name: "registered", claim: member(supervise.StateRegistered), want: inBoth},
		{name: "ready", claim: member(supervise.StateReady), want: inBoth},
		{name: "working", claim: member(supervise.StateWorking), want: inBoth},
		{name: "idle", claim: member(supervise.StateIdle), want: inBoth},
		{name: "failed", claim: member(supervise.StateFailed), want: inNeither},
		{name: "retired", claim: member(supervise.StateRetired), want: inNeither},
		{name: "suspended by operator", claim: suspendedBy(supervise.SuspendedByOperator), want: inBoth},
		{name: "suspended by controller", claim: suspendedBy(supervise.SuspendedByController), want: inBoth},
		{name: "suspended by daemon", claim: suspendedBy(supervise.SuspendedByDaemon), want: inNeither},
		{name: "suspended by exit", claim: suspendedBy(supervise.SuspendedByExit), want: inNeither},
		{name: "suspended by released", claim: suspendedBy(supervise.SuspendedByReleased), want: inNeither},
		{name: "suspended by unknown", claim: suspendedBy(supervise.SuspendedByUnknown), want: inNeither},
		{name: "suspended by project_release", claim: suspendedBy(supervise.SuspendedByProjectRelease), want: inNeither},
		{name: "suspended by released under a pause hold that stands", claim: suspendedBy(supervise.SuspendedByReleased),
			holds: pauseHold(owingTheClaim), want: inBoth},
		{name: "suspended by released under an ended pause hold that still owes its role a launch", claim: suspendedBy(supervise.SuspendedByReleased),
			holds: pauseHold(resumed, owingTheClaim), want: inBoth},
		{name: "suspended by released under an ended pause hold that still owes its role a launch let out before the round opened",
			claim: suspendedBy(supervise.SuspendedByReleased), holds: pauseHold(resumed, letOutBeforeTheOpening, owingTheClaim), want: inBoth},
		{name: "suspended by released under an ended pause hold that owes its role nothing", claim: suspendedBy(supervise.SuspendedByReleased),
			holds: pauseHold(resumed), want: inNeither},
		{name: "suspended by released under a pause hold its pod's deletion ended", claim: suspendedBy(supervise.SuspendedByReleased),
			holds: pauseHold(func(hold *store.PausePodHold) {
				hold.EndedAt, hold.End, hold.LetOut = opened.Add(-time.Minute), store.PausePodHoldDeleted, opened.Add(-time.Minute)
			}, owingTheClaim), want: inNeither},
		{name: "suspended by daemon under a pause hold that stands", claim: suspendedBy(supervise.SuspendedByDaemon),
			holds: pauseHold(owingTheClaim), want: inNeither},
		{name: "suspended by project_release under a pause hold that stands", claim: suspendedBy(supervise.SuspendedByProjectRelease),
			holds: pauseHold(owingTheClaim), want: inNeither},
		{name: "an operator suspension held over a running turn", claim: member(supervise.StateWorking, func(c *supervise.Claim) {
			c.SuspensionHeld, c.SuspensionHeldBy = true, supervise.SuspendedByOperator
		}), want: inBoth},
		{name: "a daemon suspension held over a running turn", claim: member(supervise.StateWorking, func(c *supervise.Claim) {
			c.SuspensionHeld, c.SuspensionHeldBy = true, supervise.SuspendedByDaemon
		}), want: inBoth},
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
			waiting, held, holding := named(waitingClaims(group, round, clock)), named(heldClaims(group, round, clock)), named(unanswered)
			t.Logf("over %d claims: waitingClaims %t, heldClaims %t, holding %t", len(group), waiting, held, holding)
			read = append(read, waiting || held || holding)
		}
		if read[0] != read[1] {
			t.Errorf("the wait side over the claim alone is %t, and beside an answered worker in the pod %t; want one answer", read[0], read[1])
		}
		return read[0]
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			clock := roundClock{now: now, grace: podUpdateGrace, holds: row.holds}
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
	for _, source := range supervise.SuspendSources() {
		if !slices.ContainsFunc(rows, func(row roundShape) bool {
			return row.claim.State == supervise.StateSuspended && row.claim.SuspendedBy == source
		}) {
			t.Errorf("no row holds a claim suspended by %s: add a row for the source", source)
		}
	}
}

type owedLaunchState struct {
	state               supervise.ClaimState
	by                  supervise.SuspendSource
	bare, located       bool
	sets, answeredAsked bool
}

func TestEveryClaimShapeOfARoleThePauseOwesALaunchIsReadByOneRule(t *testing.T) {
	t.Parallel()
	const round = podUpdateRound
	opened := podUpdateStart
	now := opened.Add(time.Minute)
	answeredAt := opened.Add(30 * time.Second)
	token := mustClaimToken(t, podUpdateIssue, claim.RoleImplementer)
	clock := roundClock{now: now, grace: podUpdateGrace, holds: podHolds{{
		ID: 1, Pause: 1, Project: "LEGION", Issue: podUpdateIssue, HeldAt: opened.Add(-time.Hour),
		EndedAt: opened.Add(-time.Minute), End: store.PausePodHoldResumed, Owed: []claim.Role{claim.RoleImplementer},
	}}}
	tester := supervise.Claim{Token: mustClaimToken(t, podUpdateIssue, claim.RoleTester), Project: podUpdateProject,
		Tree: podUpdateIssue, Issue: podUpdateIssue, Role: claim.RoleTester, State: supervise.StateSuspended,
		SuspendedBy: supervise.SuspendedByDaemon, Session: "ses-tester", UpdateRound: round, UpdateReasons: podUpdateDrift,
		UpdateOpenedAt: &opened, UpdateTaskedAt: &opened, UpdateSignalledAt: &answeredAt}

	rows := []owedLaunchState{
		{state: supervise.StateQueued, bare: true, sets: true, answeredAsked: true},
		{state: supervise.StateLaunchUncertain, bare: true, sets: true, answeredAsked: true},
		{state: supervise.StateLaunching, bare: true, sets: true, answeredAsked: true},
		{state: supervise.StateShimConnected, bare: true, sets: true, answeredAsked: true},
		{state: supervise.StateRegistered, bare: true, sets: true, answeredAsked: true},
		{state: supervise.StateReady, bare: true, sets: true, answeredAsked: true},
		{state: supervise.StateWorking, bare: true, sets: true, answeredAsked: true},
		{state: supervise.StateIdle, bare: true, sets: true, answeredAsked: true},
		{state: supervise.StateSuspended, by: supervise.SuspendedByReleased, bare: true, located: true, sets: true},
		{state: supervise.StateSuspended, by: supervise.SuspendedByDaemon},
		{state: supervise.StateSuspended, by: supervise.SuspendedByExit},
		{state: supervise.StateSuspended, by: supervise.SuspendedByUnknown},
		{state: supervise.StateSuspended, by: supervise.SuspendedByProjectRelease},
		{state: supervise.StateSuspended, by: supervise.SuspendedByOperator, sets: true, answeredAsked: true},
		{state: supervise.StateSuspended, by: supervise.SuspendedByController, sets: true, answeredAsked: true},
		{state: supervise.StateFailed},
		{state: supervise.StateRetired},
	}

	keepsForThePause := func(ends bool, why string) bool {
		return !ends && strings.Contains(why, "owes the implementer "+string(token)+" a launch")
	}
	isClaim := func(of supervise.Claim) bool { return of.Token == token }
	for _, row := range rows {
		for _, located := range []bool{false, true} {
			for _, session := range []bool{true, false} {
				for _, answered := range []bool{false, true} {
					c := supervise.Claim{Token: token, Project: podUpdateProject, Tree: podUpdateIssue, Issue: podUpdateIssue,
						Role: claim.RoleImplementer, State: row.state, SuspendedBy: row.by,
						UpdateRound: round, UpdateReasons: podUpdateDrift, UpdateOpenedAt: &opened}
					shape := []string{string(row.state), "no locator", "no session", "unanswered"}
					if row.by != "" {
						shape[0] += " by " + string(row.by)
					}
					if located {
						c.Locator = podUpdateLocator(token, podUpdateIssue, podUpdatePod)
						shape[1] = "a locator"
					}
					if session {
						c.Session = "ses-implementer"
						shape[2] = "a session"
					}
					if answered {
						c.UpdateTaskedAt, c.UpdateSignalledAt = &opened, &answeredAt
						shape[3] = "answered"
					}
					t.Run(strings.Join(shape, ", "), func(t *testing.T) {
						group := []supervise.Claim{c, tester}
						keep := row.bare
						if located {
							keep = row.located
						}
						keep = keep && !answered
						if got := keepsForThePause(roundPodEnds(group, round, clock)); got != keep {
							t.Errorf("the sweep's reading keeps the pod for the claim's owed launch: %t, want %t", got, keep)
						}
						if got := keepsForThePause(launchRoundPodEnds(group, c, round, clock)); got != keep {
							t.Errorf("the reading at the claim's own launch keeps the pod for its owed launch: %t, want %t", got, keep)
						}
						wantAsks, wantWaits := session && row.sets, session && row.sets
						if answered {
							wantAsks, wantWaits = session && row.answeredAsked, false
						}
						if got := roundAsks(c, round, clock); got != wantAsks {
							t.Errorf("the round asks the claim: %t, want %t", got, wantAsks)
						}
						if got := slices.ContainsFunc(waitingClaims(group, round, clock), isClaim); got != wantWaits {
							t.Errorf("the round waits for the claim: %t, want %t", got, wantWaits)
						}
						unanswered, _, _ := readRoundEnd(group, round, clock).holding()
						if got, want := slices.ContainsFunc(unanswered, isClaim), wantWaits || keep; got != want {
							t.Errorf("the round's end holds the replacement through a process for the claim: %t, want %t", got, want)
						}
					})
				}
			}
		}
	}

	for _, state := range supervise.States() {
		if !slices.ContainsFunc(rows, func(row owedLaunchState) bool { return row.state == state }) {
			t.Errorf("no row holds a claim in state %s: add a row for the state", state)
		}
	}
	for _, source := range supervise.SuspendSources() {
		if !slices.ContainsFunc(rows, func(row owedLaunchState) bool {
			return row.state == supervise.StateSuspended && row.by == source
		}) {
			t.Errorf("no row holds a claim suspended by %s: add a row for the source", source)
		}
	}
}
