//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
)

// TestDispatchFloorLive boots the real daemon against the pinned Dispatch and starts an ordinary todo root.
func TestDispatchFloorLive(t *testing.T) {
	// Not parallel: the entry script owns this proof's JetStream server.
	p := newDeliveryRankProof(t, "scripts/e2e/dispatch-floor.sh")
	_, commit := p.prepareBaseDispatch(os.Getenv("DELIVERY_RANK_BASE_DISPATCH_BUILD"))
	t.Run("root-start", func(t *testing.T) {
		run := p
		run.liveProof = liveProof{t: t}
		run.step("root-start", func() {
			a := run.oldBoard().project("F", rankPriority, 1)
			a.boot()
			issue := a.file("Dispatch floor root", 2, nil)
			a.todo(issue)
			run.note("Dispatch %s. The daemon was built from the proof's source tree", commit)
			// Only failures after setup count as the control's root-start assertion.
			defer func() {
				if t.Failed() {
					fmt.Println("FAIL dispatch-floor at root-start")
				}
			}()
			a.newWinner(issue)
			token := string(a.architectToken(issue.Key))
			a.wait("launch of "+token, func(api.State) bool {
				return a.launches(token) > 0
			})
			run.note("root-start: %s holds the slot, is in_progress in Dispatch, and its architect launched", issue.Key)
		})
	})
}
