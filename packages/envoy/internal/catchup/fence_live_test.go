//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// fencedHeaderMax is the most header bytes a fenced store of a context's key may take: R7's 256
// bytes and the head subject's expectation line, at most 2,048 bytes at the session-id bound.
const fencedHeaderMax = 2048 + 256

// contextHeadHeader is the header in which a staged part names its context's head key subject.
const contextHeadHeader = "Envoy-Context-Head"

// requireFencedOn fails t unless msg, a stored text or part, expected the head key subject head at
// a revision of at least least, and answers that revision.
func requireFencedOn(t *testing.T, what string, msg bus.SubjectMessage, head string, least uint64) uint64 {
	t.Helper()
	at, err := strconv.ParseUint(headerValueOf(msg.Header, jetstream.ExpectedLastSubjSeqHeader), 10, 64)
	if err != nil || at < least || at == 0 || headerValueOf(msg.Header, jetstream.ExpectedLastSubjSeqSubjHeader) != head {
		t.Fatalf("%s at %d carries %v; want it to expect %s at a revision of at least %d", what, msg.Sequence, msg.Header, head, max(least, 1))
	}
	if g := headerValueOf(msg.Header, jetstream.ExpectedLastSeqHeader); g != "" {
		t.Fatalf("%s at %d expects the bucket stream's last sequence %s, want no whole-bucket expectation", what, msg.Sequence, g)
	}
	return at
}

// writeKeyOn stores value on subject of the context records' stream conditional on its last
// sequence last, as another writer does, and answers the sequence it stored at.
func writeKeyOn(r *rig, subject string, value []byte, last uint64) (uint64, error) {
	header := natsgo.Header{}
	header.Set(jetstream.ExpectedStreamHeader, catchuptest.ContextRecordsStream)
	header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(last, 10))
	ack, err := r.js.PublishMsg(testnats.Context(r.t), &natsgo.Msg{Subject: subject, Header: header, Data: value})
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
}

// leadReadWait bounds each read and each step-down ask of leadOn. One sent across a leader change
// draws no answer, so the bound is what each such call costs leadOn before its next read; a
// leader's answer comes far within it.
const leadReadWait = 2 * time.Second

// leadOn makes member the leader of stream, through the operator, who may ask a stream's leader to
// step down, and returns once the stream reports member as its leader with every copy current. As
// testnats.Cluster.MoveStreamLeader does, it asks only while another member leads, and each read and
// each ask waits leadReadWait for its answer: only the stream's leader answers either, so one sent
// across a leader change draws no answer and is sent again on the next read.
func leadOn(t *testing.T, r *rig, stream string, member int) {
	t.Helper()
	want := r.cluster.Name(member)
	testwait.Until(t, stream+" to be led by "+want+" with every copy current", func() (*jetstream.StreamInfo, bool) {
		read, cancel := context.WithTimeout(testnats.Context(t), leadReadWait)
		defer cancel()
		s, err := r.js.Stream(read, stream)
		if err != nil {
			return nil, false
		}
		info := s.CachedInfo()
		if info.Cluster == nil || info.Cluster.Leader == "" {
			return info, false
		}
		if info.Cluster.Leader == want {
			current := len(info.Cluster.Replicas) == 2
			for _, peer := range info.Cluster.Replicas {
				current = current && peer.Current
			}
			return info, current
		}
		ask, cancel := context.WithTimeout(testnats.Context(t), leadReadWait)
		defer cancel()
		request := []byte(`{"placement":{"preferred":"` + want + `"}}`)
		_, _ = r.operator.RequestWithContext(ask, "$JS.API.STREAM.LEADER.STEPDOWN."+stream, request)
		return info, false
	})
}

