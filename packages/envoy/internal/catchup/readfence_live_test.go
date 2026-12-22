//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// readFences is the value service serves for envoy_catchup_read_fences_total of cause and outcome,
// and whether it serves that series.
func readFences(t *testing.T, service *catchup.Service, cause, outcome string) (int64, bool) {
	t.Helper()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	series := fmt.Sprintf("%s{cause=%q,outcome=%q} ", catchup.ReadFencesSeries, cause, outcome)
	for line := range strings.Lines(recorder.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line)+" ", series); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return n, true
		}
	}
	return 0, false
}

// fenceCounts is each outcome's count of cause that service serves, failing t where a series is
// not served.
func fenceCounts(t *testing.T, service *catchup.Service, cause string) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for _, outcome := range []string{"acknowledged", "refused", "unanswered"} {
		n, served := readFences(t, service, cause, outcome)
		if !served {
			t.Fatalf("the metrics serve no series %s{cause=%q,outcome=%q}", catchup.ReadFencesSeries, cause, outcome)
		}
		counts[outcome] = n
	}
	return counts
}

// requireFenceCounts fails t unless the counts of cause moved from before by exactly rose.
func requireFenceCounts(t *testing.T, service *catchup.Service, cause string, before map[string]int64, rose map[string]int64) {
	t.Helper()
	after := fenceCounts(t, service, cause)
	for outcome, n := range before {
		if after[outcome] != n+rose[outcome] {
			t.Errorf("%s{cause=%q,outcome=%q} = %d, want %d", catchup.ReadFencesSeries, cause, outcome, after[outcome], n+rose[outcome])
		}
	}
}

// fenceKeyOf is session sid's read-fence key.
func fenceKeyOf(t *testing.T, sid string) string {
	t.Helper()
	key, err := native.ContextReadFenceKey(sid)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// headMessage is c's head key's last message at the leader.
func headMessage(t *testing.T, r *rig, c *contextClient) bus.SubjectMessage {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadKey(t, c.sid, c.ctx))
	if err != nil {
		t.Fatalf("read the head key of %s: %v", c.ctx, err)
	}
	return msg
}

// requireFenceOver fails t unless the read-fence key of c's session holds one empty value that
// expected c's head key's subject at revision, with no Nats-Msg-Id and no expectation of the
// bucket stream's last sequence, and answers it.
func requireFenceOver(t *testing.T, r *rig, c *contextClient, revision uint64) bus.SubjectMessage {
	t.Helper()
	fence := collectionPresent(t, r, fenceKeyOf(t, c.sid))
	if len(fence.Data) != 0 {
		t.Errorf("the read fence holds %q, want an empty value", fence.Data)
	}
	if at := requireFencedOn(t, "the read fence", fence, catchuptest.HeadKey(t, c.sid, c.ctx), revision); at != revision {
		t.Errorf("the read fence expected the head at %d, want %d", at, revision)
	}
	if ids := fence.Header[jetstream.MsgIDHeader]; len(ids) != 0 {
		t.Errorf("the read fence carries the Nats-Msg-Id %v, want none", ids)
	}
	return fence
}

// fenceSubject is the subject of session sid's read-fence key in the bucket's stream.
func fenceSubject(t *testing.T, sid string) string {
	t.Helper()
	return "$KV." + native.ContextRecordsBucket + "." + fenceKeyOf(t, sid)
}

// noFenceCopies fails t unless ENVOY_NOTIFICATIONS holds no copy that the bucket's source made of
// a read fence stored at any of revisions.
func noFenceCopies(t *testing.T, r *rig, revisions []uint64) {
	t.Helper()
	client := &bus.Client{Conn: r.operator}
	for from := uint64(1); ; {
		msg, err := client.NextBySubject(testnats.Context(t), bus.Stream, ">", from)
		if errors.Is(err, bus.ErrNoMessage) {
			return
		}
		if err != nil {
			t.Fatalf("read %s from %d: %v", bus.Stream, from, err)
		}
		from = msg.Sequence + 1
		for _, source := range msg.Header["Nats-Stream-Source"] {
			if origin, ok := contextstate.ReadSourceOrigin(source, catchuptest.ContextRecordsStream, ""); ok && slices.Contains(revisions, origin.Revision) {
				t.Errorf("%s holds a copy of the read fence at %d on %s", bus.Stream, origin.Revision, msg.Subject)
			}
		}
	}
}

