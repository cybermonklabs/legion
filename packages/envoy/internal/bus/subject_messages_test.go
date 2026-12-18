//go:build natslive

// The read-back rows of the conditional write with no Nats-Msg-Id (subject_messages.go), driven by
// fencedWriter, a caller that writes a record fenced on another subject: after an uncertain
// acknowledgement it reads back the subject it wrote at the stream's leader, writes nothing on a
// read that cannot decide, and moves the fence before any second write, so a first attempt still in
// flight can no longer commit. They run against the in-process nats-server v2.15.1 that
// packages/envoy/go.mod links. The file shares the helpers of subject_messages_live_test.go, so it
// sits behind the same natslive tag, and the envoy-go CI job runs its tests in the
// container-backed NATS matrix step (.github/scripts/go-tagged-tests.sh).

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// recordIDHeader carries the identity of a fenced record, which the read-back compares.
const recordIDHeader = "Envoy-Record-ID"

// fencedOutcome is how a fencedWriter's write ended.
type fencedOutcome string

const (
	fencedAcknowledged fencedOutcome = "acknowledged"
	// fencedFound is a write whose answer did not come and whose first read-back at the stream's
	// leader found the record it sent.
	fencedFound fencedOutcome = "found by the read-back"
	// fencedFoundPastTheFence is a write the first read-back did not find, found by the read after
	// the fence moved: the first attempt landed in between.
	fencedFoundPastTheFence fencedOutcome = "found once the fence moved"
	// fencedWrittenAgain is a write sent again on the moved fence, which no earlier attempt can
	// land beside.
	fencedWrittenAgain fencedOutcome = "written again on the moved fence"
)

// fencedWriter writes a record on its own subject, conditioned on the last sequence of the fence,
// another subject, which the record leaves unchanged, as fan-out writes its authority, pass and
// retirement-request records on the copy fence. A write whose answer did not come
// (ErrUnacknowledged) is resolved by a leader read of the record's subject, never of the fence's,
// and a read that cannot decide authorizes no write. A record that read did not find is written
// again only once the writer has moved the fence, conditioned on the fence's own last sequence, so
// the first attempt, conditioned on the sequence before, can no longer land, and a leader read
// after it still finds no copy.
type fencedWriter struct {
	client        *Client
	stream        string
	fence, record string
	// unanswered, where set, is called once the first send is ErrUnacknowledged, before any read;
	// absent, where set, once a leader read found no copy of the record, before anything more is
	// written.
	unanswered, absent func()
}

// write stores the record id on w.record conditioned on the fence's last sequence fence, its first
// send bounded by attempt and what follows it by ctx.
func (w fencedWriter) write(attempt, ctx context.Context, id string, fence uint64) (fencedOutcome, error) {
	_, err := w.send(attempt, id, fence)
	if err == nil {
		return fencedAcknowledged, nil
	}
	if !errors.Is(err, ErrUnacknowledged) {
		return "", err
	}
	if w.unanswered != nil {
		w.unanswered()
	}
	if found, err := w.holds(ctx, id); err != nil || found {
		return fencedFound, err
	}
	if w.absent != nil {
		w.absent()
	}
	moved, err := w.client.PublishIfLastSubjectSequence(ctx, w.stream, SubjectWrite{Subject: w.fence, Data: []byte("fence")}, "", fence)
	if err != nil {
		return "", fmt.Errorf("move the fence past %d: %w", fence, err)
	}
	if found, err := w.holds(ctx, id); err != nil || found {
		return fencedFoundPastTheFence, err
	}
	if _, err := w.send(ctx, id, moved); err != nil {
		return "", err
	}
	return fencedWrittenAgain, nil
}

// send is one conditional write of the record id at the fence's last sequence fence.
func (w fencedWriter) send(ctx context.Context, id string, fence uint64) (uint64, error) {
	record := SubjectWrite{Subject: w.record, Header: map[string][]string{recordIDHeader: {id}}, Data: []byte("authority " + id)}
	return w.client.PublishIfLastSubjectSequence(ctx, w.stream, record, w.fence, fence)
}

