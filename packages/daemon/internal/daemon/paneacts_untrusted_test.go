package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// sayingSwitch is a paneuser.Switch that answers with the lines it holds, as a helper writes
// them. The pane user owns the helper, so a process of that user's that may trace it can make it
// write any line it likes: these are the lines such a helper writes.
type sayingSwitch struct{ lines []string }

func (s sayingSwitch) Host(_ context.Context, _ string, _ any, answer func(line []byte) error) error {
	for _, line := range s.lines {
		if err := answer([]byte(line)); err != nil {
			return err
		}
	}
	return nil
}

// Every field of every line a helper writes is read as untrusted input: a line that would panic
// the daemon, or name a path the daemon then acts on, is refused as a line out of its order and
// the act fails with it, having run none of what the line named.
func TestAHelperLineIsReadAsUntrustedInput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("a step line whose text is no step name", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		var began []string
		acts := newPaneActs(paneUserOf(t, rigPaneUser, sayingSwitch{lines: []string{
			`{"kind":"step","text":"Not A Step"}`,
			`{"kind":"done","workspace":{"dir":"` + rig.workspace.Dir + `","clone":"` + rig.workspace.Clone + `","repo":"acme/widgets","bookmark":"legion/demo-1","default_branch":"main"}}`,
		}}), rig.tools, "")
		_, err := acts.Provision(ctx, workspace.Request{
			StateDir: rig.stateDir, Repo: acmeWidgets, Issue: "DEMO-1", DefaultBranch: "main",
			Steps: workspace.NewStepsReportedTo(func(name string) { began = append(began, name) }),
		}, nil, paneuser.Lines{})
		if err == nil || !strings.Contains(err.Error(), "step") {
			t.Errorf("the provision answered %v, want a refusal of the step line", err)
		}
		if len(began) != 0 {
			t.Errorf("the daemon began the steps %q from the helper's lines, want none: the step clock panics on a name that is not lower-case words joined by hyphens", began)
		}
	})

	t.Run("a done line naming another workspace", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		acts := newPaneActs(paneUserOf(t, rigPaneUser, sayingSwitch{lines: []string{
			`{"kind":"done","workspace":{"dir":"/etc/legion","clone":"/etc","repo":"acme/widgets","bookmark":"legion/demo-1","default_branch":"main"}}`,
		}}), rig.tools, "")
		made, err := acts.Provision(ctx, workspace.Request{
			StateDir: rig.stateDir, Repo: acmeWidgets, Issue: "DEMO-1", DefaultBranch: "main",
		}, nil, paneuser.Lines{})
		if err == nil {
			t.Errorf("the provision answered the workspace %s, want a refusal of the done line: the daemon acts on no path a helper named", made.Dir)
		}
		if made.Dir != "" {
			t.Errorf("the provision answered the directory %q, want none", made.Dir)
		}
	})

	// The fix-up's own act (credentialFixUp), whose failure the boot logs and goes on past.
	t.Run("a clone line naming a path outside the state directory's clones", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		acts := paneUserActs{pane: paneUserOf(t, rigPaneUser, sayingSwitch{lines: []string{
			`{"kind":"clone","text":"/etc"}`,
			`{"kind":"done"}`,
		}}), tools: rig.tools}
		var logs logtest.Buffer
		err := acts.credentialFixUp(ctx, rig.stateDir, paneuser.Entries{Log: jsonLogger(&logs), Message: rewroteMark}, paneuser.Entries{})
		if err == nil || !strings.Contains(err.Error(), "clone") {
			t.Errorf("the credential fix-up answered %v, want a refusal of the clone line", err)
		}
		if wrote := loggedLines(t, logs.String(), rewroteMark); len(wrote) != 0 {
			t.Errorf("the daemon took the clones %v from the helper's lines, want none", wrote)
		}
	})

	t.Run("a clone line naming the clone root itself", func(t *testing.T) {
		t.Parallel()
		rig := newPaneUserRig(t)
		acts := paneUserActs{pane: paneUserOf(t, rigPaneUser, sayingSwitch{lines: []string{
			helperLine(t, paneuser.ActLine{Kind: paneuser.LineClone, Text: workspace.CloneRoot(rig.stateDir)}),
			helperLine(t, paneuser.ActLine{Kind: paneuser.LineDone}),
		}}), tools: rig.tools}
		var logs logtest.Buffer
		err := acts.credentialFixUp(ctx, rig.stateDir, paneuser.Entries{Log: jsonLogger(&logs), Message: rewroteMark}, paneuser.Entries{})
		if err == nil || !strings.Contains(err.Error(), "clone") {
			t.Errorf("the credential fix-up answered %v, want a refusal of the clone line: the root holds the clones and is none", err)
		}
		if wrote := loggedLines(t, logs.String(), rewroteMark); len(wrote) != 0 {
			t.Errorf("the daemon took the clones %v from the helper's lines, want none", wrote)
		}
	})
}

// rewroteMark is the line the rows above name each clone the fix-up rewrote with, so a row reads
// whether it named any.
const rewroteMark = "the fix-up rewrote a shared clone"