// onlyReadFences fails t unless what left c's head key at revision and the bucket's stream stored
// nothing after before but the landing wait's sync and writes of the session's read-fence key, the
// one write an unknown answer from a head adds (R7): replica a counted fences acknowledged read
// fences under the cause unknown since counted and none refused or unanswered, the key's newest
// fence is past before, and ENVOY_NOTIFICATIONS holds no copy of it.
func onlyReadFences(t *testing.T, r *rig, a *replica, c *contextClient, what string, revision, before uint64, counted map[string]int64, fences int64) {
	t.Helper()
	if got := headRevision(t, r, c); got != revision {
		t.Errorf("%s moved the head from %d to %d", what, revision, got)
	}
	onlyLandingSyncs(t, r, what, before, fenceSubject(t, c.sid))
	requireFenceCounts(t, a.service, "unknown", counted, map[string]int64{"acknowledged": fences})
	fence := collectionPresent(t, r, fenceKeyOf(t, c.sid))
	if fence.Sequence <= before {
		t.Errorf("%s left the read-fence key at %d, want a fence after %d", what, fence.Sequence, before)
	}
	noFenceCopies(t, r, []uint64{fence.Sequence})
}

// Case (32)'s runs 1, 3, 4 and 5 at the fence: the store seam answers the reader's head read with
// a head from before a later write of it, and the fence over that head is refused, counted
// refused under its cause, and stores nothing; read again, the current head's fence is
// acknowledged and counted, and r.<sid> holds one empty value that expects the head key's subject
// at the current revision. The first run's head is the registration's from before its
// confirmation, the fourth's a head that carries lost and the fifth's a retirement, each from
// before an acknowledged registration. The third run's read answers no message, so its fence
// expects the head subject to hold nothing, through the guard, which finds the registration's
// head and sends nothing.
func TestTheReadFenceRefusedByANewerHeadReadsAgainAndAnswersRegistered(t *testing.T) {
	for _, run := range []struct {
		name string
		// stale builds the context's state and answers what its head read is answered with.
		stale func(t *testing.T, r *rig, c *contextClient, replaced *recorder[bus.SubjectMessage]) (bus.SubjectMessage, error)
	}{
		{"run1_before_the_confirmation", func(t *testing.T, r *rig, c *contextClient, replaced *recorder[bus.SubjectMessage]) (bus.SubjectMessage, error) {
			c.registered(alphaTopic)
			if answer := c.tailCheck(); answer.Result == nil {
				t.Fatalf("the tail check of the registered context answered %+v, want registered", answer)
			}
			if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ContextRetirementPair == nil {
				t.Fatalf("the head after the tail check is %+v, want a confirmed registration", h)
			}
			for _, msg := range slices.Backward(replaced.all()) {
				value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
				if err == nil && value.Status == listenerwire.CatchupStatusRegistered && value.Registration.ContextRetirementPair == nil {
					return msg, nil
				}
			}
			t.Fatal("no head of the registration from before its confirmation was replaced")
			return bus.SubjectMessage{}, nil
		}},
		{"run3_no_message", func(t *testing.T, r *rig, c *contextClient, _ *recorder[bus.SubjectMessage]) (bus.SubjectMessage, error) {
			c.registered(alphaTopic)
			return bus.SubjectMessage{}, noMessage
		}},
		{"run4_lost_before_the_registration", func(t *testing.T, r *rig, c *contextClient, _ *recorder[bus.SubjectMessage]) (bus.SubjectMessage, error) {
			c.registered(alphaTopic)
			h := r.writer.Head(c.sid, c.ctx)
			lost := *h.Value
			lost.Lost = listenerwire.CatchupLostKept
			r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, lost, h.Revision))
			stale := headMessage(t, r, c)
			c.registered(alphaTopic)
			return stale, nil
		}},
		{"run5_retirement_before_the_registration", func(t *testing.T, r *rig, c *contextClient, _ *recorder[bus.SubjectMessage]) (bus.SubjectMessage, error) {
			c.registered(alphaTopic)
			c.retired()
			stale := headMessage(t, r, c)
			c.registered(alphaTopic)
			return stale, nil
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			c := r.contextOf(1, rigSession, 0)
			headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
			replaced := &recorder[bus.SubjectMessage]{}
			guarded := &recorder[[2]string]{}
			var stalled atomic.Bool
			a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
				BucketWriting: func(ctx context.Context, subject string) {
					if subject != headKey {
						return
					}
					if msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(ctx, catchuptest.ContextRecordsStream, subject); err == nil {
						replaced.add(msg)
					}
				},
				GuardWriting: func(_ context.Context, kind, subject string) { guarded.add([2]string{kind, subject}) },
				// A leader that answers a head read from before the registration lists no head key.
				EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
					if stalled.Load() && subject == headKey {
						status.Subjects = maps.Clone(status.Subjects)
						delete(status.Subjects, subject)
					}
					return status, nil
				},
			}})
			stale, staleErr := run.stale(t, r, c, replaced)
			if staleErr == nil && stale.Sequence >= r.writer.Head(c.sid, c.ctx).Revision {
				t.Fatalf("the stale head at %d is no older than the head at %d", stale.Sequence, r.writer.Head(c.sid, c.ctx).Revision)
			}
			before := fenceCounts(t, a.service, "unknown")
			guardedBefore := len(guarded.all())
			prior, priorHeld := collectionKey(t, r, fenceKeyOf(t, c.sid))
			stalled.Store(true)
			restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream == catchuptest.ContextRecordsStream && read.Subject == headKey && read.Seq == 0 {
					return stale, staleErr
				}
				return leader()
			})
			fenced, err := catchup.ReadFenceForTest(testwait.Context(t), a.service, c.sid, c.ctx, "unknown")
			restore()
			stalled.Store(false)
			if !catchup.ReadFenceRefusedForTest(err) || fenced != stale.Sequence {
				t.Fatalf("the fence over the head at %d answered %v at %d, want a refusal by the newer head", stale.Sequence, err, fenced)
			}
			requireFenceCounts(t, a.service, "unknown", before, map[string]int64{"refused": 1})
			if msg, held := collectionKey(t, r, fenceKeyOf(t, c.sid)); held != priorHeld || msg.Sequence != prior.Sequence {
				t.Fatalf("the refused fence stored %+v, want the key as it was before it: %+v", msg, prior)
			}
			if staleErr != nil && !slices.Contains(guarded.all()[guardedBefore:], [2]string{"read-fence", headKey}) {
				t.Errorf("the fence over a head read as no message made the guarded writes %v, want a read-fence write on %s", guarded.all()[guardedBefore:], headKey)
			}

			current := r.writer.Head(c.sid, c.ctx).Revision
			fenced, err = catchup.ReadFenceForTest(testwait.Context(t), a.service, c.sid, c.ctx, "unknown")
			if err != nil || fenced != current {
				t.Fatalf("the fence over the head read again answered %v at %d, want an acknowledgement at %d", err, fenced, current)
			}
			requireFenceCounts(t, a.service, "unknown", before, map[string]int64{"refused": 1, "acknowledged": 1})
			requireFenceOver(t, r, c, current)
		})
	}
}

