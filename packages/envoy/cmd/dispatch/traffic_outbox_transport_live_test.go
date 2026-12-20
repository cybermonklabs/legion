package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestOutboxTransportSurvivesACommittingProcessChange(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is required; this process proof must not skip")
	}
	for _, row := range []struct {
		name, transport string
		role, session   bool
		mixed, empty    bool
		records, later  int
	}{
		{name: "topic", transport: bus.TransportJetStream, records: 2},
		{name: "session", transport: bus.TransportJetStream, session: true, records: 3},
		{name: "role", transport: bus.TransportUnobserved, role: true, records: 3},
		{name: "no_destination", transport: bus.TransportUnobserved, empty: true},
		{name: "mixed_with_earlier_role", transport: bus.TransportUnobserved, role: true, mixed: true, records: 3, later: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newOutboxTransportTrafficRig(t)
			f := r.startOutboxFixture(t, "transport_"+row.name+"_h1", false)
			first := f.process
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("H1:\n%s", first.Output.String())
				}
			})
			const holder, role = "ses_traffic_transport_holder", "traffic-transport-reviewer"
			var standIn *listenertest.StandIn
			var route string
			if row.role || row.session {
				register(t, r.main, trafficSession{id: holder, plugin: trafficPiNew})
				standIn = listenertest.StartStandIn(t, r.admin, holder, listenertest.Done)
				route = "session:" + holder
				if row.role {
					callOK(t, r.main, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, holder, role), http.StatusOK)
					route = "role:" + role
				}
			}

			before := f.metrics(t)
			requireChange(t, "H1 starts with no publications", nil, before, trafficPublished, nil)
			copies := watchIssueCopies(t, r.admin, r.stream, "notifications.>")
			wire, err := r.admin.SubscribeSync("notifications.>")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = wire.Unsubscribe() })
			if err := r.admin.Flush(); err != nil {
				t.Fatal(err)
			}
			var id int64
			var key, commentID string
			var destinations, subjects []string
			topics := make(map[string]string)
			if !row.empty {
				id, key, commentID = f.rig.outboxTransportComment(t, route)
				legacy := contracts.LegacyDispatchIssueSubject(key, "comment.created")
				project := contracts.DispatchIssueSubject("TRAF", key, "comment.created")
				destinations = []string{legacy, project}
				subjects = []string{legacy, project}
				topics[legacy], topics[project] = legacy, project
				if row.role || row.session {
					subject := contracts.LegacyAgentSubject(holder)
					topic := subject
					if row.role {
						topic = contracts.RoleTopicPrefix + role
					}
					destinations = append(destinations, topic)
					subjects = append(subjects, subject)
					topics[subject] = topic
				}
			}
			subjects = append(subjects, contracts.LegacyAgentSubject("s1"))

			firstSamples := before
			if !row.empty {
				progress := testwait.Until(t, "H1 to record every native destination while the mention holds the event", func() (outboxTransportProgress, bool) {
					got := f.outboxTransportProgress(t, id, commentID)
					if got.published {
						t.Fatalf("H1 committed event %d while its mention is pending: %+v", id, got)
					}
					return got, len(got.destinations) >= len(destinations)
				})
				requireOutboxTransportDestinations(t, progress.destinations, destinations)
				if progress.attempts != 0 || progress.publishError != "" || progress.mention != "pending" || len(progress.owed) != 0 {
					t.Fatalf("H1 event %d is not blocked solely by s1's pending mention: %+v", id, progress)
				}
				firstSamples = testwait.Until(t, "H1 to count the acknowledged native records", func() (map[string]float64, bool) {
					got := f.metrics(t)
					return got, got[recordsCell(bus.ProducerDispatchOutbox)] >= float64(row.records)
				})
			}
			requireChange(t, "H1 records without a logical commit", before, firstSamples, trafficPublished,
				published(bus.ProducerDispatchOutbox, "", 0, float64(row.records), 0))
			requireOutboxTransportStored(t, r, id, topics)
			if standIn != nil {
				frame := standIn.Next(t)
				var envelope contracts.Envelope
				if err := json.Unmarshal(frame.Msg.Data, &envelope); err != nil {
					t.Fatalf("decode the destination session's frame: %v", err)
				}
				if envelope.EventID != fmt.Sprintf("dispatch-%d", id) || envelope.Topic != topics[contracts.LegacyAgentSubject(holder)] {
					t.Fatalf("the destination session received %+v, want H1's event %d on %s", envelope, id, route)
				}
				testwait.Until(t, "the destination session to acknowledge H1's actual frame", func() (int, bool) {
					receipts := standIn.Receipts()
					return receipts, receipts >= 2
				})
				t.Logf("H1 %s: frame=%d receipts=%d", route, frame.Number, standIn.Receipts())
			}
			mark := testwait.Until(t, "the wire and stream to contain H1's acknowledged copies", func() (trafficIssueCopyCount, bool) {
				got := copies.count(t, subjects...)
				return got, got.sends >= row.records && got.stored >= row.records
			})
			if mark != (trafficIssueCopyCount{sends: row.records, stored: row.records}) {
				t.Fatalf("H1's native sends and records = %+v, want %d fresh copies", mark, row.records)
			}
			firstLifetime := outboxTransportLifetime(t, firstSamples)
			stopTrafficDispatch(t, first)
			requireNoOutboxTransportWarning(t, first.Output.String())
			requireOutboxWarning(t, first.Output.String(), "", "", 0)
			if got := copies.count(t, subjects...); got != mark {
				t.Fatalf("H1's shutdown changed native copies from %+v to %+v", mark, got)
			}
			requireOutboxTransportWire(t, r, wire, f.prefix, id, topics)

			laterTopics := make(map[string]string)
			var laterStandIns []*listenertest.StandIn
			if row.empty {
				id = f.rig.outboxTransportAppend(t, model.Event{
					Type: "priority.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: model.PriorityEventPayload{ID: "traffic-transport", Change: model.PriorityCreated},
				})
			} else {
				if _, err := f.rig.database.Pool.Exec(testwait.Context(t), `
					update comment_deliveries set state = 'sent' where comment_id = $1 and target = 'session:s1'`, commentID); err != nil {
					t.Fatal(err)
				}
			}
			if row.mixed {
				const laterHolder, laterRole = "ses_traffic_transport_later_holder", "traffic-transport-later-reviewer"
				const claimant = "ses_traffic_transport_claimant"
				for _, session := range []string{laterHolder, claimant} {
					register(t, r.main, trafficSession{id: session, plugin: trafficPiNew})
					laterStandIns = append(laterStandIns, listenertest.StartStandIn(t, r.admin, session, listenertest.Done))
					subjects = append(subjects, contracts.LegacyAgentSubject(session))
				}
				callOK(t, r.main, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, laterHolder, laterRole), http.StatusOK)
				if _, err := f.rig.database.Pool.Exec(testwait.Context(t), `
					update issues set route = $2, claimed_by = $3::jsonb, claimed_at = now() where key = $1`,
					key, "role:"+laterRole, fmt.Sprintf(`{"kind":"session","id":%q}`, claimant)); err != nil {
					t.Fatal(err)
				}
				laterTopics[contracts.LegacyAgentSubject(laterHolder)] = contracts.RoleTopicPrefix + laterRole
				laterTopics[contracts.LegacyAgentSubject(claimant)] = contracts.LegacyAgentSubject(claimant)
				destinations = append(destinations, contracts.RoleTopicPrefix+laterRole, contracts.LegacyAgentSubject(claimant))
			}
			f.due(t, id)
			f.prefix = trafficDispatchPrefix + "_transport_" + row.name + "_h2"
			f.start(t)
			f.rig.awaitPublished(t, id)
			secondSamples := testwait.Until(t, "H2 to count the committed logical publication", func() (map[string]float64, bool) {
				got := f.metrics(t)
				var logical float64
				for _, transport := range []string{bus.TransportCore, bus.TransportJetStream, bus.TransportUnobserved, "other"} {
					logical += got[logicalCell(bus.ProducerDispatchOutbox, transport)]
				}
				return got, logical >= 1
			})
			secondLifetime := outboxTransportLifetime(t, secondSamples)
			if firstLifetime == secondLifetime {
				t.Fatalf("H1 and H2 did not have distinct process lifetimes: %v and %v", firstLifetime, secondLifetime)
			}
			want := published(bus.ProducerDispatchOutbox, row.transport, 1, float64(row.later), 0)
			for _, transport := range []string{bus.TransportCore, bus.TransportJetStream, bus.TransportUnobserved, "other"} {
				if transport != row.transport {
					want[logicalCell(bus.ProducerDispatchOutbox, transport)] = 0
				}
			}
			requireChange(t, "H2 counts only its native records and the committed logical publication", nil, secondSamples, trafficPublished, want)
			requireChange(t, "the retained H1 sample and H2 sample count each native record once", nil,
				sumSamples(firstSamples, secondSamples), trafficPublished,
				published(bus.ProducerDispatchOutbox, row.transport, 1, float64(row.records+row.later), 0))
			committed := f.outboxTransportProgress(t, id, commentID)
			mention := "sent"
			if row.empty {
				mention = ""
			}
			if !committed.published || committed.mention != mention || committed.attempts != 0 || committed.publishError != "" || len(committed.owed) != 0 {
				t.Fatalf("H2 did not commit the event with its destinations settled: %+v", committed)
			}
			requireOutboxTransportDestinations(t, committed.destinations, destinations)
			requireOutboxTransportStored(t, r, id, laterTopics)
			for _, session := range laterStandIns {
				frame := session.Next(t)
				var envelope contracts.Envelope
				if err := json.Unmarshal(frame.Msg.Data, &envelope); err != nil {
					t.Fatal(err)
				}
				if envelope.EventID != fmt.Sprintf("dispatch-%d", id) {
					t.Fatalf("H2's destination received %+v, want event %d", envelope, id)
				}
				testwait.Until(t, "the destination session to acknowledge H2's actual frame", func() (int, bool) {
					receipts := session.Receipts()
					return receipts, receipts >= 2
				})
			}
			stopTrafficDispatch(t, f.process)
			wantCopies := trafficIssueCopyCount{sends: row.records + row.later, stored: row.records + row.later}
			if got := copies.count(t, subjects...); got != wantCopies {
				t.Fatalf("H2's native copies = %+v, want %+v after H1's %+v", got, wantCopies, mark)
			}
			requireOutboxTransportWire(t, r, wire, f.prefix, id, laterTopics)
			requireNoOutboxTransportWarning(t, f.process.Output.String())
			requireOutboxWarning(t, f.process.Output.String(), "", "", 0)
			t.Logf("event=%d H1 prefix=%s lifetime=%v records=%d; H2 prefix=%s lifetime=%v logical=%s records=%d retries=0 native copies=%+v",
				id, trafficDispatchPrefix+"_transport_"+row.name+"_h1", firstLifetime, row.records, f.prefix, secondLifetime, row.transport, row.later, wantCopies)
		})
	}
}

