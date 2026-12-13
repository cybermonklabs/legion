package record

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/texts"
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
	UpdateStalledNotice:       ClassWake,
	MemoryGuardKillNotice:     ClassWake,
	ProviderErrorsNotice:      ClassWake,
	ClosedCheckFailedNotice:   ClassWake,
	"next-change-count":       ClassWake,
	ClaimWriteRefusedNotice:   ClassAlert,
	"session-store-fault":     ClassAlert,
	"worker-stalled":          ClassAlert,
	StallStoppedNotice:        ClassAlert,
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
// worker's end or a filling volume, is no controller notice. The control is the validation
// before the table, which took every architect kind as a controller notice.
func TestAControllerNoticeOfAKindNoRowClassesIsRefused(t *testing.T) {
	t.Parallel()
	for _, kind := range []NoticeKind{"phase-finished", "worker-silent", VolumeNearFullNotice, "pr-merged"} {
		_, err := NewOutboxRow("LEGION-208", ControllerNotice{Kind: kind, Role: "planner"}, time.Now())
		if err == nil || !strings.Contains(err.Error(), "unknown controller notice kind") || !strings.Contains(err.Error(), "class") {
			t.Errorf("NewOutboxRow(ControllerNotice{Kind: %s}) = %v, want a refusal naming the kind's missing class", kind, err)
		}
	}
}

func TestControllerNoticeClassesMatchDeclaredReaders(t *testing.T) {
	for _, entry := range texts.Entries() {
		if !texts.IsNotice(entry.Kind) {
			continue
		}
		_, classed := ControllerNoticeClass(entry.Kind)
		if wants := entry.Reads(claim.RoleController); classed != wants {
			t.Errorf("%s controller reader = %t, classed = %t", entry.Kind, wants, classed)
		}
	}
	for kind := range controllerNoticeClasses {
		if entry, ok := texts.Lookup(kind); !ok || !texts.IsNotice(kind) || !entry.Reads(claim.RoleController) {
			t.Errorf("classed kind %s has no declared controller reader", kind)
		}
	}
}
