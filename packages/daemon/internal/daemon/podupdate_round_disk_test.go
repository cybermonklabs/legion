package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

func TestARoundsAskSaysTheIssuesDiskEndsWithItsPodOnlyWhereTheRuntimeReadItSo(t *testing.T) {
	t.Parallel()
	const conditional = "If the replacement uses a new volume, files left only on the old volume do not move. A pod that remounts a kept volume can see files on that volume."
	const ends = "This issue's disk is not kept: it ends with this pod, and the next pod starts on a new disk without the files left on it."
	for name, tc := range map[string]struct {
		kept, ending, noReader bool
		says, omits            string
	}{
		"a kept volume":                            {kept: true, says: conditional, omits: ends},
		"a disk the runtime read as ending":        {ending: true, says: ends, omits: conditional},
		"a disk the runtime could not read at all": {says: conditional, omits: ends},
		"a runtime that reads no disk":             {ending: true, noReader: true, says: conditional, omits: ends},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			member := onRecord(readyWorker(claim.RoleImplementer))
			member.unasked = true
			rig := newPodUpdateRig(t, member)
			if tc.kept {
				rig.ownsKeptVolume(podUpdateStart.Add(-time.Hour))
			}
			rig.rt.ScriptDiskEndsWithPod(podUpdateIssue, tc.ending)
			if tc.noReader {
				rig.s.runtime = noDiskReaderRuntime{Runtime: rig.rt}
			}
			rig.tick()
			rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
			asks := rig.asks()
			if len(asks) == 0 {
				t.Fatal("the sweep queued no ask, so this case proves nothing")
			}
			for _, ask := range asks {
				if !strings.Contains(ask.Text, tc.says) || strings.Contains(ask.Text, tc.omits) {
					t.Errorf("the ask to the %s says:\n%s\nwant %q and not %q", ask.Role, ask.Text, tc.says, tc.omits)
				}
			}
		})
	}
}

type noDiskReaderRuntime struct {
	*fake.Runtime
	IssueDiskEndsWithPod struct{}
}