// readBackWait bounds each read-back on its own, so a read no leader answers ends as undecided
// with the write's own bound still left for what the writer does next.
const readBackWait = 2 * time.Second

// holds reports whether the stream's leader holds the record id as the newest message of the
// record's subject; any answer but a message or ErrNoMessage decides nothing and is an error.
func (w fencedWriter) holds(ctx context.Context, id string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, readBackWait)
	defer cancel()
	message, err := w.client.LastBySubject(ctx, w.stream, w.record)
	switch {
	case errors.Is(err, ErrNoMessage):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("the read-back of %s decided nothing: %w", w.record, err)
	}
	return slices.Equal(message.Header[recordIDHeader], []string{id}), nil
}

// copiesOf is how many messages stream holds on subject, read through client at the stream's
// leader.
func copiesOf(t *testing.T, client *Client, stream, subject string) uint64 {
	t.Helper()
	status, err := client.StreamStatus(testwait.Context(t), stream, subject)
	if err != nil {
		t.Fatalf("read %s's messages on %s: %v", stream, subject, err)
	}
	return status.Subjects[subject]
}

// An authority record conditioned on the copy fence, whose acknowledgement the proxy holds back
// once the stream stored it, is ErrUnacknowledged after one request; the writer's one read back is
// a stream message get of the record's own subject, which finds the record, and the stream holds
// one copy, the fence untouched.
func TestAnAuthorityRecordWhoseAcknowledgementIsLostIsReadBackOnItsOwnSubject(t *testing.T) {
	t.Parallel()
	const stream = "FENCED_AUTHORITY"
	const fence, record = "fanout.fence.ses_a", "fanout.authority.ses_a"
	uri := testnats.URL(t)
	_, js := streamOn(t, uri, jetstream.StreamConfig{Name: stream, Subjects: []string{"fanout.>"}, Storage: jetstream.MemoryStorage, AllowDirect: true})
	fenceAt := storeMessage(t, js, fence, nil, "fence")
	proxy := testnats.StartProxy(t, uri, testnats.ProxyRecordSubjects())
	client := serverClient(t, proxy.URL())
	proxy.WithholdPublishAck(stream, fenceAt+1)
	requests := watchAPIRequests(t, client.Connection())
	w := fencedWriter{client: client, stream: stream, fence: fence, record: record}

	// The send is expected to go unanswered, so its own short bound ends it.
	attempt, cancel := context.WithTimeout(testwait.Context(t), 500*time.Millisecond)
	defer cancel()
	outcome, err := w.write(attempt, testwait.Context(t), "rec-1", fenceAt)
	if err != nil || outcome != fencedFound {
		t.Fatalf("the write whose acknowledgement was held back = %q, %v; want %q", outcome, err, fencedFound)
	}
	requests.requireOneMessageGet(t, stream, map[string]any{"last_by_subj": record})
	if err := client.Flush(testwait.Context(t)); err != nil {
		t.Fatalf("flush the writer's connection: %v", err)
	}
	if sent := slices.DeleteFunc(proxy.TakeSubjects(t), func(subject string) bool { return subject != record && subject != fence }); !slices.Equal(sent, []string{record}) {
		t.Errorf("the writer published on %v, want the one request on %s", sent, record)
	}
	if held := copiesOf(t, client, stream, record); held != 1 {
		t.Errorf("the stream holds %d copies of the record, want 1", held)
	}
	if newest, err := client.LastBySubject(testwait.Context(t), stream, fence); err != nil || newest.Sequence != fenceAt {
		t.Errorf("the fence's newest message is %+v (%v), want the one at %d: the write leaves it unchanged", newest, err, fenceAt)
	}
}

