package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/shapetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReduceFilterSubjects(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		subjects []string
		want     []string
	}{
		{name: "nothing", subjects: nil, want: nil},
		{name: "a duplicate is kept once", subjects: []string{"a.b", "a.b"}, want: []string{"a.b"}},
		{
			name:     "a subject and everything under it do not overlap",
			subjects: []string{"notifications.github.x.>", "notifications.github.x"},
			want:     []string{"notifications.github.x", "notifications.github.x.>"},
		},
		{
			name:     "an agent subject under every agent subject is dropped",
			subjects: []string{"notifications.agent.ses_a", "notifications.agent.>"},
			want:     []string{"notifications.agent.>"},
		},
		{
			name:     "a single-token wildcard contains its literal",
			subjects: []string{"a.*", "a.b"},
			want:     []string{"a.*"},
		},
		{
			name:     "partial overlap becomes the common prefix and >",
			subjects: []string{"a.*.c", "a.b.*"},
			want:     []string{"a.>"},
		},
		{
			name:     "first tokens that differ leave > alone",
			subjects: []string{"*.b", "a.*"},
			want:     []string{">"},
		},
		{
			name:     "a merge that contains another subject drops it",
			subjects: []string{"a.x", "a.*.c", "a.b.*"},
			want:     []string{"a.>"},
		},
		{
			name:     "merges repeat until no two overlap",
			subjects: []string{"a.b.*.d", "a.b.c.*", "a.*.x.y"},
			want:     []string{"a.>"},
		},
		{
			// A digit sorts before `>`, so a subject can sort before the subject that contains it
			// (`a.1` before `a.>`), and the first subject of a pair is then the one dropped. The
			// subject after it takes its place, and must still be weighed against every subject
			// after it: `a.2.*` contains `a.2.x`, which lies between them.
			name:     "a subject dropped for a later one that contains it leaves the next weighed against every later subject",
			subjects: []string{"a.>", "a.2.x", "a.1", "a.2.*"},
			want:     []string{"a.>"},
		},
		{
			name:     "every subject a wildcard before them contains is dropped, one after another",
			subjects: []string{"a.d", "a.*", "a.c", "a.b"},
			want:     []string{"a.*"},
		},
		{
			name:     "subjects that do not overlap stay, sorted",
			subjects: []string{"notifications.github.o.r.>", "notifications.agent.ses_a", "notifications.dispatch.issue.K-1.>"},
			want:     []string{"notifications.agent.ses_a", "notifications.dispatch.issue.K-1.>", "notifications.github.o.r.>"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ReduceFilterSubjects(tc.subjects)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ReduceFilterSubjects(%q) = %q, want %q", tc.subjects, got, tc.want)
			}
			for i, a := range got {
				for _, b := range got[i+1:] {
					if subjectsOverlap(a, b) {
						t.Fatalf("ReduceFilterSubjects(%q) = %q, where %q and %q overlap", tc.subjects, got, a, b)
					}
				}
			}
		})
	}
}

// INFRA-1555. A registration reduces its topics to its consumer's filters (SessionConsumerFilters)
// inside its own 3.5 s budget, and its role claim renewal runs on what that leaves. At the largest
// registration production had seen, the reduction spent that budget: it went back to the first
// pair after every subject it dropped, so the renewal's claim read ran out of time on every
// heartbeat and the holder's claim was never renewed. The reduction now goes on from a drop
// (reduceFilterPairs), so between merges it weighs no pair twice. A merge does start the scan
// again, by design: the merged subject is new and must be weighed against every other.
//
// This case holds that by the pairs the reduction weighs, which are the same on every machine, and
// not by a clock. cmd/listener's TestReducingTheLargestShapeInProductionAllocatesPerSubjectNotPerPair
// counts the allocations of a registration's reductions. Those see a split of both subjects of
// every pair weighed, the other half of INFRA-1555, and not a scan started again on tokens already
// split, which allocates nothing: this count sees that scan.
//
// The bound, n(n-1)/2 for n subjects, is the pairs there are, and it holds only within one pass, a
// scan of the pairs that ends in no merge. So the case runs one pass of the reduction
// (reduceFilterPairs) over the forms as reduceFilters sorts and compacts them, and fails as
// UNKNOWN when that pass ends on a merge. It reads the merge from the pass itself and not from the
// filters, since a merged subject can be one of the forms already (`notifications.x.*.c` and
// `notifications.x.1.*` merge into `notifications.x.>`), which compactFilters then folds into that
// form, leaving every filter a form. It also fails as UNKNOWN when nothing was dropped, where a
// restarted scan weighs no pair twice either. A pass that ends in no merge is the whole reduction,
// so its filters are SessionConsumerFilters', which the case checks.
//
// The list is shapetest.Planned, the topics a registration of the largest shape plans, in the
// forms SessionConsumerFilters gives them: 1,610 topics, the role lane and the agent subject
// among them, in 1,612 forms, which reduce to 1,604 filters. A registration reduces another list
// (cmd/listener's sessionFilter): it leaves the role lane out, and puts the session's agent subject
// first, so the agent subject is in its list twice. That list is 1,610 subjects in 1,612 forms, the
// agent subject's two forms counted twice; held once each, 1,609 topics in 1,610 forms, which
// reduce to the 1,602 filters that cmd/listener's
// TestARegistrationOfTheLargestShapeInProductionStillRenewsItsClaim counts on the server. The two
// forms more here are the role lane's. They sort last and overlap nothing, so they add pairs that
// are each weighed once and change neither the bound's meaning nor a drop.
func TestReducingTheLargestRegistrationInProductionWeighsEachPairOnce(t *testing.T) {
	t.Parallel()
	topics := shapetest.Planned("legion-controller", "ses_largest_holder")
	forms, _ := sessionConsumerForms(topics, false)
	pass := make([]filterSubject, 0, len(forms))
	for _, form := range forms {
		pass = append(pass, filterSubject{subject: form, tokens: strings.Split(form, ".")})
	}
	slices.SortFunc(pass, func(a, b filterSubject) int { return strings.Compare(a.subject, b.subject) })
	pass = compactFilters(pass)
	subjects := len(pass)
	reduced, merged, weighed := reduceFilterPairs(pass)
	if merged {
		t.Fatalf("UNKNOWN: the pass over the %d subjects of the %d topics ended on a merge; a merge starts the scan again by design, and the bound of the pairs there are holds only within one pass", subjects, len(topics))
	}
	filters := make([]string, len(reduced))
	for index, filter := range reduced {
		filters[index] = filter.subject
	}
	if want := SessionConsumerFilters(topics); !slices.Equal(filters, want) {
		t.Fatalf("the pass reduced here gives %d filters and SessionConsumerFilters %d: this case is not weighing the list SessionConsumerFilters reduces", len(filters), len(want))
	}
	if subjects == len(filters) {
		t.Fatalf("UNKNOWN: the %d subjects reduced to as many filters, so nothing was dropped, and a scan that went back to the first pair at a drop would weigh no pair twice: this case cannot tell the two apart", subjects)
	}
	pairs := subjects * (subjects - 1) / 2
	t.Logf("%d topics, %d subjects in all their forms, %d pairs; the pass ended in no merge, dropped %d subjects and weighed %d pairs", len(topics), subjects, pairs, subjects-len(filters), weighed)
	if weighed > pairs {
		t.Fatalf("one pass over %d subjects, ending in no merge, weighed %d pairs, %.1f times the %d pairs there are: it weighed some pair again, as a scan that goes back to the first pair after a drop does (INFRA-1555)",
			subjects, weighed, float64(weighed)/float64(pairs), pairs)
	}
}

func TestSessionConsumerName(t *testing.T) {
	t.Parallel()
	if name, ok := SessionConsumerName("ses_abc-123"); !ok || name != "s-ses_abc-123" {
		t.Fatalf(`SessionConsumerName("ses_abc-123") = %q, %t, want "s-ses_abc-123", true`, name, ok)
	}
	for _, id := range []string{"", "a.b", "a*", "a>", "a b", "a\tb", "a\nb", "a/b", `a\b`} {
		if name, ok := SessionConsumerName(id); ok {
			t.Errorf("SessionConsumerName(%q) = %q, true; want no consumer", id, name)
		}
	}
}

// The relay subject travels over core NATS: no stream subject captures it, so a relay frame is
// never stored a second time.
func TestDeliverSubjectIsNotStored(t *testing.T) {
	t.Parallel()
	subject := DeliverSubject("ses_abc")
	if subject != "notifications.envoy.deliver.ses_abc" {
		t.Fatalf("DeliverSubject = %q", subject)
	}
	if StreamCaptures(subject) {
		t.Fatalf("the stream captures %s", subject)
	}
}

// A relay frame is a stored message's bytes with the relay's headers, so a message that fits the
// server's max payload alone can make a frame past it, which nats.go refuses before sending.
// Publish names that refusal ErrTooLarge, an ErrRefused, with the frame's size, headers included,
// and the limit. The connection stays up and still sends a frame at the limit.
func TestPublishNamesAFramePastTheMaxPayloadTooLarge(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	limit := int(consumers.client.Connection().MaxPayload())
	header := nats.Header{}
	header.Set("Envoy-Subject", "notifications.agent.ses_abc")
	headerBytes := len("NATS/1.0\r\nEnvoy-Subject: notifications.agent.ses_abc\r\n\r\n")
	frame := func(data int) *nats.Msg {
		return &nats.Msg{Subject: DeliverSubject("ses_abc"), Reply: "_INBOX.relay.token", Header: header, Data: make([]byte, data)}
	}

	ctx := testwait.Context(t)
	err := consumers.Publish(ctx, frame(limit-headerBytes+1))
	if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
		t.Fatalf("publish of a frame one byte past the max payload = %v, want ErrTooLarge, an ErrRefused", err)
	}
	if want := fmt.Sprintf("a frame of %d bytes, headers included, against the server's max payload of %d bytes", limit+1, limit); !strings.Contains(err.Error(), want) {
		t.Fatalf("publish error = %q, want it to say %q", err, want)
	}
	if !consumers.client.Connection().IsConnected() {
		t.Fatalf("the refusal left the connection %v, want it connected", consumers.client.Connection().Status())
	}
	if err := consumers.Publish(ctx, frame(limit-headerBytes)); err != nil {
		t.Fatalf("publish of a frame at the max payload: %v", err)
	}
}

// An edge listener's relay receipt travels over core NATS as the relay frame does: no stream
// subject captures the receipt family, so no receipt is stored.
func TestARelayReceiptIsNotStored(t *testing.T) {
	t.Parallel()
	if RelayReplyPrefix != "notifications.envoy.relayreply." {
		t.Fatalf("RelayReplyPrefix = %q", RelayReplyPrefix)
	}
	if subject := RelayReplyPrefix + "n1.t1"; StreamCaptures(subject) {
		t.Fatalf("the stream captures %s", subject)
	}
}

// sessionConsumersOnStream connects a client that owns the stream, on a JetStream account of the
// test's own, and SessionConsumers beside it. Both are built through answered, so their JetStream
// requests wait to the test's give-up and not the bus's ten seconds.
// Its consumers carry an ack wait past the test binary's deadline (pastTheDeadline): no delivery
// comes again on the ack wait while the test runs, so a row that holds a delivery unacked while it
// waits for a later one, or reads a delivery count, holds it out of reach on every machine. A row
// that needs another ack wait sets its own before its consumer is made.
func sessionConsumersOnStream(t *testing.T) (*Client, *SessionConsumers) {
	t.Helper()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return owner, consumers
}

// publishStored publishes body on subject through JetStream and returns its stream sequence.
func publishStored(t *testing.T, owner *Client, subject, body string) uint64 {
	t.Helper()
	ack, err := owner.JS().Publish(subject, []byte(body))
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	return ack.Sequence
}

// streamIDOf is the stream's identity, which a call that creates a consumer reports. The read is
// made under the shared wait's context (testwait.Context), not under the bound the code under it
// arms for a caller with no deadline, and a read that sent nothing because the session consumers'
// client read its connection down (connForRequest), which a loaded runner can read for a
// connection that is up, is made again once the connection is back (madeAgainOnceBack), as the
// listener makes it.
func streamIDOf(t *testing.T, consumers *SessionConsumers) string {
	t.Helper()
	ctx := testwait.Context(t)
	var id string
	if err := madeAgainOnceBack(ctx, func() (err error) {
		id, err = consumers.StreamID(ctx)
		return err
	}); err != nil {
		t.Fatalf("stream id: %v", err)
	}
	return id
}

// pullSession starts a pull of sessionID's consumer, s-<sessionID> in the fixed mode these tests
// run in, stopped when the test ends. A pull started while the session consumers' client reads its
// connection down sends nothing and answers the loss at once (Pull), which a loaded runner can read
// for a connection that is up (connForRequest), so the pull is started again once the connection
// is back (madeAgainOnceBack), under the shared wait's context (testwait.Context).
func pullSession(t *testing.T, consumers *SessionConsumers, sessionID string) *SessionPull {
	t.Helper()
	ctx := testwait.Context(t)
	var pull *SessionPull
	if err := madeAgainOnceBack(ctx, func() (err error) {
		pull, err = consumers.Pull(ctx, sessionID, fixedName(t, sessionID))
		return err
	}); err != nil {
		t.Fatalf("pull %s: %v", sessionID, err)
	}
	t.Cleanup(pull.Stop)
	return pull
}

// fixedName is sessionID's consumer name in the fixed mode (SessionConsumerName).
func fixedName(t *testing.T, sessionID string) string {
	t.Helper()
	name, ok := SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%q names no session consumer", sessionID)
	}
	return name
}

// next returns the next message pull holds, waiting for it until the shared wait gives up
// (testwait.Context).
func next(t *testing.T, pull *SessionPull) SessionMessage {
	t.Helper()
	msg, err := pull.Next(testwait.Context(t))
	if err != nil {
		t.Fatalf("the next message of consumer %s: %v", pull.name, err)
	}
	return msg
}

// pastTheDeadline is a span that ends after the test binary's deadline: the time left to that
// deadline plus an hour, or a year when the binary has none (-timeout 0). The helpers that build
// the session consumers of these rows (sessionConsumersOnStream, cutClients,
// sessionConsumersLogging) set it as the consumers' ack wait before any consumer is made, and a
// row that builds its own consumers and takes deliveries on them sets it itself
// (TestASessionConsumerKeepsANarrowedFilterSubjectOnAThreeCopyStream): the server sends a message
// nobody answered again once its ack wait has passed since it delivered it, as delivery 2, the
// same count a nak gives, and on these consumers that cannot happen while the test runs. The
// server's own 60 s is a timer a correct row needs never to fire, between a delivery and its ack,
// or while the row holds a delivery unacked and waits for a later one or reads a delivery count;
// a value that only far exceeds the row's work does not put it out of reach. So a delivery again
// read within the shared wait (next) came by the row's own cause -- a nak, a Release, a restart --
// and a cause that returned nothing fails the row at the shared wait's give-up. A row whose doc
// names its reliance on the ack wait checks that the server holds it (requireAckWait); the others,
// the cut rows among them, take it from their helper. A row that needs each pull's one request to
// wait at the server while it runs sets it as the consumers' pullExpires
// (TestInProgressExtendsTheAckWait). The time left is read only to set a configuration; no
// verdict reads a clock.
func pastTheDeadline(t *testing.T) time.Duration {
	t.Helper()
	deadline, bounded := t.Deadline()
	if !bounded {
		return 365 * 24 * time.Hour
	}
	return time.Until(deadline) + time.Hour
}

// consumerInfo reads the info of sessionID's consumer. Its read waits until the test's deadline
// (rowWait), whatever request wait the client was built with: a read with no deadline of its
// own waits the client's confirmedWait, which is the bus's 10 s on a client built without one. A
// read that sent nothing because the session consumers' client read its connection down
// (connForRequest), which a loaded runner can read for a connection that is up, is made again
// once the connection is back (madeAgainOnceBack), as the listener makes it.
func consumerInfo(t *testing.T, consumers *SessionConsumers, sessionID string) *jetstream.ConsumerInfo {
	t.Helper()
	ctx := rowWait(t)
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = consumers.Info(ctx, sessionID)
		return err
	}); err != nil {
		t.Fatalf("info of %s: %v", sessionID, err)
	}
	return info
}

// requireAckWait requires the consumer of sessionID to carry want as its ack wait, for a row
// that set the consumers' ack wait: a shortened one its redelivery is meant to come on, or one
// past the test binary's deadline (pastTheDeadline). It reads through consumerInfo.
func requireAckWait(t *testing.T, consumers *SessionConsumers, sessionID string, want time.Duration) {
	t.Helper()
	info := consumerInfo(t, consumers, sessionID)
	if info.Config.AckWait != want {
		t.Fatalf("the consumer of %s carries an ack wait of %s, want %s", sessionID, info.Config.AckWait, want)
	}
}

// nextAnswer is what one Next of a pull answered.
type nextAnswer struct {
	msg SessionMessage
	err error
}

// nextUntilCancelled runs pull's Next on a goroutine of its own while during runs, handed the
// channel the Next's answer comes in, then cancels the Next's context and waits for that answer. It
// returns the message the Next was handed and true, or false when the Next answered the cancel; any
// other answer fails the test.
func nextUntilCancelled(t *testing.T, pull *SessionPull, during func(answered <-chan nextAnswer)) (SessionMessage, bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan nextAnswer, 1)
	go func() {
		msg, err := pull.Next(ctx)
		answered <- nextAnswer{msg, err}
	}()
	during(answered)
	cancel()
	got := testwait.Receive(t, "the Next of consumer "+pull.name+" to end once its context was cancelled", answered)
	switch {
	case got.err == nil:
		return got.msg, true
	case !errors.Is(got.err, context.Canceled):
		t.Fatalf("the Next of consumer %s answered %v, want nothing until its context was cancelled", pull.name, got.err)
	}
	return SessionMessage{}, false
}

// requireNoMessage requires pull's Next to answer nothing for window, neither a message nor an
// error, and to end once its context is cancelled after it (nextUntilCancelled): the span
// testwait.Quiet holds, whose why says why neither a state the server reports nor a later message
// proves the absence.
func requireNoMessage(t *testing.T, pull *SessionPull, window time.Duration) {
	t.Helper()
	msg, handed := nextUntilCancelled(t, pull, func(answered <-chan nextAnswer) {
		t.Helper()
		testwait.Quiet(t, "the Next of consumer "+pull.name, answered, window, "the consumer delivers on nats-server's own schedule, which no state the server reports shows, and a message stored later orders only what the stream held before it, not a redelivery or a second delivery of a message the pull already took")
	})
	if handed {
		t.Fatalf("the Next of consumer %s was handed sequence %d (delivery %d) as its quiet span ended, want nothing until its context was cancelled", pull.name, msg.StreamSeq, msg.Delivered)
	}
}

// requireMarkerNext publishes one marker on subject, a subject pull's consumer filters (normally
// the session's own agent subject), and requires the pull's next message to be that marker on its
// first delivery, failing by name with what was handed over ahead of it; it returns the marker.
// That proves an absence by order, with a later action rather than a quiet span: the consumer
// delivers in stream order, the next stored message its filters match from the sequence it
// examines next, and serves every message it is to deliver again before any new one (nats-server
// v2.15.1 server/consumer.go getNextMsg: the redelivery queue at 4975-5016, then the next stream
// message at 5045-5061). So anything a row says must not come by then -- a message the stream
// held before the consumer's start, a second delivery of a message the pull already took, a
// message the consumer should not filter -- would be handed over ahead of the marker. A delivery
// again that only the consumer's ack wait schedules cannot come while the row runs: the helpers
// give the consumers an ack wait past the test binary's deadline (pastTheDeadline), and a row that
// shortens it is a row that waits for that delivery.
func requireMarkerNext(t *testing.T, owner *Client, pull *SessionPull, subject string) SessionMessage {
	t.Helper()
	marker := publishStored(t, owner, subject, "marker")
	got := next(t, pull)
	if got.StreamSeq != marker || got.Delivered != 1 {
		t.Fatalf("consumer %s handed over sequence %d on %s (delivery %d, %q), want the marker stored at %d on %s, on its first delivery: what came first is one the row says must not come",
			pull.name, got.StreamSeq, got.Subject, got.Delivered, got.Data, marker, subject)
	}
	return got
}

// requireDeliveredOnce requires sessionID's consumer to have made want deliveries and to have
// delivered no message again (NumRedelivered 0), for a row whose claim is that each message it
// took was delivered once. The row reads it once its pull has taken the marker that ends it
// (requireMarkerNext): the consumer takes each delivery's consumer sequence before it sends it
// (nats-server v2.15.1 server/consumer.go deliverMsg, 5808-5809) and reports the last it took as
// Delivered.Consumer, with the count of messages it delivered again (infoWithSnapAndReply,
// 3592-3601), so by then every delivery up to the marker is counted, a second delivery of a
// message among them. want counts the marker's. It reads through consumerInfo.
func requireDeliveredOnce(t *testing.T, consumers *SessionConsumers, sessionID string, want uint64) {
	t.Helper()
	info := consumerInfo(t, consumers, sessionID)
	if info.Delivered.Consumer != want || info.NumRedelivered != 0 {
		t.Fatalf("the consumer of %s made %d deliveries and delivered %d messages again, want %d deliveries, the marker's included, and none again",
			sessionID, info.Delivered.Consumer, info.NumRedelivered, want)
	}
}

// A consumer as Ensure creates it carries the session consumer settings, its reduced filters, and
// replicas left to the stream's. The row's SessionConsumers is its own, connected beside the
// helper's (which owns the stream) with the ack wait ConnectSessionConsumers gives
// (SessionConsumerAckWait), in place of the helpers' past the test binary's deadline, so the ack
// wait it reads back is the one a deployment runs with.
func TestEnsureCreatesTheConsumerWithTheSessionSettings(t *testing.T) {
	t.Parallel()
	sessionConsumersOnStream(t)
	consumers, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	ctx := testwait.Context(t)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, "ses_settings", []string{
			contracts.LegacyAgentSubject("ses_settings"), "notifications.github.o.r.>", "notifications.github.o.r.pull.*",
		}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = consumers.Info(ctx, "ses_settings")
		return err
	}); err != nil {
		t.Fatalf("info: %v", err)
	}
	if start != (SessionConsumerStart{Name: fixedName(t, "ses_settings"), Created: true, StartSeq: 1, StreamID: streamIDOf(t, consumers), CreatedAt: info.Created}) {
		t.Fatalf("Ensure of a new consumer on an empty stream = %+v, want created at 1 with no gap, naming the consumer it created", start)
	}
	config := info.Config
	if config.Durable != "s-ses_settings" {
		t.Errorf("durable = %q, want s-ses_settings", config.Durable)
	}
	if config.AckPolicy != jetstream.AckExplicitPolicy {
		t.Errorf("ack policy = %v, want explicit", config.AckPolicy)
	}
	// What DeliverNew delivers, from the sequence after the stream's last, with a start sequence the
	// ack floor reads from (ackFloor).
	if config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || config.OptStartSeq != 1 {
		t.Errorf("deliver policy = %v from %d, want by start sequence from 1", config.DeliverPolicy, config.OptStartSeq)
	}
	if config.AckWait != 60*time.Second {
		t.Errorf("ack wait = %s, want 60s", config.AckWait)
	}
	if config.MaxAckPending != 1024 {
		t.Errorf("max ack pending = %d, want 1024", config.MaxAckPending)
	}
	if config.MaxDeliver != -1 {
		t.Errorf("max deliver = %d, want -1 (unlimited)", config.MaxDeliver)
	}
	if config.InactiveThreshold != time.Hour {
		t.Errorf("inactive threshold = %s, want 1h", config.InactiveThreshold)
	}
	if config.Replicas != 0 {
		t.Errorf("replicas = %d, want 0 (the stream's)", config.Replicas)
	}
	if want := []string{"notifications.agent.*.ses_settings", contracts.LegacyAgentSubject("ses_settings"), "notifications.github.o.r.>"}; !slices.Equal(config.FilterSubjects, want) {
		t.Errorf("filters = %q, want %q", config.FilterSubjects, want)
	}

	// The same settings again create nothing and change nothing, and report the start the
	// consumer already has, which its session's entry records (SessionConsumerStart), and the
	// consumer as the call found it; the update reads no stream, so it reports no last sequence.
	var again SessionConsumerStart
	againErr := madeAgainOnceBack(ctx, func() (err error) {
		again, err = consumers.Ensure(ctx, "ses_settings", []string{contracts.LegacyAgentSubject("ses_settings"), "notifications.github.o.r.>"}, 0)
		return err
	})
	want := SessionConsumerStart{Name: fixedName(t, "ses_settings"), StartSeq: config.OptStartSeq, PriorDelivered: info.Delivered.Stream, PriorCreated: info.Created, PriorSent: info.Delivered.Consumer, CreatedAt: info.Created}
	if againErr != nil || again != want {
		t.Fatalf("Ensure of a consumer as it stands = %+v, %v; want %+v, nothing done and its start %d", again, againErr, want, config.OptStartSeq)
	}
}

