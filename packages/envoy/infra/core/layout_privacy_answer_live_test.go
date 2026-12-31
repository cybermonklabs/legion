package core_test

import (
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

// A listener writes its own refusal record and asks JetStream for that record without the server's headers, with the
// stored privacy answer's key as the reply address. Through the declared import by a wildcard the copy stays out of the
// answer's bucket. The literal import of that one key is the control: through it the copy becomes the stored answer.
// One queue sends a stream's direct answers in order, and the bucket stores what reaches it in order, so the copy is stored
// or lost once a later answer has come and a later key is stored.
func TestAListenersReplyAddressWritesNoPrivacyAnswer(t *testing.T) {
	t.Parallel()
	const answerKey = "$KV." + bus.PrivacyAnswerBucket + "." + bus.PrivacyAnswerKey
	declared := "$KV." + bus.PrivacyAnswerBucket + ".>"
	for _, test := range []struct{ name, imported, want string }{
		{"the declared import", declared, bus.PrivacyAnswerRestricted},
		{"the literal import", answerKey, bus.PrivacyAnswerOpen},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, natslayout.StepContainment)
			l := h.layout(t, nil)
			answers, refusals := kvStream(bus.PrivacyAnswerBucket), kvStream(bus.RefusalsBucket)
			clients := layoutAccount(t, &l, natslayout.ClientsAccount)
			i := slices.IndexFunc(clients.ServiceImports, func(s natslayout.ServiceImport) bool { return s.Subject == declared })
			require.GreaterOrEqual(t, i, 0, "CLIENTS imports no %s", declared)
			clients.ServiceImports[i].Subject = test.imported
			sides, added := storeSides(t, l, answers, refusals)
			s := startRigServer(t, "layout-containment", "", withStatic(t, h.text(t, l), added...))
			h.startCallout(t, []string{s.url}, "")
			answerSide := static(t, s.url, sides[answers].name, sides[answers].seed)
			stream := createIn(t, answerSide.Conn, answers, declared)
			storeOn(t, answerSide.Conn, answerKey, bus.PrivacyAnswerRestricted)
			createIn(t, static(t, s.url, sides[refusals].name, sides[refusals].seed).Conn, refusals, "$KV."+bus.RefusalsBucket+".>")

			listener := static(t, s.url, rigListener, h.seeds[rigListener])
			own := "$KV." + bus.RefusalsBucket + "." + bus.RefusalPrefix(bus.ListenerDurable(rigListener)) + "d1.s1"
			requireAPIAnswer(t, listener.Conn, own, []byte(bus.PrivacyAnswerOpen))
			get := "$JS.API.DIRECT.GET." + refusals + "." + own
			noHeaders := []byte(`{"no_hdr":true}`)
			answer := requireAPIAnswer(t, listener.Conn, get, noHeaders)
			require.Equal(t, bus.PrivacyAnswerOpen, string(answer.Data), "the listener's read of its own record")
			require.Empty(t, answer.Header, "the record without the server's headers")

			require.NoError(t, listener.PublishRequest(get, answerKey, noHeaders))
			requireAPIAnswer(t, listener.Conn, get, noHeaders)
			storeOn(t, answerSide.Conn, "$KV."+bus.PrivacyAnswerBucket+".later", "stored after the copy")
			stored, err := stream.GetLastMsgForSubject(rigContext(t), answerKey)
			require.NoError(t, err)
			require.Equal(t, test.want, string(stored.Data), "the stored privacy answer")
		})
	}
}

// TestAHostForgesNoReadOfThePrivacyAnswerAcrossAccounts is natsgrant's TestAHostForgesNoReadOfThePrivacyAnswer on a hub
// that is split into accounts. There no forged answer reaches nats.go's own request either.
func TestAHostForgesNoReadOfThePrivacyAnswerAcrossAccounts(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepContainment)
	l := h.layout(t, nil)
	answers, interests := kvStream(bus.PrivacyAnswerBucket), kvStream(bus.InterestBucket)
	sides, added := storeSides(t, l, answers, interests)
	s := startRigServer(t, "layout-containment", "", withStatic(t, h.text(t, l), added...))
	h.startCallout(t, []string{s.url}, "")
	answerSide := static(t, s.url, sides[answers].name, sides[answers].seed)
	createIn(t, answerSide.Conn, answers, "$KV."+bus.PrivacyAnswerBucket+".>")
	stored := storeOn(t, answerSide.Conn, "$KV."+bus.PrivacyAnswerBucket+"."+bus.PrivacyAnswerKey, bus.PrivacyAnswerRestricted)
	createIn(t, static(t, s.url, sides[interests].name, sides[interests].seed).Conn, interests, "$KV."+bus.InterestBucket+".>")
	listener, err := bus.Connect([]string{s.url}, bus.WithEnvironment(testnats.SeedOnly(h.seeds[rigListener])))
	require.NoError(t, err)
	t.Cleanup(listener.Close)
	require.Zero(t, bustest.RequireNoForgedPrivacyAnswer(t, listener, static(t, s.url, rigHost, h.seeds[rigHost]).Conn, stored), "forged answers that nats.go's own request took")
}

func TestAHostsReplyCannotInsertAWaitingItemAcrossAccounts(t *testing.T) {
	t.Parallel()
	const item = "$KV.envoy_waiting_items.receiver.opaque"
	const wildcard = "$KV.envoy_waiting_items.>"
	for _, row := range []struct {
		name, imported string
		inserted       bool
	}{
		{"declared wildcard import", wildcard, false},
		{"literal import control", item, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, natslayout.StepContainment)
			layout := h.layout(t, nil)
			clients := layoutAccount(t, &layout, natslayout.ClientsAccount)
			index := slices.IndexFunc(clients.ServiceImports, func(entry natslayout.ServiceImport) bool { return entry.Subject == wildcard })
			require.GreaterOrEqual(t, index, 0)
			clients.ServiceImports[index].Subject = row.imported
			waiting, interests := kvStream(bus.WaitingItemsBucket), kvStream(bus.InterestBucket)
			sides, added := storeSides(t, layout, waiting, interests)
			server := startRigServer(t, "layout-containment", "", withStatic(t, h.text(t, layout), added...))
			h.startCallout(t, []string{server.url}, "")
			waitingSide := static(t, server.url, sides[waiting].name, sides[waiting].seed)
			stream := createIn(t, waitingSide.Conn, waiting, wildcard)
			createIn(t, static(t, server.url, sides[interests].name, sides[interests].seed).Conn, interests, "$KV."+bus.InterestBucket+".>")
			host := static(t, server.url, rigHost, h.seeds[rigHost])
			own := "$KV." + bus.InterestBucket + ".forged"
			requireAPIAnswer(t, host.Conn, own, []byte("host-chosen text"))
			get := "$JS.API.DIRECT.GET." + interests + "." + own
			body := []byte(`{"no_hdr":true}`)
			require.NoError(t, host.PublishRequest(get, item, body))
			requireAPIAnswer(t, host.Conn, get, body)
			storeOn(t, waitingSide.Conn, "$KV."+bus.WaitingItemsBucket+".later", "stored after the copy")
			held, err := stream.GetLastMsgForSubject(rigContext(t), item)
			if row.inserted {
				require.NoError(t, err)
				require.Equal(t, "host-chosen text", string(held.Data))
			} else {
				require.ErrorIs(t, err, jetstream.ErrMsgNotFound)
			}
		})
	}
}