// A cluster member held behind (testnats.Cluster.HoldMemberBehind) holds no copy of a record the
// stream stored after the hold, so a direct get through it, which its own copy answers, finds
// none. A writer connected through that member whose acknowledgement is lost reads the record back
// at the stream's leader, finds it, and writes nothing more: the fence keeps its sequence and the
// stream holds one copy.
func TestALaggingReplicaDoesNotHideAFirstWrite(t *testing.T) {
	t.Parallel()
	const stream = "FENCED_LAGGING"
	const fence, record = "lagging.fence.ses_a", "lagging.authority.ses_a"
	cluster := testnats.StartClusterConfig(t, 3, "")
	cluster.CreateStream(t, nats.StreamConfig{Name: stream, Subjects: []string{"lagging.>"}, Storage: nats.FileStorage, Replicas: 3, AllowDirect: true})
	cluster.MoveStreamLeader(t, stream, 0)
	fenced, err := cluster.JetStream(t).Publish(fence, []byte("fence"))
	if err != nil {
		t.Fatalf("store the fence: %v", err)
	}
	cluster.AwaitReplicated(t, stream)
	cluster.HoldMemberBehind(t, 2, "", stream)
	client := serverClient(t, cluster.Servers[2].URL())
	thaw := cluster.Servers[2].FreezeReplies(t)
	w := fencedWriter{client: client, stream: stream, fence: fence, record: record, unanswered: func() {
		testwait.Until(t, "the stream's leader to hold the record whose acknowledgement was lost", func() (uint64, bool) {
			held := cluster.Servers[0].StoredOn(t, testnats.Context(t), stream, record)
			return held, held == 1
		})
		thaw()
	}}

	// The send is expected to go unanswered, so its own short bound ends it.
	attempt, cancel := context.WithTimeout(testwait.Context(t), 500*time.Millisecond)
	defer cancel()
	outcome, err := w.write(attempt, testwait.Context(t), "rec-1", fenced.Sequence)
	behind := testnats.Connect(t, cluster.Servers[2].URL())
	t.Cleanup(behind.Close)
	direct, directErr := behind.RequestWithContext(testwait.Context(t), "$JS.API.DIRECT.GET."+stream+"."+record, nil)
	if directErr != nil || direct.Header.Get("Status") != "404" {
		t.Fatalf("UNKNOWN: the direct get of %s through member %s answered %v (%v), want 404: the member is not behind, so the row tests nothing", record, cluster.Name(2), direct, directErr)
	}
	if err != nil || outcome != fencedFound {
		t.Fatalf("the write through the member held behind = %q, %v; want %q", outcome, err, fencedFound)
	}
	if newest, err := client.LastBySubject(testwait.Context(t), stream, fence); err != nil || newest.Sequence != fenced.Sequence {
		t.Errorf("the fence's newest message is %+v (%v), want the one at %d: the writer wrote nothing after the read-back", newest, err, fenced.Sequence)
	}
	if held := cluster.Servers[0].StoredOn(t, testnats.Context(t), stream, record); held != 1 {
		t.Errorf("the stream's leader holds %d copies of the record, want 1", held)
	}
}

