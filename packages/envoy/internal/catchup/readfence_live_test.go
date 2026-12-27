//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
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
	if expected := headerValueOf(fence.Header, jetstream.ExpectedLastSubjSeqHeader); expected != strconv.FormatUint(revision, 10) {
		t.Errorf("the read fence expected the head at %q, want %d", expected, revision)
	}
	if subject := headerValueOf(fence.Header, jetstream.ExpectedLastSubjSeqSubjHeader); subject != catchuptest.HeadKey(t, c.sid, c.ctx) {
		t.Errorf("the read fence expected subject %q, want the context's head", subject)
	}
	if expected := headerValueOf(fence.Header, jetstream.ExpectedLastSeqHeader); expected != "" {
		t.Errorf("the read fence expected the bucket's last sequence %q, want no whole-bucket expectation", expected)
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

// beforeConfirmation registers c, which the tail check then confirms with its witness, and answers
// c's head from before that confirmation, which replaced recorded when the confirmation replaced
// it: a registration with neither a witness nor a birth pair, which the resolver gives unknown only
// by its fifth row's fourth way, once its own record has left. Every record of c's head subject
// then leaves ENVOY_NOTIFICATIONS, as case (32)'s first two runs ask, and another context's creation
// record lands after them, so the bucket's last sourced revision, which the tail check reads to
// prove a head landed, stands past both of c's heads.
func beforeConfirmation(t *testing.T, r *rig, c *contextClient, replaced *recorder[bus.SubjectMessage]) bus.SubjectMessage {
	t.Helper()
	c.registered(alphaTopic)
	if answer := c.tailCheck(); answer.Result == nil {
		t.Fatalf("the tail check of the registered context answered %+v, want registered", answer)
	}
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Registration.ContextRetirementPair == nil || h.Value.Registration.Witness == nil {
		t.Fatalf("the head after the tail check is %+v, want a confirmed registration with its witness", h)
	}
	var stale bus.SubjectMessage
	for _, msg := range slices.Backward(replaced.all()) {
		value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
		if err == nil && value.Status == listenerwire.CatchupStatusRegistered && value.Registration.ContextRetirementPair == nil && value.Registration.Witness == nil {
			stale = msg
			break
		}
	}
	if stale.Sequence == 0 {
		t.Fatal("no head of the registration from before its confirmation, with neither a witness nor a birth pair, was replaced")
	}
	(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, h.Revision)}).expireRecords(t, r)
	other := contextIDOf(t, c.sid, 1)
	r.writer.Landed(c.sid, other, r.writer.WriteHead(c.sid, other, listenerwire.CatchupContextCreation{Create: true}, 0))
	return stale
}

// replacedHooks are stale's hooks with a BucketWriting hook that also records in replaced the
// message each write of c's head key replaces.
func replacedHooks(t *testing.T, r *rig, c *contextClient, stale *staleHead, replaced *recorder[bus.SubjectMessage]) catchup.Hooks {
	t.Helper()
	headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
	hooks := stale.hooks()
	hooks.BucketWriting = func(ctx context.Context, subject string) {
		if subject == headKey {
			if msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(ctx, catchuptest.ContextRecordsStream, subject); err == nil {
				replaced.add(msg)
			}
		}
		stale.writing(ctx, subject)
	}
	return hooks
}

