package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestJoinedHandOffRepairsAnOlderClaimAtALaterMember(t *testing.T) {
	t.Parallel()
	for _, wait := range []string{WaitAttestation, WaitVerifying} {
		t.Run(wait, func(t *testing.T) {
			for _, tc := range []struct {
				name, claim string
				wantPlaces  []int64
				wantMoot    *core.Moot
			}{
				{name: "old later claim", claim: "former-claim", wantPlaces: []int64{1, 2}, wantMoot: &core.Moot{
					Kind: "start", Subject: "L-7/a/2/reviewer/agent-wait", Episode: 5, By: core.EntrySuperseded,
				}},
				{name: "matching later claim", claim: "r", wantPlaces: []int64{1}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					s := retainedKeyState(wait)
					s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "a", Place: 2, Role: Reviewer, Claim: tc.claim,
						Agent: "y", ClaimAgent: tc.claim, Since: 199, Episode: 5,
						Start: Owe{Task: "a", Place: 2, Role: Reviewer, Phase: Reviewing, Claim: tc.claim}}}
					next, effects := retainedKeyHandOff(s)
					checkRetainedKeyHandOff(t, s, next, effects, tc.wantPlaces, tc.wantMoot)
					if tc.wantMoot != nil {
						if len(next.AgentWaiters) != 0 || len(next.Owed) != 2 || next.Owed[1].Role != Reviewer || next.Owed[1].Claim != "r" {
							t.Fatalf("want the planned reviewer in place of the old later wait: waits=%+v owes=%+v", next.AgentWaiters, next.Owed)
						}
					} else if !reflect.DeepEqual(next.AgentWaiters, s.AgentWaiters) {
						t.Fatalf("changed a valid dormant later waiter: %+v", next.AgentWaiters)
					}
				})
			}
		})
	}
}