// A new consumer delivers what the stream stores from its creation on, and a restart at its floor
// delivers nothing the stream held before it, never the stream from sequence 1: not when it has
// delivered nothing, not when its first delivery is still unacked, and not once everything it
// delivered is acked. nats-server v2.15.1 reports the ack floor of a consumer that has acked
// nothing as the sequence before the consumer's start, the same value the start-sequence clause
// of ackFloor answers (both logged below); nats-server 2.10.29 reported 0 there
// (docs/solutions/envoy/a-fresh-jetstream-consumer-reports-ack-floor-0-so-create-it-at-a-start-sequence-INFRA-594.md),
// and the clause is what keeps the floor right under either.
//
// What the stream holds before the consumer is on a topic the session follows, not on its own
// agent subject: a create with no position starts at the first message stored on that agent
// subject, since that message is the session's own and nothing else would ever deliver it
// (Ensure, dispatch://INFRA-771). A followed topic's history from before the session is not the
// session's, and this is the test that it is never delivered.
//
// That the restart with the first delivery unacked hands over nothing after it is shown by a
// marker stored on the session's agent subject and handed over next (requireMarkerNext). The
// marker is a delivery of its own, so "everything acked" includes it, and the last restart starts
// right after it. The consumer carries an ack wait past the test binary's deadline
// (pastTheDeadline, checked by requireAckWait), so the delivery the row holds unacked is not
// handed over again ahead of the marker however long the machine takes.
func TestRestartAtFloorNeverDeliversWhatTheStreamHeldBeforeTheConsumer(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_fresh"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent, "notifications.dispatch.issue.K-1.>"}
	publishStored(t, owner, "notifications.dispatch.issue.K-1.comment", "before 1")
	publishStored(t, owner, "notifications.github.o.r.push", "unfiltered")
	last := publishStored(t, owner, "notifications.dispatch.issue.K-1.comment", "before 2")

	var created SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		created, err = consumers.Ensure(ctx, session, filters, 0)
		return err
	}); err != nil || created.StartSeq != last+1 {
		t.Fatalf("Ensure of a new consumer = %+v, %v; want a start at %d", created, err, last+1)
	}
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatalf("info: %v", err)
	}
	t.Logf("the server reports a new consumer's ack floor as %d, its start sequence being %d and the stream's last sequence %d; the floor this package reads from that is %d",
		info.AckFloor.Stream, info.Config.OptStartSeq, last, ackFloor(info))
	if floor := ackFloor(info); floor != last {
		t.Fatalf("the floor read of a consumer that has acked nothing is %d, want the sequence before its start, %d", floor, last)
	}
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.RestartAtFloor(ctx, session, filters)
		return err
	}); err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	want := SessionConsumerStart{Name: fixedName(t, session), StartSeq: last + 1, StreamID: streamIDOf(t, consumers), AckFloor: last, LastSeq: last,
		PriorDelivered: info.Delivered.Stream, PriorCreated: info.Created, PriorSent: info.Delivered.Consumer, CreatedAt: info.Created}
	if start != want {
		t.Fatalf("RestartAtFloor of a consumer that delivered nothing = %+v, want %+v, it kept at %d with no gap", start, want, last+1)
	}

	held := publishStored(t, owner, agent, "held")
	pull := pullSession(t, consumers, session)
	first := next(t, pull)
	if first.StreamSeq != held {
		t.Fatalf("first message = %d %q, want %d \"held\"", first.StreamSeq, first.Data, held)
	}
	pull.Stop()
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatalf("info: %v", err)
	}
	t.Logf("with its first delivery unacked the server reports the ack floor as %d; the floor this package reads is %d", info.AckFloor.Stream, ackFloor(info))
	if floor := ackFloor(info); floor != held-1 {
		t.Fatalf("the floor read with the first delivery unacked is %d, want the sequence before its start, %d (the server reports %d)", floor, held-1, info.AckFloor.Stream)
	}
	waitForStoredState(t, owner, session)
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.RestartAtFloor(ctx, session, filters)
		return err
	}); err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	if start.StartSeq != held {
		t.Fatalf("RestartAtFloor with the first delivery unacked = %+v, want a start at %d", start, held)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	again := pullSession(t, consumers, session)
	redelivered := next(t, again)
	if redelivered.StreamSeq != held {
		t.Fatalf("after the restart got %d %q, want %d \"held\"", redelivered.StreamSeq, redelivered.Data, held)
	}
	// The marker comes next: nothing the stream held before the consumer, and no second delivery of
	// held, came ahead of it.
	marker := requireMarkerNext(t, owner, again, agent)
	for _, msg := range []SessionMessage{redelivered, marker} {
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	again.Stop()
	waitForAckFloor(t, consumers, session, marker.StreamSeq)
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.RestartAtFloor(ctx, session, filters)
		return err
	}); err != nil || start.StartSeq != marker.StreamSeq+1 {
		t.Fatalf("RestartAtFloor with everything acked = %+v, %v; want a start at %d, right after the marker, the last delivery", start, err, marker.StreamSeq+1)
	}
}

// After some later messages were acked and earlier ones were not, a restart at the floor delivers
// again, in stream order, everything from the first unacked message on, the acked ones after it
// included, and each message's metadata names its stored subject, sequence, delivery and time: the
// time the stream itself records for that sequence (GetMsg). Nothing else follows them, which a
// marker stored after them and handed over next shows (requireMarkerNext). The consumer carries an
// ack wait past the test binary's deadline (pastTheDeadline, checked by requireAckWait), so the
// deliveries the row holds unacked are not handed over again ahead of the marker however long the
// machine takes.
func TestRestartAtFloorRedeliversTheUnackedInStreamOrder(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_restart"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent, "notifications.github.o.r.>"}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, filters, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	var seqs []uint64
	for _, subject := range []string{agent, "notifications.github.o.r.push", agent, "notifications.slack.c.message", agent} {
		seqs = append(seqs, publishStored(t, owner, subject, subject))
	}
	// The slack message is outside the filters, so the consumer delivers four.
	delivered := []uint64{seqs[0], seqs[1], seqs[2], seqs[4]}
	pull := pullSession(t, consumers, session)
	var first []SessionMessage
	for range delivered {
		first = append(first, next(t, pull))
	}
	// Each stream read waits until the test's deadline (rowWait), as consumerInfo's does.
	wait := rowWait(t)
	for i, msg := range first {
		if msg.StreamSeq != delivered[i] || msg.Delivered != 1 {
			t.Fatalf("delivery %d = seq %d delivery %d, want seq %d delivery 1", i, msg.StreamSeq, msg.Delivered, delivered[i])
		}
		if msg.Subject != string(msg.Data) {
			t.Fatalf("delivery %d names subject %q, stored on %q", i, msg.Subject, msg.Data)
		}
		stored, err := owner.JS().GetMsg(Stream, msg.StreamSeq, nats.Context(wait))
		if err != nil {
			t.Fatalf("read message %d from the stream: %v", msg.StreamSeq, err)
		}
		if !msg.StoredAt.Equal(stored.Time) {
			t.Fatalf("delivery %d stored at %s, want %s, the time the stream records for sequence %d", i, msg.StoredAt, stored.Time, msg.StreamSeq)
		}
	}
	// The first and third are acked; the second and fourth are not.
	for _, index := range []int{0, 2} {
		if err := first[index].Ack(); err != nil {
			t.Fatalf("ack: %v", err)
		}
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, seqs[0])
	waitForAckPending(t, consumers, session, 2)
	waitForStoredState(t, owner, session)

	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.RestartAtFloor(ctx, session, filters)
		return err
	}); err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	if start.StartSeq != seqs[0]+1 || start.Gap {
		t.Fatalf("RestartAtFloor = %+v, want a start at %d and no gap", start, seqs[0]+1)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	again := pullSession(t, consumers, session)
	for _, want := range delivered[1:] {
		if msg := next(t, again); msg.StreamSeq != want {
			t.Fatalf("after the restart got seq %d, want %d", msg.StreamSeq, want)
		}
	}
	requireMarkerNext(t, owner, again, agent)
}

// A restart of a consumer with nothing awaiting an ack keeps it: no delete and no create are sent
// (the consumer's creation time stays, and a create would fail), its filters change in place, the
// start is the sequence it examines next, and it delivers the next message once: a marker stored
// after it is handed over next (requireMarkerNext). The consumer carries an ack wait past the test
// binary's deadline (pastTheDeadline, checked by requireAckWait), so the delivery the row holds
// unacked is not handed over again ahead of the marker however long the machine takes.
func TestRestartAtFloorWithNothingAwaitingAnAckKeepsTheConsumer(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_kept"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	written := publishStored(t, owner, agent, "written")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != written {
		t.Fatalf("first message = %d, want %d", msg.StreamSeq, written)
	} else if err := msg.Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, written)
	var before *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		before, err = consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatalf("info: %v", err)
	}

	consumers.SetCreateFault(func(consumer string) error {
		t.Errorf("the restart created consumer %s", consumer)
		return errors.New("no create expected")
	})
	followed := []string{agent, "notifications.github.o.r.>"}
	var start SessionConsumerStart
	err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.RestartAtFloor(ctx, session, followed)
		return err
	})
	consumers.SetCreateFault(nil)
	if err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	kept := SessionConsumerStart{Name: fixedName(t, session), StartSeq: written + 1, StreamID: streamIDOf(t, consumers), AckFloor: written, LastSeq: written,
		PriorDelivered: before.Delivered.Stream, PriorCreated: before.Created, PriorSent: before.Delivered.Consumer, CreatedAt: before.Created}
	if start != kept {
		t.Fatalf("RestartAtFloor with nothing awaiting an ack = %+v, want %+v, the consumer kept at %d", start, kept, written+1)
	}
	var after *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		after, err = consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatalf("info after the restart: %v", err)
	}
	if !after.Created.Equal(before.Created) {
		t.Fatalf("the consumer was created again at %s, want the one created at %s kept", after.Created, before.Created)
	}
	// The filters every form of the followed topics reduces to (sessionConsumerTarget): the
	// session's own agent subject in the old form and under any project, and the GitHub topic.
	_, want, err := sessionConsumerTarget(session, followed)
	if err != nil {
		t.Fatalf("target: %v", err)
	}
	if got := slices.Sorted(slices.Values(after.Config.FilterSubjects)); !slices.Equal(got, want) {
		t.Fatalf("the kept consumer filters on %v, want %v", got, want)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)

	nextOne := publishStored(t, owner, "notifications.github.o.r.push", "next")
	again := pullSession(t, consumers, session)
	if msg := next(t, again); msg.StreamSeq != nextOne || msg.Delivered != 1 {
		t.Fatalf("after the restart got seq %d delivery %d, want seq %d delivery 1", msg.StreamSeq, msg.Delivered, nextOne)
	}
	requireMarkerNext(t, owner, again, agent)
}

// A restart of a consumer with a message awaiting an ack still deletes and creates it at the floor:
// the consumer is a new one, and it delivers the unacked message again, then the next, in stream
// order, and nothing more ahead of a marker stored after them (requireMarkerNext). The restart
// waits until the delivery is in the consumer's state file (waitForStoredState), and until then
// the delete could race the server's own write of it. Both consumers carry an ack wait past the
// test binary's deadline (pastTheDeadline, checked by requireAckWait), so the deliveries the row
// holds unacked come again only by the restart, and not ahead of the marker however long the
// machine takes.
func TestRestartAtFloorWithAMessageAwaitingAnAckCreatesTheConsumerAgain(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_recreated"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, agent, "held")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != held {
		t.Fatalf("first message = %d, want %d", msg.StreamSeq, held)
	}
	pull.Stop()
	var before *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		before, err = consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatalf("info: %v", err)
	}
	if before.NumAckPending != 1 {
		t.Fatalf("the consumer has %d awaiting an ack, want the held message", before.NumAckPending)
	}

	waitForStoredState(t, owner, session)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.RestartAtFloor(ctx, session, []string{agent})
		return err
	}); err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	var after *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		after, err = consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatalf("info after the restart: %v", err)
	}
	recreated := SessionConsumerStart{Name: fixedName(t, session), Created: true, StartSeq: held, StreamID: streamIDOf(t, consumers), AckFloor: held - 1, Redeliver: true, LastSeq: held,
		PriorDelivered: before.Delivered.Stream, PriorCreated: before.Created, PriorSent: before.Delivered.Consumer, CreatedAt: after.Created}
	if start != recreated {
		t.Fatalf("RestartAtFloor with a message awaiting an ack = %+v, want %+v, the consumer created again at %d, reported as a recreation for the message awaiting an ack", start, recreated, held)
	}
	if after.Created.Equal(before.Created) {
		t.Fatalf("the consumer created at %s was kept, want it created again", before.Created)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	later := publishStored(t, owner, agent, "later")
	again := pullSession(t, consumers, session)
	for _, want := range []uint64{held, later} {
		if msg := next(t, again); msg.StreamSeq != want {
			t.Fatalf("after the restart got seq %d, want %d", msg.StreamSeq, want)
		}
	}
	requireMarkerNext(t, owner, again, agent)
}

// A message the session was delivered and never answered -- no ack, no nak, no progress -- still
// awaits an ack once its ack wait has passed, on a consumer with MaxDeliver -1 as every session
// consumer carries (applySettings), so the floor stays below it and a restart hands it to the
// session again. That is what makes ackFloor's last clause safe: the floor is read as the last
// delivery only while nothing awaits an ack, and here an unacked message never stops awaiting one.
// nats-server v2.15.1's own code says the same (server/consumer.go checkPending, 6185-6214: an
// ack wait that passed puts the message on the redelivery queue and leaves it in o.pending, which
// only a message at its MaxDeliver leaves, hasMaxDeliveries), and this row is the reading.
//
// The row runs on an ack wait of 100 ms. No verdict reads how long the server took: the row
// judges what the server reports and hands over, and its spans only give the ack wait time to
// pass, so a span the machine cuts short leaves every count the row requires as it was. Those
// counts are exact, and they make the short ack wait harmless. After each pull's Stop the row
// flushes that pull's connection, so the server has taken the unsubscribe before the row reads
// anything, and then it reads Delivered.Consumer, the consumer sequence of the last delivery:
// the consumer takes one for each delivery (deliverMsg, 5808-5809) and reports the last it took
// (infoWithSnapAndReply, 3578 and 3592-3595). Until the row stores a later message, which the
// session takes and acks, the consumer has delivered only the message nobody answered, so that
// reading counts every delivery of it, the redeliveries its ack wait made to the first pull before
// the server took the unsubscribe among them: the delivery loop holds the consumer's lock from its
// look for a waiting pull request to the delivery (loopAndGatherMsgs, 5444-5600), and the info
// read takes that lock (3544). Once no pull has interest, nothing is delivered: the loop takes the
// message off the redelivery queue and raises its delivery count (getNextMsg, 4976-5014), then asks
// for a waiting request (5519); nextWaiting answers one only while its reply has interest (4520;
// the clauses after it need leaf nodes or gateways, which the package's server has none of), drops
// one that has none (4559-4564) and answers nothing (4567); and the loop then lowers the count
// again and puts the message back on the redelivery queue without delivering it (5532-5548). So
// across the ack waits the reading does not move, and a delivery there is one made while no pull
// had interest, as a Stop that left the pull's interest in place makes; and the next pull is
// handed the message as exactly one delivery more than the reading. Last, after the restart, the
// consumer created again can deliver the message nobody answered once more on its own ack wait
// before it delivers the acked one; the row skips such a redelivery, since no product defect makes
// it.
func TestAMessageWhoseAckWaitPassedStillAwaitsAnAck(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	consumers.ackWait = 100 * time.Millisecond
	ctx := testwait.Context(t)
	const session = "ses_ack_wait_passed"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent}
	// A message the consumer does not filter is stored first, so the consumer starts at the
	// sequence after it, past the stream's last, and the floor below the unanswered message is a
	// sequence of the row's own, never the 0 of an empty stream.
	publishStored(t, owner, "notifications.github.o.r.push", "before the consumer")
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, filters, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	// The redelivery the row reads below as the ack wait's own comes an ack wait after the
	// delivery only on the ack wait the row set; on the helpers' default, past the test binary's
	// deadline, it would never come, and that read, bounded only by the test's deadline, would fail.
	requireAckWait(t, consumers, session, consumers.ackWait)
	unanswered := publishStored(t, owner, agent, "never answered")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != unanswered || msg.Delivered != 1 {
		t.Fatalf("got seq %d delivery %d, want %d delivery 1", msg.StreamSeq, msg.Delivered, unanswered)
	}
	// stop stops p and returns once the server has taken its unsubscribe: the flush of p's
	// connection ends with the server's PONG, which the server sends only once it has taken
	// everything the connection sent before the PING, the unsubscribe among it (requireSubscribed
	// says the same of a subscribe). From then on no pull request of p's has interest.
	// SessionPull.Stop flushes with sessionPullStopFlush (2 s) and discards its error, so this
	// helper flushes again under rowWait(t) and fails the row if the server still has not
	// answered.
	stop := func(p *SessionPull) {
		t.Helper()
		p.Stop()
		if err := p.watch.conn.FlushWithContext(rowWait(t)); err != nil {
			t.Fatalf("flush the pull's connection, so the server has taken its unsubscribe: %v", err)
		}
	}
	// afterAckWaits waits out three ack waits and reads the consumer's info, which must still name
	// delivered, the consumer sequence of the last delivery read once the pull had stopped.
	afterAckWaits := func(when string, delivered uint64) *jetstream.ConsumerInfo {
		t.Helper()
		testwait.Span(t, 3*consumers.ackWait, "nothing the server reports moves when the ack wait of a message no pull is reading passes: the message goes onto the redelivery queue, which the info does not show, so there is no state to poll for and the row waits out three ack waits")
		read := consumerInfo(t, consumers, session)
		t.Logf("%s, three ack waits of %s later, MaxDeliver %d: NumAckPending %d, NumRedelivered %d, NumPending %d, AckFloor.Stream %d, Delivered.Stream %d, Delivered.Consumer %d; ackFloor reads %d",
			when, read.Config.AckWait, read.Config.MaxDeliver, read.NumAckPending, read.NumRedelivered, read.NumPending, read.AckFloor.Stream, read.Delivered.Stream, read.Delivered.Consumer, ackFloor(read))
		if read.Delivered.Consumer != delivered {
			t.Fatalf("the consumer's last delivery is at consumer sequence %d, want %d, where it was once the pull had stopped: the consumer delivered while no pull had interest, as a Stop that leaves the pull's interest in place makes it", read.Delivered.Consumer, delivered)
		}
		return read
	}

	stop(pull)
	// Every delivery of the message nobody answered so far, the redeliveries its ack wait made to
	// the first pull before the server took the unsubscribe included: it is the only message this
	// consumer delivered.
	d0 := consumerInfo(t, consumers, session).Delivered.Consumer
	read := afterAckWaits(fmt.Sprintf("sequence %d delivered and never answered", unanswered), d0)
	if read.NumAckPending != 1 || read.Delivered.Stream != unanswered {
		t.Fatalf("the consumer holds %d awaiting an ack with its last delivery at %d, want sequence %d still awaiting one: a message whose ack wait passed is no longer pending, so ackFloor reads it as acked", read.NumAckPending, read.Delivered.Stream, unanswered)
	}
	if floor := ackFloor(read); floor != unanswered-1 {
		t.Fatalf("ackFloor reads %d, want %d, the sequence before the message nobody answered", floor, unanswered-1)
	}

	// The ack wait did pass: the next pull is delivered the message again with no restart, as
	// exactly one delivery more than the consumer had made. Then the ordinary case, a later
	// message the session takes and acks.
	again := pullSession(t, consumers, session)
	if first := next(t, again); first.StreamSeq != unanswered || first.Delivered != d0+1 {
		t.Fatalf("the next pull got seq %d delivery %d, want %d delivery %d, one more than the %d deliveries the consumer had made: the ack wait's own redelivery", first.StreamSeq, first.Delivered, unanswered, d0+1, d0)
	}
	later := publishStored(t, owner, agent, "taken and acked")
	for {
		msg := next(t, again)
		if msg.StreamSeq == unanswered {
			// Its ack wait passed once more while this pull ran; it stays unanswered.
			continue
		}
		if msg.StreamSeq != later {
			t.Fatalf("the next pull got seq %d, want %d", msg.StreamSeq, later)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", later, err)
		}
		break
	}
	stop(again)
	// The server takes the ack after the flush may have returned, so the row waits for it; the
	// info that saw it was read after the flush, so its last delivery counts every one this pull
	// was made.
	d1 := waitForAckPending(t, consumers, session, 1).Delivered.Consumer
	read = afterAckWaits(fmt.Sprintf("sequence %d unanswered and sequence %d acked", unanswered, later), d1)
	if read.NumAckPending != 1 || read.Delivered.Stream != later {
		t.Fatalf("the consumer holds %d awaiting an ack with its last delivery at %d, want sequence %d still awaiting one below the acked %d", read.NumAckPending, read.Delivered.Stream, unanswered, later)
	}
	if floor := ackFloor(read); floor != unanswered-1 {
		t.Fatalf("ackFloor reads %d after the later ack, want %d, the sequence before the message nobody answered", floor, unanswered-1)
	}

	waitForStoredState(t, owner, session)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.RestartAtFloor(ctx, session, filters)
		return err
	}); err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	if !start.Created || start.StartSeq != unanswered {
		t.Fatalf("RestartAtFloor = %+v, want the consumer created again at %d, the message nobody answered", start, unanswered)
	}
	restarted := pullSession(t, consumers, session)
	if msg := next(t, restarted); msg.StreamSeq != unanswered || msg.Delivered != 1 {
		t.Fatalf("after the restart got seq %d delivery %d first, want %d delivery 1", msg.StreamSeq, msg.Delivered, unanswered)
	}
	for {
		msg := next(t, restarted)
		if msg.StreamSeq == unanswered && msg.Delivered > 1 {
			// The consumer created again delivered it once more on its own ack wait before it
			// delivered the acked one; no product defect makes that.
			continue
		}
		if msg.StreamSeq != later || msg.Delivered != 1 {
			t.Fatalf("after the restart got seq %d delivery %d, want %d delivery 1", msg.StreamSeq, msg.Delivered, later)
		}
		break
	}
}

// waitUntil waits through the shared wait until ready reports true, naming want, which is what the
// caller waits for, and the reading ready last took. Each caller waits on a state that follows a
// publish the server answers nothing to -- an ack, a nak, a delivery -- or a timer of the server's
// own, so the state arrives a moment after the call that caused it rather than with it.
func waitUntil(t *testing.T, want string, ready func() (bool, string)) {
	t.Helper()
	testwait.Until(t, want, func() (string, bool) {
		done, got := ready()
		return got, done
	})
}

// untilAnAttemptDecides runs attempt through the shared wait until an attempt decides, naming
// want, which is what the row waits for. Each attempt runs on a session of its own, named prefix,
// an underscore and the attempt's number, and answers why it decided nothing, or "" once it
// decided. The row logs each attempt that decided nothing by its number and why, the failure at
// the give-up prints that log, and a give-up that falls between two attempts names the last of
// them as its last reading.
func untilAnAttemptDecides(t *testing.T, want, prefix string, attempt func(session string) string) {
	t.Helper()
	attempts := 0
	testwait.Until(t, want, func() (string, bool) {
		attempts++
		undecided := attempt(fmt.Sprintf("%s_%d", prefix, attempts))
		if undecided == "" {
			return fmt.Sprintf("attempt %d decided", attempts), true
		}
		t.Logf("attempt %d decided nothing: %s; trying again on a session of its own", attempts, undecided)
		return fmt.Sprintf("attempt %d decided nothing: %s", attempts, undecided), false
	})
}

// waitForAckFloor waits for the server to have taken the acks that bring sessionID's ack floor to
// floor. Each read is made under the shared wait's context (testwait.Context): with no deadline of
// its own a read takes the bound the code under it arms for such a caller, five seconds for the
// fresh mode's selection store (consumernames.KVStore) and RequestTimeout for a client that set no
// request wait, which a loaded runner can outlast with nothing wrong. A read that sent nothing,
// its connection read down (connForRequest), is made again once the connection is back
// (madeAgainOnceBack), as the listener makes it.
func waitForAckFloor(t *testing.T, consumers *SessionConsumers, sessionID string, floor uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	waitUntil(t, fmt.Sprintf("the ack floor of %s to reach %d", sessionID, floor), func() (bool, string) {
		var info *jetstream.ConsumerInfo
		if err := madeAgainOnceBack(ctx, func() (err error) {
			info, err = consumers.Info(ctx, sessionID)
			return err
		}); err != nil {
			t.Fatalf("info: %v", err)
		}
		return info.AckFloor.Stream == floor, fmt.Sprintf("it stayed %d", info.AckFloor.Stream)
	})
}

// waitForStoredState waits for the state file of sessionID's consumer to hold the position the
// server reports for it (testnats.AwaitConsumerStored, which says why a delete of a one-copy
// consumer followed by a create of its name waits for that). A test calls it right before a step
// that deletes the consumer after it delivered or was acked, once the server has taken every ack
// the test sent: the wait sees only the state the server already holds.
func waitForStoredState(t *testing.T, owner *Client, sessionID string) {
	t.Helper()
	name, ok := SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	testnats.AwaitConsumerStored(t, owner.Connection(), Stream, name)
}

