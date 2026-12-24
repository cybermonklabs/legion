package supervise

import "testing"

func TestALeftPodSessionEndHonorsItsTargetPod(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		pod  string
		want ClaimState
	}{
		{name: "replaced pod", pod: testOtherPod, want: StateReady},
		{name: "same pod", pod: testRoundPod, want: StateQueued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.inPod(testRoundPod)
			h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow", PodUID: tc.pod})
			if got := h.claim().State; got != tc.want {
				t.Fatalf("claim after end for pod %s is %s, want %s", tc.pod, got, tc.want)
			}
		})
	}
}
