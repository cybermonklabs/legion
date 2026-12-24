package daemon

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func TestAStartQueuedBeforeAStopFinishesWithoutActing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		key                 string
		parentAt, childAt   phase.Phase
		parentStatus, child string
		says                string
	}{
		{"an issue the stop left beneath its parent in the backlog", doorGrandchild, phase.Done, phase.Done, "backlog", "in_progress",
			"outbox start of an issue that has left the workflow; finished without acting"},
		{"an issue whose legion label was removed", doorChild, phase.Done, phase.Accepting, "in_progress", "needs_review",
			"outbox start of an issue that has left the workflow; finished without acting"},
		{"control: nothing above it stopped", doorGrandchild, phase.Accepting, phase.Accepting, "needs_review", "needs_review",
			"outbox news-only start reaches no claim; finished without acting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newChildArchitectRig(t)
			var logged testlog.Buffer
			rig.runner.log, rig.runner.gatedSteps = slog.New(slog.NewTextHandler(&logged, nil)), config.DesignGateRootIssues.Steps()
			rig.put(rig.member(doorChild, doorRoot, tc.parentAt, tc.parentStatus, "V"), rig.member(doorGrandchild, doorChild, tc.childAt, tc.child, "W"))
			row, err := record.NewOutboxRow(tc.key, record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect,
				Generation: 1, News: true}, time.Now())
			if err != nil {
				t.Fatalf("build the news-only start of %s's architect: %v", tc.key, err)
			}

			if err := rig.runner.execute(rig.ctx, row); err != nil {
				t.Fatalf("the news-only start of %s's architect with %s = %v, want it finished without acting", tc.key, tc.name, err)
			}
			if _, found := rig.sup.Machine(mustClaimToken(t, tc.key, claim.RoleArchitect)); found {
				t.Fatalf("the news-only start of %s's architect created its claim, want none created", tc.key)
			}
			if !strings.Contains(logged.String(), tc.says) {
				t.Fatalf("the outbox logged %q, want %q", logged.String(), tc.says)
			}
		})
	}
}
