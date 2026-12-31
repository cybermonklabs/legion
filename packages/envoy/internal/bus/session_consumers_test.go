package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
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
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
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
	if want := SessionConsumerFilters(nil, topics); !slices.Equal(filters, want) {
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

func TestAPassOverTheLargestValidListWeighsFewerPairsThanItHoldsFilters(t *testing.T) {
	t.Parallel()
	follows := []string{contracts.LegacyAgentSubject("ses_largest_list")}
	for issue := range 800 {
		for _, project := range []string{"AA", "INFRA"} {
			follows = append(follows, fmt.Sprintf("%s%s-%d.>", contracts.DispatchIssueTopicPrefix, project, issue+1))
		}
	}
	forms, _ := sessionConsumerForms(follows, false)
	pass := make([]filterSubject, 0, len(forms))
	for _, form := range forms {
		pass = append(pass, filterSubject{subject: form, tokens: strings.Split(form, ".")})
	}
	slices.SortFunc(pass, func(a, b filterSubject) int { return strings.Compare(a.subject, b.subject) })
	pass = compactFilters(pass)
	subjects := len(pass)
	if subjects < 3200 {
		t.Fatalf("the case built %d filters, want the two of each of 1600 issues", subjects)
	}
	reduced, merged, weighed := reduceFilterPairs(pass)
	if merged || len(reduced) != subjects {
		t.Fatalf("the pass over %d filters of which no two overlap kept %d, merged %t; want all of them", subjects, len(reduced), merged)
	}
	if weighed >= subjects {
		t.Fatalf("the pass over %d filters of which no two overlap weighed %d pairs, want fewer than it holds filters", subjects, weighed)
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

func TestDeliverSubjectIsNotStored(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{DeliverSubject("ses_abc"), RelayReplyPrefix + "n1.t1"} {
		if StreamCaptures(subject) {
			t.Fatalf("the stream captures %s", subject)
		}
	}
}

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
	if want := sizeText(limit+1, limit); !strings.Contains(err.Error(), want) {
		t.Fatalf("publish error = %q, want it to say %q", err, want)
	}
	if !consumers.client.Connection().IsConnected() {
		t.Fatalf("the refusal left the connection %v, want it connected", consumers.client.Connection().Status())
	}
	if err := consumers.Publish(ctx, frame(limit-headerBytes)); err != nil {
		t.Fatalf("publish of a frame at the max payload: %v", err)
	}
}

func sessionConsumersOnStream(t *testing.T) (*Client, *SessionConsumers) {
	t.Helper()
	uri := testnats.URL(t)
	return sessionConsumersThrough(t, uri, uri)
}

func sessionConsumersThrough(t *testing.T, uri, through string, options ...ConnectOption) (*Client, *SessionConsumers) {
	t.Helper()
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	consumers, err := ConnectSessionConsumers([]string{through}, 0, nil, answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return owner, consumers
}

func publishStored(t *testing.T, owner *Client, subject, body string) uint64 {
	t.Helper()
	ack, err := owner.JS().Publish(subject, []byte(body))
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	return ack.Sequence
}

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

func pullSession(t *testing.T, consumers *SessionConsumers, sessionID string, options ...PullOption) *SessionPull {
	t.Helper()
	ctx := testwait.Context(t)
	var pull *SessionPull
	if err := madeAgainOnceBack(ctx, func() (err error) {
		pull, err = consumers.Pull(ctx, sessionID, fixedName(t, sessionID), options...)
		return err
	}); err != nil {
		t.Fatalf("pull %s: %v", sessionID, err)
	}
	t.Cleanup(pull.Stop)
	return pull
}

func fixedName(t *testing.T, sessionID string) string {
	t.Helper()
	name, ok := SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%q names no session consumer", sessionID)
	}
	return name
}

func next(t *testing.T, pull *SessionPull) SessionMessage {
	t.Helper()
	msg, err := pull.Next(testwait.Context(t))
	if err != nil {
		t.Fatalf("the next message of consumer %s: %v", pull.name, err)
	}
	return msg
}

func pastTheDeadline(t *testing.T) time.Duration {
	t.Helper()
	deadline, bounded := t.Deadline()
	if !bounded {
		return 365 * 24 * time.Hour
	}
	return time.Until(deadline) + time.Hour
}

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

func requireAckWait(t *testing.T, consumers *SessionConsumers, sessionID string, want time.Duration) {
	t.Helper()
	info := consumerInfo(t, consumers, sessionID)
	if info.Config.AckWait != want {
		t.Fatalf("the consumer of %s carries an ack wait of %s, want %s", sessionID, info.Config.AckWait, want)
	}
}

type nextAnswer struct {
	msg SessionMessage
	err error
}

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

func requireDeliveredOnce(t *testing.T, consumers *SessionConsumers, sessionID string, want uint64) {
	t.Helper()
	info := consumerInfo(t, consumers, sessionID)
	if info.Delivered.Consumer != want || info.NumRedelivered != 0 {
		t.Fatalf("the consumer of %s made %d deliveries and delivered %d messages again, want %d deliveries, the marker's included, and none again",
			sessionID, info.Delivered.Consumer, info.NumRedelivered, want)
	}
}

// If this test fails because it is brittle, delete it.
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
	if withoutPosition(start) != (SessionConsumerStart{Name: fixedName(t, "ses_settings"), Created: true, StartSeq: 1, StreamID: streamIDOf(t, consumers), CreatedAt: info.Created}) {
		t.Fatalf("Ensure of a new consumer on an empty stream = %+v, want created at 1 with no gap, naming the consumer it created", start)
	}
	config := info.Config
	if config.Durable != "s-ses_settings" {
		t.Errorf("durable = %q, want s-ses_settings", config.Durable)
	}
	if config.AckPolicy != jetstream.AckExplicitPolicy {
		t.Errorf("ack policy = %v, want explicit", config.AckPolicy)
	}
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
	if want := []string{
		"notifications.agent.*.ses_settings",
		contracts.LegacyAgentSubject("ses_settings"),
		"notifications.dispatch.agent.*.ses_settings",
		"notifications.envoy.brokerwake.ses_settings",
		"notifications.envoy.notice.*.ses_settings",
		"notifications.github._._.merge_state.ses_settings.>",
		"notifications.github.o.r.>",
	}; !slices.Equal(config.FilterSubjects, want) {
		t.Errorf("filters = %q, want %q", config.FilterSubjects, want)
	}

	var again SessionConsumerStart
	againErr := madeAgainOnceBack(ctx, func() (err error) {
		again, err = consumers.Ensure(ctx, "ses_settings", []string{contracts.LegacyAgentSubject("ses_settings"), "notifications.github.o.r.>"}, 0)
		return err
	})
	want := SessionConsumerStart{Name: fixedName(t, "ses_settings"), StartSeq: config.OptStartSeq, PriorDelivered: info.Delivered.Stream, PriorCreated: info.Created, PriorSent: info.Delivered.Consumer, CreatedAt: info.Created}
	if againErr != nil || withoutPosition(again) != want {
		t.Fatalf("Ensure of a consumer as it stands = %+v, %v; want %+v, nothing done and its start %d", again, againErr, want, config.OptStartSeq)
	}
}

func TestRestartAtFloorNeverDeliversWhatTheStreamHeldBeforeTheConsumer(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_fresh"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent, "notifications.dispatch.issue.K-1.>"}
	oldest := publishStored(t, owner, "notifications.dispatch.issue.K-1.comment", "before 1")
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
	want := SessionConsumerStart{Name: fixedName(t, session), StartSeq: last + 1, StreamID: streamIDOf(t, consumers), AckFloor: last, FirstSeq: oldest, LastSeq: last,
		PriorDelivered: info.Delivered.Stream, PriorCreated: info.Created, PriorSent: info.Delivered.Consumer, CreatedAt: info.Created}
	if withoutPosition(start) != want {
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
	delivered := []uint64{seqs[0], seqs[1], seqs[2], seqs[4]}
	pull := pullSession(t, consumers, session)
	var first []SessionMessage
	for range delivered {
		first = append(first, next(t, pull))
	}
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
	for _, want := range []uint64{seqs[1], seqs[4]} {
		if msg := next(t, again); msg.StreamSeq != want {
			t.Fatalf("after the restart got seq %d, want %d", msg.StreamSeq, want)
		}
	}
	requireMarkerNext(t, owner, again, agent)
}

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
	kept := SessionConsumerStart{Name: fixedName(t, session), StartSeq: written + 1, StreamID: streamIDOf(t, consumers), AckFloor: written, FirstSeq: written, LastSeq: written,
		PriorDelivered: before.Delivered.Stream, PriorCreated: before.Created, PriorSent: before.Delivered.Consumer, CreatedAt: before.Created}
	if withoutPosition(start) != kept {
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

func TestRestartAtFloorWithAMessageAwaitingAnAckKeepsTheConsumerAndDeliversItAgain(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_requeued"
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
	kept := SessionConsumerStart{Name: fixedName(t, session), StartSeq: held, StreamID: streamIDOf(t, consumers), AckFloor: held - 1, Redeliver: true, Requeued: 1, FirstSeq: held, LastSeq: held,
		PriorDelivered: before.Delivered.Stream, PriorCreated: before.Created, PriorSent: before.Delivered.Consumer, CreatedAt: before.Created}
	if withoutPosition(start) != kept {
		t.Fatalf("RestartAtFloor with a message awaiting an ack = %+v, want %+v, the consumer kept at %d with the message put back", start, kept, held)
	}
	if !after.Created.Equal(before.Created) {
		t.Fatalf("the consumer created at %s was created again at %s", before.Created, after.Created)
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

func TestARestartPutsUnackedMessagesBackAfterAnotherStoppedBetweenItsTwoUpdates(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"fixed", "fresh"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var owner *Client
			var consumers *SessionConsumers
			if mode == "fresh" {
				owner, consumers, _ = freshSessionConsumersOnStream(t)
			} else {
				owner, consumers = sessionConsumersOnStream(t)
			}
			ctx := testwait.Context(t)
			session := "ses_stopped_between_" + mode
			filters := []string{contracts.LegacyAgentSubject(session)}
			created, err := consumers.Ensure(ctx, session, filters, 0)
			if err != nil {
				t.Fatalf("ensure: %v", err)
			}
			var held []uint64
			for i := range 3 {
				held = append(held, publishStored(t, owner, filters[0], fmt.Sprintf("held %d", i)))
			}
			pull := pullSessionNamed(t, consumers, session, created.Name)
			for _, want := range held {
				requireNext(t, pull, want, "the messages stored for the session")
			}
			pull.Stop()
			waitForAckPending(t, consumers, session, len(held))

			short := consumerInfo(t, consumers, session).Config
			short.AckWait = requeueAckWait
			if _, err := consumers.upsert(ctx, created.Name, short, "update"); err != nil {
				t.Fatalf("the first of the two updates: %v", err)
			}
			listed := consumerInfo(t, consumers, session)
			if _, kept, err := consumers.KeepListed(ctx, session, filters, listed); err != nil || kept {
				t.Fatalf("KeepListed of a consumer left with an ack wait of %s = %t, %v; want it left to RestartAtFloor", listed.Config.AckWait, kept, err)
			}
			start, err := consumers.RestartAtFloor(ctx, session, filters)
			if err != nil {
				t.Fatalf("restart at floor: %v", err)
			}
			if start.Created || start.Requeued == 0 || start.Name != created.Name || !start.CreatedAt.Equal(created.CreatedAt) {
				t.Fatalf("RestartAtFloor = %+v, want the consumer %s kept with its messages put back", start, created.Name)
			}
			requireAckWait(t, consumers, session, consumers.ackWait)
			later := publishStored(t, owner, filters[0], "later")
			again := pullSessionNamed(t, consumers, session, start.Name)
			for _, want := range append(held, later) {
				requireNext(t, again, want, "each unacknowledged message in stream order, then the new one")
			}
		})
	}
}

func leaveOneUnconfirmed(t *testing.T, owner *Client, consumers *SessionConsumers, session string, filters []string) uint64 {
	t.Helper()
	if _, err := consumers.Ensure(testwait.Context(t), session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, filters[0], "held")
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, held, "the message stored for the session")
	pull.Stop()
	waitUntil(t, "the message to await its ack with no pull request waiting", func() (bool, string) {
		info := consumerInfo(t, consumers, session)
		return info.NumAckPending == 1 && info.NumWaiting == 0, fmt.Sprintf("NumAckPending %d, NumWaiting %d", info.NumAckPending, info.NumWaiting)
	})
	return held
}

const relayRequeueRepeats = 2

func requirePutBack(t *testing.T, consumers *SessionConsumers, session string, filters []string, start SessionConsumerStart, held uint64) *SessionPull {
	t.Helper()
	ctx := testwait.Context(t)
	for range relayRequeueRepeats {
		pull := pullSession(t, consumers, session)
		came, err := pull.AwaitRequeued(ctx, start)
		if err != nil {
			t.Fatalf("await the message that the restart had the server put back: %v", err)
		}
		if came > 0 {
			requireNext(t, pull, held, "the unconfirmed message, which the server put back")
			return pull
		}
		pull.Stop()
		if start, err = consumers.RestartAtFloor(ctx, session, filters); err != nil {
			t.Fatalf("restart again: %v", err)
		}
	}
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, held, "the unconfirmed message, once the restart was repeated as often as a relay repeats it")
	return pull
}

