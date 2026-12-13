package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The notice of a pod no path can read goes to two recipients, each in a row of its own: the
// owning architect as a Notice and the project's controller as a ControllerNotice of the same kind.
// So the kind is on the architect's own list, the controller notice table classes it a wake, and
// each row decodes back as the payload the daemon wrote. A kind on the controller's table alone
// would refuse the architect's row, and one on neither would refuse both.
func TestTheWorkspaceNoReaderNoticeIsTheArchitectsAndTheControllers(t *testing.T) {
	if !texts.IsNotice(WorkspaceNoReaderNotice) || texts.IsControllerNotice(WorkspaceNoReaderNotice) {
		t.Fatalf("the %s kind is not on the architect's list, so the architect's row is refused", WorkspaceNoReaderNotice)
	}
	if class, classed := ControllerNoticeClass(WorkspaceNoReaderNotice); !classed || class != ClassWake {
		t.Fatalf("the %s kind is classed %q (%t), want a wake, so the controller's copy reaches the controller", WorkspaceNoReaderNotice, class, classed)
	}
	at := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	reason := "The daemon keeps the pod of LEGION-209 (pod pod-uid). No path of the pod can read its workspace."
	for _, payload := range []OutboxPayload{
		Notice{Kind: WorkspaceNoReaderNotice, Role: claim.RoleArchitect, Reason: reason},
		ControllerNotice{Kind: WorkspaceNoReaderNotice, Reason: reason},
	} {
		row, err := NewOutboxRow("LEGION-209", payload, at)
		if err != nil {
			t.Fatalf("the %T the daemon writes is refused: %v", payload, err)
		}
		decoded, err := DecodeOutboxPayload(row)
		if err != nil || !reflect.DeepEqual(decoded, payload) {
			t.Fatalf("the %s row decodes as %+v, %v; want the payload it was written from, %+v", row.Kind, decoded, err, payload)
		}
	}
}
