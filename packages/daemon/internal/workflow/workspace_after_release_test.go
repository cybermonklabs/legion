package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The wake task of a release says what stopped the session and nothing the daemon does not know
// of the workspace: it names stopped_by: release and holds none of the words that unpushed work
// was kept, which the release before said whatever its restore did, nor that nothing unpushed was
// lost, which a side head breaks. A pause keeps the pod, so its wake task names stopped_by: pause.
// The wake's record carries no prose of the workspace.
func TestTheReleasesWakeTaskNeverSaysUnpushedWorkWasKept(t *testing.T) {
	t.Parallel()
	kept := []string{"any work you had not pushed are as you left them", "saved", "put back", "restored", "holds nothing that was not pushed"}
	for _, kind := range []string{pods.WakeChecks, pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic, pods.WakeBackstop, pods.WakeDelivery} {
		task := WakeTask("LEGION-208", kind, "its detail", StoppedByRelease)
		if got := readTaskOf(t, task).fields["stopped_by"]; got != texts.StoppedByRelease {
			t.Errorf("WakeTask(%s) after a release names stopped_by %q, want %q", kind, got, texts.StoppedByRelease)
		}
		for _, word := range kept {
			if strings.Contains(task, word) {
				t.Errorf("WakeTask(%s) after a release = %q, want no %q: the daemon keeps no unpushed work", kind, task, word)
			}
		}
		paused := WakeTask("LEGION-208", kind, "its detail", StoppedByPause)
		if got := readTaskOf(t, paused).fields["stopped_by"]; got != texts.StoppedByPause {
			t.Errorf("WakeTask(%s) after a pause names stopped_by %q, want %q", kind, got, texts.StoppedByPause)
		}
	}
}
