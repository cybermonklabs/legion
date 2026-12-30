package core_test

import (
	"encoding/json"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func TestAStreamUpdateShowsAWaitingItemWhereverItIsAnswered(t *testing.T) {
	t.Parallel()
	const items = "$KV." + bus.WaitingItemsBucket + "."
	waiting, interests := kvStream(bus.WaitingItemsBucket), kvStream(bus.InterestBucket)
	for _, row := range []struct {
		name     string
		step     natslayout.Step
		answered bool
	}{
		{"one account", natslayout.StepNone, true},
		{"first hold", natslayout.StepFirstHold, true},
		{"containment", natslayout.StepContainment, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, row.step)
			l := h.layout(t, nil)
			admin := adminIn("")
			sides, added := map[string]*rigStatic{waiting: admin, interests: admin}, []*rigStatic{admin}
			if row.step != natslayout.StepNone {
				sides, added = storeSides(t, l, waiting, interests)
			}
			s := startRigServer(t, "layout-waiting-copy", "", withStatic(t, h.text(t, l), added...))
			h.startCallout(t, []string{s.url}, "")
			side := func(stream string) *natsgo.Conn {
				return static(t, s.url, sides[stream].name, sides[stream].seed).Conn
			}
			waitingSide := side(waiting)
			store := createIn(t, waitingSide, waiting, items+">")
			bucket := createIn(t, side(interests), interests, "$KV."+bus.InterestBucket+".>")

			t.Run("dispatch copies an item into a bucket", func(t *testing.T) {
				const item, text = items + "receiver.first", "a private text"
				storeOn(t, waitingSide, item, text)
				config := bucket.CachedInfo().Config
				config.Sources = []*jetstream.StreamSource{{Name: waiting}}
				body, err := json.Marshal(config)
				require.NoError(t, err)
				update := "$JS.API.STREAM.UPDATE." + interests
				requireRefusedPublish(t, static(t, s.url, rigHost, h.seeds[rigHost]), update, "", body)
				dispatch := static(t, s.url, rigDispatch, h.seeds[rigDispatch])
				if !row.answered {
					requireNoRespondersTo(t, dispatch.Conn, update, body)
					info, err := bucket.Info(rigContext(t))
					require.NoError(t, err)
					require.Empty(t, info.Config.Sources, "the sources of %s", interests)
					return
				}
				requireAPIAnswer(t, dispatch.Conn, update, body)
				read := testwait.Until(t, "Dispatch to read the item's copy", func() (string, bool) {
					var got struct {
						Message struct {
							Data []byte `json:"data"`
						} `json:"message"`
					}
					msg, err := jsRequest(t, dispatch.Conn, "$JS.API.STREAM.MSG.GET."+interests, []byte(`{"last_by_subj":"`+item+`"}`))
					if err != nil {
						return err.Error(), false
					}
					require.NoError(t, json.Unmarshal(msg.Data, &got), "%s", msg.Data)
					return string(got.Message.Data), true
				})
				require.Equal(t, text, read)
			})

			t.Run("the topology user has each new item sent to it", func(t *testing.T) {
				const copies, text = natsgrant.TopologyInbox + ".copied.", "another private text"
				topology, err := service(t, s.url, natsgrant.KindTopology, "", "")
				require.NoError(t, err)
				copied, err := topology.SubscribeSync(copies + ">")
				require.NoError(t, err)
				require.NoError(t, topology.Flush())
				config := store.CachedInfo().Config
				config.RePublish = &jetstream.RePublish{Source: items + ">", Destination: copies + ">"}
				body, err := json.Marshal(config)
				require.NoError(t, err)
				update := "$JS.API.STREAM.UPDATE." + waiting
				if !row.answered {
					requireNoRespondersTo(t, topology.Conn, update, body)
					info, err := store.Info(rigContext(t))
					require.NoError(t, err)
					require.Nil(t, info.Config.RePublish, "the republish of %s", waiting)
					return
				}
				requireAPIAnswer(t, topology.Conn, update, body)
				storeOn(t, waitingSide, items+"receiver.second", text)
				msg, err := copied.NextMsgWithContext(rigContext(t))
				require.NoError(t, err)
				require.Equal(t, copies+"receiver.second", msg.Subject)
				require.Equal(t, text, string(msg.Data))
			})
		})
	}
}