// Case (32)'s runs 1, 3, 4 and 5, read by the tail check. Until the reader writes its fence, the
// store seam (staleHead) answers every read of the head key with a head from before a later write
// of it, and the landing check's read of the head subject's newest record in ENVOY_NOTIFICATIONS
// with the newest record at or below that head, its own where the stream holds it; from
// the fence on every read goes to the leader. The seam serves the landing read rather than leave
// the landing to the tail check's proof by reads: once the bucket's last sourced revision passes the
// head, that proof reads the head subject's newest record, and a later record there sends the
// reader back to read the head, which the seam answers alike until the request's wait ends. Each
// run asserts first the row that took the fence, with the run's head, at its first classification
// and at its last before the fence: run 1's head, the registration from before its confirmation
// whose own record has left the stream, by the resolver's fifth row, its fourth way; run 3's read,
// no message, by the third row, through the guard; run 4's head that carries lost by the second;
// and run 5's retirement whose own record has left by the sixth. Then the tail check answers
// registered, and each class the reader decides after the fence is of the current head, the last
// one registered, in run 1 by the resolver's first row with the witness's pair; the fence was
// refused, counted refused under unknown and followed by a read of the head, and stored nothing. A
// fence over the current head is then acknowledged and counted, and r.<sid> holds one empty value
// that expects the head key's subject at the current revision.
func TestTheReadFenceRefusedByANewerHeadReadsAgainAndAnswersRegistered(t *testing.T) {
	for _, run := range []struct {
		name     string
		row      int
		resolver uint64
		// stale builds the context's state and answers what its head reads are answered with.
		stale func(t *testing.T, r *rig, c *contextClient, replaced *recorder[bus.SubjectMessage]) func() (bus.SubjectMessage, error)
	}{
		{"run1_before_the_confirmation", 4, 5, func(t *testing.T, r *rig, c *contextClient, replaced *recorder[bus.SubjectMessage]) func() (bus.SubjectMessage, error) {
			return staleMessage(beforeConfirmation(t, r, c, replaced))
		}},
		{"run3_no_message", 3, 0, func(t *testing.T, r *rig, c *contextClient, _ *recorder[bus.SubjectMessage]) func() (bus.SubjectMessage, error) {
			c.registered(alphaTopic)
			return staleNone
		}},
		{"run4_lost_before_the_registration", 2, 0, func(t *testing.T, r *rig, c *contextClient, _ *recorder[bus.SubjectMessage]) func() (bus.SubjectMessage, error) {
			return staleMessage(lostThenRegistered(t, r, c))
		}},
		{"run5_retirement_before_the_registration", 6, 0, func(t *testing.T, r *rig, c *contextClient, _ *recorder[bus.SubjectMessage]) func() (bus.SubjectMessage, error) {
			c.registered(alphaTopic)
			c.retired()
			stale := headMessage(t, r, c)
			(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, stale.Sequence)}).expireRecords(t, r)
			c.registered(alphaTopic)
			return staleMessage(stale)
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			c := r.contextOf(1, rigSession, 0)
			replaced := &recorder[bus.SubjectMessage]{}
			stale := &staleHead{}
			a := r.start("a", 0, replicaConfig{hooks: replacedHooks(t, r, c, stale, replaced)})
			answer := run.stale(t, r, c, replaced)
			newest := r.writer.Head(c.sid, c.ctx).Revision
			if msg, err := answer(); err == nil && msg.Sequence >= newest {
				t.Fatalf("the stale head at %d is no older than the head at %d", msg.Sequence, newest)
			}
			before := fenceCounts(t, a.service, "unknown")
			prior, priorHeld := collectionKey(t, r, fenceKeyOf(t, c.sid))
			answerPinnedReads(t, a, stale.read)
			stale.arm(t, c, 1, answer, staleRecord(t, r, c, answer))
			tail := c.tailCheck()
			stale.firstClassIs(t, run.row, run.resolver)
			stale.tookFence(t, run.row, run.resolver)
			registeredTail(t, "the tail check over the stale head", tail)
			current := r.writer.Head(c.sid, c.ctx)
			after := stale.currentAfterFence(t, newest)
			if after.revision != current.Revision || after.class.Kind != catchup.ClassRegistered {
				t.Errorf("the last class after the fence is row %d of the head at %d, want registered, row 8, of the current head at %d", after.class.Row, after.revision, current.Revision)
			}
			if run.resolver == 5 {
				witness := current.Value.Registration.Witness
				if after.class.Resolution.Row != 1 || witness == nil || after.class.Pair != witness.ContextRetirementPair {
					t.Errorf("the class after the fence is the resolver's row %d with the pair %+v, want its first row with the witness's pair %+v", after.class.Resolution.Row, after.class.Pair, witness)
				}
			}
			stale.fencedThenReadAgain(t)
			requireFenceCounts(t, a.service, "unknown", before, map[string]int64{"refused": 1})
			if msg, held := collectionKey(t, r, fenceKeyOf(t, c.sid)); held != priorHeld || msg.Sequence != prior.Sequence {
				t.Fatalf("the refused fence stored %+v, want the key as it was before it: %+v", msg, prior)
			}

			fenced, err := catchup.ReadFenceForTest(testwait.Context(t), a.service, c.sid, c.ctx, "unknown")
			if err != nil || fenced != current.Revision {
				t.Fatalf("the fence over the head read again answered %v at %d, want an acknowledgement at %d", err, fenced, current.Revision)
			}
			requireFenceCounts(t, a.service, "unknown", before, map[string]int64{"refused": 1, "acknowledged": 1})
			requireFenceOver(t, r, c, current.Revision)
		})
	}
}