// Case (32)'s second run at the fence: the replica's pinned proxy holds back the fence's publish,
// so no acknowledgement comes within the attempt's wait, and the fence answers unavailable with its
// retry and counts unanswered under its cause; once the publish goes, a fence is acknowledged.
func TestAnUnansweredReadFenceAnswersUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	before := fenceCounts(t, a.service, "stored_read")
	held := a.pinned.Withhold("$KV."+native.ContextRecordsBucket+"."+fenceKeyOf(t, c.sid), "")
	_, err := catchup.ReadFenceForTest(testwait.Context(t), a.service, c.sid, c.ctx, "stored_read")
	refusal, ok := catchup.RefusalOf(err)
	if !ok || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil {
		t.Fatalf("the fence whose publish went unanswered answered %v, want unavailable with its retry", err)
	}
	requireFenceCounts(t, a.service, "stored_read", before, map[string]int64{"unanswered": 1})
	held.Release()
	current := r.writer.Head(c.sid, c.ctx).Revision
	if _, err := catchup.ReadFenceForTest(testwait.Context(t), a.service, c.sid, c.ctx, "stored_read"); err != nil {
		t.Fatalf("the fence once its publish goes answered %v, want an acknowledgement", err)
	}
	requireFenceCounts(t, a.service, "stored_read", before, map[string]int64{"unanswered": 1, "acknowledged": 1})
	requireFenceOver(t, r, c, current)
}

