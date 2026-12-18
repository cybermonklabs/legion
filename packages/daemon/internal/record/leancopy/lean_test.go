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
	doors               = leanlink.NewTheorems(leanProject, "Cores.Close.Doors", "Close.Doors.doors_sound", "Close.Doors.doors_done_means")
	architectsParkFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.ArchitectsPark",
		"Close.Faults.ArchitectsPark.refutes", "Close.Faults.ArchitectsPark.control")
	outsideSessionPersonFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.OutsideSessionPerson",
		"Close.Faults.OutsideSessionPerson.refutes", "Close.Faults.OutsideSessionPerson.control")
	controllerParkFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.ControllerPark",
		"Close.Faults.ControllerPark.refutes", "Close.Faults.ControllerPark.control")
	mergeClosesFault = leanlink.NewTheorems(leanProject, "Cores.Close.Faults.MergeCloses",
		"Close.Faults.MergeCloses.refutes", "Close.Faults.MergeCloses.refutes_lingering", "Close.Faults.MergeCloses.control")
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

func TestLean_doors_sound(t *testing.T)      { doors.Check(t, "Close.Doors.doors_sound") }
func TestLean_doors_done_means(t *testing.T) { doors.Check(t, "Close.Doors.doors_done_means") }

func TestLean_architects_park_refutes(t *testing.T) {
	architectsParkFault.Check(t, "Close.Faults.ArchitectsPark.refutes")
}
func TestLean_architects_park_control(t *testing.T) {
	architectsParkFault.Check(t, "Close.Faults.ArchitectsPark.control")
}
func TestLean_outside_session_person_refutes(t *testing.T) {
	outsideSessionPersonFault.Check(t, "Close.Faults.OutsideSessionPerson.refutes")
}
func TestLean_outside_session_person_control(t *testing.T) {
	outsideSessionPersonFault.Check(t, "Close.Faults.OutsideSessionPerson.control")
}
func TestLean_controller_park_refutes(t *testing.T) {
	controllerParkFault.Check(t, "Close.Faults.ControllerPark.refutes")
}
func TestLean_controller_park_control(t *testing.T) {
	controllerParkFault.Check(t, "Close.Faults.ControllerPark.control")
}
func TestLean_merge_closes_refutes(t *testing.T) {
	mergeClosesFault.Check(t, "Close.Faults.MergeCloses.refutes")
}
func TestLean_merge_closes_refutes_lingering(t *testing.T) {
	mergeClosesFault.Check(t, "Close.Faults.MergeCloses.refutes_lingering")
}
func TestLean_merge_closes_control(t *testing.T) {
	mergeClosesFault.Check(t, "Close.Faults.MergeCloses.control")
}