// R7's text fence: each store of a context's topic text or authority part expects the context's
// head key on its own subject, at the head revision its step read (bus.Client.PutKeyIfSubjectAt).
func TestTheTextFence(t *testing.T) {
	// Another session writes its own head before each of a registration's text and part stores is
	// sent: none of them is refused, and each is sent once, expecting the context's head. A
	// collection record written on the head between a follow's two text stores refuses the second,
	// which is stored again only under the collection record. A registration in parts of another
	// context sends each staged part once, through the guard with its own key empty, never
	// expecting the head, and the other session's head writes refuse none.
	t.Run("another_session", func(t *testing.T) {
		const otherSession = "ses_text_fence_other"
		r := newRig(t, rigConfig{sessions: []string{otherSession}})
		c := r.contextOf(1, rigSession, 0)
		ckey, err := native.ContextCkey(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		own := "$KV." + native.ContextRecordsBucket + "." + ckey + "."
		head, err := native.ContextHeadKeySubject(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		parted := r.contextOf(1, rigSession, 1)
		partedCkey, err := native.ContextCkey(parted.sid, parted.ctx)
		if err != nil {
			t.Fatal(err)
		}
		partedOwn := "$KV." + native.ContextRecordsBucket + "." + partedCkey + "."
		partedHead, err := native.ContextHeadKeySubject(parted.sid, parted.ctx)
		if err != nil {
			t.Fatal(err)
		}
		other := r.contextOf(1, otherSession, 0)
		otherHead, err := native.ContextHeadKeySubject(other.sid, other.ctx)
		if err != nil {
			t.Fatal(err)
		}
		creation := encode(t, listenerwire.CatchupContextCreation{Create: true})
		var (
			mu         sync.Mutex
			sent       = map[string]int{}
			guarded    = map[string][]string{}
			otherAt    uint64
			hookErrors []error
			collectOn  string
			collect    func() error
		)
		writing := func(_ context.Context, subject string) {
			if !strings.HasPrefix(subject, own) && !strings.HasPrefix(subject, partedOwn) {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			sent[subject]++
			if sent[subject] > 1 {
				return
			}
			at, err := writeKeyOn(r, otherHead, creation, otherAt)
			if err != nil {
				hookErrors = append(hookErrors, err)
			}
			otherAt = at
			if subject == collectOn {
				hookErrors = append(hookErrors, collect())
			}
		}
		guarding := func(_ context.Context, kind, subject string) {
			mu.Lock()
			defer mu.Unlock()
			guarded[subject] = append(guarded[subject], kind)
		}
		r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: writing, GuardWriting: guarding}})
		const first, second = "notifications.test.fence.first", "notifications.test.fence.second"
		c.registered(first, second)
		mu.Lock()
		if err := errors.Join(hookErrors...); err != nil {
			t.Fatalf("the other session's head writes: %v", err)
		}
		// The byte budget's key is written conditional on its own subject, never on the head, so
		// only the texts and parts are the fenced stores.
		budget := "$KV." + native.ContextRecordsBucket + "." + budgetKey(t, c)
		stores := make([]string, 0, len(sent))
		for subject, n := range sent {
			if !strings.HasPrefix(subject, own) || subject == budget {
				continue
			}
			stores = append(stores, subject)
			if n != 1 {
				t.Errorf("the registration sent its store of %s %d times, want once: the other session's write refused it", subject, n)
			}
		}
		mu.Unlock()
		if len(stores) < 3 || otherAt == 0 {
			t.Fatalf("the registration stored %d texts and parts, the other session's head at %d; want two texts and a part, each after a write of the other head", len(stores), otherAt)
		}
		registered := r.writer.Head(c.sid, c.ctx)

		const third, fourth = "notifications.test.fence.third", "notifications.test.fence.fourth"
		fourthKey := collectionTopic(t, c.ctx, fourth)
		fourthSubject := "$KV." + native.ContextRecordsBucket + "." + fourthKey
		var collected uint64
		mu.Lock()
		collectOn = fourthSubject
		collect = func() error {
			h := r.writer.Head(c.sid, c.ctx)
			value := *h.Value
			value.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
			value.ExpectedRevision = h.Revision
			body, err := listenerwire.EncodeCatchup(value)
			if err != nil {
				return err
			}
			collected, err = writeKeyOn(r, head, body, h.Revision)
			return err
		}
		mu.Unlock()
		c.followed(third, fourth)
		mu.Lock()
		if err := errors.Join(hookErrors...); err != nil || collected == 0 {
			t.Fatalf("the collection record between the follow's text stores was not written: %v", err)
		}
		mu.Unlock()
		client := &bus.Client{Conn: r.operator}
		for from := collected + 1; ; {
			msg, err := client.NextBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, fourthSubject, from)
			if errors.Is(err, bus.ErrNoMessage) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			requireFencedOn(t, "the text of "+fourth+" stored after the collection record", msg, head, collected)
			from = msg.Sequence + 1
		}
		collectionPresent(t, r, fourthKey)
		// The registration's expectations are read last, so a store sent with no expectation fails
		// where it lands after the collection record.
		for _, subject := range stores {
			msg, err := client.LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, subject)
			if err != nil {
				t.Fatal(err)
			}
			if at := requireFencedOn(t, subject, msg, head, 1); at >= registered.Revision {
				t.Fatalf("%s expects the head at %d, at or past the registration's commit at %d", subject, at, registered.Revision)
			}
		}

		authority, err := listenerwire.EncodeCatchupAuthorityParts(parted.sid, parted.scope, false, parted.projects)
		if err != nil {
			t.Fatal(err)
		}
		collectionMultipartRegister(parted, authority, "notifications.test.fence.parted")
		stagedPrefix := partedOwn + native.ContextStagedKeyToken + "."
		mu.Lock()
		if err := errors.Join(hookErrors...); err != nil {
			t.Fatalf("the other session's head writes: %v", err)
		}
		var staged []string
		for subject, n := range sent {
			if !strings.HasPrefix(subject, stagedPrefix) {
				continue
			}
			staged = append(staged, subject)
			if n != 1 {
				t.Errorf("the registration in parts sent its staged part %s %d times, want once: the other session's write refused it", subject, n)
			}
			if kinds := guarded[subject]; !slices.Equal(kinds, []string{"staged-part"}) {
				t.Errorf("the guard saw the staged part %s as %v, want one expect-empty write of kind staged-part", subject, kinds)
			}
		}
		mu.Unlock()
		if len(staged) == 0 {
			t.Fatalf("the registration in parts sent no staged part")
		}
		for _, subject := range staged {
			msg, err := client.LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, subject)
			if err != nil {
				t.Fatal(err)
			}
			if headerValueOf(msg.Header, jetstream.ExpectedLastSubjSeqSubjHeader) != "" || headerValueOf(msg.Header, jetstream.ExpectedLastSubjSeqHeader) != "0" || headerValueOf(msg.Header, contextHeadHeader) != partedHead {
				t.Errorf("the staged part %s at %d carries %v; want it to expect its own key empty, name %s in %s and expect nothing of the head", subject, msg.Sequence, msg.Header, partedHead, contextHeadHeader)
			}
		}
	})

	// Two writes of one context that expect its head, a follow's text store and a part request's,
	// meet while the first is in flight at the stream's leader: the leader refuses the second, which
	// reads the head again, finds it unchanged and is sent again within its request, and both the
	// follow and the part request succeed. The follow runs on replica a and the part request on
	// replica b, since a runs at most one change of a context at a time and would hold the part
	// request in its queue until the follow ends.
	t.Run("in_flight", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		c := r.contextOf(1, rigSession, 0)
		const followed, parted = "notifications.test.fence.flight.follow", "notifications.test.fence.flight.part"
		followSubject := "$KV." + native.ContextRecordsBucket + "." + collectionTopic(t, c.ctx, followed)
		partSubject := "$KV." + native.ContextRecordsBucket + "." + collectionTopic(t, c.ctx, parted)
		var (
			mu       sync.Mutex
			armed    bool
			sends    = map[string]int{}
			arrived  = map[string]chan struct{}{followSubject: make(chan struct{}), partSubject: make(chan struct{})}
			release  = map[string]chan struct{}{followSubject: make(chan struct{}), partSubject: make(chan struct{})}
			resent   = make(chan string, 1)
			resentAt string
		)
		writing := func(ctx context.Context, subject string) {
			mu.Lock()
			if !armed || arrived[subject] == nil {
				mu.Unlock()
				return
			}
			sends[subject]++
			n := sends[subject]
			if n == 2 && resentAt == "" {
				resentAt = subject
				resent <- subject
			}
			mu.Unlock()
			if n == 1 {
				close(arrived[subject])
				select {
				case <-release[subject]:
				case <-ctx.Done():
				}
			}
		}
		r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: writing}})
		b := r.start("b", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: writing}})
		catchup.StopContextEndpointsForTest(b.service)
		c.registered()
		leadOn(t, r, catchuptest.ContextRecordsStream, 0)
		mu.Lock()
		armed = true
		mu.Unlock()
		follow := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow,
			encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{followed}}))
		testwait.Receive(t, "the follow's text store", arrived[followSubject])
		text, err := listenerwire.EncodeCatchupTopicText(parted)
		if err != nil {
			t.Fatal(err)
		}
		part := make(chan error, 1)
		go func() {
			answer, err := catchup.ContextPartForTest(testnats.Context(t), b.service, c.sid, c.ctx, listenerwire.CatchupVerbFollow,
				native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: text}}})
			if err == nil && answer.Stored != 1 {
				err = errors.New("the part request stored " + strconv.FormatUint(answer.Stored, 10) + " items, want 1")
			}
			part <- err
		}()
		testwait.Receive(t, "the part request's text store", arrived[partSubject])
		thaw := r.cluster.FreezeRoutes(t)
		defer thaw()
		close(release[partSubject])
		testwait.Until(t, "the part request's store to reach the stream's leader", func() ([]string, bool) {
			subjects := b.pinnedSubjects(t)
			for _, subject := range subjects {
				if subject == partSubject {
					return nil, true
				}
			}
			return subjects, false
		})
		close(release[followSubject])
		again := testwait.Receive(t, "a store the other's in-flight store refused, sent again", resent)
		thaw()
		answer := testwait.Receive(t, "the follow's answer", follow)
		if answer.err != nil || answer.answer.Result == nil {
			t.Fatalf("the follow whose store %s was refused in flight was answered %+v (%v), want its commit", again, answer.answer, answer.err)
		}
		if err := testwait.Receive(t, "the part request's answer", part); err != nil {
			t.Fatalf("the part request whose store %s was refused in flight: %v", again, err)
		}
		collectionPresent(t, r, collectionTopic(t, c.ctx, followed))
		collectionPresent(t, r, collectionTopic(t, c.ctx, parted))
	})

	// A context of the longest session id stores its text with the expectation of its head key's
	// subject, of more than 1,905 bytes, in a header block within the fenced store's bound.
	t.Run("long_sid", func(t *testing.T) {
		longest := strings.Repeat("s", native.NativeSessionIDMaxBytes)
		r := newRig(t, rigConfig{sessions: []string{longest}})
		r.start("a", 0, replicaConfig{})
		c := r.contextClient(1, longest, "person", catchuptest.CopyProject)
		const topic = "notifications.test.fence.long"
		c.registered(topic)
		digest, err := native.TopicDigest(topic)
		if err != nil {
			t.Fatal(err)
		}
		key, err := native.ContextTopicKey(c.sid, c.ctx, digest)
		if err != nil {
			t.Fatal(err)
		}
		head, err := native.ContextHeadKeySubject(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		msg := collectionPresent(t, r, key)
		requireFencedOn(t, "the text at the longest session id", msg, head, 1)
		largest := map[string][]string{}
		for name, values := range msg.Header {
			largest[name] = values
		}
		largest[jetstream.ExpectedLastSubjSeqHeader] = []string{"18446744073709551615"}
		if block := headerBlockBytes(largest); block > fencedHeaderMax {
			t.Fatalf("the text's header block takes %d bytes at a 20-digit revision, past %d", block, fencedHeaderMax)
		}
	})
}