var twoFollows = []string{"notifications.team.late-left", "notifications.team.late-kept"}

func giveUpUpdate(t *testing.T, fake *clocktest.Fake, sent func(), update func(ctx context.Context) error) {
	t.Helper()
	call, cancel := clock.WithShownTimeout(fake, testwait.Context(t), SessionConsumerCallTimeout)
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- update(call) }()
	sent()
	fake.Advance(SessionConsumerCallTimeout)
	if err := testwait.Receive(t, "the update to end with its call", ended); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the update that got no answer = %v, want the end of its call", err)
	}
}

func TestAPlanTheConsumerStillShowsIsSentWhileAnEarlierUpdateIsUnanswered(t *testing.T) {
	t.Parallel()
	const session = "ses_late_update"
	ctx := testwait.Context(t)
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("CREATE", fixedName(t, session)))
	fake := clocktest.New(time.Now())
	_, consumers := sessionConsumersThrough(t, uri, relay.URL(), WithClock(fake))
	if _, err := consumers.Ensure(ctx, session, twoFollows, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	followed := consumerInfo(t, consumers, session).Config.FilterSubjects

	release := make(chan struct{})
	unhold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unhold)
	relay.HoldNext(release)
	giveUpUpdate(t, fake, func() {
		testwait.Until(t, "the update without the left topic to be sent", func() (int, bool) {
			sent := relay.Sent()
			return sent, sent == 1
		})
	}, func(call context.Context) error { return consumers.UpdateFilter(call, session, twoFollows[1:]) })

	land := sync.OnceFunc(func() {
		unhold()
		testwait.Until(t, "the held update to land", func() ([]string, bool) {
			shown := consumerInfo(t, consumers, session).Config.FilterSubjects
			return shown, len(shown) < len(followed)
		})
	})
	consumers.SetUpdateFault(func(string) error {
		land()
		return nil
	})
	start, err := consumers.Ensure(ctx, session, twoFollows, 0)
	if err != nil {
		t.Fatalf("ensure the topic followed again: %v", err)
	}
	land()
	if shown := consumerInfo(t, consumers, session).Config.FilterSubjects; !slices.Equal(shown, followed) {
		t.Fatalf("the consumer filters on %v once the update that got no answer has landed, want %v: the call after it answered that the topics are in place", shown, followed)
	}
	if !start.Updated {
		t.Fatalf("Ensure over an unanswered update = %+v, want it to say that it sent an update", start)
	}
	again, err := consumers.Ensure(ctx, session, twoFollows, 0)
	if sent := relay.Sent(); err != nil || again.Updated || sent != 2 {
		t.Fatalf("Ensure of the same topics once more = %+v, %v, with %d updates sent since the first; want the held one and the one over it alone", again, err, sent)
	}
}

func TestAReadThatFindsNoConsumerForgetsItsUnansweredFilterUpdate(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	for _, row := range []struct {
		name string
		want error
		call func(session string) error
	}{
		{"ensure", nil, func(session string) error {
			_, err := consumers.Ensure(ctx, session, twoFollows, 0)
			return err
		}},
		{"delete", nil, func(session string) error {
			_, err := consumers.Delete(ctx, session, nil)
			return err
		}},
		{"filter", ErrSessionConsumerNotFound, func(session string) error { return consumers.UpdateFilter(ctx, session, twoFollows) }},
		{"restart", ErrSessionConsumerNotFound, func(session string) error {
			_, err := consumers.RestartAtFloor(ctx, session, twoFollows)
			return err
		}},
	} {
		session := "ses_gone_" + row.name
		created, err := consumers.Ensure(ctx, session, twoFollows, 0)
		if err != nil {
			t.Fatalf("%s: ensure: %v", row.name, err)
		}
		consumers.setFilterUnanswered(created.Name, unansweredFilter{filters: twoFollows[1:]})
		if err := owner.JS().DeleteConsumer(Stream, created.Name); err != nil {
			t.Fatalf("%s: delete the consumer as another listener does: %v", row.name, err)
		}
		if err := row.call(session); !errors.Is(err, row.want) {
			t.Fatalf("%s of a session whose consumer is gone = %v, want %v", row.name, err, row.want)
		}
		if left := consumers.filterUnanswered(created.Name); left.filters != nil {
			t.Errorf("%s found no consumer and left its unanswered filter update %v, want none", row.name, left.filters)
		}
	}
}

func TestAnUpdateOverAnUnansweredOneIsInPlaceOnceTheConsumerShowsIt(t *testing.T) {
	t.Parallel()
	const session = "ses_late_update_over"
	ctx := testwait.Context(t)
	uri := testnats.URL(t)
	hold := testnats.StartReplyHold(t, uri)
	fake := clocktest.New(time.Now())
	owner, consumers := sessionConsumersThrough(t, uri, hold.URL(), WithClock(fake))
	if _, err := consumers.Ensure(ctx, session, twoFollows, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	name := fixedName(t, session)
	consumers.setFilterUnanswered(name, unansweredFilter{filters: SessionConsumerFilters(SessionOwnSubjects(session), twoFollows[1:])})

	held := hold.Hold(consumerAPI("CREATE", name))
	giveUpUpdate(t, fake, func() {
		testwait.Receive(t, "the server's answer to the update to be withheld", held.Withheld())
	}, func(call context.Context) error { return consumers.UpdateFilter(call, session, twoFollows) })
	hold.Release()

	calls := spyOnConsumerCalls(t, owner.Connection())
	start, err := consumers.Ensure(ctx, session, twoFollows, 0)
	if err != nil || start.Updated {
		t.Fatalf("Ensure once the server had made the update = %+v, %v; want the topics found in place", start, err)
	}
	calls.settle(t, owner.Connection())
	calls.mu.Lock()
	written := slices.Clone(calls.creates)
	calls.mu.Unlock()
	if len(written) != 0 {
		t.Fatalf("Ensure wrote the consumers %q, want no write: where each update outlasts its call, every registration would be refused", written)
	}
}

func TestAFilterUpdateIsSentOnceForAChangeAndNeverForARepeat(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"fixed", "fresh"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var owner *Client
			var consumers *SessionConsumers
			if mode == "fresh" {
				owner, consumers, _ = freshSessionConsumersOnStream(t)
			} else {
				owner, consumers = sessionConsumersOnStream(t)
			}
			ctx := testwait.Context(t)
			session := "ses_one_update_" + mode
			created, err := consumers.Ensure(ctx, session, twoFollows[:1], 0)
			if err != nil {
				t.Fatalf("ensure: %v", err)
			}
			calls := spyOnConsumerCalls(t, owner.Connection())
			for _, step := range []struct {
				what       string
				follows    []string
				unanswered []string
				want       int
			}{
				{what: "a repeat of the first topics", follows: twoFollows[:1]},
				{what: "a topic more", follows: twoFollows, want: 1},
				{what: "a repeat with the topic more", follows: twoFollows},
				{what: "a topic less", follows: twoFollows[1:], want: 1},
				{what: "a repeat with the topic less", follows: twoFollows[1:]},
				{what: "the same topics over an unanswered update to others", follows: twoFollows[1:], unanswered: twoFollows, want: 1},
				{what: "a repeat after the answer to that update", follows: twoFollows[1:]},
			} {
				if step.unanswered != nil {
					consumers.setFilterUnanswered(created.Name, unansweredFilter{filters: SessionConsumerFilters(SessionOwnSubjects(session), step.unanswered)})
				}
				calls.reset()
				start, err := consumers.Ensure(ctx, session, step.follows, 0)
				if err != nil {
					t.Fatalf("%s: %v", step.what, err)
				}
				calls.settle(t, owner.Connection())
				calls.mu.Lock()
				written := len(calls.creates)
				calls.mu.Unlock()
				if written != step.want || start.Updated != (step.want == 1) {
					t.Fatalf("%s sent %d updates and answered %+v, want %d updates", step.what, written, start, step.want)
				}
			}
		})
	}
}

func TestAPullHandsOnReturnedMessagesInStreamOrderWhateverOrderTheyReachedTheQueue(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_returned_order"
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	var stored []uint64
	for i := range 4 {
		stored = append(stored, publishStored(t, owner, filters[0], fmt.Sprintf("held %d", i)))
	}
	pull := pullSession(t, consumers, session)
	var held []SessionMessage
	for _, want := range stored {
		held = append(held, requireNext(t, pull, want, "the messages stored for the session"))
	}
	pull.Stop()
	for _, i := range []int{3, 1} {
		if err := held[i].NakWithDelay(0); err != nil {
			t.Fatalf("return message %d: %v", stored[i], err)
		}
	}
	waitForAckPending(t, consumers, session, len(stored))
	start, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil || start.Requeued != len(stored) {
		t.Fatalf("RestartAtFloor = %+v, %v; want %d messages put back", start, err, len(stored))
	}
	stored = append(stored, publishStored(t, owner, filters[0], "later"))
	again := pullSession(t, consumers, session, PullRequeued(start.Requeued))
	if came, err := again.AwaitRequeued(ctx, start); err != nil || came != start.Requeued {
		t.Fatalf("AwaitRequeued = %d, %v; want the %d that the restart had put back", came, err, start.Requeued)
	}
	for _, want := range stored {
		requireNext(t, again, want, "in stream order, although two reached the server's queue before the others")
	}
}