func newOutboxTransportTrafficRig(t *testing.T) *trafficRig {
	t.Helper()
	r := &trafficRig{
		server: testnats.StartGranted(t),
		binary: listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
			"github.com/sjawhar/envoy/internal/metrics.maxWindowBuild=" + trafficWindow.String(),
		}}),
	}
	bustest.ProvisionStream(t, []string{r.server.AdminURL}, testnatsstream.Settings{})
	r.main = r.start(t, trafficListener{
		machine: "traffic-outbox-transport", url: r.server.AdminURL, prefix: trafficMainPrefix + "_outbox_transport",
	})
	r.admin, r.js, r.stream = openTrafficStream(t, r.server.AdminURL)
	return r
}

func (r *trafficRig) outboxTransportComment(t *testing.T, route string) (int64, string, string) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := r.database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TRAF', 'Traffic', 'alice')`); err != nil {
		t.Fatal(err)
	}
	number := int(r.names.Add(1))
	key := fmt.Sprintf("TRAF-%d", number)
	if _, err := r.database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ($1, 'TRAF', $2, 'A transport proof issue', nullif($3, ''), '{"kind":"user","id":"alice"}', 'U')`, key, number, route); err != nil {
		t.Fatal(err)
	}
	var root, reply string
	if err := r.database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ($1, '{"kind":"session","id":"s1"}', 'A draft') returning id::text`, key).Scan(&root); err != nil {
		t.Fatal(err)
	}
	if err := r.database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body, reply_to)
		values ($1, '{"kind":"user","id":"alice"}', '@s1 review this', $2) returning id::text`, key, root).Scan(&reply); err != nil {
		t.Fatal(err)
	}
	if _, err := r.database.Pool.Exec(ctx, `
		insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s1', 'steer')`, reply); err != nil {
		t.Fatal(err)
	}
	// A live future claim leaves the pending mention to this fixture, not the delivery sweep.
	if _, err := r.database.Pool.Exec(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at, claimed_at)
		values ($1, 'session:s1', 1, 'steer', 's1', 'pending', now() + interval '1 hour', now() + interval '1 hour')`, reply); err != nil {
		t.Fatal(err)
	}
	return r.outboxTransportAppend(t, model.Event{
		IssueKey: &key, Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: reply, IssueKey: &key, Body: "@s1 review this", ReplyTo: &root,
			Mentions: []model.Mention{{Target: "session:s1", Delivery: "steer", SessionID: new("s1")}},
		}},
	}), key, reply
}

func (r *trafficRig) outboxTransportAppend(t *testing.T, event model.Event) int64 {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var appended model.Event
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		return r.events.QueueAppend(batch, event, func(event model.Event) { appended = event })
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return appended.ID
}

type outboxTransportProgress struct {
	published    bool
	destinations []string
	attempts     int
	publishError string
	owed         []string
	mention      string
}

func (f *trafficOutboxFixture) outboxTransportProgress(t *testing.T, id int64, commentID string) outboxTransportProgress {
	t.Helper()
	var got outboxTransportProgress
	if err := f.rig.database.Pool.QueryRow(testwait.Context(t), `
		select e.published_at is not null, e.published_destinations, e.attempt_count,
		       coalesce(e.publish_error, ''), e.owed_keys, coalesce(d.state, '')
		from events e left join comment_deliveries d
		  on d.comment_id = nullif($2, '')::uuid and d.target = 'session:s1'
		where e.id = $1`, id, commentID).Scan(&got.published, &got.destinations, &got.attempts, &got.publishError, &got.owed, &got.mention); err != nil {
		t.Fatal(err)
	}
	return got
}

func requireOutboxTransportDestinations(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("published destinations = %v, want %v", got, want)
	}
}

func requireOutboxTransportStored(t *testing.T, r *trafficRig, id int64, topics map[string]string) {
	t.Helper()
	for subject, topic := range topics {
		stored, err := r.stream.GetLastMsgForSubject(testwait.Context(t), subject)
		if err != nil {
			t.Fatalf("read the stored copy on %s: %v", subject, err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(stored.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.EventID != fmt.Sprintf("dispatch-%d", id) || envelope.Topic != topic || envelope.Source != "dispatch" {
			t.Fatalf("stored %+v on %s, want event %d with topic %s", envelope, subject, id, topic)
		}
	}
}

// requireOutboxTransportWire attributes each native send since the last read to the process by its
// reply subject: DISPATCH_NATS_INBOX_PREFIX names the inbox of both its JetStream publishes and its
// role forwards' core requests, while the listener's relay frames and receipts carry its own.
func requireOutboxTransportWire(t *testing.T, r *trafficRig, wire *natsgo.Subscription, prefix string, id int64, topics map[string]string) {
	t.Helper()
	if err := r.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	pending, _, err := wire.Pending()
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]int)
	for range pending {
		msg, err := wire.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(msg.Reply, prefix+".") {
			continue
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatalf("decode %s's native send on %s: %v", prefix, msg.Subject, err)
		}
		topic, ok := topics[msg.Subject]
		if !ok || envelope.EventID != fmt.Sprintf("dispatch-%d", id) || envelope.Topic != topic || envelope.Source != "dispatch" {
			t.Fatalf("%s sent an unexpected native copy on %s: %+v", prefix, msg.Subject, envelope)
		}
		forward := msg.Subject != topic
		if forward != strings.HasPrefix(envelope.DedupeKey, contracts.RoleForwardDedupePrefix) || forward != strings.HasPrefix(topic, contracts.RoleTopicPrefix) {
			t.Fatalf("%s's send on %s for topic %s has dedupe key %q, want a role forward exactly where the topic is a role's", prefix, msg.Subject, topic, envelope.DedupeKey)
		}
		if msg.Header.Get(natsgo.MsgIdHdr) != bus.ForwardMsgID(envelope.DedupeKey, msg.Subject) {
			t.Fatalf("%s's send on %s has headers %v, want the message id of its dedupe key", prefix, msg.Subject, msg.Header)
		}
		got[msg.Subject]++
	}
	for subject := range topics {
		if got[subject] != 1 {
			t.Fatalf("%s native sends on %s = %d, want 1", prefix, subject, got[subject])
		}
	}
}

func outboxTransportLifetime(t *testing.T, samples map[string]float64) [4]float64 {
	t.Helper()
	var lifetime [4]float64
	for part := range lifetime {
		cell := fmt.Sprintf(`%s{part=%q}`, metrics.LifetimeIDMetric, strconv.Itoa(part))
		value, ok := samples[cell]
		if !ok {
			t.Fatalf("Dispatch serves no process lifetime part %s", cell)
		}
		lifetime[part] = value
	}
	return lifetime
}

func requireNoOutboxTransportWarning(t *testing.T, output string) {
	t.Helper()
	for line := range strings.Lines(output) {
		if strings.Contains(line, "transport_unobserved") || strings.Contains(line, "logical publish transport unobserved") {
			t.Errorf("a no-send commit logged a transport warning: %s", line)
		}
	}
}
