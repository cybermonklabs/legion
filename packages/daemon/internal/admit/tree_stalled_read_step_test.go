package admit

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// No operation of the controller's `legion` tool moves an issue back a phase, so the tree-stalled
// notice offers no such move, and R8 of dispatch://INFRA-3686 ("a fact or a step that it has the
// text give stays as a field") keeps the read step and the two choices as fields: the step to
// take first in `first` (texts.TreeStalledFirst), and in `decide` the choices to ask a role what
// it waits on and to move the tree's root to backlog (texts.TreeStalledChoices).
func TestATreeStalledNoticeTellsTheControllerToReadTheTreeAsAField(t *testing.T) {
	t.Parallel()
	members := []record.Issue{
		{Key: "LEGION-1230", Tree: "LEGION-1230", Phase: phase.Reviewing},
		{Key: "LEGION-1231", Tree: "LEGION-1230", Phase: phase.Testing},
	}
	notice := TreeStalledNotice("LEGION-1230", record.TreeQuiet{Quiet: 6 * time.Hour}, members, nil, nil)
	if !slices.Equal(notice.Decide, []string{texts.DecideAskRole, texts.DecideBacklog}) {
		t.Fatalf("`decide` holds %q, want %q and %q (texts.DecideAskRole, texts.DecideBacklog)", notice.Decide, texts.DecideAskRole, texts.DecideBacklog)
	}
	if notice.First != texts.TreeStalledFirst {
		t.Errorf("`first` holds %q, want %q", notice.First, texts.TreeStalledFirst)
	}
}
