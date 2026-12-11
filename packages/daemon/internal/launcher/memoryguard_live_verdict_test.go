//go:build linux

package launcher

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The tests of the pure parts of TestIssuePodMemoryGuardLiveSandbox, which runs in a builds Job
// and not in CI: the words it writes itself and the daemon end's acknowledgement.
// This file names what main's package lacks, and so stays out of the negative control, which copies
// memoryguard_live_test.go alone into main's package.

// The words memoryguard_live_test.go writes itself, so it builds in main's package, are the head's.
func TestIssuePodLiveWordsAreTheHeadsOwn(t *testing.T) {
	t.Parallel()
	if issueLiveGuardAgentCause != string(shimwire.MemoryKillCauseGuardAgent) {
		t.Errorf("the live test reads the cause %q, want the head's %q", issueLiveGuardAgentCause, shimwire.MemoryKillCauseGuardAgent)
	}
	if got := defaultsAck().MemoryGuard.ActPercent; got != shimwire.MemoryGuardIssueActDefault {
		t.Errorf("the live test's acknowledgement carries an act share of %d, want the issue pods' default %d", got, shimwire.MemoryGuardIssueActDefault)
	}
}

// The daemon end's acknowledgement is the issue pods' default settings, with agentKills where the
// run asks for it, as the head's launcher decodes it; without it, it is the bytes a daemon built
// before agentKills writes.
func TestIssuePodLiveAckIsTheIssuePodsDefaultsWithAgentKillsAsTheHeadDecodesIt(t *testing.T) {
	t.Parallel()
	for _, agentKills := range []bool{true, false} {
		line, err := issueLiveAck(agentKills)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("Decode(%s): %v", line, err)
		}
		want := defaultsAck()
		want.AgentKills = agentKills
		if ack, ok := frame.(shimwire.LauncherHelloAck); !ok || !reflect.DeepEqual(ack, want) {
			t.Errorf("issueLiveAck(%t) = %s, decoded %#v, want %#v", agentKills, line, frame, want)
		}
		if older, _ := json.Marshal(defaultsAck()); !agentKills && string(line) != string(older) {
			t.Errorf("issueLiveAck(false) = %s, want an older daemon's bytes %s", line, older)
		}
	}
}
