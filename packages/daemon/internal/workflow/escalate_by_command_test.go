package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestARefusedClaimWriteTellsAnArchitectByCommandHowToReachTheController(t *testing.T) {
	const topic = "notifications.role.controller-legion"
	fact := intake.ClaimWriteRefused{Issue: "LEGION-2", Role: claim.RoleImplementer, Generation: 3, Store: "PutClaim"}
	tool := claimWriteRefusedReason("LEGION-2", fact, true)
	command := EscalatesByCommand(tool, topic)
	if !strings.Contains(tool, "the legion tool's escalate") || strings.Contains(command, "legion tool") {
		t.Fatalf("the tool is named in the first text alone:\n%s\n\n%s", tool, command)
	}
	for _, words := range []string{"`envoy send --message-file - " + topic + "`", "for more than one probe interval (probe_interval_seconds)"} {
		if !strings.Contains(command, words) {
			t.Errorf("the text for an architect by command does not say %q:\n%s", words, command)
		}
	}
	if none := claimWriteRefusedReason("LEGION-2", fact, false); EscalatesByCommand(none, topic) != none {
		t.Errorf("a notice that addresses no architect changed:\n%s", EscalatesByCommand(none, topic))
	}
}