func TestAConsumerMadeAgainKnowsWhatTheOneBeforeItHandedOut(t *testing.T) {
	t.Parallel()
	restart := func(ctx context.Context, consumers *SessionConsumers, session string, filters []string) (SessionConsumerStart, error) {
		return consumers.RestartAtFloorDroppingUnfollowed(ctx, session, filters)
	}
	deleted := func(ctx context.Context, consumers *SessionConsumers, session string, filters []string) (SessionConsumerStart, error) {
		if _, err := consumers.Delete(ctx, session, nil); err != nil {
			return SessionConsumerStart{}, err
		}
		return consumers.Ensure(ctx, session, filters, 0)
	}
	for _, row := range []struct {
		name         string
		again        func(ctx context.Context, consumers *SessionConsumers, session string, filters []string) (SessionConsumerStart, error)
		acknowledged bool
	}{
		{"by a restart", restart, false},
		{"after a delete", deleted, false},
		{"after a delete, with each message acknowledged", deleted, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			const session = "ses_handed_out"
			filters := []string{contracts.LegacyAgentSubject(session)}
			if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			stored := []uint64{publishStored(t, owner, filters[0], "first"), publishStored(t, owner, filters[0], "second")}
			pull := pullSession(t, consumers, session)
			for _, want := range stored {
				msg := requireNext(t, pull, want, "the messages stored for the session")
				if row.acknowledged {
					if err := msg.Ack(); err != nil {
						t.Fatalf("acknowledge the message at %d: %v", want, err)
					}
				}
			}
			pull.Stop()
			pending, handedOut := len(stored), stored[1]
			if row.acknowledged {
				pending, handedOut = 0, 0
			}
			waitForAckPending(t, consumers, session, pending)
			made, err := row.again(ctx, consumers, session, filters)
			if err != nil || !made.Created {
				t.Fatalf("UNKNOWN: the consumer's next start is %+v (%v), want it made again", made, err)
			}
			later := publishStored(t, owner, filters[0], "later")
			kept, err := consumers.RestartAtFloor(ctx, session, filters)
			if err != nil || kept.Created {
				t.Fatalf("UNKNOWN: the start after that is %+v (%v), want the consumer kept", kept, err)
			}
			if made.HandedOut != handedOut || kept.HandedOut != handedOut {
				t.Fatalf("the consumer that was made again says that the one before it handed out mail through %d, and through %d at its next start, want %d", made.HandedOut, kept.HandedOut, handedOut)
			}
			again := pullSession(t, consumers, session, PullRequeued(len(stored)))
			if !row.acknowledged {
				for i, want := range stored {
					msg := requireNext(t, again, want, "the messages that the consumer before it handed out")
					if !kept.HandedOutBefore(msg) {
						t.Errorf("the message at %d counts as one that was never handed out", want)
					}
					if i == 0 {
						testwait.Eventually(t, "the pull to hold the second message as one that was handed out before", func() bool { return again.AwaitHandedOut(ctx, kept) })
					} else if again.AwaitHandedOut(ctx, kept) {
						t.Errorf("after the message at %d the pull says that the next one was handed out before, want none", want)
					}
				}
			}
			if msg := requireNext(t, again, later, "the message stored since"); kept.HandedOutBefore(msg) {
				t.Errorf("the message at %d was never handed out before and counts as one that was", later)
			}
		})
	}
}

func TestARestartKeepsNoConsumerThatDeliveredPastTheStreamsEnd(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_delivered_past_end"
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, filters[0], "held")
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, held, "the message stored for the session")
	pull.Stop()
	info := waitForAckPending(t, consumers, session, 1)
	info.Delivered.Stream = held + 100
	consumers.pastEndWait = time.Millisecond

	start, cause, past, err := consumers.keepAtFloor(ctx, session, info.Name, info, SessionConsumerFilters(SessionOwnSubjects(session), filters), consumers.joinStreamRead())
	if err != nil || cause != recreatePastStreamEnd || past != nil {
		t.Fatalf("keepAtFloor of a consumer that delivered through %d of a stream that ends at %d, its floor at %d = %+v, %q, %+v, %v; want it made again for %q, and its start after the floor not judged past the end",
			info.Delivered.Stream, held, held-1, start, cause, past, err, recreatePastStreamEnd)
	}
}
func waitUntil(t *testing.T, want string, ready func() (bool, string)) {
	t.Helper()
	testwait.Until(t, want, func() (string, bool) {
		done, got := ready()
		return got, done
	})
}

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

func waitForStoredState(t *testing.T, owner *Client, sessionID string) {
	t.Helper()
	name, ok := SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	testnats.AwaitConsumerStored(t, owner.Connection(), Stream, name)
}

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
	kept := SessionConsumerStart{Name: fixedName(t, session), StartSeq: gone[0], Gap: true, StreamID: streamIDOf(t, consumers), AckFloor: gone[0] - 1, FirstSeq: last, LastSeq: last,
		PriorDelivered: before.Delivered.Stream, PriorCreated: before.Created, PriorSent: before.Delivered.Consumer, CreatedAt: before.Created}
	if withoutPosition(start) != kept {
		t.Fatalf("RestartAtFloor below the stream's first sequence = %+v, want %+v, it kept at %d with a gap", start, kept, gone[0])
	}

	var seeded SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		seeded, err = consumers.Ensure(ctx, "ses_seeded", []string{contracts.LegacyAgentSubject("ses_seeded")}, gone[0])
		return err
	}); err != nil {
		t.Fatalf("ensure seeded: %v", err)
	}
	if want := (SessionConsumerStart{Name: fixedName(t, "ses_seeded"), Created: true, StartSeq: gone[0], Gap: true, StreamID: streamIDOf(t, consumers), AckFloor: gone[0] - 1, FirstSeq: last, LastSeq: last,
		CreatedAt: consumerInfo(t, consumers, "ses_seeded").Created}); withoutPosition(seeded) != want {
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
		want := SessionConsumerStart{Name: fixedName(t, ids[i]), StartSeq: seqs[i], Gap: i < gone, StreamID: streamID, AckFloor: seqs[i] - 1, FirstSeq: seqs[gone], LastSeq: seqs[sessions-1],
			PriorDelivered: before[i].Delivered.Stream, PriorCreated: before[i].Created, PriorSent: before[i].Delivered.Consumer, CreatedAt: before[i].Created}
		if errs[i] != nil || withoutPosition(starts[i]) != want {
			t.Errorf("RestartAtFloor of %s = %+v, %v; want %+v", ids[i], starts[i], errs[i], want)
		}
	}
}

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
	for i := range SessionConsumerMaxAckPending + 76 {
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
		t.Fatalf("a pull across several batches delivered %d messages out of order or not each once", len(got))
	}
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

// If this test fails because it is brittle, delete it.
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

func TestASetPullStallHoldsAPullPastTwiceItsHeartbeat(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	held := clocktest.New(time.Now())
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, WithPullClock(held))
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.pullHeartbeat = 200 * time.Millisecond
	const stall = time.Hour
	consumers.SetPullStall(stall)
	ctx := testwait.Context(t)
	const sessionID = "ses_pull_past_twice_its_heartbeat"
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure %s: %v", sessionID, err)
	}
	start := held.Now()
	pull := pullSession(t, consumers, sessionID)
	_, handed := nextUntilCancelled(t, pull, func(answered <-chan nextAnswer) {
		t.Helper()
		armed := held.AwaitArmedWhere(t, "the pull's stall armed on its pull clock", func(armed []time.Time) bool { return len(armed) > 0 })
		if want := held.Now().Add(stall); len(armed) != 1 || !armed[0].Equal(want) {
			t.Fatalf("the pull armed its stall for %v on its pull clock, want once for %s, the clock's time plus the stall of %s that SetPullStall set, not twice its heartbeat of %s",
				armed, want.Format(time.RFC3339Nano), stall, consumers.pullHeartbeat)
		}
		held.Advance(2*consumers.pullHeartbeat + time.Millisecond)
		floor := start.Add(stall)
		held.AwaitArmedWhere(t, "the pull's stall armed no earlier than "+floor.Format(time.RFC3339Nano)+", the start plus the set stall", func(armed []time.Time) bool {
			return slices.ContainsFunc(armed, func(at time.Time) bool { return !at.Before(floor) })
		})
		select {
		case got := <-answered:
			t.Fatalf("the pull answered %+v once its pull clock passed twice its heartbeat of %s, want nothing under the stall of %s that SetPullStall set", got, consumers.pullHeartbeat, stall)
		default:
		}
	})
	if handed {
		t.Fatalf("the pull was handed a message, want nothing until its Next was cancelled")
	}
}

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
	want := []string{
		"notifications.agent.*." + session,
		agent,
		"notifications.dispatch.agent.*." + session,
		"notifications.envoy.brokerwake." + session,
		"notifications.envoy.notice.*." + session,
		"notifications.github._._.merge_state." + session + ".>",
	}
	if !slices.Equal(info.Config.FilterSubjects, want) {
		t.Fatalf("filters after UpdateFilter = %q, want only %s in both forms and the session's other own subjects, %q", info.Config.FilterSubjects, agent, want)
	}
	if err := madeAgainOnceBack(ctx, func() error { return consumers.UpdateFilter(ctx, "ses_missing", []string{agent}) }); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("UpdateFilter of a missing consumer = %v, want ErrSessionConsumerNotFound", err)
	}
}

func TestAFilterChangeReportsPatternsThatLoseCoverage(t *testing.T) {
	t.Parallel()
	const session = "ses_passed_over_once"
	const everyDispatch, infraForms, infra = "notifications.dispatch.>", "notifications.dispatch.agent.INFRA.>", "notifications.dispatch.*.INFRA.>"
	for _, row := range []struct {
		name                  string
		before, follows, want []string
	}{
		{"a broad pattern partially covered by narrower follows", []string{everyDispatch}, []string{infra}, []string{everyDispatch}},
		{"a pattern partially covered by overlapping follows", []string{infraForms}, []string{"notifications.dispatch.*.INFRA." + session}, []string{infraForms}},
		{"the same follow, from its own filters to the session's", followFilters(session, []string{infra}), []string{infra}, nil},
		{"disjoint lengths together keep all subjects", []string{"notifications.team.>"}, []string{"notifications.team.*", "notifications.team.*.>"}, nil},
		{"missing one length leaves a hole", []string{"notifications.team.>"}, []string{"notifications.team.*", "notifications.team.*.*.>"}, []string{"notifications.team.>"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			addSessionConsumer(t, owner.JS(), session, row.before, 1)
			var reports [][]string
			consumers.SetNarrowed(func(_ string, dropped []string, _ bool) {
				reports = append(reports, slices.Clone(dropped))
			})
			if err := consumers.UpdateFilter(testwait.Context(t), session, row.follows); err != nil {
				t.Fatalf("change the filters: %v", err)
			}
			switch {
			case row.want == nil && len(reports) != 0:
				t.Fatalf("the change reported %v dropped patterns, want nothing", reports)
			case row.want != nil && (len(reports) != 1 || !slices.Equal(reports[0], row.want)):
				t.Fatalf("the change reported %v dropped patterns, want %v once", reports, row.want)
			}
		})
	}
}

const controlDeliveries = 3

const inProgressRounds = 24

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
	if want := (SessionConsumerDelete{Floor: last, CreatedAt: info.Created, Deleted: true}); deleted != want {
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
	pull := pullSession(t, consumers, session, PullRequeued(3))
	first := next(t, pull)
	if first.StreamSeq != stored[0] {
		t.Fatalf("the first message is %d, want %d", first.StreamSeq, stored[0])
	}
	if err := first.Ack(); err != nil {
		t.Fatalf("ack %d: %v", first.StreamSeq, err)
	}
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

func waitForQueued(t *testing.T, pull *SessionPull, want int) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("the pull of consumer %s to hold %d messages unread", pull.name, want), func() (bool, string) {
		pull.mu.Lock()
		held := len(pull.queue)
		pull.mu.Unlock()
		return held == want, fmt.Sprintf("it holds %d", held)
	})
}

// If this test fails because it is brittle, delete it.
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
	mine, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect a session consumers connection of this row's own: %v", err)
	}
	t.Cleanup(mine.Close)
	var pull *SessionPull
	if err := madeAgainOnceBack(ctx, func() (err error) {
		pull, err = mine.Pull(ctx, session, fixedName(t, session), PullRequeued(3))
		return err
	}); err != nil {
		t.Fatalf("pull %s: %v", session, err)
	}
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

// If this test fails because it is brittle, delete it.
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
	pull := pullSession(t, consumers, session, PullRequeued(2))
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

var errTestCallerStopped = errors.New("the row's first caller stopped waiting")

type detachFlushes struct {
	mu   sync.Mutex
	ends []SessionPullFlushEnd
}

func (f *detachFlushes) add(end SessionPullFlushEnd) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ends = append(f.ends, end)
}

func (f *detachFlushes) seen() []SessionPullFlushEnd {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ends)
}

// If this test fails because it is brittle, delete it.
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
	pull := pullSession(t, consumers, session, PullRequeued(2))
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

// If this test fails because it is brittle, delete it.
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
	pull := pullSession(t, consumers, session, PullRequeued(2))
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
	pull := pullSession(t, consumers, "ses_absent")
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