// streamStateAfterCut is the stream's state as the server a row's cut restarted reports it once
// it answers the read: the restarted server rebuilds the stream from what its store holds before it
// answers, so the read is asked again through the shared wait while it fails. Each read is made
// under the shared wait's context (testwait.Context), so a read still unanswered when that wait
// gives up ends with it, not at a bound of the client's own.
func streamStateAfterCut(t *testing.T, consumers *SessionConsumers) sessionStreamState {
	t.Helper()
	ctx := testwait.Context(t)
	var state sessionStreamState
	testwait.Until(t, "a read of the stream after the restart", func() (string, bool) {
		var err error
		state, err = consumers.streamState(ctx)
		return fmt.Sprintf("the read answered %v", err), err == nil
	})
	return state
}

// A restart whose floor lies below the stream's first sequence, the messages after the floor gone
// from the stream as aged-out ones are, and a consumer seeded at a sequence the stream no longer
// holds, are both a gap; one seeded at the sequence the stream stores next is not.
func TestAStartBelowTheStreamsFirstSequenceIsAGap(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_gap"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	gone := []uint64{publishStored(t, owner, agent, "one"), publishStored(t, owner, agent, "two")}
	last := publishStored(t, owner, agent, "three")
	for _, seq := range gone {
		if err := owner.JS().DeleteMsg(Stream, seq); err != nil {
			t.Fatalf("delete %d: %v", seq, err)
		}
	}
	before := consumerInfo(t, consumers, session)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.RestartAtFloor(ctx, session, []string{agent})
		return err
	}); err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	kept := SessionConsumerStart{Name: fixedName(t, session), StartSeq: gone[0], Gap: true, StreamID: streamIDOf(t, consumers), AckFloor: gone[0] - 1, LastSeq: last,
		PriorDelivered: before.Delivered.Stream, PriorCreated: before.Created, PriorSent: before.Delivered.Consumer, CreatedAt: before.Created}
	if start != kept {
		t.Fatalf("RestartAtFloor below the stream's first sequence = %+v, want %+v, it kept at %d with a gap", start, kept, gone[0])
	}

	var seeded SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		seeded, err = consumers.Ensure(ctx, "ses_seeded", []string{contracts.LegacyAgentSubject("ses_seeded")}, gone[0])
		return err
	}); err != nil {
		t.Fatalf("ensure seeded: %v", err)
	}
	if want := (SessionConsumerStart{Name: fixedName(t, "ses_seeded"), Created: true, StartSeq: gone[0], Gap: true, StreamID: streamIDOf(t, consumers), AckFloor: gone[0] - 1, LastSeq: last,
		CreatedAt: consumerInfo(t, consumers, "ses_seeded").Created}); seeded != want {
		t.Fatalf("Ensure seeded below the stream's first sequence = %+v, want %+v, created at %d with a gap", seeded, want, gone[0])
	}
	var held SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		held, err = consumers.Ensure(ctx, "ses_held", []string{contracts.LegacyAgentSubject("ses_held")}, last+1)
		return err
	}); err != nil {
		t.Fatalf("ensure held: %v", err)
	}
	if held.Gap {
		t.Fatalf("Ensure seeded at the stream's next sequence = %+v, want no gap", held)
	}
}

// Restarts made at once share their reads of the stream's state, and each still reports a gap
// exactly when the consumer it kept goes on below the stream's first sequence.
func TestRestartsAtOnceReportEachGap(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const sessions, gone = 24, 10
	ids := make([]string, sessions)
	seqs := make([]uint64, sessions)
	for i := range ids {
		ids[i] = fmt.Sprintf("ses_burst_gap_%02d", i)
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Ensure(ctx, ids[i], []string{contracts.LegacyAgentSubject(ids[i])}, 0)
			return err
		}); err != nil {
			t.Fatalf("ensure %s: %v", ids[i], err)
		}
		seqs[i] = publishStored(t, owner, contracts.LegacyAgentSubject(ids[i]), "aged out or not")
	}
	for _, seq := range seqs[:gone] {
		if err := owner.JS().DeleteMsg(Stream, seq); err != nil {
			t.Fatalf("delete %d: %v", seq, err)
		}
	}
	streamID := streamIDOf(t, consumers)
	// Each consumer as the restarts find it, which no delivery moves before they run.
	before := make([]*jetstream.ConsumerInfo, sessions)
	for i := range ids {
		before[i] = consumerInfo(t, consumers, ids[i])
	}
	starts := make([]SessionConsumerStart, sessions)
	errs := make([]error, sessions)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			errs[i] = madeAgainOnceBack(ctx, func() (err error) {
				starts[i], err = consumers.RestartAtFloor(ctx, ids[i], []string{contracts.LegacyAgentSubject(ids[i])})
				return err
			})
		})
	}
	wg.Wait()
	for i := range ids {
		want := SessionConsumerStart{Name: fixedName(t, ids[i]), StartSeq: seqs[i], Gap: i < gone, StreamID: streamID, AckFloor: seqs[i] - 1, LastSeq: seqs[sessions-1],
			PriorDelivered: before[i].Delivered.Stream, PriorCreated: before[i].Created, PriorSent: before[i].Delivered.Consumer, CreatedAt: before[i].Created}
		if errs[i] != nil || starts[i] != want {
			t.Errorf("RestartAtFloor of %s = %+v, %v; want %+v", ids[i], starts[i], errs[i], want)
		}
	}
}

// A pull sends its next pull request once the server has delivered the last one's whole batch or
// it expired, and an idle heartbeat keeps a pull that waits longer than two heartbeats alive, so it
// delivers every message in stream order however many requests that takes.
//
// A pull's stall runs on its clock (pullClock), not the machine's: the first pull's is a fake
// nothing moves, so no stall can end it however long the machine takes over 1,100 messages, and
// the second's is a fake the row moves one heartbeat at a time, each move only once the pull has
// heard the server at that clock's present. The consumer carries the helper's ack wait past the
// test binary's deadline (pastTheDeadline, checked by requireAckWait): the server hands a batch
// over at once, and the row reads and acks it one message at a time, so a message of the batch
// is held unacked until its turn, however long the machine takes to reach it.
func TestAPullRequestsAgainAfterABatchAndAnExpiry(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_pull_requests"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	consumers.pullExpires, consumers.pullHeartbeat = time.Second, 400*time.Millisecond
	consumers.pullClock = clocktest.New(time.Now())
	var want []uint64
	for i := range sessionPullBatch + 76 {
		want = append(want, publishStored(t, owner, agent, strconv.Itoa(i)))
	}
	pull := pullSession(t, consumers, session)
	var got []uint64
	for range want {
		msg := next(t, pull)
		got = append(got, msg.StreamSeq)
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a pull across two batches delivered %d messages out of order or not each once", len(got))
	}
	// The request in flight expires while nothing waits; the next request takes the next message.
	// The server answers the expiry on the pull's inbox (408), which the pull holds until Next
	// reads it, so the row waits for that answer before it stores the next message.
	testwait.Until(t, "the server to answer the pull request in flight expired", func() (string, bool) {
		pull.mu.Lock()
		defer pull.mu.Unlock()
		for _, msg := range pull.queue {
			if status, _ := pullStatus(msg); status == pullStatusExpired {
				return "the pull holds the server's 408", true
			}
		}
		return fmt.Sprintf("the pull holds %d answers, none of them a 408", len(pull.queue)), false
	})
	later := publishStored(t, owner, agent, "after an expiry")
	if msg := next(t, pull); msg.StreamSeq != later {
		t.Fatalf("after an expiry got %d, want %d", msg.StreamSeq, later)
	}
	pull.Stop()

	// A request that outlives two heartbeats is kept alive by them: four heartbeats' worth, twice
	// the stall, passes on the pull's clock, one heartbeat per move, and each move comes only once
	// the pull has heard the server at the clock's present, which only a heartbeat marks after the
	// first move. A pull that marked no heartbeat heard would leave the wait before the second move
	// to give up naming when it last heard the server. After the last move, one more heartbeat heard
	// leaves a stall time to answer before the Next is ended, and the Next must have answered
	// nothing: neither a message, since none is stored, nor the stall.
	consumers.pullExpires, consumers.pullHeartbeat = 5*time.Second, 500*time.Millisecond
	beats := clocktest.New(time.Now())
	consumers.pullClock = beats
	quiet := pullSession(t, consumers, session)
	heardAtPresent := func(what string) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			quiet.mu.Lock()
			heard := quiet.heard
			quiet.mu.Unlock()
			now := beats.Now()
			return fmt.Sprintf("the pull heard the server at %s, its clock stands at %s",
				heard.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)), !heard.Before(now)
		})
	}
	msg, handed := nextUntilCancelled(t, quiet, func(answered <-chan nextAnswer) {
		t.Helper()
		for beat := range 4 {
			heardAtPresent(fmt.Sprintf("the pull to hear the server at its clock's present before move %d", beat+1))
			beats.Advance(consumers.pullHeartbeat)
		}
		heardAtPresent("the pull to hear the server at its clock's present after the last move")
		select {
		case got := <-answered:
			t.Fatalf("the Next of consumer %s answered %+v across four heartbeats on its clock, want nothing", quiet.name, got)
		default:
		}
	})
	if handed {
		t.Fatalf("the Next of consumer %s was handed sequence %d as it was cancelled, want nothing until then", quiet.name, msg.StreamSeq)
	}
	last := publishStored(t, owner, agent, "after the heartbeats")
	if msg := next(t, quiet); msg.StreamSeq != last {
		t.Fatalf("after the heartbeats got %d, want %d", msg.StreamSeq, last)
	}
}

// A pull times its stall on the clock its connection's WithPullClock gave it: on a fake that
// nothing moves, a pull whose server stops answering never calls itself stalled, however long the
// machine waits. The control, a pull on the real clock behind the same frozen server, calls itself
// stalled once two of its heartbeats are missed, which is the marker that the held pull's
// heartbeats were missed on the machine's clock too. The held pull's stall is seen armed on the
// fake first, so the row shows where the pull times it, and its Next answers only the cancel.
func TestAPullOnAHeldPullClockDoesNotCallItselfStalled(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	held := clocktest.New(time.Now())
	connect := func(options ...ConnectOption) *SessionConsumers {
		t.Helper()
		consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, options...)
		if err != nil {
			t.Fatalf("connect session consumers: %v", err)
		}
		t.Cleanup(consumers.Close)
		consumers.pullHeartbeat = 200 * time.Millisecond
		return consumers
	}
	onHeld, onReal := connect(WithPullClock(held)), connect()
	ctx := testwait.Context(t)
	const heldSession, realSession = "ses_pull_on_held_clock", "ses_pull_on_real_clock"
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := onHeld.Ensure(ctx, heldSession, []string{contracts.LegacyAgentSubject(heldSession)}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure %s: %v", heldSession, err)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := onReal.Ensure(ctx, realSession, []string{contracts.LegacyAgentSubject(realSession)}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure %s: %v", realSession, err)
	}
	heldPull, realPull := pullSession(t, onHeld, heldSession), pullSession(t, onReal, realSession)
	_, handed := nextUntilCancelled(t, heldPull, func(answered <-chan nextAnswer) {
		t.Helper()
		held.AwaitArmedAt(t, "the held pull's stall, twice its heartbeat on its pull clock", held.Now().Add(2*onHeld.pullHeartbeat))
		thaw := server.Freeze(t)
		defer thaw()
		if _, err := realPull.Next(testwait.Context(t)); !errors.Is(err, ErrSessionPullStalled) {
			t.Fatalf("control: the pull on the real clock behind the frozen server answered %v, want ErrSessionPullStalled", err)
		}
		select {
		case got := <-answered:
			t.Fatalf("the pull on the held clock answered %+v once the control called itself stalled, want nothing", got)
		default:
		}
	})
	if handed {
		t.Fatalf("the pull on the held clock was handed a message, want nothing until its Next was cancelled")
	}
}

// A pull whose connection reconnected ends at once: the pull sends nothing more for its request,
// which the server drops once it reads the old connection's close, so a pull that waited for it
// could hand its caller nothing until twice the idle heartbeat of silence ended it
// (ErrSessionPullStalled), which is a 30 s stall of the relay of that session's consumer after an
// outage of 2 s. It ends at nats.go's report of the drop, before the reconnect is done, so the
// caller waits for the connection (Reconnected) before it reads the server's subscriptions or
// pulls again, as the relay does.
//
// The pull's stall runs on a fake clock nothing moves (pullClock), so silence can never end it:
// only the reconnect (watch.lost) can end Next with ErrSessionPullReconnected, and a pull that
// misses the reconnect waits to testwait's give-up.
func TestAPullEndsAtOnceWhenItsConnectionReconnects(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	consumers.pullClock = clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	ctx := testwait.Context(t)
	const session = "ses_pull_reconnect"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	pull := pullSession(t, consumers, session)
	before := publishStored(t, owner, agent, "before the reconnect")
	msg := next(t, pull)
	if msg.StreamSeq != before {
		t.Fatalf("before the reconnect got %d, want %d", msg.StreamSeq, before)
	}
	if err := msg.Ack(); err != nil {
		t.Fatalf("ack %d: %v", msg.StreamSeq, err)
	}

	if err := consumers.client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	_, err := pull.Next(testwait.Context(t))
	if !errors.Is(err, ErrSessionPullReconnected) {
		t.Fatalf("Next after a reconnect = %v, want %v", err, ErrSessionPullReconnected)
	}
	if !Reconnected(testwait.Context(t), err) {
		t.Fatalf("the pull's loss %v named no client whose connection came back", err)
	}
	pull.Stop()
	// The old request can still take a message while its inbox has interest (nextWaiting,
	// nats-server v2.15.1 server/consumer.go:4520). Stop removes the new connection's interest,
	// but the old socket's stays until the server reads its close. No client reads that delivery,
	// and the helpers' ack wait keeps it from the next pull past the test binary's deadline.
	// Wait for the server to hold no subscription on the old inbox before publishing.
	testnats.AwaitNoSubscription(t, pull.watch.conn, pull.inbox)

	// The caller pulls again, on the connection that came back, and takes what was published
	// once the old request had no subscriber left.
	after := publishStored(t, owner, agent, "after the reconnect")
	if msg := next(t, pullSession(t, consumers, session)); msg.StreamSeq != after {
		t.Fatalf("after the reconnect got %d, want %d", msg.StreamSeq, after)
	}
}

// The filters our code gives a consumer never overlap: Ensure reduces them first
// (ReduceFilterSubjects), so a set that overlaps becomes the subject that covers it. Overlapping
// filters cost no second delivery either - JetStream delivers a stored message to a consumer
// once, whichever of its filters match it - which is what the server's own refusal, narrowed in
// v2.15.1 from any collision (v2.10.29 server/consumer.go:611, SubjectsCollide) to one filter
// being a subset of another (v2.15.1 server/consumer.go:909, subjectIsSubsetMatch), was never
// ours to rely on. The once is shown by order and by count: a marker both filters match, stored
// after the message, is handed over next (requireMarkerNext), and the consumer then reports two
// deliveries, the marker's included, and no message delivered again (requireDeliveredOnce). The
// consumers carry an ack wait past the test binary's deadline (pastTheDeadline, checked by
// requireAckWait), so the message the row holds unacked is not handed over again ahead of the
// marker however long the machine takes.
func TestOverlappingFiltersAreReducedAndAMatchIsDeliveredOnce(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	disjoint := []string{contracts.LegacyAgentSubject("ses_filters"), "notifications.github.o.r.>"}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.create(ctx, "ses_disjoint", "s-ses_disjoint", disjoint, consumerStart{caller: true})
		return err
	}); err != nil {
		t.Fatalf("create with filters that do not overlap: %v", err)
	}
	overlapping := []string{"notifications.github.o.r.>", "notifications.github.*.r.pull"}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, "ses_overlapping", overlapping, 0)
		return err
	}); err != nil {
		t.Fatalf("Ensure with the overlapping filters: %v", err)
	}
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = consumers.Info(ctx, "ses_overlapping")
		return err
	}); err != nil {
		t.Fatalf("info: %v", err)
	}
	if want := []string{"notifications.github.>"}; !slices.Equal(info.Config.FilterSubjects, want) {
		t.Fatalf("filters = %q, want %q", info.Config.FilterSubjects, want)
	}

	// A consumer whose two filters both match one subject is delivered that message once: a
	// second delivery would come ahead of the marker, and would count among its deliveries.
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.create(ctx, "ses_collide", "s-ses_collide", overlapping, consumerStart{caller: true})
		return err
	}); err != nil {
		t.Fatalf("create with the overlapping filters: %v", err)
	}
	requireAckWait(t, consumers, "ses_collide", consumers.ackWait)
	pull := pullSession(t, consumers, "ses_collide")
	seq := publishStored(t, owner, "notifications.github.o.r.pull", "a message both filters match")
	if msg := next(t, pull); msg.StreamSeq != seq {
		t.Fatalf("the consumer was delivered sequence %d, want %d", msg.StreamSeq, seq)
	}
	requireMarkerNext(t, owner, pull, "notifications.github.o.r.pull")
	requireDeliveredOnce(t, consumers, "ses_collide", 2)
}

// A filter Ensure adds starts at the consumer's position, which an update keeps: a message stored on
// the new subject before a message the consumer has since delivered is not delivered, one stored
// after the update is. The consumer carries the helper's ack wait past the test binary's deadline
// (pastTheDeadline, checked by requireAckWait), so the message it holds unacked is not handed over
// again ahead of the one stored after the update however long the machine takes.
func TestEnsureAddsAFilterAtTheConsumersPosition(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_follow"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	publishStored(t, owner, "notifications.github.o.r.push", "before the follow")
	own := publishStored(t, owner, agent, "own")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != own {
		t.Fatalf("first message = %d %q, want %d \"own\"", msg.StreamSeq, msg.Data, own)
	}
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, session, []string{agent, "notifications.github.o.r.>"}, 0)
		return err
	}); err != nil || start.Created {
		t.Fatalf("Ensure adding a filter = %+v, %v; want an update", start, err)
	}
	after := publishStored(t, owner, "notifications.github.o.r.push", "after the follow")
	if msg := next(t, pull); msg.StreamSeq != after {
		t.Fatalf("next message = %d %q, want %d (stored after the follow)", msg.StreamSeq, msg.Data, after)
	}
	if err := madeAgainOnceBack(ctx, func() error { return consumers.UpdateFilter(ctx, session, []string{agent}) }); err != nil {
		t.Fatalf("update filter: %v", err)
	}
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatalf("info: %v", err)
	}
	if want := []string{"notifications.agent.*." + session, agent}; !slices.Equal(info.Config.FilterSubjects, want) {
		t.Fatalf("filters after UpdateFilter = %q, want only %s in both forms", info.Config.FilterSubjects, agent)
	}
	if err := madeAgainOnceBack(ctx, func() error { return consumers.UpdateFilter(ctx, "ses_missing", []string{agent}) }); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("UpdateFilter of a missing consumer = %v, want ErrSessionConsumerNotFound", err)
	}
}

// InProgress restarts a message's ack wait: a message kept in progress past two ack waits is not
// delivered again, and once InProgress stops it is, a wait later.
//
// The row reads no clock. The ack wait runs on nats-server's own clock, which no test moves, so the
// row judges InProgress against that clock on a second message of its own, the control, which it
// never answers. Each attempt (keepInProgress) stores the message and then the control, so the
// consumer delivers the message first, and keeps the message in progress, a round at a time, until
// the control has been handed over again twice, once each time its ack wait passed. A message
// InProgress did not keep would be handed over again ahead of the control: the server stamps each
// delivery with its time (nats-server v2.15.1 server/consumer.go trackPending, 5972-5985), so
// without InProgress the message's ack wait passes no later than the control's; the server queues
// every message whose ack wait passed for redelivery, sorted by sequence (checkPending, 6185 and
// 6200-6201), and serves that queue from its front before any new message (getNextMsg, 4976;
// getNextToRedeliver, 6072-6085); and only an InProgress, or a nak with a delay, that the server
// takes moves the message's stamp past the control's (progressUpdate, 2885-2894; processNak,
// 3300-3305). The row does not tell the two apart: an InProgress that sent a nak with a delay
// longer than a round's span would pass too. So an InProgress that does nothing, or one that keeps
// the message only part of the way, never decides, however late the server's timer runs: every
// attempt decides nothing, and the row fails at the shared wait's give-up, with each attempt named
// in its log.
//
// The row runs on an ack wait of 250 ms, and it holds to three conditions that make so short a wait
// safe. No verdict reads how long the server took. Where the short ack wait can fire on a path the
// row needs not to fire on, the attempt reads that as no result and goes again, never as a pass: a
// machine that holds the server past the ack wait between its first deliveries of the message and
// the control can have the message handed over again ahead of the control's first delivery; a
// machine that holds a round past the ack wait lets the server deliver the message again lawfully,
// ahead of the control; and a control the server has not handed over again twice in
// inProgressRounds rounds ran on a timer that late. The next attempt then runs on a session of its
// own, through the shared wait. And the shared wait's give-up names each attempt that decided
// nothing, and why (untilAnAttemptDecides).
//
// The consumer must carry the shortened ack wait the row sets (requireAckWait): on the helpers'
// default, past the test binary's deadline, the redelivery after InProgress stops would never come
// while the row runs, and the attempt's last read, bounded only by the test's deadline, would end
// at the give-up. And each pull's request waits at the server past the test binary's deadline
// (pastTheDeadline, as the consumers' pullExpires), so an attempt's pull has its one request
// waiting at every delivery, for sessionPullBatch messages, far more than an attempt is handed:
// with no request waiting, the server puts a message it was about to deliver again back at the end
// of the queue (loopAndGatherMsgs, 5519 and 5532-5548), behind the control.
func TestInProgressExtendsTheAckWait(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	consumers.ackWait = 250 * time.Millisecond
	consumers.pullExpires = pastTheDeadline(t)
	untilAnAttemptDecides(t, "an attempt to keep a message in progress past two ack waits that decides", "ses_progress", func(session string) string {
		return keepInProgress(t, owner, consumers, session)
	})
}

// controlDeliveries is the delivery of the control that ends an attempt's rounds: its third, the
// second the server made once the control's ack wait passed, so the message was kept in progress
// past two ack waits.
const controlDeliveries = 3

// inProgressRounds is the most rounds an attempt runs: six ack waits of quarter-spans, three times
// the two the control needs, so only a server timer that runs that late leaves an attempt with no
// result.
const inProgressRounds = 24

// keepInProgress is one attempt of TestInProgressExtendsTheAckWait on session's consumer. It stores
// the message and then the control, takes each on its first delivery, and runs rounds of an
// InProgress of the message and a span of a quarter of the ack wait, until the control has been
// handed over for the controlDeliveries-th time with the message not handed over again. Then it
// sends no more InProgress and requires the message delivered again, as delivery 2, skipping any
// later delivery of the control, which stays unanswered. It reads no clock.
//
// It answers why the attempt decided nothing, or "" once it decided. An attempt decides nothing
// when the message is handed over again ahead of the control's first delivery, which a machine that
// holds the server past the ack wait between their first deliveries may cause; when the message is
// handed over again during the rounds, which an InProgress that does not keep it always causes and
// a machine that holds a round past the ack wait may; and when the control was not handed over
// again twice in inProgressRounds rounds. A delivery of any other sequence fails the row. Its
// registration is made under the shared wait's context (testwait.Context), and made again once
// the connection is back where it sent nothing (madeAgainOnceBack).
func keepInProgress(t *testing.T, owner *Client, consumers *SessionConsumers, session string) string {
	t.Helper()
	agent := contracts.LegacyAgentSubject(session)
	ctx := testwait.Context(t)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	held := publishStored(t, owner, agent, "held")
	control := publishStored(t, owner, agent, "control")
	pull := pullSession(t, consumers, session)
	defer pull.Stop()
	msg := next(t, pull)
	if msg.StreamSeq != held || msg.Delivered != 1 {
		t.Fatalf("got seq %d delivery %d, want %d delivery 1", msg.StreamSeq, msg.Delivered, held)
	}
	switch got := next(t, pull); {
	case got.StreamSeq == held && got.Delivered > 1:
		return fmt.Sprintf("the message at %d was handed over again (delivery %d) ahead of the control's first delivery, before any InProgress: its ack wait passed between the server's two deliveries",
			held, got.Delivered)
	case got.StreamSeq != control || got.Delivered != 1:
		t.Fatalf("got seq %d delivery %d, want the control at %d, delivery 1", got.StreamSeq, got.Delivered, control)
	}
	controlDelivered := uint64(1)
	for round := 1; controlDelivered < controlDeliveries; round++ {
		if round > inProgressRounds {
			return fmt.Sprintf("the control at %d was handed over again %d times in %d rounds, not %d: nats-server's ack wait came that late on the test's own spans",
				control, controlDelivered-1, inProgressRounds, controlDeliveries-1)
		}
		if err := msg.InProgress(); err != nil {
			t.Fatalf("in progress: %v", err)
		}
		got, handed := nextUntilCancelled(t, pull, func(<-chan nextAnswer) {
			t.Helper()
			testwait.Span(t, consumers.ackWait/4, "a delivery again comes once a message's ack wait passes on nats-server's own clock, which InProgress restarts; no state the server reports shows that wait, so each round sends an InProgress and holds a span of a quarter of the ack wait, reading what the pull is handed meanwhile")
		})
		if !handed {
			continue
		}
		switch got.StreamSeq {
		case held:
			return fmt.Sprintf("the message at %d, kept in progress on a %s ack wait, was handed over again (delivery %d) in round %d, with the control at %d handed over %d times",
				held, consumers.ackWait, got.Delivered, round, control, controlDelivered)
		case control:
			controlDelivered = got.Delivered
		default:
			t.Fatalf("consumer %s handed over sequence %d (delivery %d) in round %d, which is neither the message at %d nor the control at %d",
				pull.name, got.StreamSeq, got.Delivered, round, held, control)
		}
	}
	for {
		last := next(t, pull)
		switch {
		case last.StreamSeq == control:
			// The control's ack wait passed again; it stays unanswered.
			continue
		case last.StreamSeq != held:
			t.Fatalf("after InProgress stopped consumer %s handed over sequence %d (delivery %d), which is neither the message at %d nor the control at %d",
				pull.name, last.StreamSeq, last.Delivered, held, control)
		case last.Delivered != 2:
			t.Fatalf("after InProgress stopped got seq %d delivery %d, want %d delivery 2", last.StreamSeq, last.Delivered, held)
		}
		return ""
	}
}

