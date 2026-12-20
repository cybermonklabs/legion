package record

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// wantControllerNoticeClasses records the classes: the controller gets wakes and escalations.
// The people who run the deployment get alerts.
var wantControllerNoticeClasses = map[NoticeKind]NoticeClass{
	TriageNotice:              ClassWake,
	SlotFreeNotice:            ClassWake,
	TodoNotice:                ClassWake,
	TickNotice:                ClassWake,
	ParkedDecisionNotice:      ClassWake,
	ProjectPausedNotice:       ClassWake,
	ProjectResumedNotice:      ClassWake,
	TreeStalledNotice:         ClassWake,
	PodWaitHeldNotice:         ClassWake,
	ArchitectStalledNotice:    ClassWake,
	IntakeGaveUpNotice:        ClassWake,
	"worker-died":             ClassWake,
	WorkspaceKeptNotice:       ClassWake,
	WorkspaceTakenNotice:      ClassWake,
	WorkspaceNoReaderNotice:   ClassWake,
	"held":                    ClassEscalation,
	ArchitectEscalationNotice: ClassEscalation,
	// The core obligation controller notice wakes the controller to act on a step whose start the
	// deployment refused (workflow's refuseLostStart); the table classes it ClassWake.
	CoreObligationControllerNotice: ClassWake,
	UpdateStalledNotice:            ClassWake,
	AgentQuestionNotice:            ClassWake,
	AgentDecisionNotice:            ClassWake,
	MemoryGuardKillNotice:          ClassWake,
	ProviderErrorsNotice:           ClassWake,
	ClosedCheckFailedNotice:        ClassWake,
	MergeUnreadNotice:              ClassWake,
	ClaimWriteRefusedNotice:        ClassAlert,
	"session-store-fault":          ClassAlert,
	"worker-stalled":               ClassAlert,
	StallStoppedNotice:             ClassAlert,
	RefreshHeldAlertNotice:         ClassAlert,
	// An obligation still open at its alert point goes to the alert route and never to the
	// controller (R7).
	CoreObligationAlertNotice: ClassAlert,
}

// The daemon's table classes each kind as R12 does, and classes no kind it does not name: a kind
// added to the table without a row here, or a row here the table lacks, is named.
func TestEachControllerNoticeKindHasItsClass(t *testing.T) {
	t.Parallel()
	for kind, want := range wantControllerNoticeClasses {
		if got, classed := ControllerNoticeClass(kind); !classed || got != want {
			t.Errorf("ControllerNoticeClass(%s) = %q, %t; want %q", kind, got, classed, want)
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(controllerNoticeClasses)) {
		if _, named := wantControllerNoticeClasses[kind]; !named {
			t.Errorf("the table classes %s as %s, and this test names no class for it", kind, controllerNoticeClasses[kind])
		}
	}
}

// A controller notice of a kind the table classes nowhere is refused when its row is built, and
// so when a row is decoded: an architect's kind that reaches no controller, such as a phase
// worker's end, a filling volume or the telling of a held refresh, is no controller notice. The
// control is the validation before the table, which took every architect kind as a controller
// notice.
func TestAControllerNoticeOfAKindNoRowClassesIsRefused(t *testing.T) {
	t.Parallel()
	for _, kind := range []NoticeKind{"phase-finished", "worker-silent", VolumeNearFullNotice, "pr-merged", RefreshHeldNotice} {
		_, err := NewOutboxRow("LEGION-208", ControllerNotice{Kind: kind, Role: "planner"}, time.Now())
		if err == nil || !strings.Contains(err.Error(), "unknown controller notice kind") || !strings.Contains(err.Error(), "class") {
			t.Errorf("NewOutboxRow(ControllerNotice{Kind: %s}) = %v, want a refusal naming the kind's missing class", kind, err)
		}
	}
}
