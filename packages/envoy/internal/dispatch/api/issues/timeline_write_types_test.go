package issues

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// timelineNoWriteTypes are the types of an event that is no write of the session it names.
var timelineNoWriteTypes = slices.Concat(
	// Dispatch adds these to a write, under its writer's actor, later than the write's transaction or
	// on another issue than the write's: a document edit moves anchors and checks ask blocks, a
	// child's write tells its parent, a stop tells the descendants, a deploy tells its issues, and a
	// CI run's test report, which names no issue, tells each issue whose evidence it changed.
	[]string{"ask.anchor_refreshed", "comment.anchor_refreshed", "block.invalid", "block.repaired", contracts.DispatchIssueStopped,
		"deploy.recorded", "test_report.recorded"},
	contracts.DispatchChildEventTypes(),
	// A receipt tells what became of another's post.
	contracts.DispatchReceiptEventTypes(), []string{model.RoleUndeliveredEventType},
	// Legion's records of its own work, and the controller's feed.
	[]string{model.StepRecordedEventType, model.PlanRecordedEventType, model.MilestoneRecordedEventType, model.CheckInReminded,
		model.ControllerFeedEventType, model.IssueRoleFailedEventType, "issue.role_holders_changed"},
	// Only Dispatch or a person writes these.
	[]string{"architecture.sync_failed", "architecture.synced", "artifact.human_edited", "ask.rewrite_failed", "check.state_changed",
		"github_repository.invalidated", "issue.deployed", model.IssueEligibilityChangedEventType,
		"issue.pull_request_attribution_changed", "issue.pull_request_closed", "merge_bot.group_recorded",
		"merge_window.stack_lending_changed", "pull_request.finalized", "references.published",
		"workflow.task.github_readiness.changed"},
)

func TestEveryEventTypeIsOnceAWriteOrNone(t *testing.T) {
	t.Parallel()
	decided := map[string]int{}
	for _, kind := range slices.Concat(timelineWriteTypes, timelineNoWriteTypes) {
		decided[kind]++
	}
	var undecided, unknown, twice []string
	for _, kind := range contracts.DispatchEventTypes {
		if decided[kind] == 0 {
			undecided = append(undecided, kind)
		}
	}
	for kind, times := range decided {
		if !slices.Contains(contracts.DispatchEventTypes, kind) {
			unknown = append(unknown, kind)
		}
		if times > 1 {
			twice = append(twice, kind)
		}
	}
	slices.Sort(unknown)
	slices.Sort(twice)
	if len(undecided)+len(unknown)+len(twice) != 0 {
		t.Errorf("event types neither a write nor none: %q; not types Dispatch writes: %q; in both lists or twice in one: %q",
			undecided, unknown, twice)
	}
}