// A NAK with a delay has the message delivered again once the delay has passed, by the nak and not
// by the consumer's own ack wait. What tells the two apart is the consumer's ack wait, which ends
// after the test binary's deadline (pastTheDeadline, checked by requireAckWait): the server
// cannot deliver the message again on it while the row runs, so the delivery again the row reads
// within the shared wait came by the nak, and a nak that returned nothing fails the row at the
// shared wait's give-up. It does not time the delay: a nak that asked 20 s would pass too.
func TestNakWithDelayRedelivers(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_nak"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	seq := publishStored(t, owner, agent, "refused")
	pull := pullSession(t, consumers, session)
	if err := next(t, pull).NakWithDelay(200 * time.Millisecond); err != nil {
		t.Fatalf("nak: %v", err)
	}
	if again := next(t, pull); again.StreamSeq != seq || again.Delivered != 2 {
		t.Fatalf("after the NAK got seq %d delivery %d, want %d delivery 2", again.StreamSeq, again.Delivered, seq)
	}
}

// A session that acked every message it was delivered is handed none of them again by the
// consumer created at the floor its delete recorded: with nothing awaiting an ack, the floor is
// the consumer's last delivery (ackFloor), the delete records it on the session's resume lane
// (SessionResumeSubject), and the create at the sequence after it delivers nothing the session
// took and acked: a marker stored after the create is the first thing it hands over
// (requireMarkerNext).
func TestAConsumerCreatedAgainAtTheRecordedFloorHandsBackNothingTheSessionAcked(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_acked_everything"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, filters, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	var seqs []uint64
	for i := range 3 {
		seqs = append(seqs, publishStored(t, owner, agent, strconv.Itoa(i)))
	}
	pull := pullSession(t, consumers, session)
	for _, want := range seqs {
		msg := next(t, pull)
		if msg.StreamSeq != want {
			t.Fatalf("the session was delivered sequence %d, want %d in stream order", msg.StreamSeq, want)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	pull.Stop()
	last := seqs[len(seqs)-1]
	waitForAckFloor(t, consumers, session, last)
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatalf("info: %v", err)
	}
	t.Logf("with every message acked the server reports the ack floor as %d, the last delivery as %d and %d awaiting an ack; the floor this package reads from that is %d",
		info.AckFloor.Stream, info.Delivered.Stream, info.NumAckPending, ackFloor(info))

	waitForStoredState(t, owner, session)
	deleted, err := deleteOnceBack(ctx, consumers, session, nil)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	// Every message the consumer delivered was acked and none waited for it, so it owed nothing.
	if want := (SessionConsumerDelete{Floor: last, Deleted: true}); deleted != want {
		t.Fatalf("the delete answered %+v, want %+v: the floor recorded is everything the session acked, and the consumer owed nothing", deleted, want)
	}
	var created SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		created, err = consumers.Ensure(ctx, session, filters, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure at the recorded floor: %v", err)
	}
	if !created.Created || created.StartSeq != last+1 {
		t.Fatalf("the consumer created again at the recorded floor = %+v, want it created at %d", created, last+1)
	}
	requireMarkerNext(t, owner, pullSession(t, consumers, session), agent)
}

// waitForAckPending waits for sessionID's consumer to hold want messages awaiting an ack and
// answers the info that read it. Each read is made under the shared wait's context
// (testwait.Context): with no deadline of its own a read takes the bound the code under it arms
// for such a caller, five seconds for the fresh mode's selection store (consumernames.KVStore)
// and RequestTimeout for a client that set no request wait, which a loaded runner can outlast
// with nothing wrong. A read that sent nothing, its connection read down (connForRequest), is made
// again once the connection is back (madeAgainOnceBack), as the listener makes it.
func waitForAckPending(t *testing.T, consumers *SessionConsumers, sessionID string, want int) *jetstream.ConsumerInfo {
	t.Helper()
	ctx := testwait.Context(t)
	var info *jetstream.ConsumerInfo
	waitUntil(t, fmt.Sprintf("the consumer of %s to hold %d messages awaiting an ack", sessionID, want), func() (bool, string) {
		if err := madeAgainOnceBack(ctx, func() (err error) {
			info, err = consumers.Info(ctx, sessionID)
			return err
		}); err != nil {
			t.Fatalf("info: %v", err)
		}
		return info.NumAckPending == want, fmt.Sprintf("it holds %d", info.NumAckPending)
	})
	return info
}

// Release gives the server back every message the pull holds that its caller never read, by a nak
// with no delay: the next pull of that consumer is delivered both of them, each as a second
// delivery, by that nak and not by the consumer's ack wait. What tells the two apart is that ack
// wait, which ends after the test binary's deadline (pastTheDeadline, checked by
// requireAckWait): the server cannot deliver them again on it while the row runs, so what the
// next pull reads within the shared wait came back by the nak, and a Release that returned
// nothing fails the row at the shared wait's give-up. It proves the nak returned them, not how
// soon the server acted on it: a nak that asked a delay, 20 s say, passes too. Stop in its place
// leaves them, and the server would deliver them again only once that ack wait had passed. A
// returned message is still awaiting an ack -- a nak schedules a redelivery, it does not undo the
// delivery it answers -- so the consumer holds nothing for an ack only once the next owner has
// taken and acked them, which is the state this row ends on. The order the two come back in is
// the server's, not this row's to assert: with no pull request that still has interest, the
// server's first redelivery attempt puts that message behind the other in its redelivery queue. A
// relay's next owner is pulling by then, and one that is not restarts the consumer at its ack
// floor (RestartAtFloor), which is where stream order comes from.
func TestReleaseReturnsTheMessagesThePullHoldsUnread(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_released"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	var stored []uint64
	for i := range 3 {
		stored = append(stored, publishStored(t, owner, agent, strconv.Itoa(i)))
	}
	pull := pullSession(t, consumers, session)
	first := next(t, pull)
	if first.StreamSeq != stored[0] {
		t.Fatalf("the first message is %d, want %d", first.StreamSeq, stored[0])
	}
	if err := first.Ack(); err != nil {
		t.Fatalf("ack %d: %v", first.StreamSeq, err)
	}
	// One pull request asks for a whole batch, so the server delivered all three: the two this
	// row never read are what the consumer awaits, and Release returns them once the pull holds
	// them. The row waits for the pull to hold both (waitForQueued), which is the state Release
	// gives back from. The server's count of the two awaiting an ack is no wait for that: the
	// server counts a message delivered before the message reaches the pull, and a Release run in
	// between returned the one the pull held.
	waitForQueued(t, pull, 2)
	held := waitForAckPending(t, consumers, session, 2)
	t.Logf("before Release the consumer has NumWaiting %d and NumAckPending %d", held.NumWaiting, held.NumAckPending)
	if returned, err := pull.Release(ctx); returned != 2 || err != nil {
		t.Fatalf("Release returned %d messages, %v; want the two the pull held unread and no error", returned, err)
	}
	again := pullSession(t, consumers, session)
	back := map[uint64]uint64{}
	for range stored[1:] {
		msg := next(t, again)
		back[msg.StreamSeq] = msg.Delivered
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	if len(back) != 2 || back[stored[1]] != 2 || back[stored[2]] != 2 {
		t.Fatalf("after Release the next pull got %v, want %d and %d back, each as a second delivery", back, stored[1], stored[2])
	}
	released := waitForAckPending(t, consumers, session, 0)
	t.Logf("once the next pull has acked both, the consumer has NumWaiting %d (that pull's own request) and NumAckPending %d", released.NumWaiting, released.NumAckPending)
}

// waitForQueued waits for pull to hold want messages its caller has not read, which is the state
// Release gives them back from. The server reporting them delivered is a moment ahead of it: the
// pull's inbox subscription queues each message when nats.go hands it over.
func waitForQueued(t *testing.T, pull *SessionPull, want int) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("the pull of consumer %s to hold %d messages unread", pull.name, want), func() (bool, string) {
		pull.mu.Lock()
		held := len(pull.queue)
		pull.mu.Unlock()
		return held == want, fmt.Sprintf("it holds %d", held)
	})
}

// A hand-over that could not reach the server at all says so, rather than reporting a whole
// hand-over while every message it held went out with the connection. On a connection that is
// closed the drain of the pull's inbox subscription fails, and nats.go throws away what it had
// buffered there unread; the naks of what the pull itself holds fail with it. Both halves are
// named: Detach reports the drain, and Release reports that drain together with the naks and
// counts nothing returned, so the caller's hand-over line cannot claim messages reached the
// server that never left the process.
func TestAHandOverOnAClosedConnectionReportsTheDrainAndTheNaksThatFailed(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_closed"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	for i := range 3 {
		publishStored(t, owner, agent, strconv.Itoa(i))
	}
	// A connection of this row's own, on the test's account: closing it ends no other row's
	// pull and no cleanup of the connection sessionConsumersOnStream hands out.
	mine, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect a session consumers connection of this row's own: %v", err)
	}
	t.Cleanup(mine.Close)
	var pull *SessionPull
	if err := madeAgainOnceBack(ctx, func() (err error) {
		pull, err = mine.Pull(ctx, session, fixedName(t, session))
		return err
	}); err != nil {
		t.Fatalf("pull %s: %v", session, err)
	}
	// The first Next sends the pull request, which asks for a whole batch, and reads the first
	// of the three messages the server delivers for it; the other two are queued in the pull,
	// which is what Release has to return.
	next(t, pull)
	waitForQueued(t, pull, 2)
	mine.Close()

	detachErr := pull.Detach(ctx)
	if detachErr == nil {
		t.Fatal("Detach on a closed connection reported nothing, while nats.go threw away every message the pull's inbox held unread")
	}
	if !strings.Contains(detachErr.Error(), "could not be drained") {
		t.Fatalf("Detach reported %q, want it naming the drain that failed", detachErr)
	}
	returned, err := pull.Release(ctx)
	if returned != 0 {
		t.Fatalf("Release returned %d messages on a closed connection, want none: no nak of it reached the server", returned)
	}
	if err == nil {
		t.Fatal("Release on a closed connection reported nothing, so its caller would log a whole hand-over")
	}
	if !strings.Contains(err.Error(), "could not be drained") || !strings.Contains(err.Error(), "could not return 2 of the messages it held") {
		t.Fatalf("Release reported %q, want it naming both the drain that failed and the two naks that failed", err)
	}
	t.Logf("Detach reported: %v", detachErr)
	t.Logf("Release reported: %v", err)
}

// A Release on a link that has stopped answering still ends, and says the server never confirmed
// the drain. Detach's confirmation flush ends by the drain's start plus sessionPullFlushBound
// (10 s in nats.go v1.55.0), even with a later caller deadline or none.
// That boundary applies to the initial flush, not the pending-callback wait. nats.go's checkDrained
// ignores its initial Flush error, then waits for pending callbacks with no deadline of its own.
// This row gives Release no caller deadline and does not deliberately hold callbacks.
// It expects nats.go to end the drain after the unanswered initial flush times out.
// The row asserts no duration, and logs when Release ended. The naks of the two messages the pull
// held go into the connection's buffer, so Release counts them. The row runs on a server of its
// own, whose relay it freezes, so neither flush is answered while the connection stays CONNECTED.
// It waits for Release with testwait.Receive, so a Release that never ended would fail the row by
// name before the test binary's deadline.
func TestAReleaseOnALinkThatStopsAnsweringEndsAtTheDrainsOwnBound(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	const session = "ses_stuck"
	agent := contracts.LegacyAgentSubject(session)
	ctx := testwait.Context(t)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	for i := range 2 {
		publishStored(t, owner, agent, strconv.Itoa(i))
	}
	pull := pullSession(t, consumers, session)
	waitForQueued(t, pull, 2)
	t.Cleanup(srv.Freeze(t))

	type answer struct {
		returned int
		err      error
	}
	answered := make(chan answer, 1)
	started := time.Now()
	go func() {
		returned, err := pull.Release(t.Context())
		answered <- answer{returned, err}
	}()
	got := testwait.Receive(t, "Release on a link that stopped answering to end", answered)
	t.Logf("Release on the frozen link ended after %s", time.Since(started).Round(time.Millisecond))
	if got.returned != 2 || got.err == nil || !strings.Contains(got.err.Error(), "did not confirm the end of the inbox subscription") {
		t.Fatalf("Release on a link that stopped answering returned %d messages, %v; want the two the pull held, and an error saying the server did not confirm the drain", got.returned, got.err)
	}
}

// errTestCallerStopped is the cause a row ends the context of a pull's first Detach with, so the
// row tells that call's own answer from any other.
var errTestCallerStopped = errors.New("the row's first caller stopped waiting")

// detachFlushes records how each flush the Detach calls of a row's pulls sent ended, as their flush
// observer (SetFlushObserver) is told.
type detachFlushes struct {
	mu   sync.Mutex
	ends []SessionPullFlushEnd
}

func (f *detachFlushes) add(end SessionPullFlushEnd) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ends = append(f.ends, end)
}

// seen is every end recorded so far, in the order the flushes ended.
func (f *detachFlushes) seen() []SessionPullFlushEnd {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ends)
}

// A Detach whose caller stops waiting before the server has confirmed the drain's UNSUB answers
// that caller's own cause and leaves the drain to the next caller: a Release with a live context
// then sends a flush of its own, has it answered, and returns both messages the pull held, with no
// error. The row runs on a server of its own and freezes its relay before the first Detach, so that
// Detach's flush gets no answer, and ends the first Detach's context once the pull's drain observer
// (SetDrainObserver) says the drain has begun. The call that began the drain sends its flush
// whatever its context, so that flush ends by its caller (SessionPullFlushEndedByCaller) however
// soon the row's cancel comes, and the server takes the drain's UNSUB only once the row thaws the
// link. The first Detach's context carries the shared wait's deadline (rowWait), but its
// confirmation flush still ends by the drain's start plus sessionPullFlushBound (10 s), even
// with a later caller deadline or none. The row cancels the caller before that fixed boundary.
// That initial-flush boundary does not bound nats.go's subsequent wait for pending callbacks.
// The row thaws the link once that Detach has returned. The next pull is then delivered both
// messages, each as a second delivery, by Release's naks. The consumers' ack wait ends after the
// test binary's deadline (pastTheDeadline, checked by requireAckWait), so no ack wait delivers them
// again while the row runs.
func TestADetachCancelledBeforeTheServerConfirmedIsConfirmedByTheNextCaller(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	flushes := &detachFlushes{}
	consumers.SetFlushObserver(flushes.add)
	drainBegun := make(chan struct{}, 1)
	consumers.SetDrainObserver(func() { drainBegun <- struct{}{} })
	ctx := testwait.Context(t)
	const session = "ses_drain_cancelled_unconfirmed"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	var stored []uint64
	for i := range 2 {
		stored = append(stored, publishStored(t, owner, agent, strconv.Itoa(i)))
	}
	pull := pullSession(t, consumers, session)
	waitForQueued(t, pull, 2)
	waitForAckPending(t, consumers, session, 2)
	thaw := srv.Freeze(t)
	t.Cleanup(thaw)

	first, cancelFirst := context.WithCancelCause(rowWait(t))
	t.Cleanup(func() { cancelFirst(nil) })
	detached := make(chan error, 1)
	go func() { detached <- pull.Detach(first) }()
	testwait.Receive(t, "the first Detach to begin the drain the frozen link holds", drainBegun)
	cancelFirst(errTestCallerStopped)
	err = testwait.Receive(t, "the first Detach to return once its caller stopped waiting", detached)
	if !errors.Is(err, errTestCallerStopped) {
		t.Fatalf("the first Detach returned %v, want its own caller's cause (%v)", err, errTestCallerStopped)
	}
	if ends := flushes.seen(); len(ends) != 1 || ends[0] != SessionPullFlushEndedByCaller {
		t.Fatalf("the first Detach's flushes ended %v, want one, %s", ends, SessionPullFlushEndedByCaller)
	}
	thaw()

	returned, err := pull.Release(rowWait(t))
	if err != nil {
		t.Fatalf("a Release after a Detach cancelled before the server confirmed returned: %v; want the drain confirmed by the Release's own flush, and no error", err)
	}
	if returned != len(stored) {
		t.Fatalf("Release returned %d messages, want the %d the pull held", returned, len(stored))
	}
	again := pullSession(t, consumers, session)
	back := map[uint64]uint64{}
	for range stored {
		msg := next(t, again)
		back[msg.StreamSeq] = msg.Delivered
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	if len(back) != 2 || back[stored[0]] != 2 || back[stored[1]] != 2 {
		t.Fatalf("after Release the next pull got %v, want %d and %d back, each as a second delivery", back, stored[0], stored[1])
	}
	want := []SessionPullFlushEnd{SessionPullFlushEndedByCaller, SessionPullFlushAnswered}
	if ends := flushes.seen(); !slices.Equal(ends, want) {
		t.Fatalf("the Detach calls' flushes ended %v, want %v: the cancelled caller's, then the Release's own", ends, want)
	}
}

// A Detach whose caller stops waiting once the server has confirmed the drain's UNSUB, while
// nats.go still holds deliveries for the pull's inbox, answers that caller's own cause and keeps the
// confirmation: the next caller, a Release with a live context, sends no flush of its own, waits for
// nats.go to end the drain, and then returns every message the pull held, with no error. The row
// holds the pull's receive at its queue's mutex (mu) before it publishes the messages, so none
// reaches the queue: receive is held inside the first, and nats.go holds the second behind it,
// counting both pending (Subscription.Pending counts a message until its handler returns), and its
// drain cannot end while the row holds receive. The first Detach's context has no deadline, so its
// flush runs under Detach's own bound (sessionPullFlushBound). The pull's flush observer
// (SetFlushObserver) records how each flush ended and ends that context at every end, so the first
// Detach ends whatever its flush did. That flush must have been answered, and the Detach must then
// return its caller's cause while receive is still held: one that answered nil there did not wait
// for the drain. The row starts the Release, lets receive go, and the Release must return both
// messages, its Detach having sent no flush. The next pull is then delivered both, each as a second
// delivery, by Release's naks: the consumers' ack wait ends after the test binary's deadline
// (pastTheDeadline, checked by requireAckWait), so no ack wait delivers them again while the row
// runs.
func TestADetachCancelledAfterTheServerConfirmedIsFinishedByTheNextCaller(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	first, cancelFirst := context.WithCancelCause(context.Background())
	t.Cleanup(func() { cancelFirst(nil) })
	flushes := &detachFlushes{}
	flushed := make(chan SessionPullFlushEnd, 1)
	consumers.SetFlushObserver(func(end SessionPullFlushEnd) {
		flushes.add(end)
		select {
		case flushed <- end:
		default:
		}
		cancelFirst(errTestCallerStopped)
	})
	ctx := testwait.Context(t)
	const session = "ses_drain_cancelled_confirmed"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	pull := pullSession(t, consumers, session)
	pull.mu.Lock()
	letReceiveGo := sync.OnceFunc(pull.mu.Unlock)
	t.Cleanup(letReceiveGo)
	var stored []uint64
	for i := range 2 {
		stored = append(stored, publishStored(t, owner, agent, strconv.Itoa(i)))
	}
	testwait.Until(t, "nats.go to hold both messages for the held receive, none of them queued", func() (string, bool) {
		pending, _, err := pull.sub.Pending()
		return fmt.Sprintf("pending %d, error %v, queued %d", pending, err, len(pull.queue)), err == nil && pending >= 2 && len(pull.queue) == 0
	})

	detached := make(chan error, 1)
	go func() { detached <- pull.Detach(first) }()
	if end := testwait.Receive(t, "the first Detach's flush to end", flushed); end != SessionPullFlushAnswered {
		t.Fatalf("flush confirmation did not answer: the first Detach's flush, under a context with no deadline, ended %s", end)
	}
	err := testwait.Receive(t, "the first Detach to return once the flush observer ended its context", detached)
	if err == nil {
		t.Fatal("Detach returned before held deliveries drained: it answered nil while nats.go still held both messages for the held receive")
	}
	if !errors.Is(err, errTestCallerStopped) {
		t.Fatalf("the first Detach returned %v, want its own caller's cause (%v)", err, errTestCallerStopped)
	}

	type answer struct {
		returned int
		err      error
	}
	live := rowWait(t)
	released := make(chan answer, 1)
	go func() {
		returned, err := pull.Release(live)
		released <- answer{returned, err}
	}()
	letReceiveGo()
	got := testwait.Receive(t, "the Release to end once receive has taken what nats.go held", released)
	if got.err != nil {
		t.Fatalf("a Release after a Detach cancelled once the server had confirmed returned: %v; want the drain finished with no error", got.err)
	}
	if got.returned != len(stored) {
		t.Fatalf("Release returned %d messages, want the %d the pull held", got.returned, len(stored))
	}
	again := pullSession(t, consumers, session)
	back := map[uint64]uint64{}
	for range stored {
		msg := next(t, again)
		back[msg.StreamSeq] = msg.Delivered
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	if len(back) != 2 || back[stored[0]] != 2 || back[stored[1]] != 2 {
		t.Fatalf("after Release the next pull got %v, want %d and %d back, each as a second delivery", back, stored[0], stored[1])
	}
	if ends := flushes.seen(); len(ends) != 1 || ends[0] != SessionPullFlushAnswered {
		t.Fatalf("the Detach calls' flushes ended %v, want one, answered: the Release resumes the confirmed drain without a flush of its own", ends)
	}
}

// A session the stream holds no consumer for: its info, a restart of it and a pull of it all
// report it missing; a session id that names no consumer is refused before anything is sent.
func TestSessionsWithoutAConsumer(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Info(ctx, "ses_absent")
		return err
	}); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("info of a session with no consumer = %v, want ErrSessionConsumerNotFound", err)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.RestartAtFloor(ctx, "ses_absent", []string{contracts.LegacyAgentSubject("ses_absent")})
		return err
	}); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("RestartAtFloor of a missing consumer = %v, want ErrSessionConsumerNotFound", err)
	}
	// A pull reads nothing before it starts: its first Next reports the consumer missing.
	pull := pullSession(t, consumers, "ses_absent")
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	if msg, err := pull.Next(testwait.Context(t)); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("Next of a pull of a missing consumer = %+v, %v, want ErrSessionConsumerNotFound", msg, err)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, "ses.dotted", []string{"notifications.agent.ses.dotted"}, 0)
		return err
	}); !errors.Is(err, ErrNoSessionConsumerName) {
		t.Fatalf("Ensure of a dotted session id = %v, want ErrNoSessionConsumerName", err)
	}
}

// StreamID reads the identity the stream's owner gave it, and StreamIDAndFirstSequence that
// identity with the first sequence the stream still holds, from the same read: once the stream's
// first message is deleted, the second.
func TestSessionConsumersStreamID(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	var stored []uint64
	for i := range 3 {
		stored = append(stored, publishStored(t, owner, contracts.LegacyAgentSubject("ses_stream_id"), fmt.Sprintf("stored %d", i)))
	}
	if err := owner.JS().DeleteMsg(Stream, stored[0]); err != nil {
		t.Fatalf("delete the stream's first message: %v", err)
	}
	info, err := owner.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	if info.State.FirstSeq != stored[1] {
		t.Fatalf("the stream's first sequence is %d after its first message %d was deleted, want %d", info.State.FirstSeq, stored[0], stored[1])
	}
	want := info.Config.Metadata[StreamIDMetadataKey]
	ctx := testwait.Context(t)
	var id string
	if err := madeAgainOnceBack(ctx, func() (err error) {
		id, err = consumers.StreamID(ctx)
		return err
	}); err != nil {
		t.Fatalf("stream id: %v", err)
	}
	if id == "" || id != want {
		t.Fatalf("StreamID = %q, want %q", id, want)
	}
	id, first, err := consumers.StreamIDAndFirstSequence(context.Background())
	if err != nil || id != want || first != info.State.FirstSeq {
		t.Fatalf("StreamIDAndFirstSequence = %q, %d, %v; want %q and the stream's first sequence %d", id, first, err, want, info.State.FirstSeq)
	}
}

