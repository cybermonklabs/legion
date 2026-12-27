package catchup

import (
	"strings"
	"testing"
	"time"
)

func TestHandBuiltSettingsRefuseAnInvalidFollowsRate(t *testing.T) {
	for _, rate := range []int{0, -1} {
		v := Values{NATSURLs: []string{"nats://127.0.0.1:4222"}, Identity: "catchup", NATSTokenFile: "token", HealthPort: 8080, ContextCap: 2, ReadBound: time.Minute, MaxQueueAge: time.Minute, ResponseThreshold: time.Hour, DrainLimit: time.Second, LandingWait: time.Second, FollowsRate: rate}
		if err := v.check(); err == nil || !strings.Contains(err.Error(), FollowsRateSetting) {
			t.Fatalf("hand-built follows rate %d: %v, want refusal by setting name", rate, err)
		}
	}
}
