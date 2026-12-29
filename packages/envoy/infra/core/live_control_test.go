package core_test

import (
	"strconv"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

// Dispatch reads nothing of the control store at each step, on one server started from the step's
// render. ENVOY_CONTROL is made in the account that holds it, capturing topology.ControlSubjects with no
// allow_direct, holding a canary. The render's Dispatch user, under natsgrant.Dispatch's grant in
// CLIENTS, is refused by its own grant the stream's info, its stored-message get, its direct get, by
// subject and stream-level, and a publish on a control subject, and the canary stays. A CLIENTS client
// allowed every subject draws no responders on a control subject and stores nothing, where the store
// side's own publish is stored. At the containment cut that client also draws no responders on the
// stream's info, stored-message get, consumer create and stored-message delete, and the stream keeps its
// consumers and messages, where the store side's own calls succeed.
func TestDispatchReadsNothingOfTheControlStore(t *testing.T) {
	t.Parallel()
	const (
		control = "ENVOY_CONTROL"
		canary  = "notifications.envoy.control.catchup.visibility"
		witness = "notifications.envoy.control.catchup.witness"
	)
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			sides, added := storeSides(t, l, control)
			everything := &rigStatic{name: "fixture-clients-everything", account: natslayout.ClientsAccount, grant: adminGrant}
			s := startRigServer(t, "layout-"+string(step), "", withStatic(t, h.text(t, l), append(added, everything)...))
			h.startCallout(t, []string{s.url}, "")

			side := static(t, s.url, sides[control].name, sides[control].seed)
			stream, err := rigJetStream(t, side.Conn).CreateStream(rigContext(t), jetstream.StreamConfig{
				Name: control, Subjects: topology.ControlSubjects, Storage: jetstream.MemoryStorage,
			})
			require.NoError(t, err)
			require.False(t, stream.CachedInfo().Config.AllowDirect, "%s allows direct gets", control)
			seq := storeOn(t, side.Conn, canary, "canary")
			stored := streamMsgs(t, stream)

			dispatch := static(t, s.url, rigDispatch, h.seeds[rigDispatch])
			require.Equal(t, natslayout.ClientsAccount, s.account(t, dispatch.Conn), "the account the server holds Dispatch's user in")
			info, get := "$JS.API.STREAM.INFO."+control, "$JS.API.STREAM.MSG.GET."+control
			last := []byte(`{"last_by_subj":"` + canary + `"}`)
			for _, read := range []struct {
				subject string
				body    []byte
			}{
				{info, nil},
				{get, last},
				{"$JS.API.DIRECT.GET." + control + "." + canary, nil},
				{"$JS.API.DIRECT.GET." + control, last},
			} {
				_, err := jsRequest(t, dispatch.Conn, read.subject, read.body)
				v, ok := violationOf(err)
				require.True(t, ok && v == violation{operation: "Publish", subject: read.subject}, "Dispatch's read %s was not refused by its grant: %v", read.subject, err)
				require.Equal(t, stored, streamMsgs(t, stream), "Dispatch's read changed %s", control)
			}

			requireRefusedPublish(t, dispatch, witness, "", []byte("witness"))
			require.Equal(t, stored, streamMsgs(t, stream), "Dispatch's publish changed %s", control)
			clients := static(t, s.url, everything.name, everything.seed)
			requireNotStored(t, clients.Conn, stream, witness)
			requireStored(t, side.Conn, stream, witness)

			if step != natslayout.StepContainment {
				return
			}
			requireNoRespondersTo(t, clients.Conn, info, nil)
			requireNoRespondersTo(t, clients.Conn, get, last)
			require.Equal(t, control, streamInfoName(t, requireAPIAnswer(t, side.Conn, info, nil).Data), "the stream the store side's info names")
			requireAPIAnswer(t, side.Conn, get, last)

			const reader = "fixture-control-reader"
			create := "$JS.API.CONSUMER.CREATE." + control + "." + reader
			config := []byte(`{"stream_name":"` + control + `","config":{"name":"` + reader + `","ack_policy":"explicit"}}`)
			requireNoRespondersTo(t, clients.Conn, create, config)
			require.False(t, consumerExists(t, stream, reader), "CLIENTS' consumer create made %s", reader)
			requireAPIAnswer(t, side.Conn, create, config)
			require.True(t, consumerExists(t, stream, reader), "the store side's consumer create made no %s", reader)

			remove := "$JS.API.STREAM.MSG.DELETE." + control
			body := []byte(`{"seq":` + strconv.FormatUint(seq, 10) + `}`)
			held := streamMsgs(t, stream)
			requireNoRespondersTo(t, clients.Conn, remove, body)
			require.Equal(t, held, streamMsgs(t, stream), "CLIENTS' delete changed %s", control)
			require.True(t, succeeded(t, requireAPIAnswer(t, side.Conn, remove, body)), "the store side's delete of the canary")
			require.Equal(t, held-1, streamMsgs(t, stream), "the store side's delete left %s's message count", control)
		})
	}
}