// A NATS user whose grant predates session consumers may read a consumer's info but not create
// one: Ensure returns ErrConsumerNotGranted, at once rather than after a request timeout, so the
// listener refuses that registration 503 no_grant and writes nothing - no interest row, no
// session entry - rather than making the client wait out that timeout first.
func TestEnsureWithoutTheCreateGrantIsErrConsumerNotGranted(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyGranted(t, public, "$JS.API.INFO", "$JS.API.STREAM.>", "$JS.API.CONSUMER.INFO.>", "_INBOX.>").URL
	// Both clients read the user's seed from an environment of their own (testnats.SeedOnly), not
	// the process's, so the test runs beside the others.
	environment := WithEnvironment(testnats.SeedOnly(seed))
	owner, err := ConnectOwningStream([]string{uri}, answered(t, environment)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, environment)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)

	// The refusal is the answer the moment the server sends it. Each call's context has a day to
	// its deadline, so a call that waited out a request timeout for an answer the refused request
	// never gets would still be waiting when the shared wait gives up, which fails the row naming
	// the call.
	day, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
	defer cancel()
	testwait.Returns(t, "Ensure without the create grant to return the server's refusal", func() {
		err = madeAgainOnceBack(day, func() error {
			_, err := consumers.Ensure(day, "ses_ungranted", []string{contracts.LegacyAgentSubject("ses_ungranted")}, 0)
			return err
		})
	})
	if !errors.Is(err, ErrConsumerNotGranted) || !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("Ensure without the create grant = %v, want ErrConsumerNotGranted", err)
	}
	testwait.Returns(t, "ListSessionConsumers without the list grant to return the server's refusal", func() {
		err = madeAgainOnceBack(day, func() error {
			_, err := consumers.ListSessionConsumers(day)
			return err
		})
	})
	if !errors.Is(err, ErrConsumerNotGranted) {
		t.Fatalf("ListSessionConsumers without the list grant = %v, want ErrConsumerNotGranted", err)
	}
}

// The adoption check's read of a candidate (ConsumerAdoptable) is a consumer API request like every
// other: one the NATS user may not make is ErrConsumerNotGranted, the refusal the listener answers
// as a grant's (503 no_grant for a session), not a bare publish refusal. The control is the same
// read under a grant that allows it, which the server answers itself: no such candidate.
func TestAnAdoptionReadWithoutTheInfoGrantIsErrConsumerNotGranted(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv
	// (NATS_NKEY_SEED, in each row).
	for _, tc := range []struct {
		name    string
		granted bool
	}{
		{name: "without the info grant"},
		{name: "control: with the info grant", granted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seed, public := testnats.User(t)
			grants := []string{"$JS.API.INFO", "$JS.API.STREAM.>", "_INBOX.>"}
			if tc.granted {
				grants = append(grants, "$JS.API.CONSUMER.INFO.>")
			}
			uri := testnats.StartNkeyGranted(t, public, grants...).URL
			t.Setenv("NATS_NKEY_SEED", seed)
			owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(owner.Close)
			consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
			if err != nil {
				t.Fatalf("connect session consumers: %v", err)
			}
			t.Cleanup(consumers.Close)
			const candidate = SessionConsumerNamePrefix + "~NOTGRANTED"
			ctx := testwait.Context(t)
			err = madeAgainOnceBack(ctx, func() error {
				return consumers.client.ConsumerAdoptable(ctx, candidate, consumers.freshConfig(candidate, "ses_notgranted", 1, nil))
			})
			if tc.granted {
				if err == nil || errors.Is(err, ErrPublishDenied) || !strings.Contains(err.Error(), candidate) {
					t.Fatalf("control: the granted read of a candidate the server does not hold = %v; want the server's own answer naming it", err)
				}
				return
			}
			if !errors.Is(err, ErrConsumerNotGranted) || !errors.Is(err, ErrPublishDenied) {
				t.Fatalf("the adoption read without the info grant = %v; want ErrConsumerNotGranted wrapping the server's refusal", err)
			}
		})
	}
}

// The consumer list reads every session consumer across its pages, and a listed consumer that a
// restart would keep unchanged is kept with no call, at the start RestartAtFloor's keep returns;
// one with a message awaiting an ack, or whose filter no longer matches, is left to RestartAtFloor.
// The two consumers the row reads are made by Ensure; the 298 that only fill the list past its
// first page are made with one create request each, and kept in memory.
func TestListedConsumersAreKeptWhenARestartWouldChangeNothing(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const sessions = 300 // more than one page of 256
	ids := make([]string, sessions)
	for i := range ids {
		ids[i] = fmt.Sprintf("ses_listed_%03d", i)
	}
	kept, held := ids[0], ids[1]
	for _, id := range []string{kept, held} {
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Ensure(ctx, id, []string{contracts.LegacyAgentSubject(id)}, 0)
			return err
		}); err != nil {
			t.Fatalf("ensure %s: %v", id, err)
		}
	}
	// The others only fill the list past its first page (300 > 256): they are session consumers,
	// named as Ensure names them, which the list must read across its pages, and the row reads
	// nothing else of them. So each is made with the one request Ensure's create ends on (create)
	// -- the name and filters Ensure gives the session (sessionConsumerTarget, whose name is
	// SessionConsumerName's), the session consumer settings (applySettings) and a start at
	// sequence 1 -- without the reads Ensure makes before it (the consumer's info, the stream's
	// state, the resume record, the first message on the session's own agent subject), still 16
	// at a time. Each is also kept in memory (MemoryStorage): on the file-stored stream,
	// nats-server gives a consumer kept on file a directory and metadata files of its own
	// (v2.15.1 server/filestore.go ConsumerStore, 13523-13588) and one kept in memory none
	// (13514-13521), and on the test's server those files, not the requests, are most of what 298
	// creates cost. The list reads a consumer kept in memory as it reads one kept on file.
	var wg sync.WaitGroup
	turns := make(chan struct{}, 16)
	for _, id := range ids[2:] {
		name, filters, err := sessionConsumerTarget(id, []string{contracts.LegacyAgentSubject(id)})
		if err != nil {
			t.Fatalf("the consumer of %s: %v", id, err)
		}
		config := jetstream.ConsumerConfig{Durable: name, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: 1}
		consumers.applySettings(&config, filters)
		config.MemoryStorage = true
		turns <- struct{}{}
		wg.Go(func() {
			defer func() { <-turns }()
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := consumers.upsert(ctx, name, config, "create")
				return err
			}); err != nil {
				t.Errorf("create %s: %v", name, err)
			}
		})
	}
	wg.Wait()
	written := publishStored(t, owner, contracts.LegacyAgentSubject(kept), "written")
	unacked := publishStored(t, owner, contracts.LegacyAgentSubject(held), "unacked")
	pull := pullSession(t, consumers, kept)
	if msg := next(t, pull); msg.StreamSeq != written {
		t.Fatalf("pulled %d, want %d", msg.StreamSeq, written)
	} else if err := msg.Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckFloor(t, consumers, kept, written)
	heldPull := pullSession(t, consumers, held)
	if msg := next(t, heldPull); msg.StreamSeq != unacked {
		t.Fatalf("pulled %d, want %d", msg.StreamSeq, unacked)
	}
	heldPull.Stop()

	var listed map[string]*jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		listed, err = consumers.ListSessionConsumers(ctx)
		return err
	}); err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, id := range ids {
		if listed[id] == nil {
			t.Fatalf("the list holds no consumer for %s (%d listed)", id, len(listed))
		}
	}
	// The start carries the floor it kept the consumer at, StartSeq-1, as every other start does,
	// so the relay drops what it passed at or below that floor (cmd/listener relayPassedSet.prune);
	// the stream's last sequence, the held session's message; and the consumer as listed.
	var start SessionConsumerStart
	var ok bool
	err := madeAgainOnceBack(ctx, func() (err error) {
		start, ok, err = consumers.KeepListed(ctx, kept, []string{contracts.LegacyAgentSubject(kept)}, listed[kept])
		return err
	})
	want := SessionConsumerStart{Name: fixedName(t, kept), StartSeq: written + 1, StreamID: streamIDOf(t, consumers), AckFloor: written, LastSeq: unacked,
		PriorDelivered: listed[kept].Delivered.Stream, PriorCreated: listed[kept].Created, PriorSent: listed[kept].Delivered.Consumer, CreatedAt: listed[kept].Created}
	if err != nil || !ok || start != want {
		t.Fatalf("KeepListed of an acked consumer = %+v, %t, %v; want %+v kept, its AckFloor StartSeq-1", start, ok, err, want)
	}
	if err := madeAgainOnceBack(ctx, func() (err error) {
		_, ok, err = consumers.KeepListed(ctx, held, []string{contracts.LegacyAgentSubject(held)}, listed[held])
		return err
	}); err != nil || ok {
		t.Fatalf("KeepListed of a consumer with a message awaiting an ack = %t, %v; want it left to RestartAtFloor", ok, err)
	}
	if err := madeAgainOnceBack(ctx, func() (err error) {
		_, ok, err = consumers.KeepListed(ctx, kept, []string{contracts.LegacyAgentSubject(kept), "notifications.github.o.r.>"}, listed[kept])
		return err
	}); err != nil || ok {
		t.Fatalf("KeepListed with a new filter = %t, %v; want it left to RestartAtFloor", ok, err)
	}
}

// consumerListStandIn answers every consumer-list request of the stream on a server with no
// JetStream, so it is the one that answers, with nats-server v2.15.1's own answer type
// (JSApiConsumerListResponse): total consumers named names[i] in name order, pageSize a page, each
// position as entry gives it. entry answers the info the page places in Consumers, nil for none,
// and whether the page names the consumer missing. It returns the session consumers connected to
// that server and a read of the offsets the list asked for, in order.
func consumerListStandIn(t *testing.T, names []string, pageSize int, entry func(i int) (*natsserver.ConsumerInfo, bool)) (*SessionConsumers, func() []int) {
	t.Helper()
	server := testnats.StartWithoutJetStream(t)
	stand, err := nats.Connect(server.URL(), nats.Name(t.Name()+"-stand-in"))
	if err != nil {
		t.Fatalf("connect the stand-in: %v", err)
	}
	t.Cleanup(stand.Close)
	total := len(names)
	var asked sync.Mutex
	var offsets []int
	if _, err := stand.Subscribe("$JS.API.CONSUMER.LIST."+Stream, func(msg *nats.Msg) {
		var request struct {
			Offset int `json:"offset"`
		}
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			t.Errorf("read the consumer-list request %s: %v", msg.Data, err)
			return
		}
		asked.Lock()
		offsets = append(offsets, request.Offset)
		asked.Unlock()
		offset := min(max(request.Offset, 0), total)
		answer := natsserver.JSApiConsumerListResponse{
			ApiResponse: natsserver.ApiResponse{Type: natsserver.JSApiConsumerListResponseType},
			ApiPaged:    natsserver.ApiPaged{Total: total, Offset: offset, Limit: pageSize},
			Consumers:   []*natsserver.ConsumerInfo{},
		}
		for i := offset; i < min(offset+pageSize, total); i++ {
			info, missing := entry(i)
			if info != nil {
				answer.Consumers = append(answer.Consumers, info)
			}
			if missing {
				answer.Missing = append(answer.Missing, names[i])
			}
		}
		data, err := json.Marshal(answer)
		if err != nil {
			t.Errorf("write the consumer-list answer: %v", err)
			return
		}
		if err := msg.Respond(data); err != nil {
			t.Errorf("answer the consumer-list request: %v", err)
		}
	}); err != nil {
		t.Fatalf("subscribe the stand-in: %v", err)
	}
	if err := stand.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the stand-in's subscription: %v", err)
	}
	consumers, err := ConnectSessionConsumers([]string{server.URL()}, 0, nil, answered(t, WithJetStreamAPIBank(NewJetStreamAPIBank(metrics.NewProcessIdentity())))...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	return consumers, func() []int {
		asked.Lock()
		defer asked.Unlock()
		return slices.Clone(offsets)
	}
}

// standInNames is total consumer names in name order.
func standInNames(total int) []string {
	names := make([]string, total)
	for i := range names {
		names[i] = sessionConsumerPrefix + fmt.Sprintf("ses_%03d", i)
	}
	return names
}

// readInfo is the info a consumer-list page places for a consumer the server read.
func readInfo(name string) *natsserver.ConsumerInfo {
	return &natsserver.ConsumerInfo{
		Stream: Stream,
		Name:   name,
		Config: &natsserver.ConsumerConfig{Durable: name, AckPolicy: natsserver.AckExplicit},
	}
}

// The census's read of the consumer list goes on past a page the server could read none of. A hub
// whose consumer leaders do not answer within its wait names each of them missing and places no
// entry for it (nats-server v2.15.1 server/jetstream_cluster.go, jsClusteredConsumerListRequest,
// the timeout after its requests): over 600 consumers whose positions 256-511 the server could not
// read, the read lists every consumer it could read, names each of 256-511 missing once, and asks
// for each page after the first at the offset of the last name the page before held, read or
// missing (readConsumerList).
func TestTheConsumerListReadsPastAPageWhoseConsumersAreAllMissing(t *testing.T) {
	t.Parallel()
	const total, pageSize = 600, 256
	names := standInNames(total)
	missing := func(i int) bool { return i >= pageSize && i < 2*pageSize }
	consumers, offsets := consumerListStandIn(t, names, pageSize, func(i int) (*natsserver.ConsumerInfo, bool) {
		if missing(i) {
			return nil, true
		}
		return readInfo(names[i]), false
	})

	before := bankCounts(consumers.client.apiBank())
	list, err := consumers.ListConsumers(testwait.Context(t))
	if err != nil {
		t.Fatalf("list the consumers: %v", err)
	}
	wantCounts := countsOf(rawAnswered("CONSUMER.LIST", "census", "none", 3), operation("census", "api", "success", "none", 3))
	if got := countsSince(before, bankCounts(consumers.client.apiBank())); !maps.Equal(got, wantCounts) {
		t.Errorf("the three pages counted\n%swant\n%s", sortedCounts(got), sortedCounts(wantCounts))
	}
	if consumers.ConsumerCallAnswered() {
		t.Error("a census list recorded evidence of the session consumer grant")
	}
	read := map[string]bool{}
	for _, info := range list.Consumers {
		read[info.Name] = true
	}
	named := map[string]bool{}
	for _, name := range list.Missing {
		named[name] = true
	}
	var wrong []string
	for i, name := range names {
		if read[name] == missing(i) || named[name] != missing(i) {
			wrong = append(wrong, name)
		}
	}
	if len(wrong) != 0 || len(list.Consumers) != total-pageSize || len(list.Missing) != pageSize {
		t.Errorf("the list read %d consumers and named %d missing, wrong about %d of them (the first %q), want the %d of the first and the third page read and the %d of the second missing",
			len(list.Consumers), len(list.Missing), len(wrong), wrong[:min(len(wrong), 3)], total-pageSize, pageSize)
	}
	if want := []int{0, pageSize - 1, 2*pageSize - 2}; !slices.Equal(offsets(), want) {
		t.Errorf("the list asked for the pages at offsets %v, want %v", offsets(), want)
	}
}

// A consumer all of whose servers are offline holds one position of its page, though the page
// both names it missing and places an entry for it: nats-server v2.15.1's
// jsClusteredConsumerListRequest builds that entry by hand from the consumer's assignment, with its
// configuration (Config.Name set), its creation time, its cluster and a timestamp, and no
// top-level Name. Over 300 consumers with such an entry at position 100 of the first full page of
// 256, the read asks for the second page at offset 255 exactly, the last position of the first
// page (readConsumerList), reads every other consumer the two pages hold, names the offline one
// missing, and gives no consumer without a name.
func TestAnOfflineConsumersUnnamedEntryHoldsOnePositionOfItsPage(t *testing.T) {
	t.Parallel()
	const total, pageSize, offline = 300, 256, 100
	names := standInNames(total)
	created := time.Now().UTC().Add(-time.Hour)
	consumers, offsets := consumerListStandIn(t, names, pageSize, func(i int) (*natsserver.ConsumerInfo, bool) {
		if i != offline {
			return readInfo(names[i]), false
		}
		return &natsserver.ConsumerInfo{
			Config:    &natsserver.ConsumerConfig{Name: names[i], Durable: names[i], AckPolicy: natsserver.AckExplicit},
			Created:   created,
			Cluster:   &natsserver.ClusterInfo{Name: "stand-in"},
			TimeStamp: time.Now().UTC(),
		}, true
	})

	before := bankCounts(consumers.client.apiBank())
	list, err := consumers.ListConsumers(testwait.Context(t))
	if err != nil {
		t.Fatalf("list the consumers: %v", err)
	}
	wantCounts := countsOf(rawAnswered("CONSUMER.LIST", "census", "none", 2), operation("census", "api", "success", "none", 2))
	if got := countsSince(before, bankCounts(consumers.client.apiBank())); !maps.Equal(got, wantCounts) {
		t.Errorf("the two pages counted\n%swant\n%s", sortedCounts(got), sortedCounts(wantCounts))
	}
	read := map[string]bool{}
	for _, info := range list.Consumers {
		if info.Name == "" {
			t.Errorf("the list read a consumer with no name, with config name %q", info.Config.Name)
		}
		read[info.Name] = true
	}
	var unread []string
	for i, name := range names {
		if i != offline && !read[name] {
			unread = append(unread, name)
		}
	}
	if len(unread) != 0 || read[names[offline]] {
		t.Errorf("the list left %d consumers unread (the first %q) and read the offline one: %v, want every consumer but the offline one read", len(unread), unread[:min(len(unread), 3)], read[names[offline]])
	}
	if !slices.Equal(list.Missing, []string{names[offline]}) {
		t.Errorf("the list named %q missing, want %q alone", list.Missing, names[offline])
	}
	if want := []int{0, pageSize - 1}; !slices.Equal(offsets(), want) {
		t.Errorf("the list asked for the pages at offsets %v, want %v", offsets(), want)
	}
}

// A page of the consumer list ($JS.API.CONSUMER.LIST) can hold positions that answer no session
// consumer: nats-server v2.15.1 names a consumer it could not read in `missing`, one it reports
// offline in `offline` and in `missing`, and one all of whose peers are offline as a stand-in
// record with an empty name beside its name in `missing` (consumerListPage). A page can also name
// one consumer in two places: as an answered record and in `missing`, or as two answered records.
// ListSessionConsumers lists every answered session consumer of every page once, and none that a
// page names in `missing` or `offline` or answers with an empty name. It asks each page after the
// first at the offset of the last position of the page before it, with which the page must share
// exactly one name (readConsumerList), each consumer one position however many places its page
// names it in, so a page that answers no record but the one it shares does not end the read. Each
// row's list is served by a stand-in for the server's list handler (serveConsumerList) on a core
// server with no JetStream, where it is the only answer, from pages built of the shapes of the
// committed fixtures (loadConsumerListShapes); the row holds the read to the exact session ids it
// lists, or to the list's failure, and to the exact offsets of the pages it asks for.
func TestListedSessionConsumersReadPastAPageWhoseConsumersAreAllMissing(t *testing.T) {
	t.Parallel()
	shapes := loadConsumerListShapes(t)
	if shapes.limit != 256 {
		t.Fatalf("the fixtures' page limit is %d; the rows below lay out pages of 256", shapes.limit)
	}
	for _, tc := range []struct {
		name string
		// total is the list's total, which every page reports, and held the number of positions
		// the list holds, total unless the row says otherwise.
		total, held int
		// at is position i of the list.
		at func(t *testing.T, i int) listPosition
		// offsets are the offsets of the pages the read must ask for, in order.
		offsets []int
		// unsettled says the list must fail, since none of its reads adds up.
		unsettled bool
	}{
		// Positions 256-511 are missing: the page at 255 answers one record, ses_255, the one it
		// shares with the first page, and names the 255 after it in `missing`, so the read goes on
		// to the page at 510 and lists 512-599. A read that counted a page's records alone would
		// find the page at 255 naming no consumer past the one it shares, and never list 512-599.
		{name: "missing_page", total: 600, held: 600, offsets: []int{0, 255, 510}, at: func(t *testing.T, i int) listPosition {
			if i >= 256 && i < 512 {
				return shapes.missing(t, i)
			}
			return shapes.session(t, i)
		}},
		// Position 100 is a stand-in: its record, with an empty name, and its name in `missing`
		// are one position, so the first page holds 256 positions and the read asks for the page
		// at 255 next, which shares ses_255 with it, and position 100's session is not listed. A
		// read that counted the stand-in's empty name as a position beside its name in `missing`
		// would ask for the page at 256 next, which shares no name with the first page, so none of
		// its reads would add up. A read that counted a page's records alone asks for the same pages
		// as this one here, since it counts the stand-in's record among the 256: this row does not
		// tell that read apart, and missing_page does.
		{name: "unnamed_standin_boundary", total: 260, held: 260, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i == 100 {
				return shapes.standIn(t, i)
			}
			return shapes.session(t, i)
		}},
		// Positions 10-15 are offline, each named in `offline` and in `missing` with no record:
		// each is one position, not one for each field that names it, so the second page is asked
		// at 255, and none of them is listed.
		{name: "offline_missing_overlap", total: 300, held: 300, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i >= 10 && i <= 15 {
				return shapes.offline(t, i)
			}
			return shapes.session(t, i)
		}},
		// Position 0 is a listener's durable, no session consumer: it is a position of its page,
		// so the second page is asked at 255, and it is not listed.
		{name: "non_session_position", total: 258, held: 258, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i == 0 {
				return shapes.listener(t, i)
			}
			return shapes.session(t, i)
		}},
		// Position 100 is ses_100's answered session record, whose name the page also names in
		// `missing` and not in `offline`. A consumer its page names missing is not listed, whatever
		// record names it, so ses_100 is not; its record and its name are one position, so the
		// first page holds 256 positions and the read asks for the page at 255 next, which lists
		// ses_256 and ses_257. A read that handed on every named record would list ses_100, and one
		// that counted the record and the name apart would ask for the page at 256, which shares no
		// name with the first page, so none of its reads would add up. nats-server v2.15.1
		// names an answered consumer in `missing` only with an offline reason beside it, as
		// answered_and_offline holds: it puts each info reply it reads either in `consumers` or,
		// with an offline reason, in `offline` and `missing`
		// (server/jetstream_cluster.go:12125-12135), and it names a consumer in `missing` alone only
		// as a stand-in, whose record has an empty name (12091-12100), or once its info reply has
		// not come by its 4 s timeout, with no record (12119-12124). So this row holds the `missing`
		// half of the rule apart from `offline`: a read that left out only the names in `offline`
		// lists ses_100 here, and passes answered_and_offline, whose name is in both fields.
		{name: "answered_and_missing", total: 258, held: 258, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i == 100 {
				return shapes.answeredMissing(t, i)
			}
			return shapes.session(t, i)
		}},
		// Position 100 is ses_100's answered session record, whose name the page also names in
		// `offline`, with offline-reason.json's reason, and in `missing`. The clustered server
		// sends such a page: it puts each info reply it reads either in `consumers` or, with an
		// offline reason, in `offline` and `missing`, and it goes on reading replies while other
		// names are still pending (nats-server v2.15.1 server/jetstream_cluster.go:12115 and
		// 12125-12135), and a server that holds the consumer's assignment without supporting it
		// answers the same info request with an offline reason 500 ms after it
		// (server/jetstream_cluster.go:722-725, errRespDelay), beside the record the consumer's
		// leader answers. ses_100 is not listed, and its record and its names are one position, so
		// the first page holds 256 positions and the read asks for the page at 255 next.
		{name: "answered_and_offline", total: 258, held: 258, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i == 100 {
				return shapes.answeredOffline(t, i)
			}
			return shapes.session(t, i)
		}},
		// Position 100 is ses_100's session consumer, answered by two records of its name on one
		// page. The clustered server puts each info reply it reads with no offline reason in
		// `consumers` without looking for a record of that name already there, and goes on reading
		// replies while other names are still pending (nats-server v2.15.1
		// server/jetstream_cluster.go:12115 and 12125-12128), so two replies to one consumer's info
		// request that both carry a record are two records of one name. ses_100 is listed once, and
		// its two records are one position, so the first page holds 256 positions and the read asks
		// for the page at 255 next; a read that counted every record would ask for the page at
		// 256, which shares no name with the first page, so none of its reads would add up.
		{name: "repeated_record", total: 258, held: 258, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i == 100 {
				return shapes.answeredTwice(t, i)
			}
			return shapes.session(t, i)
		}},
		// Position 0 is the consumer the server sorts first, whose name, ses_999, sorts after every
		// other: a clustered server sorts its consumers by the configured name and reports the
		// assigned one, and a consumer made on the bare create subject keeps an empty configured name
		// beside the name it is given (nats-server v2.15.1 server/jetstream_cluster.go:12022-12025,
		// 12608-12621), so it sorts first. The first page's names thus run from ses_001 to ses_999
		// and the page at 255 begins with ses_255; it shares ses_255 alone with the first page, as a
		// list that did not move, so the read adds up and lists all 301. A read that held each page
		// to begin with the greatest name of the page before it would wait for ses_999 there, and
		// none of its reads would add up while such a consumer stands.
		{name: "unnamed_create_sorted_first", total: 301, held: 301, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i == 0 {
				return shapes.session(t, 999)
			}
			return shapes.session(t, i)
		}},
		// The list names 256 consumers and reports a total of 300: the page at 255 names ses_255,
		// the one it shares with the first page, and no consumer past it, so the read does not add
		// up, and the list, which never changes, fails after its third read. A page past a list's
		// end never answers so, since the offset reaches the total first: a clustered server's page
		// past the end reports a total of 0 (nats-server v2.15.1
		// server/jetstream_cluster.go:12049-12053), and a single server clamps the offset to the
		// total it reports (server/jetstream_api.go:5517-5520). A single server's page does when the
		// consumers it listed closed between its listing and their info: it reports such a consumer
		// in no field, its info being nil (server/jetstream_api.go:5532 and
		// server/consumer.go:3546-3548), and still counts it in its total. Such a consumer leaves the
		// stream's consumers in the call that closed it (server/consumer.go:6750-6856,
		// stopWithFlags), so a read after it adds up, where one that ended at this page with the 256
		// named would list a list the server's total says is short.
		{name: "empty_terminal", total: 300, held: 256, offsets: []int{0, 255, 0, 255, 0, 255}, at: shapes.session, unsettled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			positions := make([]listPosition, tc.held)
			var want []string
			for i := range positions {
				positions[i] = tc.at(t, i)
				if positions[i].listed != "" {
					want = append(want, positions[i].listed)
				}
			}
			_, uri := testnats.StartConfig(t, "", nil, true)
			asked := serveConsumerList(t, uri, shapes, false, func(int) (int, []listPosition) { return tc.total, positions })
			consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, WithJetStreamAPIBank(NewJetStreamAPIBank(metrics.NewProcessIdentity())))...)
			if err != nil {
				t.Fatalf("connect session consumers: %v", err)
			}
			t.Cleanup(consumers.Close)

			ctx := testwait.Context(t)
			before := bankCounts(consumers.client.apiBank())
			var listed map[string]*jetstream.ConsumerInfo
			err = madeAgainOnceBack(ctx, func() (err error) {
				listed, err = consumers.ListSessionConsumers(ctx)
				return err
			})
			if tc.unsettled {
				if err == nil {
					t.Errorf("the list holds %d session consumers from reads that never add up; want it to fail after its third read", len(listed))
				} else if !strings.Contains(err.Error(), Stream) || !strings.Contains(err.Error(), "read 3: ") {
					t.Errorf("the failed list's error %q does not name %s and its third read", err, Stream)
				}
				if got := asked(); !slices.Equal(got, tc.offsets) {
					t.Errorf("the list asked for the pages at offsets %v, want %v", got, tc.offsets)
				}
				return
			}
			if err != nil {
				t.Fatalf("list the session consumers: %v; the list asked for the pages at offsets %v", err, asked())
			}
			pages := uint64(len(tc.offsets))
			wantCounts := countsOf(rawAnswered("CONSUMER.LIST", "session_consumers", "none", pages), operation("session_consumers", "api", "success", "none", pages))
			if got := countsSince(before, bankCounts(consumers.client.apiBank())); !maps.Equal(got, wantCounts) {
				t.Errorf("the pages counted\n%swant\n%s", sortedCounts(got), sortedCounts(wantCounts))
			}
			if got := asked(); !slices.Equal(got, tc.offsets) {
				t.Errorf("the list asked for the pages at offsets %v, want %v", got, tc.offsets)
			}
			got := slices.Sorted(maps.Keys(listed))
			slices.Sort(want)
			if !slices.Equal(got, want) {
				lacks := slices.DeleteFunc(slices.Clone(want), func(id string) bool { return listed[id] != nil })
				extra := slices.DeleteFunc(got, func(id string) bool { return slices.Contains(want, id) })
				t.Errorf("the list holds %d session consumers, want %d: it lacks %d (the first %q) and holds %d it should not (the first %q)",
					len(listed), len(want), len(lacks), lacks[:min(len(lacks), 5)], len(extra), extra[:min(len(extra), 5)])
			}
		})
	}
}

