package record

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// TestATreeStalledNoticeIsForTheRootsArchitectAndALeftoverControllerOneStillDecodes builds the notice of a stopped
// tree for the root's architect, which an earlier release refused as an unknown notice kind, and decodes the
// controller notice of the kind that an earlier release queued. This release settles such a row unsent; a row that
// failed its decode would instead be retried for good.
func TestATreeStalledNoticeIsForTheRootsArchitectAndALeftoverControllerOneStillDecodes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	row, err := NewOutboxRow("LEGION-208", Notice{Kind: TreeStalledNotice, Role: claim.RoleArchitect, Reason: "LEGION-208 has stopped."}, at)
	if err != nil {
		t.Fatalf("build the root architect's notice of a stopped tree: %v", err)
	}
	if row.Kind != OutboxKindNotice {
		t.Fatalf("the notice of a stopped tree is a %s row, want a %s row", row.Kind, OutboxKindNotice)
	}
	decoded, err := DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode the root architect's notice of a stopped tree: %v", err)
	}
	if notice, ok := decoded.(Notice); !ok || notice.Kind != TreeStalledNotice || notice.Role != claim.RoleArchitect {
		t.Fatalf("the root architect's notice decodes to %+v, want a %s notice for the architect", decoded, TreeStalledNotice)
	}

	leftover := OutboxRow{ID: 7, Kind: OutboxKindControllerNotice, Issue: "LEGION-208",
		Payload: []byte(`{"kind":"tree-stalled","reason":"LEGION-208 has stopped. The tree has been quiet for 7.0 hours."}`)}
	decoded, err = DecodeOutboxPayload(leftover)
	if err != nil {
		t.Fatalf("decode the controller notice of a stopped tree that an earlier release queued: %v", err)
	}
	if notice, ok := decoded.(ControllerNotice); !ok || notice.Kind != TreeStalledNotice {
		t.Fatalf("the leftover controller notice decodes to %+v, want a %s controller notice", decoded, TreeStalledNotice)
	}
	if kind, retired := RetiredControllerNotice(leftover); !retired || kind != TreeStalledNotice {
		t.Fatalf("the leftover controller notice is retired = %v as %q, want it settled unsent as %s", retired, kind, TreeStalledNotice)
	}
}
