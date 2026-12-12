//go:build e2e

package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// firstMessageAwaitWakeAck proves that the listener stored this role's kept report and the daemon's
// wake consumer acknowledged that report before the test judges whether it created a claim.
func firstMessageAwaitWakeAck(t *testing.T, r *rig, token claim.Token) {
	t.Helper()
	var sequence uint64
	r.await("the kept wake report for "+string(token), 3*time.Minute, func() bool {
		for _, message := range r.nats.storedOn("notifications.legion.wake") {
			var envelope struct {
				Payload string `json:"payload"`
			}
			var wake struct {
				Kind string `json:"kind"`
				Role string `json:"role"`
				Kept bool   `json:"kept"`
			}
			if json.Unmarshal(message.data, &envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &wake) != nil {
				continue
			}
			if wake.Kind == "role_message" && wake.Role == string(token) && wake.Kept {
				sequence = message.seq
				return true
			}
		}
		return false
	})
	r.await("the daemon to acknowledge the kept wake for "+string(token), 3*time.Minute, func() bool {
		consumer, err := r.nats.js.Consumer(testwait.Context(t), "ENVOY_NOTIFICATIONS", "legion-go-"+r.cfg.Project+"-wake")
		if err != nil {
			return false
		}
		info, err := consumer.Info(testwait.Context(t))
		return err == nil && info.AckFloor.Stream >= sequence
	})
}
