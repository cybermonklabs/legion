package sandbox

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A launcher's hello says whether it waits for a start's credential, and the runtime answers it for
// the slot by the slot's claim token (SlotWaitsForCredential, launchers.credentialWaits): a launcher
// of an image before that wait answers its pod's uid and false, which a re-role into its slot waits
// out; a launcher that waits answers true; and a slot with no launcher connected, or one whose
// connection closed, answers true, since the launch then builds or waits for a pod of this release.
// The tester's slot is asked, whose token the launchers are registered under (workerToken).
func TestASlotsLauncherSaysWhetherItWaitsForTheCredential(t *testing.T) {
	t.Parallel()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	slot := claim.Agent(claim.RoleTester)
	ask := func(when, wantPod string, wantWaits bool) {
		t.Helper()
		if pod, waits, err := r.SlotWaitsForCredential(testTree, slot); err != nil || pod != wantPod || waits != wantWaits {
			t.Fatalf("the slot %s %s = %q, %t, %v; want %q, %t", slot, when, pod, waits, err, wantPod, wantWaits)
		}
	}
	ask("with no launcher connected", "", true)
	old := r.launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-1", LauncherID: "old"})
	ask("with a launcher that said no credential wait", "pod-1", false)
	r.launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-2", LauncherID: "new", CredentialWait: true})
	ask("with a launcher that waits", "", true)
	if !old.closed {
		t.Fatal("the earlier launcher's connection is still open: the case's premise")
	}
	r.launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod-3", LauncherID: "newest"}).close()
	ask("after the launcher's connection closed", "", true)
}

// A slot whose name no claim token carries is refused, never answered as a slot whose launcher
// waits for the credential: that answer lets a re-role into the slot start with no credential wait
// (the daemon's reroleWaitsForCredential). The control: the slot of an agent's name with no
// launcher connected still answers that the launch waits.
func TestASlotNoTokenCarriesIsRefusedRatherThanLetThrough(t *testing.T) {
	t.Parallel()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if pod, waits, err := r.SlotWaitsForCredential(testTree, "implementer"); err != nil || pod != "" || !waits {
		t.Fatalf("the slot implementer with no launcher connected = %q, %t, %v; want none, waits", pod, waits, err)
	}
	if pod, waits, err := r.SlotWaitsForCredential(testTree, "Implementer"); err == nil {
		t.Fatalf("the slot Implementer, a name no claim token carries = %q, %t: a re-role into it would start with no credential wait; want a refusal", pod, waits)
	}
}
