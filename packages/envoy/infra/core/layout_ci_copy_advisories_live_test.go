package core_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// At each step the webhook listener host, under its rendered grant in CLIENTS, receives the CI copy
// stream's create and delete advisories when the stream's holder makes the stream and deletes it.
func TestTheWebhookListenerHostSeesTheCICopyStreamsAdvisories(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			sides, added := storeSides(t, natsLayout(t, step), topology.CICopiesStream)
			r := startStepRig(t, step, nil, "", added...)
			webhook := static(t, r.s.url, rigWebhook, r.hub.seeds[rigWebhook])
			require.Equal(t, natslayout.ClientsAccount, r.s.account(t, webhook.Conn), "the webhook listener host's account")
			var subs []*natsgo.Subscription
			for _, advisory := range natsgrant.CICopyAdvisories() {
				sub, err := webhook.SubscribeSync(advisory)
				require.NoError(t, err)
				subs = append(subs, sub)
			}
			require.NoError(t, webhook.Flush())
			side := static(t, r.s.url, sides[topology.CICopiesStream].name, sides[topology.CICopiesStream].seed)
			createIn(t, side.Conn, topology.CICopiesStream, topology.CICopiesSubjects)
			require.NoError(t, rigJetStream(t, side.Conn).DeleteStream(rigContext(t), topology.CICopiesStream))
			for i, advisory := range natsgrant.CICopyAdvisories() {
				msg, err := subs[i].NextMsg(testwait.UntilGiveUp(t))
				require.NoError(t, err, "%s did not reach the webhook listener host", advisory)
				require.Equal(t, advisory, msg.Subject)
			}
		})
	}
}
