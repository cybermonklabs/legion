//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var (
	codecLaws = leanlink.NewTheorems(leanProject, "Cores.Close.Codec", "Close.closeFacts_get_put", "Close.closeWait_get_put")
	guarantee = leanlink.NewTheorems(leanProject, "Cores.Close.Guarantee", "Close.closeWaitOf_sound",
		"Close.every_agreed_check_passed", "Close.manual_close_not_counted", "Close.check_reason_answered_by_read")
	dropsUnknownFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.DropsUnknown",
		"Close.Faults.DropsUnknown.refutes", "Close.Faults.DropsUnknown.control")
	readBeforeEntryFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.ReadBeforeEntry",
		"Close.Faults.ReadBeforeEntry.refutes", "Close.Faults.ReadBeforeEntry.control")
	personsCloseFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.PersonsClose",
		"Close.Faults.PersonsClose.refutes_reads_facts_only", "Close.Faults.PersonsClose.refutes_sound",
		"Close.Faults.PersonsClose.control")
)

func TestLean_closeFacts_get_put(t *testing.T) { codecLaws.Check(t, "Close.closeFacts_get_put") }
func TestLean_closeWait_get_put(t *testing.T)  { codecLaws.Check(t, "Close.closeWait_get_put") }

func TestLean_closeWaitOf_sound(t *testing.T) { guarantee.Check(t, "Close.closeWaitOf_sound") }
func TestLean_every_agreed_check_passed(t *testing.T) {
	guarantee.Check(t, "Close.every_agreed_check_passed")
}
func TestLean_manual_close_not_counted(t *testing.T) {
	guarantee.Check(t, "Close.manual_close_not_counted")
}
func TestLean_check_reason_answered_by_read(t *testing.T) {
	guarantee.Check(t, "Close.check_reason_answered_by_read")
}

func TestLean_drops_unknown_refutes(t *testing.T) {
	dropsUnknownFault.Check(t, "Close.Faults.DropsUnknown.refutes")
}
func TestLean_drops_unknown_control(t *testing.T) {
	dropsUnknownFault.Check(t, "Close.Faults.DropsUnknown.control")
}
func TestLean_read_before_entry_refutes(t *testing.T) {
	readBeforeEntryFault.Check(t, "Close.Faults.ReadBeforeEntry.refutes")
}
func TestLean_read_before_entry_control(t *testing.T) {
	readBeforeEntryFault.Check(t, "Close.Faults.ReadBeforeEntry.control")
}
func TestLean_persons_close_refutes_reads_facts_only(t *testing.T) {
	personsCloseFault.Check(t, "Close.Faults.PersonsClose.refutes_reads_facts_only")
}
func TestLean_persons_close_refutes_sound(t *testing.T) {
	personsCloseFault.Check(t, "Close.Faults.PersonsClose.refutes_sound")
}
func TestLean_persons_close_control(t *testing.T) {
	personsCloseFault.Check(t, "Close.Faults.PersonsClose.control")
}
