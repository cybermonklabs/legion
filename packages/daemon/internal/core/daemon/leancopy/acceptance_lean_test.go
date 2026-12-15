//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

const accDoNothing, accForgot = "AcceptDaemon.DoNothing.", "AcceptDaemon.OutageForgotOnRestart."

var (
	accTableDoNothing = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Daemon.TableDoNothing",
		accDoNothing+"id_not_created", accDoNothing+"id_not_kept", accDoNothing+"id_not_effects_emitted",
		accDoNothing+"id_deadline_met", accDoNothing+"id_owner_told", accDoNothing+"id_notice_discharge")
	accTableOutageForgotOnRestart = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Daemon.TableOutageForgotOnRestart",
		accForgot+"forget_breaks_deadline_met")
)

func TestLean_Acc_TableDoNothing_id_not_created(t *testing.T) {
	accTableDoNothing.Check(t, accDoNothing+"id_not_created")
}
func TestLean_Acc_TableDoNothing_id_not_kept(t *testing.T) {
	accTableDoNothing.Check(t, accDoNothing+"id_not_kept")
}
func TestLean_Acc_TableDoNothing_id_not_effects_emitted(t *testing.T) {
	accTableDoNothing.Check(t, accDoNothing+"id_not_effects_emitted")
}
func TestLean_Acc_TableDoNothing_id_deadline_met(t *testing.T) {
	accTableDoNothing.Check(t, accDoNothing+"id_deadline_met")
}
func TestLean_Acc_TableDoNothing_id_owner_told(t *testing.T) {
	accTableDoNothing.Check(t, accDoNothing+"id_owner_told")
}
func TestLean_Acc_TableDoNothing_id_notice_discharge(t *testing.T) {
	accTableDoNothing.Check(t, accDoNothing+"id_notice_discharge")
}
func TestLean_Acc_TableOutageForgotOnRestart_forget_breaks_deadline_met(t *testing.T) {
	accTableOutageForgotOnRestart.Check(t, accForgot+"forget_breaks_deadline_met")
}