// Case (32)'s second run, through the first run's seam and head: the registration's head from
// before its confirmation, whose own record has left the stream, takes the tail check's read fence
// by the resolver's fifth row, and the replica's pinned proxy holds back the fence's publish, so no
// acknowledgement comes within the attempt's wait: the tail check answers unavailable with its retry
// and the fence counts unanswered under unknown. Once the publish goes, a fence over the current
// head is acknowledged.
func TestAnUnansweredReadFenceAnswersUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	replaced := &recorder[bus.SubjectMessage]{}
	stale := &staleHead{}
	a := r.start("a", 0, replicaConfig{hooks: replacedHooks(t, r, c, stale, replaced)})
	answer := staleMessage(beforeConfirmation(t, r, c, replaced))
	before := fenceCounts(t, a.service, "unknown")
	held := a.pinned.Withhold(fenceSubject(t, c.sid), "")
	answerPinnedReads(t, a, stale.read)
	stale.arm(t, c, 1, answer, staleRecord(t, r, c, answer))
	tail := c.tailCheck()
	stale.firstClassIs(t, 4, 5)
	stale.tookFence(t, 4, 5)
	if tail.Result != nil || tail.Refusal == nil || tail.Refusal.Code != listenerwire.CatchupRefusalUnavailable || tail.Refusal.RetryAfterMs == nil {
		t.Fatalf("the tail check whose fence went unanswered answered %+v, want unavailable with its retry", tail)
	}
	requireFenceCounts(t, a.service, "unknown", before, map[string]int64{"unanswered": 1})
	held.Release()
	current := r.writer.Head(c.sid, c.ctx).Revision
	if _, err := catchup.ReadFenceForTest(testwait.Context(t), a.service, c.sid, c.ctx, "unknown"); err != nil {
		t.Fatalf("the fence once its publish goes answered %v, want an acknowledgement", err)
	}
	requireFenceCounts(t, a.service, "unknown", before, map[string]int64{"unanswered": 1, "acknowledged": 1})
	requireFenceOver(t, r, c, current)
}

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

	collect := func(c *contextClient) bus.SubjectMessage {
		t.Helper()
		counted := map[string]map[string]int64{}
		for _, cause := range []string{"stored_read", "unknown", "dispatch_removal"} {
			counted[cause] = fenceCounts(t, a.service, cause)
		}
		collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
		head := catchuptest.HeadKey(t, c.sid, c.ctx)
		var fenced bus.SubjectMessage
		catchup.SetCollectorDeletesForTest(collector, func(_ context.Context, subject string) {
			if subject == head {
				fenced = requireFenceOver(t, r, c, r.writer.Head(c.sid, c.ctx).Revision)
			}
		})
		collectionPass(t, collector)
		collectionDeleted(t, r, strings.TrimPrefix(head, "$KV."+native.ContextRecordsBucket+"."), "72h")
		if fenced.Sequence == 0 {
			t.Fatalf("the pass sent no delete of the head of %s", c.ctx)
		}
		for cause, before := range counted {
			requireFenceCounts(t, a.service, cause, before, nil)
		}
		return fenced
	}

	first.retired()
	landedHead(t, r, first)
	dropContextRecords(t, r)
	clock.advance(73 * time.Hour)
	collected := collect(first)
	if kept := collectionPresent(t, r, key); kept.Sequence != collected.Sequence {
		t.Errorf("the read-fence key is at %d after the first head went, want the collector's fence at %d kept", kept.Sequence, collected.Sequence)
	}

	second.retired()
	landedHead(t, r, second)
	dropContextRecords(t, r)
	clock.advance(73 * time.Hour)
	last := collect(second)
	marker := collectionDeleted(t, r, key, "72h")
	if conditions := marker.Header[jetstream.ExpectedLastSubjSeqHeader]; len(conditions) != 1 || conditions[0] != strconv.FormatUint(last.Sequence, 10) {
		t.Errorf("the read-fence key's delete was stored on the condition %v, want its revision %d", conditions, last.Sequence)
	}
	noFenceCopies(t, r, []uint64{collected.Sequence, last.Sequence})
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