// The consumer list ($JS.API.CONSUMER.LIST) is read a page at a time, and the stream's consumers
// can change between two pages, or under one: nats-server v2.15.1's single server counts in its
// total a consumer that closed between its listing and its info and names it in no field
// (server/jetstream_api.go:5514-5543, server/consumer.go:3546-3548), and a create or a delete
// between two pages moves each position past it by one. A read that took each page as it came
// would hand one consumer on twice, or miss one the stream held all through the read. So
// eachListedConsumer hands on only a read whose pages add up to one list (listConsumers), each
// consumer once, and reads a list that does not add up again from its start, a fixed number of
// times, after which the list fails, naming the stream and why each read did not add up. Each
// row's list is served by the stand-in (serveConsumerList), which answers each request from the
// list as it stands at that request, a list of session consumers of ses_<i> (listedSessionID)
// that the row names by i, and pages it as the clustered server does or, where the row says so, as
// a single server does. The row holds the read to the exact offsets of the pages it asks for and
// to the consumers it hands on, in their order.
func TestTheConsumerListIsReadAgainFromItsStartUntilItsPagesAddUp(t *testing.T) {
	t.Parallel()
	shapes := loadConsumerListShapes(t)
	if shapes.limit != 256 {
		t.Fatalf("the fixtures' page limit is %d; the rows below lay out pages of 256", shapes.limit)
	}
	// sessions is from to to, each of them but except.
	sessions := func(from, to int, except ...int) []int {
		var ids []int
		for i := from; i <= to; i++ {
			if !slices.Contains(except, i) {
				ids = append(ids, i)
			}
		}
		return ids
	}
	for _, tc := range []struct {
		name string
		// held is the list at the stand-in's request-th request: the sessions whose consumers the
		// stream holds, in the order of their names, and closed, the one of them whose consumer
		// closed between the server's listing and its info, which its page names in no field, or
		// -1 for none.
		held func(request int) (ids []int, closed int)
		// offsets are the offsets of the pages the read must ask for, in order.
		offsets []int
		// single pages the list as a single server does (serveConsumerList) rather than as the
		// clustered server does.
		single bool
		// listed are the sessions whose consumers the read must hand on, in order; unsettled says
		// the list must fail instead, since none of its reads adds up.
		listed    []int
		unsettled bool
	}{
		// ses_100's consumer closed between the server's listing and its info at the first two
		// requests, and is gone from the third on. The stand-in pages the clustered way, 256
		// positions a page, and names the closed consumer in no field: a page no server sends,
		// since a clustered server names every position of its page and a single server pages past
		// a closed consumer to 256 records (closed_on_a_single_server). It stands for any page whose
		// names fall short of its positions. The first page counts ses_100 in its total of 300 and
		// names the 255 others of positions 0-255, to ses_255. The page after it is asked at 254,
		// the last position the first page named, so it shares ses_254 and ses_255 with it, not one
		// name, and the read is made again. The second read, of 299 consumers, adds up. A read that
		// took the second page at 255, past the 255 positions named, would be answered ses_255 again
		// and hand it on twice.
		{name: "closed_then_gone", held: func(request int) ([]int, int) {
			if request <= 2 {
				return sessions(0, 299), 100
			}
			return sessions(0, 299, 100), -1
		}, offsets: []int{0, 254, 0, 255}, listed: sessions(0, 299, 100)},
		// The same closed consumer on a single server's pages: the server walks past it, still
		// counting it in its total, and answers 256 records, ses_000 to ses_256 but ses_100
		// (nats-server v2.15.1 server/jetstream_api.go:5523-5538). The page at 255 shares ses_255
		// and ses_256 with it, not one name, so the read is made again, and the second read, of 299
		// consumers, adds up. A read that took the second page at 256, past the 256 names, would be
		// answered ses_256 again and hand it on twice.
		{name: "closed_on_a_single_server", single: true, held: func(request int) ([]int, int) {
			if request <= 2 {
				return sessions(0, 299), 100
			}
			return sessions(0, 299, 100), -1
		}, offsets: []int{0, 255, 0, 255}, listed: sessions(0, 299, 100)},
		// ses_010's consumer is deleted after the first page. The second page reports a total of
		// 299, not the first page's 300, so the read is made again. A read that took the second
		// page at 256 would begin it with ses_257, which the delete moved to position 256, and
		// never list ses_256, which the stream held all through.
		{name: "deleted_between_pages", held: func(request int) ([]int, int) {
			if request == 1 {
				return sessions(0, 299), -1
			}
			return sessions(0, 299, 10), -1
		}, offsets: []int{0, 255, 0, 255}, listed: sessions(0, 299, 10)},
		// ses_005's consumer is created after the first page, before the first page's last
		// position. The second page reports a total of 301, so the read is made again. A read
		// that took the second page at 256 would begin it with ses_256, which the create moved to
		// position 256, and hand ses_256 on twice.
		{name: "created_before_the_offset", held: func(request int) ([]int, int) {
			if request == 1 {
				return sessions(0, 300, 5), -1
			}
			return sessions(0, 300), -1
		}, offsets: []int{0, 255, 0, 255}, listed: sessions(0, 300)},
		// ses_010's consumer is deleted after the first page and ses_300's created, past the
		// first page's positions, so the total stays 300. The second page, asked at 255, begins
		// with ses_256 and shares no name with the first page, so the read is made again. A read
		// that held only each page to the first page's total, and the pages' names to that total,
		// would take the second page at 256, whose 44 names make the 300 the total counts, and
		// never list ses_256, which the stream held all through.
		{name: "deleted_and_created_between_pages", held: func(request int) ([]int, int) {
			if request == 1 {
				return sessions(0, 299), -1
			}
			return sessions(0, 300, 10), -1
		}, offsets: []int{0, 255, 0, 255}, listed: sessions(0, 300, 10)},
		// ses_100's consumer stays closed and never goes, so no read adds up: each asks for the
		// pages at 0 and 254, and the list fails after its third read, naming the stream and each
		// read, and hands on nothing.
		{name: "never_adds_up", held: func(int) ([]int, int) { return sessions(0, 299), 100 },
			offsets: []int{0, 254, 0, 254, 0, 254}, unsettled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Every position a row's list can hold, made before the stand-in serves, since the
			// stand-in answers on a goroutine of its connection's.
			const most = 300
			records, closed := make([]listPosition, most+1), make([]listPosition, most+1)
			for i := range records {
				records[i], closed[i] = shapes.session(t, i), shapes.closed(t, i)
			}
			_, uri := testnats.StartConfig(t, "", nil, true)
			asked := serveConsumerList(t, uri, shapes, tc.single, func(request int) (int, []listPosition) {
				ids, gone := tc.held(request)
				list := make([]listPosition, len(ids))
				for n, i := range ids {
					list[n] = records[i]
					if i == gone {
						list[n] = closed[i]
					}
				}
				return len(list), list
			})
			consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
			if err != nil {
				t.Fatalf("connect session consumers: %v", err)
			}
			t.Cleanup(consumers.Close)

			ctx := testwait.Context(t)
			var handed []string
			err = madeAgainOnceBack(ctx, func() error {
				handed = nil
				return consumers.eachListedConsumer(ctx, CallerSessionConsumers, true, func(info *jetstream.ConsumerInfo) { handed = append(handed, info.Name) })
			})
			if got := asked(); !slices.Equal(got, tc.offsets) {
				t.Errorf("the list asked for the pages at offsets %v, want %v", got, tc.offsets)
			}
			if tc.unsettled {
				if err == nil {
					t.Fatalf("the list handed on %d consumers from reads that never add up; want it to fail after its third read", len(handed))
				}
				for _, want := range []string{Stream, "read 1: ", "read 2: ", "read 3: "} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the failed list's error %q does not name %q", err, want)
					}
				}
				if strings.Contains(err.Error(), "read 4: ") {
					t.Errorf("the failed list's error %q names a fourth read", err)
				}
				if len(handed) != 0 {
					t.Errorf("the failed list handed on %d consumers, want none", len(handed))
				}
				return
			}
			if err != nil {
				t.Fatalf("list the consumers: %v; the list asked for the pages at offsets %v", err, asked())
			}
			want := make([]string, len(tc.listed))
			for n, i := range tc.listed {
				want[n] = records[i].name
			}
			if !slices.Equal(handed, want) {
				seen := map[string]int{}
				var twice []string
				for _, name := range handed {
					if seen[name]++; seen[name] == 2 {
						twice = append(twice, name)
					}
				}
				lacks := slices.DeleteFunc(slices.Clone(want), func(name string) bool { return seen[name] > 0 })
				extra := slices.DeleteFunc(slices.Clone(handed), func(name string) bool { return slices.Contains(want, name) })
				t.Errorf("the list handed on %d consumers, want %d, each once in the list's order: %d twice (the first %q), %d lacking (the first %q), %d it should not (the first %q)",
					len(handed), len(want), len(twice), twice[:min(len(twice), 5)], len(lacks), lacks[:min(len(lacks), 5)], len(extra), extra[:min(len(extra), 5)])
			}
		})
	}
}

// readConsumerList refuses a read for each of its checks apart from the others, and says which:
// each row hands it pages by offset, three positions a page, of a list of consumers named by
// letters whose order the row lays out, and holds the read to the offsets it asks for and to the
// reason it refuses the read, or to the consumers it answers. A read without the row's check gives
// another reason, or answers a read it must refuse, so each row fails for a read that lacks it.
func TestEachCheckOfAConsumerListReadRefusesAReadOnItsOwn(t *testing.T) {
	t.Parallel()
	page := func(total int, names ...string) consumerListPage {
		p := consumerListPage{Total: total}
		for _, name := range names {
			p.Consumers = append(p.Consumers, &jetstream.ConsumerInfo{Name: name})
		}
		return p
	}
	for _, tc := range []struct {
		name string
		// pages are the pages the list answers, by the offset asked.
		pages map[int]consumerListPage
		// offsets are the offsets the read must ask for, in order.
		offsets []int
		// listed are the consumers the read must answer, in order, where change is empty; change is
		// the reason it must refuse the read otherwise.
		listed []string
		change string
	}{
		// The list a-e, unchanged: the page at 2 shares c with the first page, and the two name
		// the five consumers the total counts.
		{name: "adds_up", pages: map[int]consumerListPage{0: page(5, "a", "b", "c"), 2: page(5, "c", "d", "e")},
			offsets: []int{0, 2}, listed: []string{"a", "b", "c", "d", "e"}},
		// The list a-g. After the first page a and b are deleted and h and i created, so the page
		// at 2 is e-g and shares no name with it. A read without this check would go on to the
		// page at 4; with aa created and i deleted by then, that page is f-h, which shares f and g
		// with the page before it, and its seven names make the seven the total counts, though d,
		// which the stream held all through, was never named.
		{name: "shares_none", pages: map[int]consumerListPage{0: page(7, "a", "b", "c"), 2: page(7, "e", "f", "g"), 4: page(7, "f", "g", "h")},
			offsets: []int{0, 2}, change: "the page at offset 2 shared 0 names with the page before it, not one"},
		// The list a-e. After the first page aa is created and e deleted, so the page at 2 is b-d
		// and shares b and c with it. A read without this check would refuse the read too, but
		// only at its end and for another reason: its pages name four consumers of five.
		{name: "shares_two", pages: map[int]consumerListPage{0: page(5, "a", "b", "c"), 2: page(5, "b", "c", "d")},
			offsets: []int{0, 2}, change: "the page at offset 2 shared 2 names with the page before it, not one"},
		// The page at 4 names a again, a consumer of the first page and not of the page at 2, so
		// each page shares one name with the page before it while the three name six consumers of
		// the seven the total counts, as a list whose order is not its names' order can
		// (readConsumerList).
		{name: "names_again_a_page_two_back", pages: map[int]consumerListPage{0: page(7, "a", "b", "c"), 2: page(7, "c", "d", "e"), 4: page(7, "a", "e", "f")},
			offsets: []int{0, 2, 4}, change: "its pages named 6 distinct consumers, of a total of 7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var asked []int
			listed, change, err := readConsumerList(t.Context(), func(_ context.Context, offset int) (consumerListPage, error) {
				asked = append(asked, offset)
				p, ok := tc.pages[offset]
				if !ok {
					return consumerListPage{}, fmt.Errorf("no page at offset %d", offset)
				}
				return p, nil
			})
			if err != nil {
				t.Fatalf("read the list: %v; it asked for the pages at offsets %v", err, asked)
			}
			if !slices.Equal(asked, tc.offsets) {
				t.Errorf("the read asked for the pages at offsets %v, want %v", asked, tc.offsets)
			}
			if change != tc.change {
				t.Errorf("the read's reason to refuse it = %q, want %q", change, tc.change)
			}
			var names []string
			for _, info := range listed.Consumers {
				names = append(names, info.Name)
			}
			if !slices.Equal(names, tc.listed) {
				t.Errorf("the read answered %v, want %v", names, tc.listed)
			}
		})
	}
}

// consumerListShapes are the parts of the committed consumer list fixtures (testdata/consumer-list,
// loadConsumerListFixture) a stand-in list (serveConsumerList) builds its pages from: an answer's
// type and page limit, the records answered.json holds for a session consumer and for a listener's
// durable, all-offline.json's stand-in record, and offline-reason.json's reason.
type consumerListShapes struct {
	typ            string
	limit          int
	sessionRecord  map[string]json.RawMessage
	listenerRecord map[string]json.RawMessage
	standInRecord  map[string]json.RawMessage
	reason         string
}

// listPosition is one position of a stand-in list: the record its page answers for it, if any,
// placed among the page's records by recordName as the server sorts them, and answered a second
// time beside itself where twice holds; whether the page names it in `missing` and in `offline`;
// and the session id ListSessionConsumers must list for it, or "" where it must list none.
type listPosition struct {
	name       string
	record     json.RawMessage
	recordName string
	twice      bool
	missing    bool
	offline    bool
	listed     string
}

// loadConsumerListShapes reads the shapes a stand-in list builds its pages from out of the
// committed fixtures, failing t where a fixture lacks one.
func loadConsumerListShapes(t *testing.T) consumerListShapes {
	t.Helper()
	var shapes consumerListShapes
	fields, records := consumerListFixtureAnswer(t, "answered")
	if err := json.Unmarshal(fields["type"], &shapes.typ); err != nil {
		t.Fatalf("decode the answered fixture's type %s: %v", fields["type"], err)
	}
	if err := json.Unmarshal(fields["limit"], &shapes.limit); err != nil {
		t.Fatalf("decode the answered fixture's limit %s: %v", fields["limit"], err)
	}
	for _, record := range records {
		var name string
		if err := json.Unmarshal(record["name"], &name); err != nil {
			t.Fatalf("decode the answered fixture's record name %s: %v", record["name"], err)
		}
		switch {
		case strings.HasPrefix(name, sessionConsumerPrefix):
			shapes.sessionRecord = record
		case strings.HasPrefix(name, consumernames.ListenerDurablePrefix):
			shapes.listenerRecord = record
		}
	}
	if shapes.sessionRecord == nil || shapes.listenerRecord == nil {
		t.Fatalf("the answered fixture holds no session consumer record or no listener durable record: %d records", len(records))
	}
	if _, records := consumerListFixtureAnswer(t, "all-offline"); len(records) != 1 {
		t.Fatalf("the all-offline fixture holds %d records, want its one stand-in", len(records))
	} else {
		shapes.standInRecord = records[0]
	}
	fields, _ = consumerListFixtureAnswer(t, "offline-reason")
	var reasons map[string]string
	if err := json.Unmarshal(fields["offline"], &reasons); err != nil || len(reasons) != 1 {
		t.Fatalf("the offline-reason fixture's offline consumers are %s (%v), want one", fields["offline"], err)
	}
	for _, reason := range reasons {
		shapes.reason = reason
	}
	return shapes
}

// consumerListFixtureAnswer is the answer the fixture name holds (loadConsumerListFixture): its
// top-level fields as sent, and its records, each as its fields as sent.
func consumerListFixtureAnswer(t *testing.T, name string) (map[string]json.RawMessage, []map[string]json.RawMessage) {
	t.Helper()
	answer := loadConsumerListFixture(t, name).Answer
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(answer), &fields); err != nil {
		t.Fatalf("decode the %s fixture's answer: %v\n%s", name, err, answer)
	}
	var records []map[string]json.RawMessage
	if err := json.Unmarshal(fields["consumers"], &records); err != nil {
		t.Fatalf("decode the %s fixture's records: %v\n%s", name, err, answer)
	}
	return fields, records
}

// listedSessionID is the session whose consumer position i of a stand-in list holds: the ids are
// zero-padded, so the list sorts them, as the server sorts its consumers by name, in the order of
// their positions.
func listedSessionID(i int) string { return fmt.Sprintf("ses_%03d", i) }

// session is position i answered as ses_<i>'s session consumer: answered.json's session record,
// renamed for it.
func (s consumerListShapes) session(t *testing.T, i int) listPosition {
	t.Helper()
	id := listedSessionID(i)
	name := fixedName(t, id)
	return listPosition{name: name, record: renamedRecord(t, s.sessionRecord, name, false), recordName: name, listed: id}
}

// listener is position i answered as the durable of machine-<i>'s listener, no session consumer:
// answered.json's listener record, renamed for it. Its name sorts before every session consumer's,
// listener- before s-.
func (s consumerListShapes) listener(t *testing.T, i int) listPosition {
	t.Helper()
	name := ListenerDurable(fmt.Sprintf("machine-%03d", i))
	return listPosition{name: name, record: renamedRecord(t, s.listenerRecord, name, false), recordName: name}
}

// standIn is position i, ses_<i>'s consumer, as the clustered server answers a consumer all of
// whose peers are offline: all-offline.json's stand-in record with its config renamed for the
// consumer and its own name left the empty string it was captured with, and the consumer's name
// in `missing`.
func (s consumerListShapes) standIn(t *testing.T, i int) listPosition {
	t.Helper()
	name := fixedName(t, listedSessionID(i))
	return listPosition{name: name, record: renamedRecord(t, s.standInRecord, name, true), missing: true}
}

// missing is position i, ses_<i>'s consumer, as a server answers one whose info did not come:
// its name in `missing` and no record, as in missing-only.json.
func (s consumerListShapes) missing(t *testing.T, i int) listPosition {
	t.Helper()
	return listPosition{name: fixedName(t, listedSessionID(i)), missing: true}
}

// closed is position i, ses_<i>'s consumer, as a single server answers one that closed between
// its listing and its info: in no field, while the page's total still counts it (nats-server
// v2.15.1 server/jetstream_api.go:5530-5538, server/consumer.go:3546-3548).
func (s consumerListShapes) closed(t *testing.T, i int) listPosition {
	t.Helper()
	return listPosition{name: fixedName(t, listedSessionID(i))}
}

// offline is position i, ses_<i>'s consumer, as a server answers one it reports offline: its name
// in `offline`, with offline-reason.json's reason, and in `missing`, and no record.
func (s consumerListShapes) offline(t *testing.T, i int) listPosition {
	t.Helper()
	return listPosition{name: fixedName(t, listedSessionID(i)), missing: true, offline: true}
}

// answeredMissing is position i answered as ses_<i>'s session consumer (session) whose name the
// page also names in `missing`, so ListSessionConsumers must list none for it.
func (s consumerListShapes) answeredMissing(t *testing.T, i int) listPosition {
	t.Helper()
	p := s.session(t, i)
	p.missing, p.listed = true, ""
	return p
}

// answeredOffline is position i answered as ses_<i>'s session consumer (session) whose name the
// page also names in `offline`, with offline-reason.json's reason, and in `missing`, so
// ListSessionConsumers must list none for it.
func (s consumerListShapes) answeredOffline(t *testing.T, i int) listPosition {
	t.Helper()
	p := s.answeredMissing(t, i)
	p.offline = true
	return p
}

// answeredTwice is position i answered as ses_<i>'s session consumer (session) by two records of
// its name on its page, which ListSessionConsumers must list once.
func (s consumerListShapes) answeredTwice(t *testing.T, i int) listPosition {
	t.Helper()
	p := s.session(t, i)
	p.twice = true
	return p
}

// renamedRecord is record, a consumer record of a fixture, with its config's durable_name and name
// set to name, and its own name too unless keepName holds.
func renamedRecord(t *testing.T, record map[string]json.RawMessage, name string, keepName bool) json.RawMessage {
	t.Helper()
	var config map[string]json.RawMessage
	if err := json.Unmarshal(record["config"], &config); err != nil {
		t.Fatalf("decode the fixture record's config %s: %v", record["config"], err)
	}
	quoted, err := json.Marshal(name)
	if err != nil {
		t.Fatalf("encode the name %q: %v", name, err)
	}
	config["durable_name"], config["name"] = quoted, quoted
	renamed := maps.Clone(record)
	if renamed["config"], err = json.Marshal(config); err != nil {
		t.Fatalf("encode the renamed config: %v", err)
	}
	if !keepName {
		renamed["name"] = quoted
	}
	encoded, err := json.Marshal(renamed)
	if err != nil {
		t.Fatalf("encode the renamed record: %v", err)
	}
	return encoded
}