// TestAPullThatNoServerTookAsksAgainWhileTheServerHoldsTheConsumer holds a pull to what a 503 says:
// no server took the request, which the server answers for a consumer it does not hold and, around a
// change of the consumer's leader, for one it holds. The pull's first request goes out before the
// consumer is made, so the server answers it 503, and the consumer is made before the pull reads
// that answer: the pull reads the consumer, finds it, and asks again.
func TestAPullThatNoServerTookAsksAgainWhileTheServerHoldsTheConsumer(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_untaken_pull"
	agent := contracts.LegacyAgentSubject(session)
	pull := pullSession(t, consumers, session)
	awaitUntaken(t, pull, "the server's 503 to the pull's first request, sent before the consumer was made")
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	stored := publishStored(t, owner, agent, "stored once the server holds the consumer")
	requireNext(t, pull, stored, "a 503 says that no server took the request, and the server holds the consumer the pull asks again")
}

func awaitUntaken(t *testing.T, pull *SessionPull, what string) {
	t.Helper()
	if answer := testwait.Until(t, what, func() (string, bool) {
		pull.mu.Lock()
		defer pull.mu.Unlock()
		for _, msg := range pull.queue {
			switch status, _ := pullStatus(msg); status {
			case pullStatusNoResponders:
				return "503", true
			case "":
				return "a message", true
			}
		}
		return fmt.Sprintf("%d answers queued, none a 503", len(pull.queue)), false
	}); answer != "503" {
		t.Fatalf("control: the pull's first request was answered with %s, want %s", answer, what)
	}
}

// TestAPullSentWhileItsConsumersLeaderIsGoneHandsOverOnceAnotherLeads holds a pull to a change of its
// consumer's leader. The member that the pull is connected to stays up, and the other two stop,
// the consumer's leader last, with the routes held while it stops, so that the leadership it hands
// on reaches no member that can take it. No member can then lead the consumer, and once the pull's
// member holds no subscription to the consumer's pull subject, its own or routed, it answers the
// pull's first request 503 while the cluster holds the consumer. A stopped member then starts
// again, and the pull hands over the message once the leader that the two members elect takes its
// requests.
func TestAPullSentWhileItsConsumersLeaderIsGoneHandsOverOnceAnotherLeads(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	owner, consumers := clusterSessionConsumers(t, cluster)
	ctx := testwait.Context(t)
	const session = "ses_pull_leader_gone"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	stored := publishStored(t, owner, agent, "stored before the consumer's leader stops")
	name := fixedName(t, session)
	client := consumers.client.Connection().ConnectedServerName()
	led := testnats.AwaitConsumerCopies(t, consumers.client.JS(), Stream, name, 3)
	if led.Cluster.Leader == client {
		moveConsumerLeader(t, owner.Conn, owner.JS(), name)
		led = testnats.AwaitConsumerCopies(t, consumers.client.JS(), Stream, name, 3)
	}
	leader, member := cluster.Member(led.Cluster.Leader), cluster.Member(client)
	if leader < 0 || member < 0 || leader == member {
		t.Fatalf("control: the consumer is led by %q, want a member other than the pull's %q", led.Cluster.Leader, client)
	}
	follower := 3 - leader - member
	subject := consumerAPI("MSG.NEXT", name)
	testwait.Until(t, "control: member "+client+" to hold a subscription to "+subject, func() (string, bool) {
		takers, err := pullTakers(t, cluster.Servers[member], subject)
		return fmt.Sprintf("%v (%v)", takers, err), err == nil && len(takers) > 0
	})
	cluster.Servers[follower].Stop(t)
	thaw := cluster.FreezeRoutes(t)
	t.Cleanup(thaw)
	cluster.Servers[leader].Stop(t)
	thaw()
	testwait.Until(t, "member "+client+", the only member running, to hold no subscription to "+subject, func() (string, bool) {
		takers, err := pullTakers(t, cluster.Servers[member], subject)
		return fmt.Sprintf("%v (%v)", takers, err), err == nil && len(takers) == 0
	})
	pull := pullSession(t, consumers, session)
	awaitUntaken(t, pull, "a 503 of member "+client+", the only member running")
	cluster.Servers[follower].Start(t)
	requireNext(t, pull, stored, "the cluster holds the consumer, and the leader that two members elect takes the pull's requests")
}

func pullTakers(t *testing.T, member *testnats.Server, subject string) ([]string, error) {
	t.Helper()
	var subs natsserver.Subsz
	query := url.Values{"subs": {"1"}, "acc": {natsserver.DEFAULT_GLOBAL_ACCOUNT}, "test": {subject}}
	if err := readMonitor(t, member, "/subsz?"+query.Encode(), &subs); err != nil {
		return nil, err
	}
	var takers []string
	for _, sub := range subs.Subs {
		if sub.Subject == subject {
			takers = append(takers, "its own")
		}
	}
	var routes natsserver.Routez
	if err := readMonitor(t, member, "/routez?subs=1", &routes); err != nil {
		return nil, err
	}
	for _, route := range routes.Routes {
		if slices.Contains(route.Subs, subject) {
			takers = append(takers, "routed from "+route.RemoteName)
		}
	}
	return takers, nil
}

func readMonitor(t *testing.T, member *testnats.Server, path string, into any) error {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, member.MonitorURL()+path, nil)
	if err != nil {
		t.Fatalf("ask member %s for %s: %v", member.Name(), path, err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("member %s answered %s for %s", member.Name(), response.Status, path)
	}
	return json.NewDecoder(response.Body).Decode(into)
}

// TestAPullWhoseRequestsNoServerTakesEndsStalledAtTwoHeartbeatIntervals holds a pull whose reads of
// its consumer never find it gone to the bound on untaken requests: two heartbeat intervals since
// the first 503, on the pull's clock. Where each read is refused at once, the waits between the
// requests double from 50 ms, and the last one ends at the bound, with no request after it. Where
// no server answers a read, each read ends at its own bound of a second, and the pull ends stalled
// once a read ends past the bound. Either way the error names the read's failure, and a caller
// that checks for its own context's deadline cannot take it for one.
func TestAPullWhoseRequestsNoServerTakesEndsStalledAtTwoHeartbeatIntervals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session string
		refused       error
		steps         []time.Duration
		requests      uint64
		read          string
	}{
		{
			name: "the read of the consumer is refused", session: "ses_untaken_refused",
			refused: errors.New("the read of the consumer was refused"),
			steps:   refusedSteps, requests: 6, read: "the read of the consumer was refused",
		},
		{
			name: "no server answers the read of the consumer", session: "ses_untaken_unanswered",
			steps:    []time.Duration{time.Second, 1050 * time.Millisecond, 2050 * time.Millisecond},
			requests: 2, read: context.DeadlineExceeded.Error(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := startUntakenPull(t, tc.session, tc.refused)
			rig.advance(t, rig.answered, rig.beats.Now(), tc.steps)
			got := testwait.Receive(t, "the end of the pull whose requests went untaken for two heartbeat intervals", rig.answered)
			if !errors.Is(got.err, ErrSessionPullStalled) || errors.Is(got.err, context.DeadlineExceeded) || !strings.Contains(fmt.Sprint(got.err), tc.read) {
				t.Fatalf("Next of a pull no server takes = %+v, %v; want ErrSessionPullStalled naming the read's failure %q, and no deadline of the caller's", got.msg, got.err, tc.read)
			}
			if rig.pull.requests != tc.requests {
				t.Fatalf("the pull sent %d requests, want %d: the first, and one after each wait that ended before two heartbeat intervals had passed since the first 503", rig.pull.requests, tc.requests)
			}
		})
	}
}

// TestAPullWhoseConnectionIsLostAfterA503EndsWithTheLoss holds a pull to the loss of its connection
// while it answers a 503: during its read of the consumer, which no server answers, and during its
// wait before the next request, with the pull's clock held so that only the loss can end either.
// The pull ends with ErrSessionPullReconnected, the error with which a caller starts it again, and
// sends no request on the connection that replaced the lost one.
func TestAPullWhoseConnectionIsLostAfterA503EndsWithTheLoss(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session string
		refused       error
	}{
		{name: "during the read of the consumer, which no server answers", session: "ses_untaken_lost_reading"},
		{name: "during the wait before the next request", session: "ses_untaken_lost_waiting", refused: errors.New("the read of the consumer was refused")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := startUntakenPull(t, tc.session, tc.refused)
			if tc.refused == nil {
				testwait.UntilBeforeAnswer(t, "the pull's read of the consumer to reach the relay that withholds it", "the pull's Next", rig.answered, rig.readWithheld)
			} else {
				at := rig.beats.Now().Add(50 * time.Millisecond)
				testwait.UntilBeforeAnswer(t, "the pull's wait after a 503 armed for "+at.Format(time.RFC3339Nano), "the pull's Next", rig.answered, armedFor(rig.beats, at))
			}
			if err := rig.consumers.ForceReconnect(); err != nil {
				t.Fatalf("reconnect: %v", err)
			}
			got := testwait.Receive(t, "the end of the pull whose connection was lost after a 503", rig.answered)
			if !errors.Is(got.err, ErrSessionPullReconnected) {
				t.Fatalf("Next of a pull whose connection was lost after a 503 = %+v, %v; want ErrSessionPullReconnected", got.msg, got.err)
			}
			if rig.pull.requests != 1 {
				t.Fatalf("the pull sent %d requests, want only the first, which the server answered 503", rig.pull.requests)
			}
		})
	}
}

// TestAPullWhoseCallEndsAfterA503KeepsItsWaitAndItsBound ends a call of a pull by the call's
// context after a 503, with the pull's clock held: during the wait before the next request, with
// each read of the consumer refused at once, and during a read of the consumer that no server
// answers. The wait and the bound on untaken requests outlast that call. A later call before the
// bound sends no request until the wait is over, and the waits go on doubling up to the bound, as
// for a pull whose call no context ended. A later call after the bound ends with
// ErrSessionPullStalled and sends no request.
func TestAPullWhoseCallEndsAfterA503KeepsItsWaitAndItsBound(t *testing.T) {
	t.Parallel()
	refused := errors.New("the read of the consumer was refused")
	t.Run("the call ends during the wait, and a later call before the bound waits out the rest", func(t *testing.T) {
		t.Parallel()
		renewals := &countedRenewals{}
		rig := newUntakenPull(t, "ses_untaken_ended_waiting", refused, renewals)
		began := rig.beats.Now()
		first := began.Add(50 * time.Millisecond)
		rig.endCall(t, "the pull's wait after a 503 armed for "+first.Format(time.RFC3339Nano), armedFor(rig.beats, first))
		answered := rig.next(testwait.Context(t))
		rig.waitsBeforeRenewing(t, answered, renewals, first)
		rig.advance(t, answered, began, refusedSteps)
		got := testwait.Receive(t, "the end of the later call", answered)
		if !errors.Is(got.err, ErrSessionPullStalled) {
			t.Fatalf("the later Next = %+v, %v; want ErrSessionPullStalled", got.msg, got.err)
		}
		if rig.pull.requests != 6 {
			t.Fatalf("the pull sent %d requests, want 6, as a pull whose call no context ended", rig.pull.requests)
		}
	})
	t.Run("the call ends during the read, and a later call before the bound waits out the wait", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		renewals := &countedRenewals{hold: release}
		rig := newUntakenPull(t, "ses_untaken_ended_reading", nil, renewals)
		began := rig.beats.Now()
		rig.endCall(t, "the pull's read of the consumer to reach the relay that withholds it", rig.readWithheld)
		answered := rig.next(testwait.Context(t))
		rig.waitsBeforeRenewing(t, answered, renewals, began.Add(50*time.Millisecond))
		// The move to the bound fires the wait at the wait's own time, and the pull may try a renewal
		// at that reading of its clock, before the move reaches the bound. The observer holds that try
		// until the move has ended, so the pull checks the bound after the move, at any speed of the
		// runner.
		rig.beats.Set(began.Add(2 * time.Second))
		close(release)
		got := testwait.Receive(t, "the end of the later call", answered)
		if !errors.Is(got.err, ErrSessionPullStalled) || errors.Is(got.err, context.Canceled) {
			t.Fatalf("the later Next = %+v, %v; want ErrSessionPullStalled, and not the ended call's context.Canceled", got.msg, got.err)
		}
		if rig.pull.requests != 1 {
			t.Fatalf("the pull sent %d requests, want only the first", rig.pull.requests)
		}
	})
	t.Run("the call ends during the wait, and a later call after the bound ends stalled", func(t *testing.T) {
		t.Parallel()
		rig := newUntakenPull(t, "ses_untaken_ended_late", refused, nil)
		began := rig.beats.Now()
		first := began.Add(50 * time.Millisecond)
		rig.endCall(t, "the pull's wait after a 503 armed for "+first.Format(time.RFC3339Nano), armedFor(rig.beats, first))
		rig.beats.Set(began.Add(2 * time.Second))
		got := testwait.Receive(t, "the end of the later call, after the bound", rig.next(testwait.Context(t)))
		if !errors.Is(got.err, ErrSessionPullStalled) || !strings.Contains(fmt.Sprint(got.err), refused.Error()) {
			t.Fatalf("the later Next = %+v, %v; want ErrSessionPullStalled naming the read's failure %q", got.msg, got.err, refused)
		}
		if rig.pull.requests != 1 {
			t.Fatalf("the pull sent %d requests, want only the first", rig.pull.requests)
		}
	})
}

