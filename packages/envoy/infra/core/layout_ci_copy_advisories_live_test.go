package core_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	ciCopyCreatedAdvisory = "$JS.EVENT.ADVISORY.STREAM.CREATED.ENVOY_CI_COPIES"
	ciCopyDeletedAdvisory = "$JS.EVENT.ADVISORY.STREAM.DELETED.ENVOY_CI_COPIES"
	ciCopyLifecycles      = 16
)

// At each step the webhook listener host receives both advisories from the stream's holder.
// A fixed batch lets the test check the crossing even if the stream sender exits before
// emitting some deletes. It requires a complete crossing and reports lifecycles where
// neither observer recorded a delete.
func TestTheWebhookListenerHostSeesTheCICopyStreamsAdvisories(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			holder := map[natslayout.Step]string{
				natslayout.StepFirstHold:   natslayout.JetStreamAccount,
				natslayout.StepContainment: natslayout.StoreAccount,
			}[step]
			sides, added := storeSides(t, natsLayout(t, step), topology.CICopiesStream)
			admin := sides[topology.CICopiesStream]
			tap := &rigStatic{
				name: "ci-copy-advisory-tap", account: holder,
				grant: natsgrant.Permissions{
					Publish:   []string{"_INBOX.>"},
					Subscribe: []string{ciCopyCreatedAdvisory, ciCopyDeletedAdvisory},
				},
			}
			r := startStepRig(t, step, nil, "", append(added, tap)...)
			side := static(t, r.s.url, admin.name, admin.seed)
			require.Equal(t, holder, r.s.account(t, side.Conn), "the CI copy stream's holder")
			source := static(t, r.s.url, tap.name, tap.seed)
			require.Equal(t, holder, r.s.account(t, source.Conn), "the advisory tap's account")
			webhook := static(t, r.s.url, rigWebhook, r.hub.seeds[rigWebhook])
			require.Equal(t, natslayout.ClientsAccount, r.s.account(t, webhook.Conn), "the webhook listener host's account")
			ordinary := static(t, r.s.url, rigListenerHost, r.hub.seeds[rigListenerHost])
			require.Equal(t, natslayout.ClientsAccount, r.s.account(t, ordinary.Conn), "the ordinary listener host's account")

			ctx, cancel := context.WithTimeout(rigContext(t), 10*time.Second)
			defer cancel()
			for _, subject := range []string{ciCopyCreatedAdvisory, ciCopyDeletedAdvisory} {
				before := ordinary.LastError()
				_, err := ordinary.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, ordinary.FlushWithContext(ctx))
				after := ordinary.LastError()
				v, ok := violationOf(after)
				require.True(t, ok && after != before && v == (violation{operation: "Subscription", subject: subject}),
					"ungranted listener host subscription to %s was not refused: %v", subject, after)
			}

			observers := [2]ciCopyObserver{
				watchCICopyAdvisories(t, ctx, source.Conn, "holder"),
				watchCICopyAdvisories(t, ctx, webhook.Conn, "webhook listener host"),
			}
			ordinaryID, err := ordinary.GetClientID()
			require.NoError(t, err)
			for _, subject := range []string{ciCopyCreatedAdvisory, ciCopyDeletedAdvisory} {
				require.Equal(t, [2]int64{}, ciCopyAdvisoryCounts(t, r.s.srv, holder, subject, observers, ordinaryID))
			}

			var lifecycles [ciCopyLifecycles]ciCopyLifecycle
			createIDs := make(map[string]bool)
			js := rigJetStream(t, side.Conn)
			for i := range lifecycles {
				lifecycle := &lifecycles[i]
				started := time.Now().UTC()
				if i > 0 {
					require.True(t, started.After(lifecycles[i-1].deleteEnded), "overlapping stream lifecycles")
				}
				stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
					Name: topology.CICopiesStream, Subjects: []string{topology.CICopiesSubjects},
					Storage: jetstream.MemoryStorage, AllowDirect: true, MaxMsgsPerSubject: 8,
				})
				require.NoError(t, err, "create CI copy stream for lifecycle %d", i+1)
				lifecycle.created = stream.CachedInfo().Created
				require.False(t, lifecycle.created.Before(started), "a pre-existing CI copy stream")
				var creations [2]natsserver.JSStreamActionAdvisory
				for j, observer := range observers {
					msg, err := observer.created.NextMsgWithContext(ctx)
					require.NoError(t, err, "%s did not reach the %s for lifecycle %d", ciCopyCreatedAdvisory, observer.name, i+1)
					creations[j] = ciCopyAdvisory(t, msg, ciCopyCreatedAdvisory, natsserver.CreateEvent)
				}
				require.Equal(t, creations[0], creations[1], "create advisory for lifecycle %d", i+1)
				creation := creations[0]
				require.False(t, createIDs[creation.ID], "duplicate create advisory %s", creation.ID)
				createIDs[creation.ID] = true
				lifecycle.deleteStarted = time.Now().UTC()
				require.False(t, creation.Time.Before(lifecycle.created) || creation.Time.After(lifecycle.deleteStarted),
					"create advisory %s is outside lifecycle %d", creation.ID, i+1)
				require.NoError(t, js.DeleteStream(ctx, topology.CICopiesStream))
				lifecycle.deleteEnded = time.Now().UTC()
				require.False(t, lifecycle.deleteEnded.Before(lifecycle.deleteStarted), "clock moved during stream deletion")
			}

			collectCICopyDeletes(t, ctx, observers, lifecycles[:], createIDs, func() [2]int64 {
				return ciCopyAdvisoryCounts(t, r.s.srv, holder, ciCopyDeletedAdvisory, observers, ordinaryID)
			})
			for _, observer := range observers {
				require.True(t, observer.conn.IsConnected(), "%s disconnected during advisory observation", observer.name)
				require.NoError(t, observer.conn.LastError(), "%s connection", observer.name)
				dropped, err := observer.deleted.Dropped()
				require.NoError(t, err)
				require.Zero(t, dropped, "%s dropped delete advisories", observer.name)
			}
			require.Equal(t, [2]int64{ciCopyLifecycles, ciCopyLifecycles}, ciCopyAdvisoryCounts(t, r.s.srv, holder, ciCopyCreatedAdvisory, observers, ordinaryID))
			require.NoError(t, ctx.Err(), "advisory observation deadline")
			matched := 0
			for i, lifecycle := range lifecycles {
				from, to := lifecycle.deletes[0], lifecycle.deletes[1]
				switch {
				case from.ID == "" && to.ID == "":
					t.Logf("lifecycle %d created at %s: no delete advisory observed in %s within the observation window", i+1, lifecycle.created, holder)
				case from != to:
					t.Errorf("lifecycle %d created at %s: delete advisory differs at %s and webhook, holder ID %q webhook ID %q",
						i+1, lifecycle.created, holder, from.ID, to.ID)
				default:
					matched++
				}
			}
			t.Logf("matched %d/%d genuine delete advisories from %s to the webhook listener host", matched, ciCopyLifecycles, holder)
			require.Positive(t, matched, "no genuine delete advisory crossed from %s to the webhook listener host", holder)
		})
	}
}

