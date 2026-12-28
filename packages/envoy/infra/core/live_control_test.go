package core_test

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

type storedMessage struct {
	Message struct {
		Subject string `json:"subject"`
		Seq     uint64 `json:"seq"`
		Data    []byte `json:"data"`
	} `json:"message"`
}

// Dispatch reads the control store through CLIENTS at each step, on one server started from the
// step's render. ENVOY_CONTROL is made in the account that holds it, capturing
// topology.ControlSubjects with no allow_direct, holding a canary. The render's Dispatch user, under
// natsgrant.Dispatch's grant in CLIENTS, gets the stream's info and the canary by its stored-message
// get, last by subject and by sequence, at the stream's leader: through CLIENTS' whole-API import at
// the first hold and its two literal imports at the containment cut. Its direct get of the stream,
// by subject and stream-level, is refused by its own grant, and the canary stays. So is its publish
// on a control subject. A CLIENTS client allowed every subject draws no responders there and stores
// nothing, where the store side's own publish is stored. At the containment cut that client also
// draws no responders on the stream's consumer create and stored-message delete, and the stream
// keeps its consumers and messages, where the store side's own create and delete succeed.
func TestDispatchReadsTheControlStoreThroughCLIENTS(t *testing.T) {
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
			info := requireAPIAnswer(t, dispatch.Conn, "$JS.API.STREAM.INFO."+control, nil)
			require.Equal(t, control, streamInfoName(t, info.Data), "the stream Dispatch's info names")
			for name, body := range map[string]string{
				"last-by-subject": `{"last_by_subj":"` + canary + `"}`,
				"by-sequence":     `{"seq":` + strconv.FormatUint(seq, 10) + `}`,
			} {
				msg := requireAPIAnswer(t, dispatch.Conn, "$JS.API.STREAM.MSG.GET."+control, []byte(body))
				var got storedMessage
				require.NoError(t, json.Unmarshal(msg.Data, &got), "the %s get's answer: %s", name, msg.Data)
				require.Equal(t, canary, got.Message.Subject, "the %s get's subject", name)
				require.Equal(t, seq, got.Message.Seq, "the %s get's sequence", name)
				require.Equal(t, "canary", string(got.Message.Data), "the %s get's body", name)
			}

			for _, get := range []struct{ subject, body string }{
				{"$JS.API.DIRECT.GET." + control + "." + canary, ""},
				{"$JS.API.DIRECT.GET." + control, `{"last_by_subj":"` + canary + `"}`},
			} {
				_, err := jsRequest(t, dispatch.Conn, get.subject, []byte(get.body))
				v, ok := violationOf(err)
				require.True(t, ok && v == violation{operation: "Publish", subject: get.subject}, "Dispatch's direct get %s was not refused by its grant: %v", get.subject, err)
				require.Equal(t, stored, streamMsgs(t, stream), "Dispatch's direct get changed %s", control)
			}

			requireRefusedPublish(t, dispatch, witness, "", []byte("witness"))
			require.Equal(t, stored, streamMsgs(t, stream), "Dispatch's publish changed %s", control)
			clients := static(t, s.url, everything.name, everything.seed)
			requireNotStored(t, clients.Conn, stream, witness)
			requireStored(t, side.Conn, stream, witness)

			if step != natslayout.StepContainment {
				return
			}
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