// TestAPullWhoseObserverHoldsARequestPastTheBoundEndsStalledWithoutSendingIt holds a pull's next
// request after a 503 in an observer's BeforeRequest while the pull's clock passes the bound on
// untaken requests, with each read of the consumer refused at once. The pull checks the bound after
// the observer: it ends with ErrSessionPullStalled and sends no request past the bound.
func TestAPullWhoseObserverHoldsARequestPastTheBoundEndsStalledWithoutSendingIt(t *testing.T) {
	t.Parallel()
	var holding atomic.Bool
	release := make(chan struct{})
	observer := newRecordingObserver()
	observer.before = func(ctx context.Context, request PullRequest) {
		if request.Kind != PullRequestRenewal {
			return
		}
		holding.Store(true)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	rig := newUntakenPull(t, "ses_untaken_held_renewal", errors.New("the read of the consumer was refused"), observer)
	answered := rig.next(testwait.Context(t))
	began := rig.beats.Now()
	rig.advance(t, answered, began, []time.Duration{50 * time.Millisecond})
	testwait.UntilBeforeAnswer(t, "the observer to hold the pull's renewal", "the pull's Next", answered, func() (string, bool) {
		held := holding.Load()
		return fmt.Sprintf("held: %v", held), held
	})
	rig.beats.Set(began.Add(2 * time.Second))
	close(release)
	got := testwait.Receive(t, "the end of the pull whose renewal the observer held past the bound", answered)
	if !errors.Is(got.err, ErrSessionPullStalled) {
		t.Fatalf("Next of a pull whose renewal an observer held past the bound = %+v, %v; want ErrSessionPullStalled", got.msg, got.err)
	}
	if rig.pull.requests != 1 {
		t.Fatalf("the pull sent %d requests, want only the first: the renewal that the observer held past the bound went out", rig.pull.requests)
	}
}

// TestAPullWhoseConnectionCameBackBeforeARenewalEndsWithoutSendingIt holds a pull to the loss of
// its connection after its first request was delivered in full and before it sends the next one,
// with no frame waiting for an answer, until the connection that replaced the lost one has
// connected: in the pull's hook before its next request, and in an observer's BeforeRequest, the
// last step before the pull sends a request. nats.go would send the renewal on the new connection,
// where the server would hold a request of a pull that has ended; the pull ends with
// ErrSessionPullReconnected instead, the error with which its caller starts it again, and sends no
// renewal. While NATS still reconnects, nats.go refuses the renewal, which
// TestAJetStreamSendWhileNATSReconnectsFailsByName holds.
func TestAPullWhoseConnectionCameBackBeforeARenewalEndsWithoutSendingIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session string
		observed      bool
	}{
		{name: "in the hook before the next request", session: "ses_back_before_renewal"},
		{name: "in an observer's BeforeRequest", session: "ses_back_in_observer", observed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			agent := contracts.LegacyAgentSubject(tc.session)
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := consumers.Ensure(ctx, tc.session, []string{agent}, 0)
				return err
			}); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			stored := publishStored(t, owner, agent, "delivered by the pull's first request")
			var pull *SessionPull
			var lose atomic.Bool
			reconnect := func(where string) {
				if !lose.Load() {
					return
				}
				if err := consumers.ForceReconnect(); err != nil {
					t.Errorf("reconnect: %v", err)
					return
				}
				if err := testwait.InHelper(where, "the pull's connection life to end at the reconnect, and the connection to connect again", func() bool {
					return !lifeCurrent(pull.watch.life) && consumers.client.Connection().IsConnected()
				}); err != nil {
					t.Error(err)
				}
			}
			if tc.observed {
				observer := newRecordingObserver()
				observer.before = func(context.Context, PullRequest) { reconnect("the observer's BeforeRequest") }
				consumers.SetPullObserver(observer)
			} else {
				consumers.SetBeforeNextPull(func(string) { reconnect("the pull's beforeNextPull hook") })
			}
			pull = pullSession(t, consumers, tc.session)
			requireNext(t, pull, stored, "the pull's first request asks for one message, which the stream holds")
			lose.Store(true)
			msg, err := pull.Next(ctx)
			if !errors.Is(err, ErrSessionPullReconnected) {
				t.Fatalf("Next of a pull whose connection came back before its renewal = %+v, %v; want ErrSessionPullReconnected", msg, err)
			}
			if pull.requests != 1 {
				t.Fatalf("the pull counted %d requests, want only the first, which the stream answered before the loss", pull.requests)
			}
		})
	}
}

type untakenPull struct {
	consumers *SessionConsumers
	pull      *SessionPull
	beats     *clocktest.Fake
	reads     *testnats.UnansweredRelay
	answered  <-chan nextAnswer
}

var refusedSteps = []time.Duration{
	50 * time.Millisecond, 150 * time.Millisecond, 350 * time.Millisecond, 750 * time.Millisecond,
	1550 * time.Millisecond, 2 * time.Second,
}

func startUntakenPull(t *testing.T, session string, refused error) untakenPull {
	t.Helper()
	rig := newUntakenPull(t, session, refused, nil)
	rig.answered = rig.next(testwait.Context(t))
	return rig
}

func newUntakenPull(t *testing.T, session string, refused error, observer PullObserver) untakenPull {
	t.Helper()
	uri := testnats.URL(t)
	reads := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("INFO", fixedName(t, session)))
	_, consumers := sessionConsumersThrough(t, uri, reads.URL())
	beats := clocktest.New(time.Now())
	consumers.pullClock, consumers.pullHeartbeat = beats, time.Second
	if observer != nil {
		consumers.SetPullObserver(observer)
	}
	if refused != nil {
		consumers.SetInfoFault(func(string) error { return refused })
	} else {
		reads.Arm(1 << 20)
	}
	return untakenPull{consumers: consumers, pull: pullSession(t, consumers, session), beats: beats, reads: reads}
}

func (rig untakenPull) next(ctx context.Context) <-chan nextAnswer {
	answered := make(chan nextAnswer, 1)
	go func() {
		msg, err := rig.pull.Next(ctx)
		answered <- nextAnswer{msg, err}
	}()
	return answered
}

func (rig untakenPull) advance(t *testing.T, answered <-chan nextAnswer, began time.Time, steps []time.Duration) {
	t.Helper()
	for _, step := range steps {
		at := began.Add(step)
		testwait.UntilBeforeAnswer(t, "a timer of the pull armed for "+at.Format(time.RFC3339Nano), "the pull's Next", answered, armedFor(rig.beats, at))
		rig.beats.Set(at)
	}
}

func (rig untakenPull) readWithheld() (string, bool) {
	sent := rig.reads.Sent()
	return fmt.Sprintf("%d reads withheld", sent), sent > 0
}

func (rig untakenPull) endCall(t *testing.T, fact string, reached func() (string, bool)) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	answered := rig.next(ctx)
	testwait.UntilBeforeAnswer(t, fact, "the pull's Next", answered, reached)
	cancel()
	got := testwait.Receive(t, "the end of the call whose context ended", answered)
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("Next whose context ended after a 503 = %+v, %v; want context.Canceled", got.msg, got.err)
	}
}

func (rig untakenPull) waitsBeforeRenewing(t *testing.T, answered <-chan nextAnswer, renewals *countedRenewals, at time.Time) {
	t.Helper()
	armed := armedFor(rig.beats, at)
	testwait.UntilBeforeAnswer(t, "the later call's wait armed for "+at.Format(time.RFC3339Nano)+", or its renewal", "the pull's later Next", answered, func() (string, bool) {
		timers, waits := armed()
		sent := renewals.Load()
		return fmt.Sprintf("%s, %d renewals", timers, sent), waits || sent > 0
	})
	if tried := renewals.Load(); tried > 0 {
		t.Fatalf("the later call tried %d renewals before the wait that the ended call began was over", tried)
	}
}

// countedRenewals counts the renewals a pull tries, before the pull checks its bound for each. Where
// hold is set, each try waits in BeforeRequest until hold closes or the call's context ends.
type countedRenewals struct {
	atomic.Int32
	hold <-chan struct{}
}

func (c *countedRenewals) BeforeRequest(ctx context.Context, request PullRequest) {
	if request.Kind != PullRequestRenewal {
		return
	}
	c.Add(1)
	if c.hold == nil {
		return
	}
	select {
	case <-c.hold:
	case <-ctx.Done():
	}
}

func (c *countedRenewals) RequestSent(PullRequest, error) {}

func armedFor(beats *clocktest.Fake, at time.Time) func() (string, bool) {
	return func() (string, bool) {
		armed := beats.Armed()
		return fmt.Sprintf("timers armed for %v", armed), slices.ContainsFunc(armed, at.Equal)
	}
}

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

func TestEnsureWithoutTheCreateGrantIsErrConsumerNotGranted(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyGranted(t, public, "$JS.API.INFO", "$JS.API.STREAM.>", "$JS.API.CONSUMER.INFO.>", "_INBOX.>").URL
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
			_, _, err := consumers.ListSessionConsumers(day)
			return err
		})
	})
	if !errors.Is(err, ErrConsumerNotGranted) {
		t.Fatalf("ListSessionConsumers without the list grant = %v, want ErrConsumerNotGranted", err)
	}
}

