package core_test

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natslayout"
)

type markStreamInfo struct {
	Config struct {
		Name string `json:"name"`
	} `json:"config"`
	State struct {
		Subjects map[string]uint64 `json:"subjects"`
	} `json:"state"`
}

// Dispatch and the listeners read the session marks through CLIENTS at each step, on one server
// started from the step's render. envoy_session_marks is made in the account that holds it, with
// allow_direct as nats.go makes every bucket, holding one mark, and envoy_session_ends beside it.
// The render's Dispatch, listener, listener host and webhook listener users, each in CLIENTS under
// its natsgrant grant, get the stream's info filtered to the mark records, which lists the mark,
// the mark by its stored-message get last by subject at the stream's leader, and the mark by its
// direct get: through CLIENTS' whole-API import at the first hold, and at the containment cut
// through its three same-name imports from the account that holds the bucket. The host's and the
// daemon's users, in CLIENTS with no read of the bucket in their grants, are refused each read by
// their own grants. At the containment cut a CLIENTS client allowed every subject gets the three
// reads answered, and draws no responders on a mark's write, the stream's message delete, purge and
// consumer create, its direct get with no key in the subject, and the ends bucket's info and
// stored-message get; the stream keeps its messages and makes no consumer, where the store side's
// own consumer create, message delete and ends info succeed. The subjects are written here as
// literals.
func TestDispatchAndTheListenersReadTheSessionMarksThroughCLIENTS(t *testing.T) {
	t.Parallel()
	const (
		bucket = "envoy_session_marks"
		marks  = "KV_envoy_session_marks"
		ends   = "KV_envoy_session_ends"
		key    = "$KV.envoy_session_marks.mark.s1"
		body   = "suspended"
	)
	reads := []struct{ name, subject, body string }{
		{"stream-info", "$JS.API.STREAM.INFO." + marks, `{"subjects_filter":"$KV.envoy_session_marks.mark.>"}`},
		{"stored-message-get", "$JS.API.STREAM.MSG.GET." + marks, `{"last_by_subj":"` + key + `"}`},
		{"direct-get", "$JS.API.DIRECT.GET." + marks + "." + key, ""},
	}
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, step)
			l := h.layout(t, nil)
			sides, added := storeSides(t, l, marks, ends)
			everything := &rigStatic{name: "fixture-clients-everything", account: natslayout.ClientsAccount, grant: adminGrant}
			s := startRigServer(t, "layout-"+string(step), "", withStatic(t, h.text(t, l), append(added, everything)...))
			h.startCallout(t, []string{s.url}, "")

			side := static(t, s.url, sides[marks].name, sides[marks].seed)
			kv, err := rigJetStream(t, side.Conn).CreateKeyValue(rigContext(t), jetstream.KeyValueConfig{Bucket: bucket, Storage: jetstream.MemoryStorage})
			require.NoError(t, err)
			endsSide := static(t, s.url, sides[ends].name, sides[ends].seed)
			_, err = rigJetStream(t, endsSide.Conn).CreateKeyValue(rigContext(t), jetstream.KeyValueConfig{Bucket: "envoy_session_ends", Storage: jetstream.MemoryStorage})
			require.NoError(t, err)
			stream, err := rigJetStream(t, side.Conn).Stream(rigContext(t), marks)
			require.NoError(t, err)
			require.True(t, stream.CachedInfo().Config.AllowDirect, "%s allows no direct get", marks)
			seq, err := kv.Put(rigContext(t), "mark.s1", []byte(body))
			require.NoError(t, err)
			held := streamMsgs(t, stream)

			requireReadsTheMark := func(t *testing.T, c *rigClient, who string) {
				t.Helper()
				info := requireAPIAnswer(t, c.Conn, reads[0].subject, []byte(reads[0].body))
				var listed markStreamInfo
				require.NoError(t, json.Unmarshal(info.Data, &listed), "%s's stream info: %s", who, info.Data)
				require.Equal(t, marks, listed.Config.Name, "the stream %s's info names", who)
				require.Equal(t, map[string]uint64{key: 1}, listed.State.Subjects, "the marks %s's info lists", who)

				msg := requireAPIAnswer(t, c.Conn, reads[1].subject, []byte(reads[1].body))
				var got storedMessage
				require.NoError(t, json.Unmarshal(msg.Data, &got), "%s's stored-message get: %s", who, msg.Data)
				require.Equal(t, key, got.Message.Subject, "the subject of %s's stored-message get", who)
				require.Equal(t, seq, got.Message.Seq, "the sequence of %s's stored-message get", who)
				require.Equal(t, body, string(got.Message.Data), "the body of %s's stored-message get", who)

				direct := requireAPIAnswer(t, c.Conn, reads[2].subject, nil)
				require.Equal(t, key, direct.Header.Get("Nats-Subject"), "the subject of %s's direct get", who)
				require.Equal(t, strconv.FormatUint(seq, 10), direct.Header.Get("Nats-Sequence"), "the sequence of %s's direct get", who)
				require.Equal(t, body, string(direct.Data), "the body of %s's direct get", who)
			}

			for _, reader := range []string{rigDispatch, rigListener, rigListenerHost, rigWebhook} {
				t.Run(reader, func(t *testing.T) {
					c := static(t, s.url, reader, h.seeds[reader])
					require.Equal(t, natslayout.ClientsAccount, s.account(t, c.Conn), "the account the server holds %s in", reader)
					requireReadsTheMark(t, c, reader)
				})
			}
			for _, refused := range []string{rigHost, rigDaemon} {
				t.Run(refused, func(t *testing.T) {
					c := static(t, s.url, refused, h.seeds[refused])
					require.Equal(t, natslayout.ClientsAccount, s.account(t, c.Conn), "the account the server holds %s in", refused)
					for _, read := range reads {
						_, err := jsRequest(t, c.Conn, read.subject, []byte(read.body))
						v, ok := violationOf(err)
						require.True(t, ok && v == violation{operation: "Publish", subject: read.subject},
							"%s's %s was not refused by its grant: %v", refused, read.name, err)
					}
				})
			}
			require.Equal(t, held, streamMsgs(t, stream), "the reads changed %s", marks)

			if step != natslayout.StepContainment {
				return
			}
			clients := static(t, s.url, everything.name, everything.seed)
			requireReadsTheMark(t, clients, everything.name)
			const reader = "fixture-marks-reader"
			create := "$JS.API.CONSUMER.CREATE." + marks + "." + reader
			config := `{"stream_name":"` + marks + `","config":{"name":"` + reader + `","ack_policy":"explicit"}}`
			remove := "$JS.API.STREAM.MSG.DELETE." + marks
			bySeq := `{"seq":` + strconv.FormatUint(seq, 10) + `}`
			for _, call := range []struct{ name, subject, body string }{
				{"mark-write", "$KV.envoy_session_marks.mark.s2", body},
				{"message-delete", remove, bySeq},
				{"purge", "$JS.API.STREAM.PURGE." + marks, ""},
				{"consumer-create", create, config},
				{"direct-get-without-key", "$JS.API.DIRECT.GET." + marks, `{"last_by_subj":"` + key + `"}`},
				{"ends-info", "$JS.API.STREAM.INFO." + ends, ""},
				{"ends-get", "$JS.API.STREAM.MSG.GET." + ends, `{"last_by_subj":"$KV.envoy_session_ends.s1"}`},
			} {
				t.Run(call.name, func(t *testing.T) {
					requireNoRespondersTo(t, clients.Conn, call.subject, []byte(call.body))
				})
			}
			require.Equal(t, held, streamMsgs(t, stream), "CLIENTS' calls changed %s", marks)
			require.False(t, consumerExists(t, stream, reader), "CLIENTS' consumer create made %s", reader)

			require.Equal(t, ends, streamInfoName(t, requireAPIAnswer(t, endsSide.Conn, "$JS.API.STREAM.INFO."+ends, nil).Data), "the store side's info of %s", ends)
			requireAPIAnswer(t, side.Conn, create, []byte(config))
			require.True(t, consumerExists(t, stream, reader), "the store side's consumer create made no %s", reader)
			// A KV stream denies message deletes, so the store side's delete draws the stream's own
			// refusal, 10057, where CLIENTS' drew no responders: the call reaches the stream.
			_, err := jsRequest(t, side.Conn, remove, []byte(bySeq))
			var refusal *jetstream.APIError
			require.ErrorAs(t, err, &refusal, "the store side's delete of the mark reached no stream")
			require.EqualValues(t, 10057, refusal.ErrorCode, "the store side's delete of the mark: %v", refusal)
			require.Equal(t, held, streamMsgs(t, stream), "the store side's refused delete changed %s", marks)
		})
	}
}
