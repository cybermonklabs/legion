package shim

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestOpeningAdmissionDoesNotNeedAProcessSnapshot(t *testing.T) {
	t.Parallel()
	s := &shim{admission: turnAdmission{idleErr: errors.New("process snapshot failed")}}
	command := shimwire.LauncherAdmission{TransitionID: "save", Closed: true}
	if result, _ := s.setAdmission(command); result.Error == "" {
		t.Fatal("close should report the missing process snapshot")
	}
	command.Closed = false
	if result, _ := s.setAdmission(command); result.Error != "" || result.Closed {
		t.Fatalf("open with no process snapshot = %+v, want an open acknowledgement", result)
	}
	command = shimwire.LauncherAdmission{TransitionID: "next", Closed: true}
	if result, _ := s.setAdmission(command); result.Error == "admission transition does not match" {
		t.Fatalf("open did not clear the original transition: %+v", result)
	}
}
