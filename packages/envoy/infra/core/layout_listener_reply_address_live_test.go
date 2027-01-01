package core_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

// A listener writes its own refusal record and asks JetStream for that record without the server's headers, with the
// key of another listener's lease as the reply address. Through the declared import by a wildcard the copy stays out of
// the leases' bucket. The literal import of that one key is the control: through it the copy becomes the other
// listener's lease.
// One queue sends a stream's direct answers in order, and the bucket stores what reaches it in order, so the copy is stored
// or lost once a later answer has come and a later key is stored.
func TestAListenersReplyAddressWritesNoLeaseOfAnotherListener(t *testing.T) {
	t.Parallel()
	const held, forged = "the lease that the other listener holds", "a lease that the other listener did not write"
	leaseKey := "$KV." + bus.ListenerStateBucket + "." + bus.ListenerLeaseKey("other-listener")
	declared := "$KV." + bus.ListenerStateBucket + ".>"
	for _, test := range []struct{ name, imported, want string }{
		{"the declared import", declared, held},
		{"the literal import", leaseKey, forged},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, natslayout.StepContainment)
			l := h.layout(t, nil)
			leases, refusals := kvStream(bus.ListenerStateBucket), kvStream(bus.RefusalsBucket)
			clients := layoutAccount(t, &l, natslayout.ClientsAccount)
			i := slices.IndexFunc(clients.ServiceImports, func(s natslayout.ServiceImport) bool { return s.Subject == declared })
			require.GreaterOrEqual(t, i, 0, "CLIENTS imports no %s", declared)
			clients.ServiceImports[i].Subject = test.imported
			sides, added := storeSides(t, l, leases, refusals)
			s := startRigServer(t, "layout-containment", "", withStatic(t, h.text(t, l), added...))
			h.startCallout(t, []string{s.url}, "")
			leaseSide := static(t, s.url, sides[leases].name, sides[leases].seed)
			stream := createIn(t, leaseSide.Conn, leases, declared)
			storeOn(t, leaseSide.Conn, leaseKey, held)
			createIn(t, static(t, s.url, sides[refusals].name, sides[refusals].seed).Conn, refusals, "$KV."+bus.RefusalsBucket+".>")

			listener := static(t, s.url, rigListener, h.seeds[rigListener])
			own := "$KV." + bus.RefusalsBucket + "." + bus.RefusalPrefix(bus.ListenerDurable(rigListener)) + "d1.s1"
			requireAPIAnswer(t, listener.Conn, own, []byte(forged))
			get := "$JS.API.DIRECT.GET." + refusals + "." + own
			noHeaders := []byte(`{"no_hdr":true}`)
			answer := requireAPIAnswer(t, listener.Conn, get, noHeaders)
			require.Equal(t, forged, string(answer.Data), "the listener's read of its own record")
			require.Empty(t, answer.Header, "the record without the server's headers")

			require.NoError(t, listener.PublishRequest(get, leaseKey, noHeaders))
			requireAPIAnswer(t, listener.Conn, get, noHeaders)
			storeOn(t, leaseSide.Conn, "$KV."+bus.ListenerStateBucket+".later", "stored after the copy")
			stored, err := stream.GetLastMsgForSubject(rigContext(t), leaseKey)
			require.NoError(t, err)
			require.Equal(t, test.want, string(stored.Data), "the other listener's lease")
		})
	}
}
