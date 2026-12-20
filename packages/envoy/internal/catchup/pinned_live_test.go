//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// bucketTraffic reports whether subject is a change's call on the storage streams that a pinned
// connection carries: a publish of envoy_context_records, a request for the state of its stream, or a
// message get, by the stream's leader or by a direct get on the bucket's stream or ENVOY_NOTIFICATIONS.
func bucketTraffic(subject string) bool {
	for _, prefix := range []string{
		"$KV." + native.ContextRecordsBucket + ".",
		"$JS.API.STREAM.INFO." + catchuptest.ContextRecordsStream,
		"$JS.API.STREAM.MSG.GET.",
		"$JS.API.DIRECT.GET." + catchuptest.ContextRecordsStream,
		"$JS.API.DIRECT.GET." + bus.Stream,
	} {
		if strings.HasPrefix(subject, prefix) {
			return true
		}
	}
	return false
}

// storageCall reports whether subject is a JetStream API call on a storage stream a change attempt
// reads: ENVOY_MAILBOXES, envoy_transfers, ENVOY_NOTIFICATIONS or envoy_context_records. A call on
// the catchup-retirements durable is none, since its pull stays on the reconnecting connection.
func storageCall(subject string) bool {
	if !strings.HasPrefix(subject, "$JS.API.") || strings.HasPrefix(subject, "$JS.API.CONSUMER.") && strings.HasSuffix(subject, "."+topology.CatchupRetirementsDurable) {
		return false
	}
	for _, token := range strings.Split(subject, ".") {
		switch token {
		case native.MailboxStream, "KV_" + native.TransfersBucket, bus.Stream, catchuptest.ContextRecordsStream:
			return true
		}
	}
	return false
}

// A change makes every call on the storage streams on the replica's pinned connection, and on its
// reconnecting connections none but admission's readings: a registration, a follow in parts, an
// unfollow and a retirement; then, in a moved session at its context cap, a registration that
// passes the transfer gate of an open transfer and activates it, captures the mailbox tail, and
// has admission's count collect a retired context whose retirement's record the stream no longer
// holds; and a follow of that context. Each window closes once the replica runs no handler and
// both its proxies have passed every publish of its three connections.
func TestAChangeReadsAndWritesTheBucketOnlyOnThePinnedConnection(t *testing.T) {
	const movedSession = "ses_catchup_moved"
	r := newRig(t, rigConfig{sessions: []string{movedSession}})
	clock := &collectionClock{}
	histories := catchuptest.NewHistories()
	var readings atomic.Int64
	a := r.start("a", 0, replicaConfig{
		now: clock.now, histories: histories, env: []string{catchup.ContextCapSetting + "=2"},
		hooks: catchup.Hooks{AdmissionReading: func(context.Context) { readings.Add(1) }},
	})
	c := r.contextOf(1, rigSession, 0)
	text, err := listenerwire.EncodeCatchupTopicText(betaTopic)
	if err != nil {
		t.Fatal(err)
	}
	follow := newChangeID()
	other, retired, activating := r.contextOf(1, movedSession, 0), r.contextOf(1, movedSession, 1), r.contextOf(1, movedSession, 2)
	transferID := id.New()
	// prepareMoved makes the moved session's state while it is still a session created native: a
	// registered context, and a retired one whose head subject's records are deleted; then its
	// move, an open transfer, and keys old enough for the collection to take the retired context's.
	prepareMoved := func() {
		other.registered(alphaTopic)
		retired.registered(alphaTopic)
		retired.retired()
		stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range r.writer.Records(movedSession, retired.ctx) {
			if err := stream.DeleteMsg(testnats.Context(t), record.Seq); err != nil {
				t.Fatal(err)
			}
		}
		histories.Set(movedSession, moved(t, transferID))
		g := &gate{t: t, r: r, sid: movedSession, keyState: native.TransferOpen}
		g.put(g.key(native.TransferOpen, transferID, ""))
		clock.advance(73 * time.Hour)
	}
	for _, change := range []struct {
		name    string
		c       *contextClient
		prepare func()
		run     func()
	}{
		{name: "a registration", c: c, run: func() { c.registered(alphaTopic) }},
		{name: "a follow in parts", c: c, run: func() {
			sendContextPart(c, listenerwire.CatchupVerbFollow, follow, native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text})
			answer := askContext[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, manifestBody(t, follow, native.ContextChangeFollow, 0, betaTopic))
			stored(t, "the follow in parts", answer.Result, answer.Refusal)
		}},
		{name: "an unfollow", c: c, run: func() { c.unfollowed(alphaTopic) }},
		{name: "a retirement", c: c, run: func() { c.retired() }},
		{name: "a registration at the cap that activates a transfer and collects a retired context", c: activating, prepare: prepareMoved, run: func() {
			result := activating.registered()
			if result.Transfer == nil || result.Transfer.ID != transferID {
				t.Errorf("the moved session's registration answered the transfer %+v, want the activation of %s", result.Transfer, transferID)
			}
			head, err := native.ContextHeadKey(movedSession, retired.ctx)
			if err != nil {
				t.Fatal(err)
			}
			collectionDeleted(t, r, head, "72h")
		}},
		{name: "a follow in the moved session", c: activating, run: func() { activating.followed(betaTopic) }},
	} {
		if change.prepare != nil {
			change.prepare()
		}
		before, pinnedBefore, readingsBefore := len(a.subjects(t)), len(a.pinnedSubjects(t)), readings.Load()
		change.run()
		testwait.Until(t, "the replica to run no handler", func() (int64, bool) {
			running := catchup.HandlersRunning(a.service)
			return running, running == 0
		})
		if err := catchup.FlushForTest(testnats.Context(t), a.service); err != nil {
			t.Fatalf("flush the replica's connections: %v", err)
		}
		admissionReadings := readings.Load() - readingsBefore
		for _, subject := range a.subjects(t)[before:] {
			if subject == "$JS.API.STREAM.INFO."+bus.Stream && admissionReadings > 0 {
				admissionReadings--
				continue
			}
			if bucketTraffic(subject) || storageCall(subject) {
				t.Errorf("%s sent %s on the replica's reconnecting connection, want it on the pinned connection", change.name, subject)
			}
		}
		pinned := slices.DeleteFunc(a.pinnedSubjects(t)[pinnedBefore:], func(subject string) bool { return !bucketTraffic(subject) })
		if !slices.Contains(pinned, catchuptest.HeadKey(t, change.c.sid, change.c.ctx)) || !slices.Contains(pinned, "$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream) ||
			!slices.ContainsFunc(pinned, func(subject string) bool { return strings.HasPrefix(subject, "$JS.API.STREAM.MSG.GET.") }) {
			t.Errorf("%s sent %v on the pinned connection, want its commit, a read of the bucket's state and its message reads there", change.name, pinned)
		}
	}
}
