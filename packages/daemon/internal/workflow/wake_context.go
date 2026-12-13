package workflow

import (
	"strings"

	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// MessageWakeContext recognizes ordinary release wording even on starts queued before provenance
// existed. The wording check also keeps a protected retell active if its old marker survived.
func MessageWakeContext(start record.SuperviseRequest) *record.WakeContext {
	if start.Op != "start" || start.Task == "" || start.Phase != "" || start.Entry != 0 ||
		start.RetroRun != 0 || start.RetroWake || start.CheckLook != 0 || start.News || start.ReleaseResume ||
		start.PlanTask != "" || start.Branch != "" || start.StartAt != nil || start.Awaiting != nil || start.Kept != nil ||
		start.RuleResume || start.ResumeTask || start.ResendEntry || start.NeedsSlot || start.AfterSignOff ||
		start.Readmission != nil || start.FreshSession || start.Reason != "" {
		return nil
	}
	switch start.WakeKind {
	case pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic:
	default:
		return nil
	}
	if start.WakeDetail != "" {
		if !strings.HasPrefix(start.Task, WakeTask(start.WakeKind, start.WakeDetail, StoppedByRelease)) {
			return nil
		}
	} else {
		const marker = "legacy-wake-detail"
		needle := marker
		if start.WakeKind == pods.WakeFollowedTopic {
			needle = codeSpan(marker)
		}
		before, after, _ := strings.Cut(WakeTask(start.WakeKind, marker, StoppedByRelease), needle)
		rest, ok := strings.CutPrefix(start.Task, before)
		if !ok || !strings.Contains(rest, after) {
			return nil
		}
	}
	if start.WakeContext != nil {
		return start.WakeContext
	}
	return &record.WakeContext{}
}