// consumerListAnswer is a page of the consumer list as nats-server v2.15.1 encodes one, its fields
// in the order of JSApiConsumerListResponse with its ApiResponse and ApiPaged
// (server/jetstream_api.go:905-911, 432-435 and 458-462), each record the bytes renamedRecord made.
type consumerListAnswer struct {
	Type      string              `json:"type"`
	Error     *jetstream.APIError `json:"error,omitempty"`
	Total     int                 `json:"total"`
	Offset    int                 `json:"offset"`
	Limit     int                 `json:"limit"`
	Consumers []json.RawMessage   `json:"consumers"`
	Missing   []string            `json:"missing,omitempty"`
	Offline   map[string]string   `json:"offline,omitempty"`
}

// serveConsumerList answers the consumer list of Stream on the core server at uri, which has no
// JetStream, so these are the only answers a list request gets. It pages as the clustered server
// does (nats-server v2.15.1 server/jetstream_cluster.go:12022-12039 and 12139-12147): each page is
// at the offset asked, clamped to [0, total], and holds the positions of the list from there, the
// page limit of them, as records sorted by name (a position's record twice where its twice holds),
// names in `missing` and names in `offline`, and it reports total, which may count more positions
// than the list holds. With single it pages as a single server does
// (server/jetstream_api.go:5523-5538): from the offset it walks the list, names each position
// `missing` or `offline` names without counting it, passes over a position with no record and no
// such name (a consumer that closed between the listing and its info), and stops at the page
// limit of records. list is the list as it stands at each request, numbered from 1: its total and
// its positions, so a row can change the list between two pages or between two reads. It returns
// a reading of the offsets asked so far. A request past the 32nd is answered with an error page,
// so a read that never ends fails, naming the offsets it asked for, rather than holding the test.
func serveConsumerList(t *testing.T, uri string, shapes consumerListShapes, single bool, list func(request int) (total int, positions []listPosition)) func() []int {
	t.Helper()
	const maxRequests = 32
	stand, err := testnats.ConnectSeed(t, uri, "", nats.Name(t.Name()+"-stand-in"))
	if err != nil {
		t.Fatalf("connect the stand-in list: %v", err)
	}
	t.Cleanup(stand.Close)
	var mu sync.Mutex
	var offsets []int
	if _, err := stand.Subscribe(consumerListSubject, func(msg *nats.Msg) {
		var request struct {
			Offset int `json:"offset"`
		}
		decodeErr := json.Unmarshal(msg.Data, &request)
		mu.Lock()
		offsets = append(offsets, request.Offset)
		asked := len(offsets)
		mu.Unlock()
		answer := consumerListAnswer{Type: shapes.typ}
		switch {
		case decodeErr != nil:
			t.Errorf("decode the list request %s: %v", msg.Data, decodeErr)
			answer.Error = &jetstream.APIError{Code: 400, Description: "the stand-in list could not decode the request"}
		case asked > maxRequests:
			answer.Error = &jetstream.APIError{Code: 500, Description: fmt.Sprintf("the stand-in list answers %d requests and no more", maxRequests)}
		default:
			total, positions := list(asked)
			offset := min(max(request.Offset, 0), total)
			answer.Total, answer.Offset, answer.Limit = total, offset, shapes.limit
			page := positions[min(offset, len(positions)):min(offset+shapes.limit, len(positions))]
			if single {
				page = nil
				records := 0
				for _, p := range positions[min(offset, len(positions)):] {
					if p.missing || p.offline {
						page = append(page, p)
						continue
					}
					if p.record == nil {
						continue
					}
					page = append(page, p)
					if records++; records >= shapes.limit {
						break
					}
				}
			}
			records := slices.DeleteFunc(slices.Clone(page), func(p listPosition) bool { return p.record == nil })
			slices.SortStableFunc(records, func(a, b listPosition) int { return cmp.Compare(a.recordName, b.recordName) })
			answer.Consumers = make([]json.RawMessage, 0, len(records))
			for _, p := range records {
				answer.Consumers = append(answer.Consumers, p.record)
				if p.twice {
					answer.Consumers = append(answer.Consumers, p.record)
				}
			}
			for _, p := range page {
				if p.missing {
					answer.Missing = append(answer.Missing, p.name)
				}
				if p.offline {
					if answer.Offline == nil {
						answer.Offline = map[string]string{}
					}
					answer.Offline[p.name] = shapes.reason
				}
			}
		}
		data, err := json.Marshal(answer)
		if err != nil {
			t.Errorf("encode the stand-in list's answer: %v", err)
			return
		}
		if err := msg.Respond(data); err != nil {
			t.Errorf("answer the list request: %v", err)
		}
	}); err != nil {
		t.Fatalf("subscribe the stand-in list: %v", err)
	}
	if err := stand.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the stand-in list's subscription: %v", err)
	}
	return func() []int {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(offsets)
	}
}

// Delete removes the session's consumer, so it holds a slot of the stream's consumer cap no
// longer, and answers the floor it recorded for it, that it deleted the consumer, and what the
// consumer owed: the messages stored for it that it had yet to deliver. A Delete of a consumer the
// stream no longer holds is no error and deletes nothing, whether it reads the consumer itself or
// is handed info listed before another call deleted it, and nor is one of a session id that names
// no consumer, which costs no call at all; the first two record the floor their info holds, 0 for
// this consumer, and none of them owes anything.
//
// The server counts a stored message as pending for the consumer a moment after it acknowledges
// the publish (docs/testing/a-go-test-that-opens-a-nats-client.md), so the row waits for the
// consumer's info to count both before the delete reads it.
func TestDeleteRemovesTheConsumerAndIsNoErrorWithoutOne(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_deleted"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	publishStored(t, owner, agent, "owed 1")
	publishStored(t, owner, agent, "owed 2")
	var listed *jetstream.ConsumerInfo
	waitUntil(t, "the consumer of "+session+" to count both messages stored for it as pending", func() (bool, string) {
		listed = consumerInfo(t, consumers, session)
		return listed.NumPending == 2, fmt.Sprintf("it counted %d", listed.NumPending)
	})
	deleted, err := deleteOnceBack(ctx, consumers, session, nil)
	if want := (SessionConsumerDelete{Floor: 0, Deleted: true, Owed: 2}); err != nil || deleted != want {
		t.Fatalf("Delete of a consumer that acked nothing and had two messages to deliver = %+v, %v; want %+v", deleted, err, want)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Info(ctx, session)
		return err
	}); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer's info after the delete = %v, want ErrSessionConsumerNotFound", err)
	}
	if deleted, err := deleteOnceBack(ctx, consumers, session, nil); err != nil || deleted != (SessionConsumerDelete{}) {
		t.Fatalf("a second Delete of a consumer the stream no longer holds = %+v, %v; want the floor 0, nothing deleted, nothing owed and no error", deleted, err)
	}
	if deleted, err := deleteOnceBack(ctx, consumers, session, listed); err != nil || deleted != (SessionConsumerDelete{}) {
		t.Fatalf("a Delete handed the info of a consumer since deleted = %+v, %v; want the floor 0 that info holds, nothing deleted, nothing owed and no error", deleted, err)
	}
	if deleted, err := deleteOnceBack(ctx, consumers, "ses.dotted", nil); err != nil || deleted != (SessionConsumerDelete{}) {
		t.Fatalf("Delete of a session id that names no consumer = %+v, %v; want the floor 0, nothing deleted, nothing owed and no error", deleted, err)
	}
}

// Only a consumer request the server answered proves that the client may make that call. No-op
// deletes and requests the grant refuses leave no such record; a not-found API answer still counts.
// Each call is made under the shared wait's context (testwait.Context), and made again once the
// connection is back where it sent nothing (madeAgainOnceBack): a call that sent nothing records
// nothing either way.
func TestOnlyAConsumerRequestTheServerAnsweredIsRecorded(t *testing.T) {
	t.Parallel()
	t.Run("fixed mode: an id that names no consumer", func(t *testing.T) {
		_, consumers := sessionConsumersOnStream(t)
		if consumers.ConsumerCallAnswered() {
			t.Fatal("precondition: the new client's consumer request was already answered")
		}
		if deleted, err := deleteOnceBack(testwait.Context(t), consumers, "ses.no.consumer", nil); err != nil || deleted != (SessionConsumerDelete{}) {
			t.Fatalf("Delete of an id that names no consumer = %+v, %v; want the zero answer, nil", deleted, err)
		}
		if consumers.ConsumerCallAnswered() {
			t.Fatal("a fixed-mode delete that sent no consumer request recorded an answer")
		}
	})
	t.Run("fresh mode: a key the naming rule refuses", func(t *testing.T) {
		_, consumers, _ := freshSessionConsumersOnStream(t)
		if consumers.ConsumerCallAnswered() {
			t.Fatal("precondition: the new client's consumer request was already answered")
		}
		if deleted, err := deleteOnceBack(testwait.Context(t), consumers, "ses.no.consumer", nil); err != nil || deleted != (SessionConsumerDelete{}) {
			t.Fatalf("Delete of a key the naming rule refuses = %+v, %v; want the zero answer, nil", deleted, err)
		}
		if consumers.ConsumerCallAnswered() {
			t.Fatal("a fresh-mode delete of a refused key recorded a consumer answer")
		}
	})
	t.Run("fresh mode: no selection record", func(t *testing.T) {
		_, consumers, _ := freshSessionConsumersOnStream(t)
		if consumers.ConsumerCallAnswered() {
			t.Fatal("precondition: the new client's consumer request was already answered")
		}
		if deleted, err := deleteOnceBack(testwait.Context(t), consumers, "ses_no_selection_record", nil); err != nil || deleted != (SessionConsumerDelete{}) {
			t.Fatalf("Delete of a session with no selection record = %+v, %v; want the zero answer, nil", deleted, err)
		}
		if consumers.ConsumerCallAnswered() {
			t.Fatal("a fresh-mode delete with no current consumer recorded a consumer answer")
		}
	})
	t.Run("a request the grant refuses", func(t *testing.T) {
		conn, _ := grantedClient(t, clocktest.New(time.Now()))
		consumers := sessionConsumersOn(clientOwning(conn), 0, nil)
		ctx := testwait.Context(t)
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Info(ctx, "ses_without_the_grant")
			return err
		}); !errors.Is(err, ErrConsumerNotGranted) {
			t.Fatalf("Info without the consumer grant = %v; want ErrConsumerNotGranted", err)
		}
		if consumers.ConsumerCallAnswered() {
			t.Fatal("a consumer request the grant refused recorded an answer")
		}
	})
	t.Run("control: a not-found consumer answer", func(t *testing.T) {
		_, consumers := sessionConsumersOnStream(t)
		if consumers.ConsumerCallAnswered() {
			t.Fatal("precondition: the new client's consumer request was already answered")
		}
		ctx := testwait.Context(t)
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Info(ctx, "ses_missing_consumer")
			return err
		}); !errors.Is(err, ErrSessionConsumerNotFound) {
			t.Fatalf("Info of a missing consumer = %v; want ErrSessionConsumerNotFound", err)
		}
		if !consumers.ConsumerCallAnswered() {
			t.Fatal("the server's not-found consumer answer was not recorded")
		}
	})
}

// deleteAnsweredOnceBack is DeleteAnswered of sessionID under ctx, made again each time it answers
// a loss that sent nothing and the connection is back (madeAgainOnceBack): the session consumers'
// client reads its connection's status within ConnLockWait (connForRequest), and a loaded runner
// can read a connection that is up as down, for a fresh cleanup's selection-store read too. It
// answers the delete's answer (SessionConsumerDelete), the answered flag and the error of one
// invocation alone, the last, so a row judges a single call's reply accounting. earlier reports
// whether any invocation before it, made again for its unsent loss, still answered something
// other than the zero answer, or a reply: such a call reached the server, and a row that wants
// nothing answered fails on it too.
func deleteAnsweredOnceBack(ctx context.Context, consumers *SessionConsumers, sessionID string, listed *jetstream.ConsumerInfo) (deleted SessionConsumerDelete, answered, earlier bool, err error) {
	err = madeAgainOnceBack(ctx, func() error {
		earlier = earlier || answered || deleted != (SessionConsumerDelete{})
		var callErr error
		deleted, answered, callErr = consumers.DeleteAnswered(ctx, sessionID, listed)
		return callErr
	})
	return deleted, answered, earlier, err
}

// DeleteAnswered reports only this cleanup's consumer replies, not an earlier reply on the
// client or an unrelated concurrent request. Fresh selection-store reads alone do not count.
// Every call is made under the shared wait's context (testwait.Context), and a call that sent
// nothing because the session consumers' client read its connection down, which a loaded runner
// can read for a connection that is up, is made again once the connection is back
// (deleteAnsweredOnceBack, madeAgainOnceBack), as the listener makes it; a call the server
// answered is the row's verdict.
func TestDeleteAnsweredReportsOnlyRepliesToItsOwnOperation(t *testing.T) {
	t.Parallel()
	t.Run("fixed mode: not-found reply then no-call cleanup", func(t *testing.T) {
		_, consumers := sessionConsumersOnStream(t)
		ctx := testwait.Context(t)
		if deleted, answered, _, err := deleteAnsweredOnceBack(ctx, consumers, "ses_missing_answer", nil); deleted != (SessionConsumerDelete{}) || !answered || err != nil {
			t.Fatalf("DeleteAnswered of a missing consumer = %+v, %t, %v; want the zero answer, true, nil", deleted, answered, err)
		}
		if !consumers.ConsumerCallAnswered() {
			t.Fatal("the real not-found reply did not set the permanent reply record")
		}
		for range 2 {
			if deleted, answered, earlier, err := deleteAnsweredOnceBack(ctx, consumers, "ses.no.consumer", nil); deleted != (SessionConsumerDelete{}) || answered || earlier || err != nil {
				t.Fatalf("no-call DeleteAnswered after an earlier reply = %+v, %t (an invocation sent again before it answered: %t), %v; want the zero answer, false, nil", deleted, answered, earlier, err)
			}
		}
	})
	t.Run("fixed mode: answered delete from listed info", func(t *testing.T) {
		_, consumers := sessionConsumersOnStream(t)
		ctx := testwait.Context(t)
		const sessionID = "ses_answered_delete"
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0)
			return err
		}); err != nil {
			t.Fatalf("ensure the consumer: %v", err)
		}
		var info *jetstream.ConsumerInfo
		if err := madeAgainOnceBack(ctx, func() (err error) {
			info, err = consumers.Info(ctx, sessionID)
			return err
		}); err != nil {
			t.Fatalf("read the listed consumer: %v", err)
		}
		if _, answered, _, err := deleteAnsweredOnceBack(ctx, consumers, sessionID, info); !answered || err != nil {
			t.Fatalf("DeleteAnswered from listed info = answered %t, %v; want true, nil", answered, err)
		}
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Info(ctx, sessionID)
			return err
		}); !errors.Is(err, ErrSessionConsumerNotFound) {
			t.Fatalf("Info after the answered delete = %v; want ErrSessionConsumerNotFound", err)
		}
	})
	t.Run("fresh mode: current reply then no-call cleanups", func(t *testing.T) {
		_, consumers, _ := freshSessionConsumersOnStream(t)
		ctx := testwait.Context(t)
		const sessionID = "ses_fresh_answered_delete"
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0)
			return err
		}); err != nil {
			t.Fatalf("ensure the fresh consumer: %v", err)
		}
		if _, answered, _, err := deleteAnsweredOnceBack(ctx, consumers, sessionID, nil); !answered || err != nil {
			t.Fatalf("DeleteAnswered through Names with a current consumer = answered %t, %v; want true, nil", answered, err)
		}
		if !consumers.ConsumerCallAnswered() {
			t.Fatal("the answered fresh cleanup left no permanent reply record")
		}
		for _, key := range []string{sessionID, "ses_no_selection_record", "ses.no.consumer"} {
			if deleted, answered, earlier, err := deleteAnsweredOnceBack(ctx, consumers, key, nil); deleted != (SessionConsumerDelete{}) || answered || earlier || err != nil {
				t.Fatalf("fresh no-call DeleteAnswered(%q) after an earlier reply = %+v, %t (an invocation sent again before it answered: %t), %v; want the zero answer, false, nil", key, deleted, answered, earlier, err)
			}
		}
	})
	t.Run("a real request the grant refuses", func(t *testing.T) {
		conn, _ := grantedClient(t, clocktest.New(time.Now()))
		consumers := sessionConsumersOn(clientOwning(conn), 0, nil)
		deleted, answered, earlier, err := deleteAnsweredOnceBack(testwait.Context(t), consumers, "ses_denied_delete", nil)
		if deleted != (SessionConsumerDelete{}) || answered || earlier || !errors.Is(err, ErrConsumerNotGranted) || !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("denied DeleteAnswered = %+v, %t (an invocation sent again before it answered: %t), %v; want the zero answer, false, ErrConsumerNotGranted wrapping ErrPublishDenied", deleted, answered, earlier, err)
		}
		if consumers.ConsumerCallAnswered() {
			t.Fatal("the denied request set the permanent reply record")
		}
	})
	t.Run("concurrent replies belong to their own operation", func(t *testing.T) {
		_, consumers, _ := freshSessionConsumersOnStream(t)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		const sessionID = "ses_concurrent_reply"
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0)
			return err
		}); err != nil {
			t.Fatalf("ensure the consumer read concurrently: %v", err)
		}
		// The Info calls go on until every DeleteAnswered below has returned, so the deletes run
		// while answered requests are made on the same client. An Info that sent nothing, its
		// connection read down within ConnLockWait, is made again once the connection is back
		// (madeAgainOnceBack), so the loop goes on past such a loss rather than ending on it.
		firstReply := make(chan error, 1)
		infoErr := make(chan error, 1)
		var requests sync.WaitGroup
		requests.Add(1)
		defer func() {
			cancel()
			testwait.Returns(t, "the concurrent Info goroutine to stop before its client closes", requests.Wait)
		}()
		go func() {
			defer requests.Done()
			for first := true; ctx.Err() == nil; first = false {
				err := madeAgainOnceBack(ctx, func() error {
					_, err := consumers.Info(ctx, sessionID)
					return err
				})
				if first {
					firstReply <- err
				}
				if err != nil {
					if ctx.Err() == nil {
						infoErr <- err
					}
					return
				}
			}
		}()
		if err := testwait.Receive(t, "the first concurrent Info reply", firstReply); err != nil {
			t.Fatalf("the first concurrent Info failed: %v", err)
		}
		for range 256 {
			for _, key := range []string{"ses.no.consumer", "ses_concurrent_no_selection"} {
				if deleted, answered, earlier, err := deleteAnsweredOnceBack(ctx, consumers, key, nil); deleted != (SessionConsumerDelete{}) || answered || earlier || err != nil {
					t.Fatalf("no-call DeleteAnswered(%q) beside answered Info calls = %+v, %t (an invocation sent again before it answered: %t), %v; want the zero answer, false, nil", key, deleted, answered, earlier, err)
				}
			}
		}
		cancel()
		testwait.Returns(t, "the concurrent Info calls to stop", requests.Wait)
		select {
		case err := <-infoErr:
			t.Fatalf("concurrent Info: %v", err)
		default:
		}
	})
}

// A restart whose create faulted leaves the consumer's pending start behind, and every later call
// would create the consumer there whatever it was asked for. Delete drops it, recording the floor
// before it on the session's resume lane, so the next registration creates the consumer from that
// record rather than from the pending start of a restart of a session that has since ended: its
// resume point past the floor is lowered to the floor plus one (create), which hands the session
// everything the dropped start held.
func TestDeleteAfterAFaultedRestartLeavesNoPendingStart(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_delete_pending"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, agent, "held")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != held {
		t.Fatalf("first message = %d, want %d", msg.StreamSeq, held)
	}
	pull.Stop()
	waitForAckPending(t, consumers, session, 1)
	waitForStoredState(t, owner, session)

	consumers.SetCreateFault(func(string) error { return errors.New("the create faulted") })
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.RestartAtFloor(ctx, session, []string{agent})
		return err
	}); err == nil {
		t.Fatal("RestartAtFloor whose create faulted reported no error")
	}
	consumers.SetCreateFault(nil)
	if start, ok := consumers.pendingStart("s-" + session); !ok || start != held {
		t.Fatalf("the pending start after the faulted create = %d, %t; want %d", start, ok, held)
	}

	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Delete(ctx, session, nil)
		return err
	}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if start, ok := consumers.pendingStart("s-" + session); ok {
		t.Fatalf("the pending start after the delete = %d, want none: the next registration would undo the delete", start)
	}
	later := publishStored(t, owner, agent, "later")
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, session, []string{agent}, later+1)
		return err
	}); err != nil || start.StartSeq != held || !start.Created {
		t.Fatalf("Ensure carrying a resume point past the recorded floor = %+v, %v; want the consumer created at %d, the floor the delete recorded plus one", start, err, held)
	}
}

// The server removes a consumer idle longer than the inactive threshold its configuration
// carries, which is what frees the slot of a consumer no listener deleted. The threshold here is
// 100 ms rather than the hour a deployment runs with (SessionConsumerInactiveThreshold), and the
// row waits the server out: nats-server v2.15.1 arms a pull consumer's removal at the threshold
// plus 100 ms plus up to 900 ms of jitter (server/consumer.go updateInactiveThreshold, 1524-1525,
// o.dthresh), so the removal comes 200 ms to 1.1 s after the consumer was last active.
//
// That threshold is safe on three conditions, and the row meets each. No verdict reads how long
// the server took: the row waits for the removal through the shared wait (waitUntil), each read
// made under the shared wait's context (testwait.Context) and made again once the connection is
// back where it sent nothing (madeAgainOnceBack). Where the short threshold can fire on a path the
// row needs not to fire on, the row reads that as no result and goes again, never as a pass: the
// configuration is read back before the removal, which the server may make once the consumer has
// been idle past its threshold, however long the machine takes between the create and the read,
// so a create whose consumer is gone at its read is made again for a session of its own, until a
// read finds the consumer its create made. And the shared wait's give-up names each attempt that
// decided nothing, and why (untilAnAttemptDecides).
//
// What this shows nothing about is a clustered hub: nats-server arms this timer in setLeader and
// returns from deleteNotActive while the consumer is not the leader, so every leader election
// restarts the clock, and a consumer on a replicated stream outlives its threshold many times
// over. The server here is one in-process member that elects a leader once.
func TestTheServerRemovesAConsumerIdlePastTheInactiveThreshold(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	consumers.inactiveThreshold = 100 * time.Millisecond
	ctx := testwait.Context(t)
	var (
		session string
		info    *jetstream.ConsumerInfo
	)
	untilAnAttemptDecides(t, fmt.Sprintf("a consumer created with a %s inactive threshold to be read back before the server removes it", consumers.inactiveThreshold), "ses_idle", func(attempt string) string {
		session = attempt
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, 0)
			return err
		}); err != nil {
			t.Fatalf("ensure: %v", err)
		}
		var read *jetstream.ConsumerInfo
		err := madeAgainOnceBack(ctx, func() (err error) {
			read, err = consumers.Info(ctx, session)
			return err
		})
		if errors.Is(err, ErrSessionConsumerNotFound) {
			return fmt.Sprintf("the consumer of %s was gone at its read, the server's removal before it", session)
		}
		if err != nil {
			t.Fatalf("info: %v", err)
		}
		info = read
		return ""
	})
	if info.Config.InactiveThreshold != consumers.inactiveThreshold {
		t.Fatalf("inactive threshold = %s, want the %s this row created the consumer with", info.Config.InactiveThreshold, consumers.inactiveThreshold)
	}
	waitUntil(t, "the server to remove the idle consumer", func() (bool, string) {
		err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Info(ctx, session)
			return err
		})
		if err != nil && !errors.Is(err, ErrSessionConsumerNotFound) {
			t.Fatalf("info: %v", err)
		}
		return errors.Is(err, ErrSessionConsumerNotFound), "the stream still holds it"
	})
}

