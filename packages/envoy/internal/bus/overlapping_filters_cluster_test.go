package bus

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const overlappingSubjectFilters = jetstream.ErrorCode(10138)

func addSessionConsumer(t *testing.T, js nats.JetStreamContext, sessionID string, filters []string, start uint64) {
	t.Helper()
	config := &nats.ConsumerConfig{
		Durable: fixedName(t, sessionID), AckPolicy: nats.AckExplicitPolicy,
		DeliverPolicy: nats.DeliverByStartSequencePolicy, OptStartSeq: start, FilterSubjects: filters,
	}
	if _, err := js.AddConsumer(Stream, config, testnats.MaxWait(t)); err != nil {
		t.Fatalf("add the consumer of %s on %q: %v", sessionID, filters, err)
	}
}

func moveConsumerLeader(t *testing.T, conn *nats.Conn, js nats.JetStreamContext, consumer string) {
	t.Helper()
	const infoWait, askAgain = time.Second, 3 * time.Second
	var first, answered string
	var asked time.Time
	testwait.Until(t, "another server to lead the consumer", func() (string, bool) {
		info, err := js.ConsumerInfo(Stream, consumer, nats.MaxWait(infoWait))
		if err != nil || info.Cluster == nil || info.Cluster.Leader == "" {
			return fmt.Sprintf("no leader answered: %v; the step-down answered %s", err, answered), false
		}
		first = cmp.Or(first, info.Cluster.Leader)
		if info.Cluster.Leader != first {
			return "led by " + info.Cluster.Leader, true
		}
		if asked.IsZero() || time.Since(asked) > askAgain {
			var answer struct {
				Success bool `json:"success"`
			}
			reply, err := conn.Request("$JS.API.CONSUMER.LEADER.STEPDOWN."+Stream+"."+consumer, nil, RequestTimeout)
			if err != nil {
				return "led by " + first + "; the step-down answered " + err.Error(), false
			}
			answered = string(reply.Data)
			if json.Unmarshal(reply.Data, &answer) == nil && answer.Success {
				asked = time.Now()
			}
		}
		return "led by " + first + "; the step-down answered " + answered, false
	})
}

// TestFiltersThatOverlapInPartDeliverEachMessageOnceOnACluster holds what every session's consumer
// rests on, on a three-server cluster and a stream of three copies: a follow and an own form that
// overlap in part are taken at the consumer's create and at an update of one that filters as its
// follows alone do, and each message either matches arrives once, in stream order, before and after
// the consumer's leader moves. A filter that another contains is refused, which is why the filters
// leave such a one out. A server that refuses the partial overlap fails here. The next store waits
// until the consumer's leader has dropped the stopped pull's request: the leader hears of the
// unsubscribe over a route, after Stop returns, and hands a message stored before that to the
// stopped pull.
func TestFiltersThatOverlapInPartDeliverEachMessageOnceOnACluster(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	ctx := testwait.Context(t)
	owner := startOnCluster(t, cluster, answered(t, WithReplicas(3))...)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.AwaitSettledStream(t, js, Stream)
	consumers, err := ConnectSessionConsumers(cluster.URLs(), 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)

	follows := []string{"notifications.dispatch.*.INFRA.>"}
	for _, updated := range []bool{false, true} {
		name, session := "created with both", "ses_overlap_created"
		if updated {
			name, session = "updated from its follows alone", "ses_overlap_updated"
		}
		t.Run(name, func(t *testing.T) {
			both := "notifications.dispatch.agent.INFRA." + session
			var want []uint64
			store := func(when string) {
				t.Helper()
				for _, subject := range []string{both, "notifications.dispatch.issue.INFRA.INFRA-1.comment.created", "notifications.dispatch.issue.OTHER.OTHER-1.comment.created", "notifications.dispatch.agent.OTHER." + session} {
					if seq := publishStored(t, owner, subject, when); subject != "notifications.dispatch.issue.OTHER.OTHER-1.comment.created" {
						want = append(want, seq)
					}
				}
			}
			store("before the create")
			if updated {
				addSessionConsumer(t, js, session, followFilters(session, follows), want[0])
				store("before the update")
				if _, err := consumers.UpdateFilter(ctx, session, follows); err != nil {
					t.Fatalf("the server refused the update to filters that overlap in part: %v", err)
				}
			} else if _, err := consumers.Ensure(ctx, session, follows, want[0]); err != nil {
				t.Fatalf("the server refused a consumer whose filters overlap in part: %v", err)
			}
			held := consumerInfo(t, consumers, session).Config.FilterSubjects
			if matching := slices.DeleteFunc(slices.Clone(held), func(filter string) bool { return !SubjectContains(filter, both) }); len(matching) != 2 {
				t.Fatalf("UNKNOWN: %q of the consumer's filters match %s, want two, or no message is matched twice", matching, both)
			}
			store("after the write")
			got := 0
			fetch := func(pull *SessionPull) {
				t.Helper()
				for ; got < len(want); got++ {
					msg := next(t, pull)
					if msg.StreamSeq != want[got] || msg.Delivered != 1 {
						t.Fatalf("message %d is sequence %d on %s (delivery %d, %s), want sequence %d on its first delivery", got, msg.StreamSeq, msg.Subject, msg.Delivered, msg.Data, want[got])
					}
					if err := msg.SessionAcker.(sessionAck).msg.AckSync(nats.Context(testwait.Context(t))); err != nil {
						t.Fatalf("ack %s: %v", msg.Subject, err)
					}
				}
			}
			before := pullSession(t, consumers, session)
			fetch(before)
			before.Stop()
			testwait.Eventually(t, "the consumer's leader to hold no request of the stopped pull", func() bool {
				return consumerInfo(t, consumers, session).NumWaiting == 0
			})
			store("before the leader moves")
			moveConsumerLeader(t, conn, js, fixedName(t, session))
			store("after the leader moved")
			after := pullSession(t, consumers, session)
			fetch(after)
			if err := requireMarkerNext(t, owner, after, contracts.LegacyAgentSubject(session)).Ack(); err != nil {
				t.Fatalf("ack the marker: %v", err)
			}
			waitForAckPending(t, consumers, session, 0)
		})
	}

	contained := []string{"notifications.dispatch.agent.*.ses_overlap_refused", "notifications.dispatch.agent.INFRA.ses_overlap_refused"}
	_, err = consumers.create(ctx, "ses_overlap_refused", fixedName(t, "ses_overlap_refused"), contained, consumerStart{caller: true})
	var refused *jetstream.APIError
	if !errors.As(err, &refused) || refused.ErrorCode != overlappingSubjectFilters {
		t.Fatalf("a create on %s answered %v, want the server's refusal %d", strings.Join(contained, " and "), err, overlappingSubjectFilters)
	}
}
