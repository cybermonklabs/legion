//go:build natslive

package core_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Check the broker's effective timeout separately from whether it accepts the service's
// answer. The two-second default leaves the service its 1.5-second budget without asking a
// loaded test process to wake within the remaining half-second.
func TestACalloutAnswerInsideTheRenderedTimeoutAdmitsTheClient(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	server := testnats.StartRelease(t, rig.render(t, true), testnats.ReleaseOptions{Monitor: true})
	ctx := testwait.Context(t)
	var settings struct {
		AuthTimeout float64 `json:"auth_timeout"`
	}
	readNATSMonitor(t, ctx, server.MonitorURL, "/varz", &settings)
	require.Equal(t, 2.0, settings.AuthTimeout, "authorization timeout in seconds")

	service, _ := connect(t, server.URL, rig.serviceSeed)
	requests, err := service.SubscribeSync(calloutSubject)
	require.NoError(t, err)
	require.NoError(t, service.FlushWithContext(ctx))

	for _, answer := range []bool{true, false} {
		name := "without an answer"
		if answer {
			name = "with an answer"
		}
		t.Run(name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() {
				conn, err := testnats.ConnectSeed(t, server.URL, "", natsgo.Token(sessionToken))
				if conn != nil {
					conn.Close()
				}
				done <- err
			}()
			msg, err := requests.NextMsgWithContext(ctx)
			require.NoError(t, err, "the broker must send the client to the callout")
			if answer {
				response, err := rig.prepareAnswer(msg)
				require.NoError(t, err)
				require.NoError(t, msg.Respond(response))
			}
			result := testwait.Receive(t, "the broker's verdict on the client's connection", done)
			if answer {
				require.NoError(t, result)
			} else {
				require.ErrorIs(t, result, natsgo.ErrAuthorization)
			}
		})
	}
}