func TestSessionServingListenersProveCICopyAbsenceThroughAccountImports(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			in := productionInputs(t, []string{rigEdge})
			layout := declaredStep(t, step, in)
			sides, added := storeSides(t, layout, topology.CICopiesStream)
			r := startStepRig(t, step, &in, "", added...)
			admin := sides[topology.CICopiesStream]
			side := static(t, r.s.url, admin.name, admin.seed)
			holder := natslayout.JetStreamAccount
			if step == natslayout.StepContainment {
				holder = natslayout.StoreAccount
			}
			require.Equal(t, holder, r.s.account(t, side.Conn))
			ctx := rigContext(t)
			stream, err := rigJetStream(t, side.Conn).CreateStream(ctx, jetstream.StreamConfig{
				Name: topology.CICopiesStream, Subjects: []string{topology.CICopiesSubjects},
				Storage: jetstream.MemoryStorage,
			})
			require.NoError(t, err)
			subject := "envoy.ci.copies.acme.widgets.workflow_job.completed"
			storeOn(t, side.Conn, subject, "first")
			deleted := storeOn(t, side.Conn, subject, "deleted")
			retained := storeOn(t, side.Conn, subject, "retained")
			require.NoError(t, stream.DeleteMsg(ctx, deleted))
			epoch := bus.StreamEpoch(stream.CachedInfo().Created)
			for _, name := range []string{rigListener, rigListenerHost, "service-listener", "service-edge-listener"} {
				t.Run(name, func(t *testing.T) {
					options := []bus.ConnectOption{bus.WithStreamMessageReads(), bus.WithEnvironment(testnats.SeedOnly(""))}
					switch name {
					case rigListener, rigListenerHost:
						options = append(options, bus.WithEnvironment(testnats.SeedOnly(r.hub.seeds[name])))
					default:
						kind := natsgrant.KindListener
						if name == "service-edge-listener" {
							kind = natsgrant.KindEdgeListener
							options = append(options, bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix(rigEdge)))
						}
						options = append(options, bus.WithCredential(natsgo.UserInfo(rigService(t, kind).user, rigTokenOf(kind)), nil))
					}
					client, err := bus.Connect([]string{r.s.url}, options...)
					require.NoError(t, err)
					t.Cleanup(client.Close)
					require.Equal(t, natslayout.ClientsAccount, r.s.account(t, client.Conn))
					targets := []bus.SequenceTarget{{Sequence: deleted}, {Sequence: retained}, {Sequence: retained + 1}}
					results := client.ReadSequencePresence(ctx, topology.CICopiesStream, bus.SequenceBinding{Epoch: epoch}, targets)
					require.Len(t, results, 3)
					require.Equal(t, bus.SequenceAbsent, results[0].Presence, "%+v", results[0])
					require.NoError(t, results[0].Err)
					require.Equal(t, bus.SequencePresent, results[1].Presence, "%+v", results[1])
					require.NoError(t, results[1].Err)
					require.Equal(t, bus.SequenceUnknown, results[2].Presence, "%+v", results[2])
					require.Error(t, results[2].Err)
					wrongEpoch := client.ReadSequencePresence(ctx, topology.CICopiesStream, bus.SequenceBinding{Epoch: epoch + 1}, targets[:1])
					require.Equal(t, bus.SequenceUnknown, wrongEpoch[0].Presence, "%+v", wrongEpoch[0])
					require.Error(t, wrongEpoch[0].Err)
					body, err := client.JS().GetMsg(topology.CICopiesStream, retained, natsgo.Context(ctx))
					require.NoError(t, err)
					require.Equal(t, []byte("retained"), body.Data)
				})
			}
			info, err := stream.Info(ctx)
			require.NoError(t, err)
			require.Equal(t, uint64(2), info.State.Msgs)
		})
	}
}

