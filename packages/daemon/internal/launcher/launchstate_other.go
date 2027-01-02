//go:build !linux

package launcher

import (
	"errors"
	"os"

	"github.com/sjawhar/legion/daemon/internal/launchreport"
)

// launchState has no report outside Linux: launch reports need its sockets and process descriptors,
// so every generation keeps the rule of a launch without a report.
type launchState struct{}

func newLaunchState(uint64, func() (int64, error)) *launchState { return nil }

func (s *launchState) setSlot(*os.File, int) {}

func (s *launchState) observe(message launchreport.Message) {
	if message.Process != nil {
		_ = message.Process.Close()
	}
}

func (s *launchState) invalid(message launchreport.Message, _ error) {
	if message.Process != nil {
		_ = message.Process.Close()
	}
}

func (s *launchState) end(string) {}

func (s *launchState) tick() {}

func (s *launchState) close() {}

type launchSnapshot struct {
	decision          launchDecision
	reason            string
	armed             bool
	deadline          int64
	slotPID, agentPID int
	slot, agent       *os.File
	disposals         []string
	changed           <-chan struct{}
}

func (s *launchState) Snapshot() launchSnapshot {
	return launchSnapshot{decision: decisionFallback, reason: "launch reports need Linux"}
}

func (snap launchSnapshot) checkReported(string, int, string) error { return errNoReport }

func (snap launchSnapshot) liveIdentity(string, string) (agentPID, slotPID int, ok bool) {
	return 0, 0, false
}

func inUserNamespaceOf(string, int, *os.File) (bool, error) { return false, errNoReport }

var errNoReport = errors.New("launch reports need Linux")
