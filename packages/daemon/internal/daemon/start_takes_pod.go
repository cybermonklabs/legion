package daemon

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const startWaitLimit = 30 * time.Minute

func (s *supervision) startTakesPod(token claim.Token, podUID string) runtime.PodTaking {
	own, ok := s.supervisor.Machine(token)
	if !ok {
		return runtime.PodTaking{Held: "the daemon supervises no claim " + string(token)}
	}
	now := s.plan.clock.Now()
	since := now
	if awaited, began := own.AwaitsPod(); podOf(awaited) == podUID {
		since = began
	}
	var taking runtime.PodTaking
	var turns []string
	for _, c := range s.machinesGroup(own.View().Issue) {
		if c.Token == token || podOf(c.Locator) != podUID {
			continue
		}
		name := roundClaimName(c.Role, c.Token)
		taking.Ends = append(taking.Ends, name)
		if c.State == supervise.StateWorking {
			turns = append(turns, name)
		}
	}
	if until := since.Add(startWaitLimit); len(turns) > 0 && now.Before(until) {
		taking.Held = fmt.Sprintf("a turn runs in it: %s. The start waits until no turn does, and until %s at the latest",
			strings.Join(turns, ", "), until.UTC().Format(time.RFC3339))
	}
	return taking
}