func TestAnAdoptionReadWithoutTheInfoGrantIsErrConsumerNotGranted(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv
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

func TestListedConsumersAreKeptWhenARestartWouldChangeNothing(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const sessions = 300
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
		listed, _, err = consumers.ListSessionConsumers(ctx)
		return err
	}); err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, id := range ids {
		if listed[id] == nil {
			t.Fatalf("the list holds no consumer for %s (%d listed)", id, len(listed))
		}
	}
	var start SessionConsumerStart
	var ok bool
	err := madeAgainOnceBack(ctx, func() (err error) {
		start, ok, err = consumers.KeepListed(ctx, kept, []string{contracts.LegacyAgentSubject(kept)}, listed[kept])
		return err
	})
	want := SessionConsumerStart{Name: fixedName(t, kept), StartSeq: written + 1, StreamID: streamIDOf(t, consumers), AckFloor: written, FirstSeq: written, LastSeq: unacked,
		PriorDelivered: listed[kept].Delivered.Stream, PriorCreated: listed[kept].Created, PriorSent: listed[kept].Delivered.Consumer, CreatedAt: listed[kept].Created}
	if err != nil || !ok || withoutPosition(start) != want {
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

func TestListedSessionConsumersReadPastAPageWhoseConsumersAreAllMissing(t *testing.T) {
	t.Parallel()
	shapes := loadConsumerListShapes(t)
	if shapes.limit != 256 {
		t.Fatalf("the fixtures' page limit is %d; the rows below lay out pages of 256", shapes.limit)
	}
	for _, tc := range []struct {
		name        string
		complete    bool
		total, held int
		at          func(t *testing.T, i int) listPosition
		offsets     []int
		unsettled   bool
	}{
		{name: "missing_page", total: 600, held: 600, offsets: []int{0, 255, 510}, at: func(t *testing.T, i int) listPosition {
			if i >= 256 && i < 512 {
				return shapes.missing(t, i)
			}
			return shapes.session(t, i)
		}},
		{name: "unnamed_standin_boundary", total: 260, held: 260, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i == 100 {
				return shapes.standIn(t, i)
			}
			return shapes.session(t, i)
		}},
		{name: "offline_missing_overlap", total: 300, held: 300, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i >= 10 && i <= 15 {
				return shapes.offline(t, i)
			}
			return shapes.session(t, i)
		}},
		{name: "non_session_position", complete: true, total: 258, held: 258, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i == 0 {
				return shapes.listener(t, i)
			}
			return shapes.session(t, i)
		}},
		{name: "answered_and_missing", total: 258, held: 258, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i == 100 {
				return shapes.answeredMissing(t, i)
			}
			return shapes.session(t, i)
		}},
		{name: "answered_and_offline", total: 258, held: 258, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i == 100 {
				return shapes.answeredOffline(t, i)
			}
			return shapes.session(t, i)
		}},
		{name: "repeated_record", complete: true, total: 258, held: 258, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i == 100 {
				return shapes.answeredTwice(t, i)
			}
			return shapes.session(t, i)
		}},
		{name: "unnamed_create_sorted_first", complete: true, total: 301, held: 301, offsets: []int{0, 255}, at: func(t *testing.T, i int) listPosition {
			if i == 0 {
				return shapes.session(t, 999)
			}
			return shapes.session(t, i)
		}},
		{name: "empty_terminal", total: 300, held: 256, offsets: []int{0, 255, 0, 255, 0, 255}, at: shapes.session, unsettled: true},
		{name: "empty_complete_list", complete: true, offsets: []int{0}, at: shapes.session},
		{name: "unnamed_record", total: 260, held: 260, offsets: []int{0, 254, 0, 254, 0, 254}, unsettled: true, at: func(t *testing.T, i int) listPosition {
			if i == 100 {
				p := shapes.standIn(t, i)
				p.missing = false
				return p
			}
			return shapes.session(t, i)
		}},
		{name: "nil_record", total: 260, held: 260, offsets: []int{0, 254, 0, 254, 0, 254}, unsettled: true, at: func(t *testing.T, i int) listPosition {
			p := shapes.session(t, i)
			if i == 100 {
				p.record, p.listed = json.RawMessage("null"), ""
			}
			return p
		}},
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
			consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
			if err != nil {
				t.Fatalf("connect session consumers: %v", err)
			}
			t.Cleanup(consumers.Close)

			ctx := testwait.Context(t)
			var listed map[string]*jetstream.ConsumerInfo
			var complete bool
			err = madeAgainOnceBack(ctx, func() (err error) {
				listed, complete, err = consumers.ListSessionConsumers(ctx)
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
			if complete != tc.complete {
				t.Errorf("the scan is complete: %t, want %t", complete, tc.complete)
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

func TestTheConsumerListIsReadAgainFromItsStartUntilItsPagesAddUp(t *testing.T) {
	t.Parallel()
	shapes := loadConsumerListShapes(t)
	if shapes.limit != 256 {
		t.Fatalf("the fixtures' page limit is %d; the rows below lay out pages of 256", shapes.limit)
	}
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
		name      string
		held      func(request int) (ids []int, closed int)
		offsets   []int
		single    bool
		listed    []int
		unsettled bool
	}{
		{name: "closed_then_gone", held: func(request int) ([]int, int) {
			if request <= 2 {
				return sessions(0, 299), 100
			}
			return sessions(0, 299, 100), -1
		}, offsets: []int{0, 254, 0, 255}, listed: sessions(0, 299, 100)},
		{name: "closed_on_a_single_server", single: true, held: func(request int) ([]int, int) {
			if request <= 2 {
				return sessions(0, 299), 100
			}
			return sessions(0, 299, 100), -1
		}, offsets: []int{0, 255, 0, 255}, listed: sessions(0, 299, 100)},
		{name: "deleted_between_pages", held: func(request int) ([]int, int) {
			if request == 1 {
				return sessions(0, 299), -1
			}
			return sessions(0, 299, 10), -1
		}, offsets: []int{0, 255, 0, 255}, listed: sessions(0, 299, 10)},
		{name: "created_before_the_offset", held: func(request int) ([]int, int) {
			if request == 1 {
				return sessions(0, 300, 5), -1
			}
			return sessions(0, 300), -1
		}, offsets: []int{0, 255, 0, 255}, listed: sessions(0, 300)},
		{name: "deleted_and_created_between_pages", held: func(request int) ([]int, int) {
			if request == 1 {
				return sessions(0, 299), -1
			}
			return sessions(0, 300, 10), -1
		}, offsets: []int{0, 255, 0, 255}, listed: sessions(0, 300, 10)},
		{name: "never_adds_up", held: func(int) ([]int, int) { return sessions(0, 299), 100 },
			offsets: []int{0, 254, 0, 254, 0, 254}, unsettled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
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
				_, err := consumers.eachListedConsumer(ctx, func(info *jetstream.ConsumerInfo) { handed = append(handed, info.Name) })
				return err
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

// If this test fails because it is brittle, delete it.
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
		name    string
		pages   map[int]consumerListPage
		offsets []int
		listed  []string
		change  string
	}{
		{name: "adds_up", pages: map[int]consumerListPage{0: page(5, "a", "b", "c"), 2: page(5, "c", "d", "e")},
			offsets: []int{0, 2}, listed: []string{"a", "b", "c", "d", "e"}},
		{name: "shares_none", pages: map[int]consumerListPage{0: page(7, "a", "b", "c"), 2: page(7, "e", "f", "g"), 4: page(7, "f", "g", "h")},
			offsets: []int{0, 2}, change: "the page at offset 2 shared 0 names with the page before it, not one"},
		{name: "shares_two", pages: map[int]consumerListPage{0: page(5, "a", "b", "c"), 2: page(5, "b", "c", "d")},
			offsets: []int{0, 2}, change: "the page at offset 2 shared 2 names with the page before it, not one"},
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
			for _, info := range listed {
				names = append(names, info.Name)
			}
			if !slices.Equal(names, tc.listed) {
				t.Errorf("the read answered %v, want %v", names, tc.listed)
			}
		})
	}
}

type consumerListShapes struct {
	typ            string
	limit          int
	sessionRecord  map[string]json.RawMessage
	listenerRecord map[string]json.RawMessage
	standInRecord  map[string]json.RawMessage
	reason         string
}

type listPosition struct {
	name       string
	record     json.RawMessage
	recordName string
	twice      bool
	missing    bool
	offline    bool
	listed     string
}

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
		case strings.HasPrefix(name, "listener-"):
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

func listedSessionID(i int) string { return fmt.Sprintf("ses_%03d", i) }

func (s consumerListShapes) session(t *testing.T, i int) listPosition {
	t.Helper()
	id := listedSessionID(i)
	name := fixedName(t, id)
	return listPosition{name: name, record: renamedRecord(t, s.sessionRecord, name, false), recordName: name, listed: id}
}

func (s consumerListShapes) listener(t *testing.T, i int) listPosition {
	t.Helper()
	name := ListenerDurable(fmt.Sprintf("machine-%03d", i))
	return listPosition{name: name, record: renamedRecord(t, s.listenerRecord, name, false), recordName: name}
}

func (s consumerListShapes) standIn(t *testing.T, i int) listPosition {
	t.Helper()
	name := fixedName(t, listedSessionID(i))
	return listPosition{name: name, record: renamedRecord(t, s.standInRecord, name, true), missing: true}
}

func (s consumerListShapes) missing(t *testing.T, i int) listPosition {
	t.Helper()
	return listPosition{name: fixedName(t, listedSessionID(i)), missing: true}
}

func (s consumerListShapes) closed(t *testing.T, i int) listPosition {
	t.Helper()
	return listPosition{name: fixedName(t, listedSessionID(i))}
}

func (s consumerListShapes) offline(t *testing.T, i int) listPosition {
	t.Helper()
	return listPosition{name: fixedName(t, listedSessionID(i)), missing: true, offline: true}
}

func (s consumerListShapes) answeredMissing(t *testing.T, i int) listPosition {
	t.Helper()
	p := s.session(t, i)
	p.missing, p.listed = true, ""
	return p
}

func (s consumerListShapes) answeredOffline(t *testing.T, i int) listPosition {
	t.Helper()
	p := s.answeredMissing(t, i)
	p.offline = true
	return p
}

func (s consumerListShapes) answeredTwice(t *testing.T, i int) listPosition {
	t.Helper()
	p := s.session(t, i)
	p.twice = true
	return p
}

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
	if err := stand.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the stand-in list's subscription: %v", err)
	}
	return func() []int {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(offsets)
	}
}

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
	if want := (SessionConsumerDelete{Floor: 0, CreatedAt: listed.Created, Deleted: true, Owed: 2}); err != nil || deleted != want {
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
	if deleted, err := deleteOnceBack(ctx, consumers, session, listed); err != nil || deleted != (SessionConsumerDelete{CreatedAt: listed.Created}) {
		t.Fatalf("a Delete handed the info of a consumer since deleted = %+v, %v; want the floor 0 and the creation time that info holds, nothing deleted, nothing owed and no error", deleted, err)
	}
	if deleted, err := deleteOnceBack(ctx, consumers, "ses.dotted", nil); err != nil || deleted != (SessionConsumerDelete{}) {
		t.Fatalf("Delete of a session id that names no consumer = %+v, %v; want the floor 0, nothing deleted, nothing owed and no error", deleted, err)
	}
}

func TestADeleteOwesNoMessageThatTheServerHasStillToCount(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		listed   bool
		counting bool
		want     uint64
	}{
		{name: "read while the server counts", counting: true},
		{name: "listed while the server counts", listed: true, counting: true},
		{name: "read once the server has counted", want: 2},
		{name: "listed once the server has counted", listed: true, want: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session, counted = "ses_deleted_while_counted", "answers.counted"
			owner, observer := sessionConsumersOnStream(t)
			ctx, agent := testwait.Context(t), contracts.LegacyAgentSubject(session)
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := observer.Ensure(ctx, session, []string{agent}, 0)
				return err
			}); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			publishStored(t, owner, agent, "owed 1")
			publishStored(t, owner, agent, "owed 2")
			var made time.Time
			waitUntil(t, "the consumer of "+session+" to count both messages stored for it as pending", func() (bool, string) {
				info := consumerInfo(t, observer, session)
				made = info.Created
				return info.NumPending == 2, fmt.Sprintf("it counted %d", info.NumPending)
			})
			read := consumerAPI("INFO", fixedName(t, session))
			if row.listed {
				read = sessionConsumerListSubject
			}
			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), read)
			consumers := sessionConsumersOn(relayedClient(t, relay, withLossAtOnce()), 0, nil)
			if row.counting {
				testnats.CountOn(t, testnats.Connect(t, testnats.URL(t)), counted, read)
				relay.Misdirect(0, 1<<10, counted)
			}
			var listed *jetstream.ConsumerInfo
			if row.listed {
				all, complete, err := consumers.ListSessionConsumers(ctx)
				if err != nil || !complete || all[session] == nil {
					t.Fatalf("the list = %v, complete %t, %v; want the consumer of %s", all, complete, err, session)
				}
				listed = all[session]
			}
			deleted, err := deleteOnceBack(ctx, consumers, session, listed)
			if want := (SessionConsumerDelete{CreatedAt: made, Deleted: true, Owed: row.want}); err != nil || deleted != want {
				t.Errorf("Delete = %+v, %v; want %+v", deleted, err, want)
			}
		})
	}
}

type unansweredCreate struct {
	consumers, observer *SessionConsumers
	relay               *testnats.UnansweredRelay
	fake                *clocktest.Fake
	sent                time.Time
	session             string
	subjects            []string
}

