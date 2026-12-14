package admit

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An earlier release's tree-stalled notice (admit/stalled.go:stalledTreeReason) ended "Read the
// tree and decide what it needs. You can ask a role what it waits on.
// You can park the tree.": it no longer told the controller that it can move an issue back a
// phase, since no operation of the controller's `legion` tool makes that move
// (packages/daemon/.changes/unreleased/pr4622-tree-stalled-no-backward-move.yaml). The record
// names what the controller decides among in `decide`, so `decide` holds that notice's two
// choices, in its order, and no move back.
func TestATreeStalledNoticeOffersNoMoveBackAPhase(t *testing.T) {
	t.Parallel()
	members := []record.Issue{
		{Key: "LEGION-1240", Tree: "LEGION-1240", Phase: phase.Reviewing},
		{Key: "LEGION-1241", Tree: "LEGION-1240", Phase: phase.Testing},
	}
	notice := TreeStalledNotice("LEGION-1240", record.TreeQuiet{Quiet: 6 * time.Hour}, members, nil, nil)
	want := []string{"ask_role_what_it_waits_on", "move_root_to_backlog"}
	if !slices.Equal(notice.Decide, want) {
		t.Fatalf("the tree-stalled notice decides among %q, want %q: an earlier release's notice named asking a role what it waits on "+
			"and moving the tree's root to backlog, and no move of an issue back a phase, which no operation of the controller's makes", notice.Decide, want)
	}
}
