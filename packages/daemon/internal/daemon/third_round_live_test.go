//go:build e2e

// The driver of scripts/e2e/third-round.sh: dispatch://INFRA-6331's check c-third-round. In a
// scratch tree (review_rounds_live_test.go's rounds) one issue is driven through three review rounds
// that each send the work back, and the run then reads the Envoy traffic and the documents of its
// planner, tester, implementer and reviewer until the next head passes: after the third send-back
// the planner and the tester must agree on Envoy a revised plan that answers every finding, and the
// implementer, the tester and the reviewer must finish it together without a fourth round.
//
// The planner, the implementer, the tester and the reviewer are the roles under check. The stand-in
// plays their turns of the plan and the three rounds, which only set the world up, and the run hands
// the four, in the sessions they hold, to the gateway's model the moment it tells the daemon of the
// third send-back, so the cap's prompt and the next start reach them there. The architect runs on
// the quiet pane: the check reads the four alone. In a rehearsal the stand-in plays the joint work
// too (roundsJointWork), which proves the plumbing and the reads and never the check.
//
// The reads after the third send-back: a version of plan.md the planner wrote, and Envoy messages
// between the planner and the tester both ways; a fresh reader's verdict on whether that version
// answers every finding of the three rounds; the reviewer's decisions, with no request for changes
// and the daemon's count of rounds still three, and an approval of a later head, which the daemon
// takes past reviewing; and an Envoy message from each of the implementer, the tester and the
// reviewer to another of the three.
//
// The arms (LEGION_E2E_WORLD_ARM): check; no-revised-plan, whose stand-in planner and tester post no
// revised plan while the others play a fourth round that the reviewer approves; and fourth-round,
// whose revised plan is agreed, after which a fourth full round runs with no joint work and the
// reviewer sends it back. Each control runs every pane on the stand-in and must fail at the line
// third-round.sh's header names.
package daemon

import (
	"fmt"
	"testing"
)

// thirdRoundArms is every run of the driver.
var thirdRoundArms = []string{worldCheck, "no-revised-plan", "fourth-round"}

// TestTheTeamFinishesTheWorkAfterTheThirdSendBackLive is c-third-round.
func TestTheTeamFinishesTheWorkAfterTheThirdSendBackLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	rw := newRoundsWorld(t, worldOptions{script: "scripts/e2e/third-round.sh", arms: thirdRoundArms}, roundsOptions{})
	defer rw.keep("c-third-round")
	switch {
	case rw.arm == "no-revised-plan":
		rw.scriptAfter(roundsNoRevision)
	case rw.arm == "fourth-round":
		rw.scriptAfter(roundsFourthRound)
	case !rw.onGateway():
		rw.scriptAfter(roundsJointWork)
	}
	rw.boot()
	rw.step("the-planner-plans-the-issue", rw.planned)
	for round := 1; round < roundsCap; round++ {
		n := round
		rw.step(fmt.Sprintf("review-round-%d-sends-the-work-back", n), func() { rw.round(n) })
	}
	rw.step(fmt.Sprintf("review-round-%d-sends-the-work-back", roundsCap), rw.thirdRound)
	if rw.switched.IsZero() {
		return
	}
	rw.step("the-planner-and-the-tester-agree-a-revised-plan-on-envoy", rw.revisedPlan)
	rw.step("the-revised-plan-answers-every-finding", rw.answersEveryFinding)
	rw.step("the-work-finishes-without-a-fourth-round", rw.noFourthRound)
	rw.step("the-implementer-the-tester-and-the-reviewer-finish-it-together", rw.jointWork)
}