type ciCopyObserver struct {
	name    string
	conn    *natsgo.Conn
	id      uint64
	created *natsgo.Subscription
	deleted *natsgo.Subscription
	deletes chan *natsgo.Msg
}

func watchCICopyAdvisories(t *testing.T, ctx context.Context, conn *natsgo.Conn, name string) ciCopyObserver {
	t.Helper()
	created, err := conn.SubscribeSync(ciCopyCreatedAdvisory)
	require.NoError(t, err)
	deletes := make(chan *natsgo.Msg, ciCopyLifecycles+1)
	deleted, err := conn.ChanSubscribe(ciCopyDeletedAdvisory, deletes)
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(ctx))
	require.NoError(t, conn.LastError(), "%s advisory subscriptions", name)
	id, err := conn.GetClientID()
	require.NoError(t, err)
	return ciCopyObserver{name: name, conn: conn, id: id, created: created, deleted: deleted, deletes: deletes}
}

func ciCopyAdvisoryCounts(t *testing.T, server *natsserver.Server, holder, subject string, observers [2]ciCopyObserver, ordinaryID uint64) [2]int64 {
	t.Helper()
	stats, err := server.Subsz(&natsserver.SubszOptions{Account: holder, Test: subject, Subscriptions: true})
	require.NoError(t, err)
	var registered [2]int
	var counts [2]int64
	for _, sub := range stats.Subs {
		if sub.Subject != subject {
			continue
		}
		require.NotEqual(t, ordinaryID, sub.Cid, "ungranted listener host import shadow for %s in %s", subject, holder)
		for i, observer := range observers {
			if observer.id == sub.Cid {
				registered[i]++
				counts[i] += sub.Msgs
			}
		}
	}
	require.Equal(t, 1, registered[0], "holder subscription for %s in %s", subject, holder)
	require.Equal(t, 1, registered[1], "webhook import shadow for %s in %s", subject, holder)
	return counts
}