func newUnansweredCreate(t *testing.T, session string) *unansweredCreate {
	t.Helper()
	c := &unansweredCreate{fake: clocktest.New(time.Now()), session: session, subjects: []string{contracts.LegacyAgentSubject(session)}}
	_, c.observer = sessionConsumersOnStream(t)
	c.relay = testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("CREATE", fixedName(t, session)))
	c.consumers = sessionConsumersOn(relayedClient(t, c.relay, WithClock(c.fake), withLossAtOnce()), 0, nil)
	c.consumers.ackWait = c.observer.ackWait
	c.relay.Arm(1)
	c.sent = c.fake.Now()
	ctx, cancel := clock.WithShownTimeout(c.fake, testwait.Context(t), 5*time.Second)
	defer cancel()
	create := runCall(func() (SessionConsumerStart, error) { return c.consumers.Ensure(ctx, session, c.subjects, 0) })
	awaitSent(t, c.relay, 1, "the create, which no server answers")
	moveTo(t, c.fake, c.sent.Add(5*time.Second), "the create's bound")
	if start, err := create.await(t, "the create to end at its bound"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the create no server answers = %+v, %v; want its deadline", start, err)
	}
	if !c.consumers.CreateUnderWay(session) {
		t.Fatal("no create is under way once its bound has passed with no answer")
	}
	return c
}

func (c *unansweredCreate) ensure(t *testing.T) error {
	t.Helper()
	_, err := c.consumers.Ensure(testwait.Context(t), c.session, c.subjects, 0)
	return err
}

func TestAnUnansweredCreateIsSentAgainOnlyOnceTheServerCanNoLongerMakeIt(t *testing.T) {
	t.Parallel()
	c := newUnansweredCreate(t, "ses_create_unanswered")
	for _, after := range []time.Duration{6 * time.Second, unansweredCreateSettles - time.Millisecond} {
		c.fake.Set(c.sent.Add(after))
		if err := c.ensure(t); !errors.Is(err, ErrSessionConsumerCreating) || c.relay.Sent() != 1 {
			t.Fatalf("%s after the create, the next one = %v with %d creates sent; want ErrSessionConsumerCreating and one", after, err, c.relay.Sent())
		}
	}
	c.fake.Set(c.sent.Add(unansweredCreateSettles))
	if err := c.ensure(t); err != nil || c.relay.Sent() != 2 || c.consumers.CreateUnderWay(c.session) {
		t.Fatalf("%s after the create, the next one = %v with %d creates sent, under way %t; want the consumer made by a second create",
			unansweredCreateSettles, err, c.relay.Sent(), c.consumers.CreateUnderWay(c.session))
	}
}

func TestACreateThatWasNeverSentLeavesNoneUnderWay(t *testing.T) {
	t.Parallel()
	const session = "ses_create_never_sent"
	sessionConsumersOnStream(t)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("CREATE", fixedName(t, session)))
	consumers := sessionConsumersOn(relayedClient(t, relay, withLossAtOnce()), 0, nil)
	_, create, err := consumers.Prepare(testwait.Context(t), session, []string{contracts.LegacyAgentSubject(session)}, 0, false)
	if err != nil || create == nil {
		t.Fatalf("plan the consumer = %+v, %v; want a create to send", create, err)
	}
	ended, end := context.WithCancel(testwait.Context(t))
	end()
	if _, err := create.Send(ended); !errors.Is(err, context.Canceled) || relay.Sent() != 0 || consumers.CreateUnderWay(session) {
		t.Fatalf("a create whose context had ended = %v with %d sent, under way %t; want its cancellation, none sent and none under way", err, relay.Sent(), consumers.CreateUnderWay(session))
	}
	if _, err := create.Send(testwait.Context(t)); err != nil || relay.Sent() != 1 {
		t.Fatalf("the create sent next = %v with %d sent, want the consumer made by one", err, relay.Sent())
	}
}

func TestAReadThatFindsTheConsumerSettlesItsUnansweredCreate(t *testing.T) {
	t.Parallel()
	c := newUnansweredCreate(t, "ses_create_landed_late")
	ctx := testwait.Context(t)
	if _, err := c.consumers.Info(ctx, c.session); !errors.Is(err, ErrSessionConsumerNotFound) || !c.consumers.CreateUnderWay(c.session) {
		t.Fatalf("a read before the consumer exists = %v, under way %t; want ErrSessionConsumerNotFound and the create under way", err, c.consumers.CreateUnderWay(c.session))
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := c.observer.Ensure(ctx, c.session, c.subjects, 0)
		return err
	}); err != nil {
		t.Fatalf("make the consumer, as the server does late: %v", err)
	}
	if _, err := c.consumers.Info(ctx, c.session); err != nil || c.consumers.CreateUnderWay(c.session) {
		t.Fatalf("a read of the consumer = %v, under way %t; want it found and the create settled", err, c.consumers.CreateUnderWay(c.session))
	}
	if err := c.ensure(t); err != nil || c.relay.Sent() != 1 {
		t.Fatalf("the next registration = %v with %d creates sent; want the consumer adopted and one create", err, c.relay.Sent())
	}
}

func TestALaterConsumerOfAnotherCallStandsUntilAnUnansweredCreateSettles(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session string
		call          func(ctx context.Context, c *unansweredCreate, told uint64) (SessionConsumerStart, error)
	}{
		{"a registration's repair", "ses_create_beside_a_later_one_repaired", func(ctx context.Context, c *unansweredCreate, told uint64) (SessionConsumerStart, error) {
			return c.consumers.EnsureNoLater(ctx, c.session, c.subjects, told)
		}},
		{"a relay's restart", "ses_create_beside_a_later_one_restarted", func(ctx context.Context, c *unansweredCreate, _ uint64) (SessionConsumerStart, error) {
			return c.consumers.RestartAtFloor(ctx, c.session, c.subjects)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c, ctx := newUnansweredCreate(t, row.session), testwait.Context(t)
			told, _ := c.consumers.StartUnderWay(c.session)
			c.consumers.SetPromised(func(context.Context, string, ConsumerRead) (uint64, error) { return told.StartSeq, nil })
			publishStored(t, c.observer.client, c.subjects[0], "from the start that the session was told")
			later := publishStored(t, c.observer.client, c.subjects[0], "from the other call's start")
			standing, err := c.observer.Ensure(ctx, c.session, c.subjects, later)
			if err != nil || standing.StartSeq != later || later <= told.StartSeq {
				t.Fatalf("control: the other call's consumer = %+v, %v; want one at %d, past the told start %d", standing, err, later, told.StartSeq)
			}
			waitForStoredState(t, c.observer.client, c.session)

			if start, err := row.call(ctx, c, told.StartSeq); !errors.Is(err, ErrSessionConsumerCreating) || !c.consumers.CreateUnderWay(c.session) {
				t.Errorf("%s beside the unanswered create = %+v, %v, under way %t; want ErrSessionConsumerCreating and the create under way", row.name, start, err, c.consumers.CreateUnderWay(c.session))
			}
			info, err := c.observer.Info(ctx, c.session)
			if err != nil || !info.Created.Equal(standing.CreatedAt) {
				t.Fatalf("the other call's consumer reads %+v, %v while the create can still be made; want it untouched", info, err)
			}
			if start, kept, err := c.consumers.KeepListed(ctx, c.session, c.subjects, info); err != nil || kept {
				t.Errorf("KeepListed beside the unanswered create = %+v, %t, %v; want the consumer left to a restart", start, kept, err)
			}

			c.fake.Set(c.sent.Add(unansweredCreateSettles))
			if start, err := row.call(ctx, c, told.StartSeq); err != nil || !start.Created {
				t.Fatalf("%s once the create can no longer be made = %+v, %v; want the consumer made again", row.name, start, err)
			}
			requireConsumerStart(t, c.observer, c.session, told.StartSeq, "the start that the session was told")
		})
	}
}

func TestALostCreateAsksOnlyForARegistrationThatCameAfterIt(t *testing.T) {
	t.Parallel()
	c := newUnansweredCreate(t, "ses_create_lost_asks")
	var asked []ConsumerRead
	c.consumers.SetPromised(func(_ context.Context, _ string, read ConsumerRead) (uint64, error) {
		asked = append(asked, read)
		return 0, nil
	})
	c.fake.Set(c.sent.Add(unansweredCreateSettles))
	if start, err := c.consumers.RestartAtFloor(testwait.Context(t), c.session, c.subjects); err != nil || !start.Created {
		t.Fatalf("the restart after the lost create = %+v, %v; want the consumer made", start, err)
	}
	if len(asked) != 1 || !asked[0].Created.Equal(c.sent) || !asked[0].At.Equal(c.sent) {
		t.Errorf("the restart asked for registrations since %+v, want once, since %s, when the lost create was sent", asked, c.sent)
	}
}

type unansweredRead struct {
	name   string
	owner  *Client
	client *Client
	relay  *testnats.UnansweredRelay
	fake   *clocktest.Fake
	logs   *logtest.Buffer
	start  time.Time
}

func newUnansweredRead(t *testing.T, sessionID string, fake *clocktest.Fake) *unansweredRead {
	t.Helper()
	r := &unansweredRead{name: fixedName(t, sessionID), fake: fake, logs: &logtest.Buffer{}, start: fake.Now()}
	r.owner, _ = sessionConsumersOnStream(t)
	r.relay = testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("INFO", r.name))
	r.client = relayedClient(t, r.relay, WithClock(r.fake), withLossAtOnce(), WithLogger(slog.New(slog.NewJSONHandler(r.logs, nil))))
	return r
}

func (r *unansweredRead) create(t *testing.T) {
	t.Helper()
	config := jetstream.ConsumerConfig{Durable: r.name, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: "notifications.agent." + r.name}
	if _, err := r.owner.upsertConsumer(testwait.Context(t), r.name, config, "create"); err != nil {
		t.Fatalf("create the consumer the read is of: %v", err)
	}
}

func (r *unansweredRead) begin(t *testing.T) *running[*jetstream.ConsumerInfo] {
	t.Helper()
	ctx, cancel := clock.WithShownTimeout(r.fake, testwait.Context(t), 5*time.Second)
	t.Cleanup(cancel)
	return runCall(func() (*jetstream.ConsumerInfo, error) { return r.client.consumerInfo(ctx, r.name) })
}

func (r *unansweredRead) requireLine(t *testing.T, requests int, answered bool) {
	t.Helper()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, r.logs.String()) {
		if line["msg"] == "consumer read asked again, since no server had answered it" {
			lines = append(lines, line)
		}
	}
	if requests == 1 {
		if len(lines) != 0 {
			t.Errorf("a read of one request logged %v, want no line", lines)
		}
		return
	}
	if len(lines) != 1 || lines[0]["consumer"] != r.name || lines[0]["requests"] != float64(requests) || lines[0]["answered"] != answered {
		t.Errorf("the read logged %v, want one line of %s with %d requests, answered %t", lines, r.name, requests, answered)
	}
}

//nolint:paralleltest // every read of the process shares the count of open repeats.
func TestAConsumerReadNoServerAnswersIsAskedAgain(t *testing.T) {
	for _, exists := range []bool{true, false} {
		t.Run(fmt.Sprintf("consumer exists %t", exists), func(t *testing.T) {
			r := newUnansweredRead(t, fmt.Sprintf("ses_asked_again_%t", exists), clocktest.New(time.Now()))
			if exists {
				r.create(t)
			}
			before := r.client.Connection().NumSubscriptions()
			r.relay.Arm(1)
			read := r.begin(t)
			awaitSent(t, r.relay, 1, "the first request, which no server answers")
			standJustBefore(t, r.fake, r.start.Add(2*time.Second), "the first repeat")
			if sends := r.relay.Sent(); sends != 1 {
				t.Fatalf("%d requests before 2 s, want one", sends)
			}
			r.fake.Set(r.start.Add(2 * time.Second))
			info, err := read.await(t, "the repeat's answer")
			switch {
			case exists && (err != nil || info.Name != r.name):
				t.Fatalf("the read = %+v, %v; want the consumer", info, err)
			case !exists && !errors.Is(err, jetstream.ErrConsumerNotFound):
				t.Fatalf("the read = %+v, %v; want the server's not-found answer", info, err)
			}
			untilSubscriptions(t, r.client.Connection(), before, "both requests to end their reply subscriptions")
			r.requireLine(t, 2, true)
		})
	}
}