// A session that comes back loses nothing to the delete: the floor recorded before it
// (SessionResumeSubject) is where the consumer is created again when the registration carries no
// resume point of its own, so the pull is delivered every message stored since that floor, each
// once, and none below it, and then a marker stored after them (requireMarkerNext). Without the
// record the consumer would be created at the stream's end and the messages stored while the
// session was away would never reach it.
func TestAConsumerCreatedAgainStartsAtTheRecordedResumeFloor(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_resume"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	acked := publishStored(t, owner, agent, "acked")
	held := publishStored(t, owner, agent, "held")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != acked {
		t.Fatalf("first message = %d, want %d", msg.StreamSeq, acked)
	} else if err := msg.Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, acked)
	waitForStoredState(t, owner, session)

	deleted, err := deleteOnceBack(ctx, consumers, session, nil)
	if err != nil || deleted.Floor != acked {
		t.Fatalf("delete = %+v, %v; want the floor %d it recorded", deleted, err, acked)
	}
	away := publishStored(t, owner, agent, "stored while the session was away")
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil || !start.Created || start.StartSeq != acked+1 {
		t.Fatalf("Ensure after the delete = %+v, %v; want the consumer created at %d, the sequence after the recorded floor", start, err, acked+1)
	}
	again := pullSession(t, consumers, session)
	for _, want := range []uint64{held, away} {
		msg := next(t, again)
		if msg.StreamSeq != want {
			t.Fatalf("after the delete got seq %d, want %d", msg.StreamSeq, want)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	requireMarkerNext(t, owner, again, agent)
}

// A resume record naming another stream's identity names sequences of a stream this one is not,
// so it is ignored and the consumer is created where a session with no record at all is created:
// at the first message this stream holds on the session's own agent subject, which is what hands
// a session what was stored for it before it could register (create, dispatch://INFRA-771), and
// at the stream's end only where it holds none.
func TestAResumeRecordOfAnotherStreamIsIgnored(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_other_stream"
	agent := contracts.LegacyAgentSubject(session)
	// Floor 7 is no sequence this fixture's start could be by accident: a trusted record would
	// start the consumer at 8, while the agent-subject start is the second sequence the stream
	// holds. With a floor of 1 the two were the same number, so the case passed whether the
	// record was ignored or trusted (dispatch://INFRA-771, the tester's reading of this round).
	record, err := json.Marshal(SessionResumeRecord{Floor: 7, StreamID: "a stream this is not"})
	if err != nil {
		t.Fatalf("marshal the resume record: %v", err)
	}
	publishStored(t, owner, SessionResumeSubject(session), string(record))
	stored := publishStored(t, owner, agent, "stored before the registration")
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil || !start.Created || start.StartSeq != stored {
		t.Fatalf("Ensure with a resume record of another stream = %+v, %v; want the consumer created at %d, the first message the stream holds on the session's agent subject", start, err, stored)
	}
}

// With that record of another stream and nothing stored on the session's own agent subject, the
// consumer starts at the stream's end, as a session the stream holds nothing of does.
func TestAResumeRecordOfAnotherStreamWithNothingStoredStartsAtTheStreamsEnd(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_other_stream_empty"
	agent := contracts.LegacyAgentSubject(session)
	record, err := json.Marshal(SessionResumeRecord{Floor: 1, StreamID: "a stream this is not"})
	if err != nil {
		t.Fatalf("marshal the resume record: %v", err)
	}
	publishStored(t, owner, SessionResumeSubject(session), string(record))
	last := publishStored(t, owner, contracts.LegacyAgentSubject("ses_another_session"), "another session's message")
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil || !start.Created || start.StartSeq != last+1 {
		t.Fatalf("Ensure with a resume record of another stream and nothing stored = %+v, %v; want the consumer created at %d, the stream's end", start, err, last+1)
	}
}

// The resume lane is the listener's own: no session may register a topic reaching it, by name or
// through a wildcard, so no replay hands out another session's resume floor; the stream carries
// the lane where the consumer list every filter takes does not, so no consumer delivers a record.
func TestTheResumeLaneIsTheListenersOwn(t *testing.T) {
	t.Parallel()
	if subject := SessionResumeSubject("ses_abc"); subject != "notifications.envoy.resume.ses_abc" {
		t.Fatalf("SessionResumeSubject = %q", subject)
	}
	for _, topic := range []string{
		SessionResumeSubject("ses_a"),
		SessionResumeSubject("ses_b"),
		SessionResumeSubjectPrefix + "*",
		SessionResumeSubjectPrefix + ">",
	} {
		if !ReachesPrivateStreamSubject("ses_a", topic, nil) {
			t.Errorf("ReachesPrivateStreamSubject(%q, %q) = false, want true", "ses_a", topic)
		}
	}
	lane := SessionResumeSubjectPrefix + ">"
	if slices.Contains(StreamSubjects(), lane) {
		t.Errorf("StreamSubjects() = %q, want no %s among them: no consumer filter takes the lane", StreamSubjects(), lane)
	}
	if !slices.Contains(StreamCarriedSubjects(), lane) {
		t.Errorf("StreamCarriedSubjects() = %q, want %s among them", StreamCarriedSubjects(), lane)
	}
	if got := consumerFilterSubjects(StreamCarriedSubjects()); slices.Contains(got, lane) {
		t.Errorf("a consumer's filters over the stream's own subjects = %q, want no %s among them", got, lane)
	}
	if !StreamCaptures(SessionResumeSubject("ses_abc")) {
		t.Errorf("the stream does not capture %s, so no resume floor would survive a delete", SessionResumeSubject("ses_abc"))
	}
}

// A delete that is handed the consumer's info deletes from it, as the sweep does: it reads
// every session consumer in a few paged requests (ListSessionConsumers) and then deletes from
// what it read, where a delete handed nil reads the info itself. The floor it records, and the
// floor it answers, is the listed info's, so the session comes back where its delivery stopped
// either way, and so is what it answers the consumer owed: here the one message the listed
// consumer had delivered and not had acked, though by the delete it awaits an ack for a second,
// which a read of the delete's own would count. The listed consumer had nothing left to deliver:
// a consumer past the stream's last sequence reports no message pending (nats-server v2.15.1
// server/consumer.go checkNumPending).
func TestADeleteFromListedInfoRecordsAndAnswersThatInfosFloor(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_delete_listed"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	acked := publishStored(t, owner, agent, "acked")
	held := publishStored(t, owner, agent, "held")
	pull := pullSession(t, consumers, session)
	msg := next(t, pull)
	if msg.StreamSeq != acked {
		t.Fatalf("first message = %d, want %d", msg.StreamSeq, acked)
	}
	if err := msg.Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if msg := next(t, pull); msg.StreamSeq != held {
		t.Fatalf("second message = %d, want %d left unacked", msg.StreamSeq, held)
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, acked)
	waitForAckPending(t, consumers, session, 1)

	var listed map[string]*jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		listed, err = consumers.ListSessionConsumers(ctx)
		return err
	}); err != nil {
		t.Fatalf("list: %v", err)
	}
	if listed[session] == nil {
		t.Fatalf("the list holds no consumer for %s (%d listed)", session, len(listed))
	}
	if info := listed[session]; info.NumAckPending != 1 || info.NumPending != 0 {
		t.Fatalf("the list holds the consumer of %s with %d awaiting an ack and %d pending, want the held message awaiting one and nothing pending", session, info.NumAckPending, info.NumPending)
	}
	later := publishStored(t, owner, agent, "later")
	again := pullSession(t, consumers, session)
	if msg := next(t, again); msg.StreamSeq != later {
		t.Fatalf("the message after the list = %d, want %d left unacked", msg.StreamSeq, later)
	}
	again.Stop()
	waitForAckPending(t, consumers, session, 2)

	deleted, err := deleteOnceBack(ctx, consumers, session, listed[session])
	if want := (SessionConsumerDelete{Floor: acked, Deleted: true, Owed: 1}); err != nil || deleted != want {
		t.Fatalf("Delete from the listed info = %+v, %v; want %+v, the floor it recorded and what the listed consumer owed", deleted, err, want)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Info(ctx, session)
		return err
	}); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer's info after the delete = %v, want ErrSessionConsumerNotFound", err)
	}
	streamID := streamIDOf(t, consumers)
	var recordedFloor uint64
	var recorded bool
	if err := madeAgainOnceBack(ctx, func() (err error) {
		recordedFloor, recorded, err = consumers.resumeFloor(ctx, session, streamID)
		return err
	}); err != nil || !recorded || recordedFloor != deleted.Floor {
		t.Fatalf("the resume record after the delete = %d, %t, %v; want the floor %d the delete answered", recordedFloor, recorded, err, deleted.Floor)
	}
}

// A delete that finds no consumer finds one a restart deleted and did not create again
// (RestartAtFloor), and the pending start that restart left is the only position anyone holds
// for the session. So the delete records the sequence before it on the resume lane before it
// drops that start: dropping it with nothing recorded would leave the session's position
// nowhere, and the next registration would create its consumer at the stream's end, past every
// message stored since the floor. The floor it answers is that same sequence, so the caller
// that gives the consumer back gives it back there, and the consumer created from that record
// hands over what was stored since it and then a marker stored after them (requireMarkerNext). A
// session that never had a consumer has no position to record, and that delete is still no
// error, writes nothing and answers 0.
func TestADeleteThatFindsNoConsumerRecordsThePendingStartItDrops(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_delete_missing"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	acked := publishStored(t, owner, agent, "acked")
	held := publishStored(t, owner, agent, "held")
	pull := pullSession(t, consumers, session)
	first := next(t, pull)
	if first.StreamSeq != acked {
		t.Fatalf("first message = %d, want %d", first.StreamSeq, acked)
	}
	if err := first.Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if msg := next(t, pull); msg.StreamSeq != held {
		t.Fatalf("second message = %d, want %d left unacked", msg.StreamSeq, held)
	}
	pull.Stop()
	waitForAckPending(t, consumers, session, 1)
	waitForAckFloor(t, consumers, session, acked)
	waitForStoredState(t, owner, session)

	// A restart whose create faults leaves the consumer deleted and its start pending, which is
	// the state a listener killed between the two is in when the sweep reaches that session.
	consumers.SetCreateFault(func(string) error { return errors.New("the create faulted") })
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.RestartAtFloor(ctx, session, []string{agent})
		return err
	}); err == nil {
		t.Fatal("RestartAtFloor whose create faulted reported no error")
	}
	consumers.SetCreateFault(nil)
	if start, ok := consumers.pendingStart("s-" + session); !ok || start != held {
		t.Fatalf("the pending start after the faulted create = %d, %t; want %d", start, ok, held)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Info(ctx, session)
		return err
	}); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer's info after the faulted restart = %v, want it deleted", err)
	}

	deleted, err := deleteOnceBack(ctx, consumers, session, nil)
	if want := (SessionConsumerDelete{Floor: held - 1}); err != nil || deleted != want {
		t.Fatalf("a delete that found no consumer = %+v, %v; want %+v, the floor it recorded, the sequence before the pending start it dropped, and no consumer deleted", deleted, err, want)
	}
	streamID := streamIDOf(t, consumers)
	var floor uint64
	var recorded bool
	if err := madeAgainOnceBack(ctx, func() (err error) {
		floor, recorded, err = consumers.resumeFloor(ctx, session, streamID)
		return err
	}); err != nil || !recorded || floor != deleted.Floor {
		t.Fatalf("the resume record after a delete that found no consumer = %d, %t, %v; want the floor %d it answered", floor, recorded, err, deleted.Floor)
	}
	if start, ok := consumers.pendingStart("s-" + session); ok {
		t.Fatalf("the pending start after the delete = %d, want none: the next registration would undo the delete", start)
	}
	away := publishStored(t, owner, agent, "stored while the session was away")
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil || !start.Created || start.StartSeq != held {
		t.Fatalf("Ensure after the delete = %+v, %v; want the consumer created at %d, the sequence after the recorded floor", start, err, held)
	}
	again := pullSession(t, consumers, session)
	for _, want := range []uint64{held, away} {
		msg := next(t, again)
		if msg.StreamSeq != want {
			t.Fatalf("after the delete got seq %d, want %d", msg.StreamSeq, want)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	requireMarkerNext(t, owner, again, agent)

	const never = "ses_never_had_a_consumer"
	if deleted, err := deleteOnceBack(ctx, consumers, never, nil); err != nil || deleted != (SessionConsumerDelete{}) {
		t.Fatalf("Delete of a session that never had a consumer = %+v, %v; want the floor 0, nothing deleted and no error", deleted, err)
	}
	if err := madeAgainOnceBack(ctx, func() (err error) {
		_, recorded, err = consumers.resumeFloor(ctx, never, streamID)
		return err
	}); err != nil || recorded {
		t.Fatalf("the resume lane of a session that never had a consumer holds a record = %t, %v; want none written", recorded, err)
	}
}

// The threshold a listener derives stands above the bound on when its sweep deletes a consumer,
// for every set of windows a deployment runs: the sweep records the consumer's resume floor
// before it deletes and the server's own removal records nothing, so a consumer the server takes
// first costs its session every message stored while it was away. The case that the 1 hour
// backstop alone fails is a session bucket whose MaxAge stands well above the gone horizon,
// since the sweep waits for the record to leave the bucket.
func TestInactiveThresholdForStandsAboveTheSweepsBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                    string
		recordLife, reapInterval, sweepInterval time.Duration
	}{
		{"the default windows", time.Hour, time.Minute, 5 * time.Minute},
		{"a session bucket aged well above the gone horizon", 24 * time.Hour, time.Minute, 5 * time.Minute},
		{"a raised horizon and slower passes", 6 * time.Hour, 10 * time.Minute, 30 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := InactiveThresholdFor(tc.recordLife, tc.reapInterval, tc.sweepInterval)
			bound := tc.recordLife + tc.reapInterval + tc.sweepInterval
			if got <= bound {
				t.Errorf("InactiveThresholdFor(%s, %s, %s) = %s, want it above the sweep's bound of %s: the server would remove the consumer before the sweep could record its floor",
					tc.recordLife, tc.reapInterval, tc.sweepInterval, got, bound)
			}
			if got < SessionConsumerInactiveThreshold {
				t.Errorf("InactiveThresholdFor(%s, %s, %s) = %s, want at least the floor %s",
					tc.recordLife, tc.reapInterval, tc.sweepInterval, got, SessionConsumerInactiveThreshold)
			}
		})
	}
}

// It is total: a window the caller passes as zero or negative counts as zero, so no
// configuration derives a threshold below the floor the constant sets.
func TestInactiveThresholdForIsNeverBelowItsFloor(t *testing.T) {
	t.Parallel()
	if got := InactiveThresholdFor(0, 0, 0); got != SessionConsumerInactiveThreshold {
		t.Errorf("InactiveThresholdFor(0, 0, 0) = %s, want the floor %s", got, SessionConsumerInactiveThreshold)
	}
	for _, windows := range [][3]time.Duration{
		{-time.Hour, 0, 0},
		{0, -time.Minute, 0},
		{0, 0, -5 * time.Minute},
		{-time.Hour, -time.Minute, -5 * time.Minute},
		{time.Hour, -time.Minute, -5 * time.Minute},
	} {
		if got := InactiveThresholdFor(windows[0], windows[1], windows[2]); got < SessionConsumerInactiveThreshold {
			t.Errorf("InactiveThresholdFor(%s, %s, %s) = %s, want at least the floor %s",
				windows[0], windows[1], windows[2], got, SessionConsumerInactiveThreshold)
		}
	}
}

// A consumer carries the inactive threshold its connection was opened with
// (ConnectSessionConsumers's inactiveThreshold), which is how a listener gives every consumer
// the one its own windows derive (InactiveThresholdFor), and the constant where that threshold
// is zero or negative, so no configuration turns the server's backstop off. The threshold
// is given at the connection and never set after it, so no consumer is created before the
// deployment's threshold is in hand.
func TestAConsumerCarriesTheInactiveThresholdItsHandleWasOpenedWith(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	const given = 2 * time.Hour
	for _, tc := range []struct {
		name      string
		session   string
		threshold time.Duration
		want      time.Duration
	}{
		{"opened with a threshold", "ses_threshold_given", given, given},
		{"opened with none", "ses_threshold_none", 0, SessionConsumerInactiveThreshold},
		{"opened with a negative threshold", "ses_threshold_negative", -time.Minute, SessionConsumerInactiveThreshold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			consumers, err := ConnectSessionConsumers([]string{uri}, tc.threshold, nil, answered(t)...)
			if err != nil {
				t.Fatalf("connect session consumers: %v", err)
			}
			t.Cleanup(consumers.Close)
			ctx := testwait.Context(t)
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := consumers.Ensure(ctx, tc.session, []string{contracts.LegacyAgentSubject(tc.session)}, 0)
				return err
			}); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			var info *jetstream.ConsumerInfo
			if err := madeAgainOnceBack(ctx, func() (err error) {
				info, err = consumers.Info(ctx, tc.session)
				return err
			}); err != nil {
				t.Fatalf("info: %v", err)
			}
			if info.Config.InactiveThreshold != tc.want {
				t.Fatalf("the consumer's inactive threshold = %s, want the %s its handle was opened with", info.Config.InactiveThreshold, tc.want)
			}
		})
	}
}

// deleteOnceBack is consumers.Delete, made again once the connection is back where its request
// went unsent (madeAgainOnceBack).
func deleteOnceBack(ctx context.Context, consumers *SessionConsumers, sessionID string, listed *jetstream.ConsumerInfo) (deleted SessionConsumerDelete, err error) {
	err = madeAgainOnceBack(ctx, func() (err error) {
		deleted, err = consumers.Delete(ctx, sessionID, listed)
		return err
	})
	return deleted, err
}

func TestGitHubWildcardNarrowingCountsOnlyTheCICopyPassedOver(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	consumers.SetNarrowed(func(string, map[string]uint64, bool) {})
	const prefix = "notifications.github.acme.widgets"
	const ci = prefix + ".ci.>"
	for _, subject := range []string{prefix + ".pr.7", prefix + ".stream.7.read", prefix + ".ci.workflow_job.completed"} {
		publishStored(t, owner, subject, subject)
	}
	info := &jetstream.ConsumerInfo{Config: jetstream.ConsumerConfig{FilterSubject: prefix + ".>"}}
	filters := contracts.GithubTopicWithoutCI(prefix + ".>")
	for _, row := range []struct {
		name    string
		filters []string
		want    map[string]uint64
	}{
		{"without a CI follow", filters, map[string]uint64{ci: 1}},
		{"with a CI follow", append(slices.Clone(filters), prefix+".ci.workflow_job.>"), map[string]uint64{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := consumers.passedOverBy(testwait.Context(t), "s-ci-narrowing", info, row.filters, 1)
			if err != nil || !maps.Equal(got, row.want) {
				t.Fatalf("passed over %v, %v; want %v", got, err, row.want)
			}
		})
	}
}

// A narrowing whose count of passed-over messages loses its connection before the counting
// consumer's create is sent returns that loss, unsent, and changes nothing, through each call
// that narrows a session consumer's filter: the filter update (update), the fixed mode's restart
// at the ack floor (restartAtFloor) and the fresh mode's (freshRestartAtFloor). Each row cuts the
// connection just before the create sends, reads the loss as the create's, reads the session's
// consumer unchanged and no report made, and once the connection is back makes the same call
// again, as its caller's retry does: the filter is narrowed and both messages on the dropped
// subject are reported once. The restart rows leave the messages unacknowledged, so the restart
// replaces the consumer rather than keep it.
//
// The control is pendingOn answering a lost create as 0 again: the narrowing goes on and fails
// at a later request on the down connection, or reports a count without the dropped subject, and
// every row fails at its read of the loss.
func TestAPassedOverCountKeepsAnUnsentConnectionLoss(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		restart bool
		fresh   bool
	}{
		{name: "update"},
		{name: "restart_at_floor", restart: true},
		{name: "fresh_restart_at_floor", restart: true, fresh: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			// No other read of the stream's info runs in the row's account: the restart rows arm
			// their cut at the first STREAM.INFO they see, which must be the restart's own, so the
			// owner's keeper runs on a held clock and neither client refreshes its subjects.
			owner, err := ConnectOwningStream([]string{url}, answered(t, WithReplicas(1), WithKeepClock(clocktest.Held()), WithStreamSubjectsRefresh(time.Hour))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(owner.Close)
			ctx := testwait.Context(t)
			observer := testnats.Connect(t, url)
			t.Cleanup(observer.Close)
			if row.fresh {
				if _, err := consumernames.CreateSessionBucket(ctx, observer, ConnRequester{Conn: observer}, 1,
					consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
					t.Fatal(err)
				}
			}
			hold := testnats.StartReplyHold(t, url)
			var consumers *SessionConsumers
			var sendsUntilCut atomic.Int32
			// The restart rows' pulls run on a held clock (WithPullClock), so no stall judged on the
			// machine's clock ends them.
			options := answered(t, WithStreamSubjectsRefresh(time.Hour), WithPullClock(clocktest.Held()), withBeforeRequestSend(func() {
				if sendsUntilCut.Add(-1) != 0 {
					return
				}
				hold.Cut()
				// Closing after admission names this create in the loss. A swallowed loss
				// followed by a different request on the down connection must not pass.
				consumers.CloseConnection()
				testwait.Until(t, "the counting consumer's connection to read down before its send", func() (bool, bool) {
					up := consumers.client.Connected()
					return up, !up
				})
			}))
			if row.fresh {
				options = append(options, WithConsumerNames(consumernames.ModeFresh))
			}
			consumers, err = ConnectSessionConsumers([]string{hold.URL()}, 0, nil, options...)
			if err != nil {
				t.Fatal(err)
			}
			consumers.ackWait = pastTheDeadline(t)
			t.Cleanup(consumers.Close)
			t.Cleanup(hold.Restore)
			const session, dropped = "ses_count_loss", "notifications.team.count-loss"
			agent := contracts.LegacyAgentSubject(session)
			type report struct {
				sessionID string
				counts    map[string]uint64
				confirmed bool
			}
			var reports []report
			consumers.SetNarrowed(func(sessionID string, counts map[string]uint64, confirmed bool) {
				reports = append(reports, report{sessionID, maps.Clone(counts), confirmed})
			})
			start, err := consumers.Ensure(ctx, session, []string{agent, dropped}, 0)
			if err != nil {
				t.Fatal(err)
			}
			publishStored(t, owner, dropped, "one")
			publishStored(t, owner, dropped, "two")
			if row.restart {
				pull := pullSessionNamed(t, consumers, session, start.Name)
				next(t, pull)
				next(t, pull)
				pull.Stop()
				waitForAckPending(t, consumers, session, 2)
			}
			info := consumerInfo(t, consumers, session)
			filters := SessionConsumerFilters([]string{agent})
			call := func() error {
				if row.fresh {
					_, err := consumers.freshRestartAtFloor(ctx, session, []string{agent}, false)
					return err
				}
				if row.restart {
					_, err := consumers.restartAtFloor(ctx, session, []string{agent}, false)
					return err
				}
				_, err := consumers.update(ctx, session, start.Name, info, filters)
				return err
			}
			if row.restart {
				if mayKeepAtFloor(info, false) {
					t.Fatal("the restart would keep the consumer, want its unacknowledged messages to require a replacement")
				}
				streamRequests := make(chan *nats.Msg, 1)
				if _, err := observer.ChanSubscribe("$JS.API.STREAM.INFO."+Stream, streamRequests); err != nil {
					t.Fatal(err)
				}
				if err := observer.FlushWithContext(ctx); err != nil {
					t.Fatal(err)
				}
				consumers.SetInfoFault(func(string) error {
					// The restart starts its stream read beside the info read. Wait until that
					// request has sent, so only the info and the count remain before the cut.
					testwait.Receive(t, "the restart's stream info request", streamRequests)
					sendsUntilCut.Store(2)
					return nil
				})
			} else {
				sendsUntilCut.Store(1)
			}
			err = call()
			consumers.SetInfoFault(nil)
			counter := passedOverConsumerPrefix + strings.TrimPrefix(start.Name, sessionConsumerPrefix)
			if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) ||
				!strings.Contains(err.Error(), consumerAPI("CREATE", counter)) {
				t.Fatalf("the narrowing call returned %v; want the counting consumer %s's unsent create loss", err, counter)
			}
			loss := err
			unchanged, err := owner.consumerInfo(ctx, CallerSessionConsumers, start.Name)
			if err != nil {
				t.Fatalf("read the original consumer while the narrowing connection is down: %v", err)
			}
			if !unchanged.Created.Equal(info.Created) || unchanged.Config.FilterSubject != info.Config.FilterSubject ||
				!slices.Equal(unchanged.Config.FilterSubjects, info.Config.FilterSubjects) ||
				unchanged.Delivered.Consumer != info.Delivered.Consumer || unchanged.Delivered.Stream != info.Delivered.Stream ||
				unchanged.AckFloor.Consumer != info.AckFloor.Consumer || unchanged.AckFloor.Stream != info.AckFloor.Stream ||
				unchanged.NumAckPending != info.NumAckPending {
				t.Fatalf("the failed count changed the consumer: before %+v, after %+v", info, unchanged)
			}
			if len(reports) != 0 {
				t.Fatalf("the failed count reported passed-over messages: %+v", reports)
			}
			hold.Restore()
			if !Reconnected(ctx, loss) {
				t.Fatal("the counting consumer's connection did not come back")
			}
			if err := call(); err != nil {
				t.Fatalf("retry the same narrowing call after reconnect: %v", err)
			}
			narrowed := consumerInfo(t, consumers, session)
			if narrowed.Config.FilterSubject != "" || !slices.Equal(narrowed.Config.FilterSubjects, filters) {
				t.Fatalf("the retry left filters %q, %q; want only %q", narrowed.Config.FilterSubject, narrowed.Config.FilterSubjects, filters)
			}
			if len(reports) != 1 || reports[0].sessionID != session || !reports[0].confirmed ||
				!maps.Equal(reports[0].counts, map[string]uint64{dropped: 2}) {
				t.Fatalf("the retry reported %+v, want one confirmed report of both messages on %s for %s", reports, dropped, session)
			}
		})
	}
}