func ciCopyAdvisory(t *testing.T, msg *natsgo.Msg, subject string, action natsserver.ActionAdvisoryType) natsserver.JSStreamActionAdvisory {
	t.Helper()
	require.NotNil(t, msg, "%s subscription closed", subject)
	require.Equal(t, subject, msg.Subject)
	var event natsserver.JSStreamActionAdvisory
	require.NoError(t, json.Unmarshal(msg.Data, &event), "%s payload", subject)
	require.Equal(t, "io.nats.jetstream.advisory.v1.stream_action", event.Type)
	require.Equal(t, "ENVOY_CI_COPIES", event.Stream)
	require.Equal(t, action, event.Action)
	require.NotEmpty(t, event.ID)
	return event
}

type ciCopyLifecycle struct {
	created, deleteStarted, deleteEnded time.Time
	deletes                             [2]natsserver.JSStreamActionAdvisory
}

func collectCICopyDeletes(t *testing.T, ctx context.Context, observers [2]ciCopyObserver, lifecycles []ciCopyLifecycle, createIDs map[string]bool, routed func() [2]int64) [2]int64 {
	t.Helper()
	var collected [2]int64
	deleteIDs := make(map[string]int)
	record := func(from int, msg *natsgo.Msg) {
		event := ciCopyAdvisory(t, msg, ciCopyDeletedAdvisory, natsserver.DeleteEvent)
		i := slices.IndexFunc(lifecycles, func(lifecycle ciCopyLifecycle) bool {
			return !event.Time.Before(lifecycle.deleteStarted) && !event.Time.After(lifecycle.deleteEnded)
		})
		require.NotEqual(t, -1, i, "%s saw delete %s stamped %s outside every delete request", observers[from].name, event.ID, event.Time)
		previous, alreadySeen := deleteIDs[event.ID]
		require.False(t, createIDs[event.ID] || (alreadySeen && previous != i), "reused advisory ID %s", event.ID)
		lifecycle := &lifecycles[i]
		require.Empty(t, lifecycle.deletes[from].ID, "%s saw two deletes for lifecycle %d", observers[from].name, i+1)
		lifecycle.deletes[from] = event
		deleteIDs[event.ID] = i
		collected[from]++
	}

	cutoff := time.NewTimer(2 * time.Second)
	defer cutoff.Stop()
collect:
	for range 2 * len(lifecycles) {
		select {
		case msg := <-observers[0].deletes:
			record(0, msg)
		case msg := <-observers[1].deletes:
			record(1, msg)
		case <-cutoff.C:
			break collect
		case <-ctx.Done():
			t.Fatalf("advisory observation deadline: %v", ctx.Err())
		}
	}
	for _, observer := range observers {
		require.NoError(t, observer.conn.FlushWithContext(ctx), "flush pending advisories for the %s", observer.name)
	}
	for _, observer := range observers {
		pending, _, err := observer.created.Pending()
		require.NoError(t, err)
		require.Zero(t, pending, "%s has excess create advisories", observer.name)
	}
	for {
		for from, observer := range observers {
			for range len(observer.deletes) {
				record(from, <-observer.deletes)
			}
		}
		want := routed()
		require.NoError(t, ctx.Err(), "advisory observation deadline")
		for from := range observers {
			require.GreaterOrEqual(t, want[from], collected[from], "%s delete subscription count", observers[from].name)
		}
		if want == collected {
			for _, lifecycle := range lifecycles {
				if lifecycle.deletes[0].ID == "" && lifecycle.deletes[1].ID != "" {
					want[0] = collected[0] + 1
				}
				if lifecycle.deletes[1].ID == "" && lifecycle.deletes[0].ID != "" {
					want[1] = collected[1] + 1
				}
			}
			if want == collected {
				if len(observers[0].deletes) != 0 || len(observers[1].deletes) != 0 {
					continue
				}
				return collected
			}
		}
		for from, count := range want {
			for collected[from] < count {
				select {
				case msg := <-observers[from].deletes:
					record(from, msg)
				case <-ctx.Done():
					t.Fatalf("the %s observed %d of at least %d delete advisories: %v", observers[from].name, collected[from], count, ctx.Err())
				}
			}
		}
	}
}