//nolint:paralleltest // every read of the process shares the count of open repeats.
func TestAConsumerReadTakesALateAnswerToItsFirstRequest(t *testing.T) {
	r := newUnansweredRead(t, "ses_answered_late", clocktest.New(time.Now()))
	r.create(t)
	release := make(chan struct{})
	r.relay.HoldNext(release)
	read := r.begin(t)
	awaitSent(t, r.relay, 1, "the first request, which the relay holds")
	r.relay.Arm(2)
	moveTo(t, r.fake, r.start.Add(2*time.Second), "the first repeat")
	awaitSent(t, r.relay, 1, "the first repeat, which no server answers")
	moveTo(t, r.fake, r.start.Add(3*time.Second), "the second repeat")
	awaitSent(t, r.relay, 2, "the second repeat, which no server answers")
	r.fake.Set(r.start.Add(3500 * time.Millisecond))
	close(release)
	if info, err := read.await(t, "the first request's late answer"); err != nil || info.Name != r.name {
		t.Fatalf("the read = %+v, %v; want the consumer of the first request's answer", info, err)
	}
	r.requireLine(t, 3, true)
}

//nolint:paralleltest // every read of the process shares the count of open repeats.
func TestAConsumerReadNoServerEverAnswersEndsWithItsCallersBudget(t *testing.T) {
	r := newUnansweredRead(t, "ses_never_answered", clocktest.New(time.Now()))
	before := r.client.Connection().NumSubscriptions()
	r.relay.Arm(16)
	read := r.begin(t)
	awaitSent(t, r.relay, 1, "the first request")
	moveTo(t, r.fake, r.start.Add(2*time.Second), "the first repeat")
	awaitSent(t, r.relay, 2, "the first repeat")
	moveTo(t, r.fake, r.start.Add(3*time.Second), "the second repeat")
	awaitSent(t, r.relay, 3, "the second repeat")
	standJustBefore(t, r.fake, r.start.Add(5*time.Second), "the budget's end")
	if read.ended() {
		t.Fatal("the read ended before its budget")
	}
	r.fake.Set(r.start.Add(5 * time.Second))
	if info, err := read.await(t, "the read to end with its budget"); info != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the read = %+v, %v; want deadline exceeded", info, err)
	}
	if sends := r.relay.Sent(); sends != 3 {
		t.Errorf("%d requests, want 3", sends)
	}
	untilSubscriptions(t, r.client.Connection(), before, "the three requests to end their reply subscriptions")
	r.requireLine(t, 3, false)
}

//nolint:paralleltest // every read of the process shares the count of open repeats.
func TestAConsumerReadThatFailsIsNotAskedAgain(t *testing.T) {
	const refused = "test.consumer.info.refused"
	for _, row := range []struct {
		name    string
		answer  func(t *testing.T, r *unansweredRead)
		fails   func(r *unansweredRead)
		want    func(err error) bool
		repeats int
	}{
		{name: "an answer that is an error", answer: func(t *testing.T, r *unansweredRead) {
			answer := fmt.Appendf(nil, `{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":503,"err_code":%d,"description":"JetStream system temporarily unavailable"}}`, clusterNotAvailable)
			if _, err := r.owner.Connection().Subscribe(refused, func(m *nats.Msg) { _ = m.Respond(answer) }); err != nil {
				t.Fatal(err)
			}
			if err := r.owner.Connection().Flush(); err != nil {
				t.Fatal(err)
			}
			r.relay.Misdirect(0, 2, refused)
		}, want: func(err error) bool {
			var api *jetstream.APIError
			return errors.As(err, &api) && api.ErrorCode == clusterNotAvailable
		}},
		{name: "no responders", answer: func(_ *testing.T, r *unansweredRead) { r.relay.Misdirect(0, 2, "test.consumer.info.nobody") },
			want: func(err error) bool { return errors.Is(err, nats.ErrNoResponders) }},
		{name: "the connection lost", answer: func(_ *testing.T, r *unansweredRead) { r.relay.Arm(16) },
			fails: func(r *unansweredRead) { r.relay.Drop() },
			want:  func(err error) bool { return errors.Is(err, ErrRequestLostWithConnection) }},
		{name: "the connection lost with a repeat open", answer: func(_ *testing.T, r *unansweredRead) { r.relay.Arm(16) }, repeats: 1,
			fails: func(r *unansweredRead) { r.relay.Drop() },
			want:  func(err error) bool { return errors.Is(err, ErrRequestLostWithConnection) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newUnansweredRead(t, "ses_read_fails", clocktest.New(time.Now()))
			row.answer(t, r)
			read := r.begin(t)
			awaitSent(t, r.relay, 1, "the first request")
			if row.repeats > 0 {
				moveTo(t, r.fake, r.start.Add(2*time.Second), "the first repeat")
				awaitSent(t, r.relay, 2, "the first repeat")
			}
			if row.fails != nil {
				row.fails(r)
			}
			if info, err := read.await(t, "the read to end with the failure"); info != nil || !row.want(err) {
				t.Fatalf("the read = %+v, %v; want %s", info, err, row.name)
			}
			if sends := r.relay.Sent(); sends != 1+row.repeats {
				t.Errorf("%d requests, want %d", sends, 1+row.repeats)
			}
			r.requireLine(t, 1+row.repeats, false)
		})
	}
}

func untilNoRepeatIsOpen(t *testing.T) {
	t.Helper()
	testwait.Until(t, "every repeat to end and give its place back (the last read is how many are open)", func() (int, bool) {
		open := len(openConsumerReadRepeats)
		return open, open == 0
	})
}

//nolint:paralleltest // every read of the process shares the count of open repeats.
func TestTenUnansweredConsumerReadsKeepTwoRepeatsOpen(t *testing.T) {
	const reads = 10
	rows := make([]*unansweredRead, reads)
	calls := make([]*running[*jetstream.ConsumerInfo], reads)
	sent := func() (total int) {
		for _, r := range rows {
			total += r.relay.Sent()
		}
		return total
	}
	fake := clocktest.New(time.Now())
	for i := range rows {
		rows[i] = newUnansweredRead(t, fmt.Sprintf("ses_unanswered_together_%d", i), fake)
		rows[i].relay.Arm(16)
		calls[i] = rows[i].begin(t)
		awaitSent(t, rows[i].relay, 1, "the first request")
	}
	start := fake.Now()
	for _, step := range []struct {
		at    time.Duration
		armed int
	}{{2 * time.Second, reads}, {2250 * time.Millisecond, reads - 2}, {3 * time.Second, reads}, {3250 * time.Millisecond, reads}} {
		fake.AwaitArmedCountAt(t, "the reads' next repeats, or the ends of their waits for a place", start.Add(step.at), step.armed)
		fake.Set(start.Add(step.at))
	}
	testwait.Until(t, "two repeats to be sent", func() (int, bool) { total := sent(); return total, total >= reads+2 })
	fake.AwaitArmedCountAt(t, "every read's budget", start.Add(5*time.Second), reads)
	fake.Set(start.Add(5 * time.Second))
	for i, call := range calls {
		if _, err := call.await(t, "the read to end with its budget"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("read %d = %v, want deadline exceeded", i, err)
		}
		if err := rows[i].client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	if total := sent(); total != reads+2 {
		t.Errorf("ten reads sent %d requests, want their ten first ones and two repeats", total)
	}
	untilNoRepeatIsOpen(t)
}

//nolint:paralleltest // every read of the process shares the count of open repeats.
func TestABurstOfUnansweredConsumerReadsTakesTurnsForTheTwoRepeats(t *testing.T) {
	const reads = 5
	fake := clocktest.New(time.Now())
	rows := make([]*unansweredRead, reads)
	calls := make([]*running[*jetstream.ConsumerInfo], reads)
	for i := range rows {
		rows[i] = newUnansweredRead(t, fmt.Sprintf("ses_unanswered_burst_%d", i), fake)
		rows[i].create(t)
		rows[i].relay.Arm(1)
		calls[i] = rows[i].begin(t)
		awaitSent(t, rows[i].relay, 1, "the first request, which no server answers")
	}
	for range cap(openConsumerReadRepeats) {
		openConsumerReadRepeats <- struct{}{}
	}
	start := fake.Now()
	fake.AwaitArmedCountAt(t, "every read's first repeat", start.Add(2*time.Second), reads)
	fake.Set(start.Add(2 * time.Second))
	fake.AwaitArmedCountAt(t, "every read's wait for a place", start.Add(2250*time.Millisecond), reads)
	for range cap(openConsumerReadRepeats) {
		<-openConsumerReadRepeats
	}
	for i, call := range calls {
		if info, err := call.await(t, "the answer of the read's repeat"); err != nil || info.Name != rows[i].name {
			t.Errorf("read %d = %+v, %v; want the consumer", i, info, err)
		}
		rows[i].requireLine(t, 2, true)
	}
}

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

func deleteAnsweredOnceBack(ctx context.Context, consumers *SessionConsumers, sessionID string, listed *jetstream.ConsumerInfo) (deleted SessionConsumerDelete, answered, earlier bool, err error) {
	err = madeAgainOnceBack(ctx, func() error {
		earlier = earlier || answered || deleted != (SessionConsumerDelete{})
		var callErr error
		deleted, answered, callErr = consumers.DeleteAnswered(ctx, sessionID, listed)
		return callErr
	})
	return deleted, answered, earlier, err
}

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

func TestAResumeRecordOfAnotherStreamIsIgnored(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_other_stream"
	agent := contracts.LegacyAgentSubject(session)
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

// If this test fails because it is brittle, delete it.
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
		t.Errorf("StreamSubjects() = %q, want no %s among them: no session consumer's filter takes the lane", StreamSubjects(), lane)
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
		listed, _, err = consumers.ListSessionConsumers(ctx)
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
	if want := (SessionConsumerDelete{Floor: acked, CreatedAt: listed[session].Created, Deleted: true, Owed: 1}); err != nil || deleted != want {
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
	waitForAckPending(t, consumers, session, 1)
	waitForAckFloor(t, consumers, session, acked)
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

func deleteOnceBack(ctx context.Context, consumers *SessionConsumers, sessionID string, listed *jetstream.ConsumerInfo) (deleted SessionConsumerDelete, err error) {
	err = madeAgainOnceBack(ctx, func() (err error) {
		deleted, err = consumers.Delete(ctx, sessionID, listed)
		return err
	})
	return deleted, err
}

func TestGitHubWildcardNarrowingNamesPatternsThatLoseCoverage(t *testing.T) {
	t.Parallel()
	consumers := SessionConsumers{narrowed: func(string, []string, bool) {}}
	const prefix = "notifications.github.acme.widgets"
	const ci = prefix + ".ci.>"
	const eventStream = prefix + ".stream.>"
	config := jetstream.ConsumerConfig{FilterSubject: prefix + ".>"}
	filters := contracts.GithubSessionTopics(prefix + ".>")
	withoutStream := []string{
		prefix + ".body", prefix + ".body.>",
		prefix + ".ci", ci,
		prefix + ".readiness", prefix + ".readiness.>",
	}
	allNamed := append(slices.Clone(withoutStream), prefix+".stream", eventStream)
	for _, row := range []struct {
		name    string
		filters []string
		want    []string
	}{
		{"no explicit follow", filters, allNamed},
		{"with a stream follow", slices.Concat(filters, []string{prefix + ".stream", eventStream}), withoutStream},
		{"with a partial CI follow", append(slices.Clone(filters), prefix+".ci.workflow_job.>"), allNamed},
		{"with all named follows", slices.Concat(filters, allNamed), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := consumers.droppedFilterSubjects(config, row.filters)
			if !slices.Equal(got, row.want) {
				t.Fatalf("dropped filters %v; want %v", got, row.want)
			}
		})
	}
}