// A read-back that no leader answers decides nothing, so the writer writes nothing: once the
// stream's leader and one other copy stop after a record's acknowledgement was lost, the writer's
// leader read through the copy left running fails, its write ends with that error, and its
// connection publishes nothing more on the record's subject or the fence's.
func TestAnUndecidedReadAuthorizesNoSecondWrite(t *testing.T) {
	t.Parallel()
	const stream = "FENCED_UNDECIDED"
	const fence, record = "undecided.fence.ses_a", "undecided.authority.ses_a"
	cluster := testnats.StartCluster(t, 3)
	cluster.CreateStream(t, nats.StreamConfig{Name: stream, Subjects: []string{"undecided.>"}, Storage: nats.FileStorage, Replicas: 3})
	cluster.MoveStreamLeader(t, stream, 0)
	fenced, err := cluster.JetStream(t).Publish(fence, []byte("fence"))
	if err != nil {
		t.Fatalf("store the fence: %v", err)
	}
	cluster.AwaitReplicated(t, stream)
	client := serverClient(t, cluster.Servers[2].URL())
	writes := []*nats.Subscription{watchSubject(t, client.Connection(), record), watchSubject(t, client.Connection(), fence)}
	thaw := cluster.Servers[2].FreezeReplies(t)
	w := fencedWriter{client: client, stream: stream, fence: fence, record: record, unanswered: func() {
		testwait.Until(t, "the stream's leader to hold the record whose acknowledgement was lost", func() (uint64, bool) {
			held := cluster.Servers[0].StoredOn(t, testnats.Context(t), stream, record)
			return held, held == 1
		})
		thaw()
		for _, sub := range writes {
			heldBefore(t, client.Connection(), sub)
		}
		// A server that stops first hands each Raft leadership it holds to a live peer (nats-server
		// v2.15.1 Shutdown and raft StepDown, server.go:2627-2628, raft.go:2366-2442). The copy left
		// running, handed the stream's by either stop, wins it with the vote of the other member
		// before that member is gone, and then leads alone, answering leader reads from its own copy,
		// until it finds its quorum lost 10 seconds on (lostQuorumInterval). The routes are frozen
		// across both stops, so no hand-off and no vote reaches it.
		thawRoutes := cluster.FreezeRoutes(t)
		cluster.Servers[0].Stop(t)
		cluster.Servers[1].Stop(t)
		thawRoutes()
	}}

	// The send is expected to go unanswered, so its own short bound ends it; the read-back, which no
	// leader answers, ends at readBackWait, well inside the write's bound.
	attempt, cancel := context.WithTimeout(testwait.Context(t), 500*time.Millisecond)
	defer cancel()
	resolve, cancelResolve := context.WithTimeout(testwait.Context(t), 5*readBackWait)
	defer cancelResolve()
	outcome, err := w.write(attempt, resolve, "rec-1", fenced.Sequence)
	if err == nil || errors.Is(err, ErrNoMessage) {
		t.Fatalf("the write whose read-back no leader answered = %q, %v; want the read-back's failure", outcome, err)
	}
	for _, sub := range writes {
		if sent := heldBefore(t, client.Connection(), sub); len(sent) != 0 {
			t.Errorf("the writer published %d messages on %s after the read-back decided nothing, want none", len(sent), sub.Subject)
		}
	}
}

// A first attempt still in flight at the writer's read-back, which lands after that read, is
// applied once: the read finds no copy, the writer moves the fence, the read after it finds the
// first attempt, and the stream holds one copy of the record. The proxy holds the first send back
// (testnats.Proxy.Withhold) and lets it land once the read found nothing.
func TestAnOutstandingFirstAttemptIsAppliedOnce(t *testing.T) {
	t.Parallel()
	const stream = "FENCED_OUTSTANDING"
	const fence, record = "outstanding.fence.ses_a", "outstanding.authority.ses_a"
	uri := testnats.URL(t)
	_, js := streamOn(t, uri, jetstream.StreamConfig{Name: stream, Subjects: []string{"outstanding.>"}, Storage: jetstream.MemoryStorage})
	fenceAt := storeMessage(t, js, fence, nil, "fence")
	proxy := testnats.StartProxy(t, uri)
	client := serverClient(t, proxy.URL())
	reader := serverClient(t, uri)
	held := proxy.Withhold(record, "rec-1")
	w := fencedWriter{client: client, stream: stream, fence: fence, record: record, absent: func() {
		held.Release()
		testwait.Until(t, "the first attempt, let go once the read found no copy, to land", func() (uint64, bool) {
			n := copiesOf(t, reader, stream, record)
			return n, n == 1
		})
	}}

	// The send is expected to go unanswered, so its own short bound ends it.
	attempt, cancel := context.WithTimeout(testwait.Context(t), 500*time.Millisecond)
	defer cancel()
	outcome, err := w.write(attempt, testwait.Context(t), "rec-1", fenceAt)
	if err != nil || outcome != fencedFoundPastTheFence {
		t.Fatalf("the write whose first attempt landed after the read-back = %q, %v; want %q", outcome, err, fencedFoundPastTheFence)
	}
	if n := copiesOf(t, reader, stream, record); n != 1 {
		t.Errorf("the stream holds %d copies of the record, want 1: a reader would apply it %d times", n, n)
	}
}