// The read-fence key of a session keeps one message however many fences its contexts write, no
// message of it reaches ENVOY_NOTIFICATIONS, and the collector deletes it, conditional on its
// revision, with the session's last head: the pass that deletes one context's head keeps it while
// another context's head holds a value, and the pass that deletes the last one deletes it.
func TestTheReadFenceKeyKeepsOneMessageAndGoesWithTheSessionsLastHead(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	first, second := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	first.registered(alphaTopic)
	second.registered(alphaTopic)
	key := fenceKeyOf(t, rigSession)
	var fences []uint64
	for _, c := range []*contextClient{first, first, second} {
		if _, err := catchup.ReadFenceForTest(testwait.Context(t), a.service, c.sid, c.ctx, "unknown"); err != nil {
			t.Fatalf("the fence of %s: %v", c.ctx, err)
		}
		fences = append(fences, collectionPresent(t, r, key).Sequence)
	}
	stream, err := r.js.Stream(testnats.Context(t), catchuptest.ContextRecordsStream)
	if err != nil {
		t.Fatal(err)
	}
	subject := fenceSubject(t, rigSession)
	info, err := stream.Info(testnats.Context(t), jetstream.WithSubjectFilter(subject))
	if err != nil {
		t.Fatal(err)
	}
	if n := info.State.Subjects[subject]; n != 1 {
		t.Errorf("%s holds %d messages after three fences, want one", subject, n)
	}
	first.followed(betaTopic)
	landedHead(t, r, first)
	noFenceCopies(t, r, fences)

	first.retired()
	landedHead(t, r, first)
	dropContextRecords(t, r)
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	collectionDeleted(t, r, strings.TrimPrefix(catchuptest.HeadKey(t, first.sid, first.ctx), "$KV."+native.ContextRecordsBucket+"."), "72h")
	if kept := collectionPresent(t, r, key); kept.Sequence != fences[len(fences)-1] {
		t.Errorf("the read-fence key is at %d after the first head went, want its fence at %d kept", kept.Sequence, fences[len(fences)-1])
	}

	second.retired()
	landedHead(t, r, second)
	dropContextRecords(t, r)
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}))
	collectionDeleted(t, r, strings.TrimPrefix(catchuptest.HeadKey(t, second.sid, second.ctx), "$KV."+native.ContextRecordsBucket+"."), "72h")
	marker := collectionDeleted(t, r, key, "72h")
	if conditions := marker.Header[jetstream.ExpectedLastSubjSeqHeader]; len(conditions) != 1 || conditions[0] != strconv.FormatUint(fences[len(fences)-1], 10) {
		t.Errorf("the read-fence key's delete was stored on the condition %v, want its revision %d", conditions, fences[len(fences)-1])
	}
}

// Case (34)'s third run at the fence: a fence of a context of a session at the 1,905-byte bound
// stores with both expectation headers, the head key's subject and its revision, and its header
// block stays within the fenced store's 2,048 + 256 bytes at a 20-digit revision.
func TestAReadFenceAtTheSessionIDBoundCarriesItsExpectationHeader(t *testing.T) {
	longest := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	r := newRig(t, rigConfig{sessions: []string{longest}})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextClient(1, longest, "person", catchuptest.CopyProject)
	c.registered(alphaTopic)
	current := r.writer.Head(c.sid, c.ctx).Revision
	if _, err := catchup.ReadFenceForTest(testwait.Context(t), a.service, c.sid, c.ctx, "unknown"); err != nil {
		t.Fatalf("the fence at the session-id bound: %v", err)
	}
	fence := requireFenceOver(t, r, c, current)
	largest := map[string][]string{}
	for name, values := range fence.Header {
		largest[name] = values
	}
	largest[jetstream.ExpectedLastSubjSeqHeader] = []string{"18446744073709551615"}
	if block := headerBlockBytes(largest); block > fencedHeaderMax {
		t.Errorf("the read fence at the session-id bound takes a header block of %d bytes at a 20-digit revision, past %d", block, fencedHeaderMax)
	}
}
