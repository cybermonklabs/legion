//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

// The test's L and M, through the sendingLife and confirmMargin hooks and the callout's cap of each
// sending user.
const (
	confirmationLife   = 3 * time.Second
	confirmationMargin = 2 * time.Second
	confirmationWait   = confirmationLife + confirmationMargin
)

// confirmationSender is the predecessor whose mail the inherited row of closingPaths reads.
const confirmationSender = "ses_closing_sender"

// confirmationReadEvent is one copy a replica's read seam recorded (Hooks.PassReadAnswered).
type confirmationReadEvent struct {
	before, after string
	seq           uint64
	at            time.Time
}

// confirmationStoreEvent is one publish of a confirmation record (Hooks.RecordStored).
type confirmationStoreEvent struct {
	started, published, acked time.Time
	seq                       uint64
	record                    listenerwire.CatchupVisibilityConfirmation
	err                       error
}

// confirmationLog records one replica's reads of copies and publishes of records.
type confirmationLog struct {
	reads  recorder[confirmationReadEvent]
	stores recorder[confirmationStoreEvent]
}

// hooks is h with the test's L and M and the log's seams, each beside the one h holds.
func (log *confirmationLog) hooks(h catchup.Hooks) catchup.Hooks {
	h.SendingLife, h.ConfirmMargin = confirmationLife, confirmationMargin
	read, stored := h.PassReadAnswered, h.RecordStored
	h.PassReadAnswered = func(before string, seq uint64, after string, at time.Time) {
		log.reads.add(confirmationReadEvent{before, after, seq, at})
		if read != nil {
			read(before, seq, after, at)
		}
	}
	h.RecordStored = func(started, published, acked time.Time, seq uint64, record listenerwire.CatchupVisibilityConfirmation, err error) {
		log.stores.add(confirmationStoreEvent{started, published, acked, seq, record, err})
		if stored != nil {
			stored(started, published, acked, seq, record, err)
		}
	}
	return h
}

// read waits for the replica's read of copy seq between two reads that both found identity.
func (log *confirmationLog) read(t *testing.T, identity string, seq uint64) confirmationReadEvent {
	t.Helper()
	return waitFor(t, fmt.Sprintf("a read of copy %d between two reads of %s", seq, identity), &log.reads, func(events []confirmationReadEvent) (confirmationReadEvent, bool) {
		for _, event := range events {
			if event.seq == seq && event.before == identity && event.after == identity {
				return event, true
			}
		}
		return confirmationReadEvent{}, false
	})
}

// confirmed waits for the replica's acknowledged record of copy seq of identity or a later copy.
func (log *confirmationLog) confirmed(t *testing.T, identity string, seq uint64) confirmationStoreEvent {
	t.Helper()
	return waitFor(t, fmt.Sprintf("an acknowledged record of copy %d of %s or a later copy", seq, identity), &log.stores, func(events []confirmationStoreEvent) (confirmationStoreEvent, bool) {
		for _, event := range events {
			if event.err == nil && event.record.StreamID == identity && event.record.Confirmed >= seq {
				return event, true
			}
		}
		return confirmationStoreEvent{}, false
	})
}

// newestConfirmation is the newest message on the record's subject, read at ENVOY_CONTROL's leader,
// and false where the subject holds none.
func newestConfirmation(t *testing.T, r *rig) (listenerwire.CatchupVisibilityConfirmation, bus.SubjectMessage, bool) {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), native.ControlStream, native.CatchupVisibilitySubject)
	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.CatchupVisibilityConfirmation{}, msg, false
	}
	if err != nil {
		t.Fatal(err)
	}
	record, err := listenerwire.DecodeCatchupConfirmation(msg.Data)
	if err != nil {
		t.Fatalf("the newest confirmation record at %d does not decode: %v", msg.Sequence, err)
	}
	return record, msg, true
}

// requireHeldCopy fails t unless record names a copy ENVOY_CONTROL holds on its pass subject at the
// stored time record carries.
func requireHeldCopy(t *testing.T, r *rig, record listenerwire.CatchupVisibilityConfirmation) {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), native.ControlStream, record.Confirmed)
	if err != nil {
		t.Fatalf("the record names copy %d, which ENVOY_CONTROL does not hold: %v", record.Confirmed, err)
	}
	if msg.Subject != native.ControlPassSubject || !msg.Time.Equal(record.ConfirmedAt) {
		t.Fatalf("the record names %d at %s, where ENVOY_CONTROL holds %s at %s", record.Confirmed, record.ConfirmedAt, msg.Subject, msg.Time)
	}
	if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](msg.Data); err != nil {
		t.Fatalf("the record names %d, which decodes as no pass copy: %v", record.Confirmed, err)
	}
}

// requireStoredRecord fails t unless the stored record is form 3, names a held copy, and carries
// no Nats-Msg-Id and no expectation.
func requireStoredRecord(t *testing.T, r *rig, stored confirmationStoreEvent) {
	t.Helper()
	requireHeldCopy(t, r, stored.record)
	msg, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), native.ControlStream, stored.seq)
	if err != nil {
		t.Fatal(err)
	}
	var form struct {
		Form int `json:"form"`
	}
	if err := json.Unmarshal(msg.Data, &form); err != nil || form.Form != listenerwire.CatchupConfirmationRecordForm {
		t.Errorf("the stored record %s carries form %d (%v), want %d", msg.Data, form.Form, err, listenerwire.CatchupConfirmationRecordForm)
	}
	for _, header := range []string{jetstream.MsgIDHeader, jetstream.ExpectedLastSubjSeqHeader, jetstream.ExpectedLastSeqHeader, jetstream.ExpectedLastMsgIDHeader} {
		if len(msg.Header[header]) != 0 {
			t.Errorf("the stored record carries %s: %v", header, msg.Header)
		}
	}
}

// requireWaitedFrom fails t unless stored was published no earlier than L + M after read, and
// acknowledged within a second plus its store time after that.
func requireWaitedFrom(t *testing.T, read confirmationReadEvent, stored confirmationStoreEvent) {
	t.Helper()
	due := read.at.Add(confirmationWait)
	if stored.published.Before(due) {
		t.Errorf("the record was published %s after the read of its copy, before L + M %s", stored.published.Sub(read.at), confirmationWait)
	}
	if storeTime := stored.acked.Sub(stored.started); stored.acked.After(due.Add(time.Second + storeTime)) {
		t.Errorf("the record landed %s after L + M from the read, later than a second plus its store time %s", stored.acked.Sub(due), storeTime)
	}
}

// confirmationStepOff is a start check that reads Dispatch's step off, so the replica waits at its
// start, serving nothing and dialing no sending connection, with its hub check passing.
type confirmationStepOff struct{}

func (confirmationStepOff) StepOn(context.Context) (bool, string) {
	return false, "the test holds Dispatch's native removal step off"
}

func newConfirmationSendCase(t *testing.T, path closingPath, life time.Duration) *closingSendCase {
	t.Helper()
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Name() == bus.Stream {
			store.Stream.MaxMsgSize = readSourceLimit
		}
	}})
	r.cluster.Callout().SetSendingLife(life)
	c := &closingSendCase{t: t, r: r, path: path, subject: contracts.GithubSubject("acme", "closing", "push.branch.main")}
	c.n = r.client(1, r.publicContext(rigSession, closingListed))
	c.m = r.client(1, r.publicContext(rigSession, closingListed, closingP))
	r.writer.AuthorityRecord("acme", "closing", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "closing", Projects: []string{closingP}}}})
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 10)}})
	for _, n := range []*client{c.n, c.m} {
		sid, cid := rigSession, n.ctx
		switch path.name {
		case "merged_view":
			cid = newContext()
		case "inherited_read":
			sid, cid = confirmationSender, newContext()
		}
		count := 3
		if path.name == "merged_view" {
			count = 4
		}
		for i := range count {
			subject, body := contracts.AgentSubject(closingP, sid), []byte("P's copy")
			stamps := []string{cid}
			if path.name == "merged_view" && i >= 2 {
				subject, body = c.subject, repositoryEvent(t, c.subject, "acme/closing")
				stamps = append(stamps, c.n.ctx, c.m.ctx)
			}
			seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: sid, ContextID: cid, OriginSubject: subject, Data: body, SessionContexts: stamps})
			if n == c.n {
				c.copies = append(c.copies, seq)
			}
		}
	}
	for range 3 {
		r.writer.Notification(c.subject, repositoryEvent(t, c.subject, "acme/closing"))
	}
	return c
}

// serve starts the case's serving replica with hooks, whose chain reader names
// confirmationSender as N's gone predecessor, and returns once it covers a rate slot and has
// applied the public copy.
func (c *closingSendCase) serve(hooks catchup.Hooks, env ...string) {
	c.t.Helper()
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), confirmationSender)...)
	c.a = c.r.start("a", 0, replicaConfig{chain: chains, hooks: hooks, env: env})
	c.r.cover(c.a)
	requireApplied(c.t, c.a, c.r.writer.ControlIdentity(), c.r.writer.LastCopy())
}

// The handover hold is after the applied-copy decision; the ordinary SendHeld stays before that
// decision so its own tests can require the decision to change when the hold is released.
type heldSend struct {
	armed   atomic.Bool
	entered chan bus.SubjectWrite
	release chan struct{}
}

func newHeldSend() *heldSend {
	return &heldSend{entered: make(chan bus.SubjectWrite, 1), release: make(chan struct{})}
}

func (h *heldSend) hook(ctx context.Context, msg bus.SubjectWrite) {
	if !h.armed.CompareAndSwap(true, false) {
		return
	}
	h.entered <- msg
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

// The replica waits at its start for Dispatch's step with its hub check passing, and the pass
// record of r is stored, copy first: the replica reads the copy and stores the record no earlier
// than L + M after its read and within a second plus its store time after that, naming r's copy,
// while it holds no sending connection and serves nothing.
func TestTheConfirmationWaitsLPlusMAndNamesTheClosingPass(t *testing.T) {
	r := newRig(t, rigConfig{})
	log := &confirmationLog{}
	a := r.launch("a", 0, replicaConfig{step: confirmationStepOff{}, hooks: log.hooks(catchup.Hooks{})})
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
	seq, identity := r.writer.LastCopy(), r.writer.ControlIdentity()
	read := log.read(t, identity, seq)
	stored := log.confirmed(t, identity, seq)
	requireWaitedFrom(t, read, stored)
	requireStoredRecord(t, r, stored)
	if catchup.ServingForTest(a.service) || catchup.SendingClientForTest(a.service) != nil {
		t.Fatal("the replica served or held a sending connection during its start wait")
	}
	for _, dial := range r.cluster.Callout().Requests() {
		if strings.HasPrefix(dial.Name, catchup.ServiceName+"-send") {
			t.Errorf("the replica dialed a sending connection during its start wait: %+v", dial)
		}
	}
}

// The hub check refuses past the replica's read of r plus L + M and a one-second retry, on the
// answering connection's reconnect and not by an end of the pinned connection: the replica stores
// no record while it refuses, and stores it once the check passes.
func TestNoConfirmationWhileTheHubCheckRefuses(t *testing.T) {
	r := newRig(t, rigConfig{})
	log := &confirmationLog{}
	var refuse atomic.Bool
	refuse.Store(true)
	gate := func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		rule := natsversion.HubRule{}
		if refuse.Load() {
			rule = natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{{Version: "0.0.0", GitCommit: "refused"}}}
		}
		return bus.NewHubGateForTest(t, service, rule, clients...)
	}
	var ends recorder[string]
	h := log.hooks(catchup.Hooks{PinnedEnded: func(cause string) { ends.add(cause) }})
	a := r.launch("a", 0, replicaConfig{step: confirmationStepOff{}, hubGate: gate, hooks: h})
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
	seq, identity := r.writer.LastCopy(), r.writer.ControlIdentity()
	read := log.read(t, identity, seq)
	testwait.Span(t, time.Until(read.at.Add(confirmationWait+2*time.Second)), "a record held back by the hub check shows only as its absence once L + M and a retry have passed")
	if _, _, stands := newestConfirmation(t, r); stands {
		t.Fatal("a record was stored while the hub check refused")
	}
	for _, event := range log.stores.all() {
		t.Errorf("the writer published %+v while the hub check refused", event)
	}
	refuse.Store(false)
	a.answer.Cut()
	a.answer.Restore()
	stored := log.confirmed(t, identity, seq)
	requireStoredRecord(t, r, stored)
	if causes := ends.all(); len(causes) != 0 {
		t.Errorf("the pinned connection ended (%v), which would have started the writer again", causes)
	}
}

// The writer's wait runs only from reads made after the replacement of a pinned connection that
// ended unplanned was installed. The pinned connection drops while the storage connection stands, as
// where a writer hold reaches the replica's servers one after another, and the replica's follower
// goes on reading copy A there for two seconds before the pinned connection is dialled again: the
// record of A lands no sooner than L + M after that dial could be made.
func TestTheWriterStartsAgainAsAnUnplannedPinnedReplacementIsInstalled(t *testing.T) {
	r := newRig(t, rigConfig{})
	log := &confirmationLog{}
	var ends recorder[string]
	h := log.hooks(catchup.Hooks{PinnedEnded: func(cause string) { ends.add(cause) }})
	a := r.launch("a", 0, replicaConfig{step: confirmationStepOff{}, hooks: h})
	a.pinned.Cut()
	waitFor(t, "the drop of the pinned connection", &ends, func(causes []string) (string, bool) {
		return "connection", slices.Contains(causes, "connection")
	})
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
	seq, identity := r.writer.LastCopy(), r.writer.ControlIdentity()
	first := log.read(t, identity, seq)
	waitFor(t, "the follower to read the copy again two seconds after its first read", &log.reads, func(events []confirmationReadEvent) (confirmationReadEvent, bool) {
		last := events[len(events)-1]
		return last, last.seq == seq && last.at.Sub(first.at) >= 2*time.Second
	})
	restored := time.Now()
	a.pinned.Restore()
	stored := log.confirmed(t, identity, seq)
	if waited := stored.published.Sub(restored); waited < confirmationWait {
		t.Errorf("the record of copy %d was published %s after the replacement could be dialled, before L + M %s: its wait began at a read made before the install", seq, waited, confirmationWait)
	}
	requireStoredRecord(t, r, stored)
}

// A walk of the copies that began before the pinned connection's unplanned end gives the writer no
// read, though its answer reaches the replica after the replacement is installed: the walk can have
// read its copy before a writer hold. The test holds the follower's first answer that carries copy A
// across the end and the replacement; the replica then applies A, the writer keeps no read of it, and
// the follower's next walk gives it one.
func TestAWalkHeldAcrossAnUnplannedPinnedEndGivesTheWriterNoRead(t *testing.T) {
	var armed, parks atomic.Bool
	answered, release := make(chan struct{}), make(chan struct{})
	parked, resume := make(chan struct{}, 1), make(chan struct{})
	free, goOn := sync.OnceFunc(func() { close(release) }), sync.OnceFunc(func() { close(resume) })
	t.Cleanup(free)
	t.Cleanup(goOn)
	r := newRig(t, rigConfig{})
	a := r.launch("a", 0, replicaConfig{step: confirmationStepOff{}, hooks: catchup.Hooks{
		HoldPassAnswer: func(context.Context, uint64) {
			if armed.CompareAndSwap(true, false) {
				close(answered)
				<-release
			}
		},
		PassReading: func(ctx context.Context) {
			if parks.CompareAndSwap(true, false) {
				parked <- struct{}{}
				select {
				case <-resume:
				case <-ctx.Done():
				}
			}
		},
	}})
	armed.Store(true)
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
	seq := r.writer.LastCopy()
	testwait.Receive(t, "the follower's first answer that carries the copy", answered)
	original, err := catchup.PinnedForTest(a.service)
	if err != nil {
		t.Fatal(err)
	}
	a.pinned.Cut()
	testwait.Until(t, "the pinned connection to drop", func() (bool, bool) {
		connected := original.Connected()
		return connected, !connected
	})
	a.pinned.Restore()
	testwait.Until(t, "the replacement pinned connection", func() (*bus.Client, bool) {
		client, err := catchup.PinnedForTest(a.service)
		return client, err == nil && client != original
	})
	parks.Store(true)
	free()
	testwait.Receive(t, "the follower to end the held walk", parked)
	if applied := catchup.AppliedForTest(a.service).Seq; applied != seq {
		t.Fatalf("after the held walk the replica applies the copy %d, want %d", applied, seq)
	}
	if reads := catchup.ConfirmationReadsForTest(a.service); len(reads) != 0 {
		t.Errorf("a walk begun before the pinned connection dropped gave the writer the reads %v, want none", reads)
	}
	goOn()
	testwait.Until(t, "the follower's next walk to give the writer the copy", func() ([]uint64, bool) {
		reads := catchup.ConfirmationReadsForTest(a.service)
		return reads, slices.Contains(reads, seq)
	})
}

// With a test's age of each read, a store names the newest copy read at least L + M before that
// ENVOY_CONTROL still holds, and a store whose newest such read is younger stores nothing.
func TestTheStoreNamesTheNewestCopyReadLPlusMBefore(t *testing.T) {
	r := newRig(t, rigConfig{})
	log := &confirmationLog{}
	h := log.hooks(catchup.Hooks{WriterTurn: func(ctx context.Context) { <-ctx.Done() }})
	a := r.launch("a", 0, replicaConfig{step: confirmationStepOff{}, hooks: h})
	identity := r.writer.ControlIdentity()
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
	first := r.writer.LastCopy()
	log.read(t, identity, first)
	requireApplied(t, a, identity, first)
	if err := catchup.ConfirmationTryForTest(testnats.Context(t), a.service); err != nil {
		t.Fatal(err)
	}
	if record, _, stands := newestConfirmation(t, r); stands {
		t.Fatalf("a try whose newest read is younger than L + M stored %+v", record)
	}
	catchup.AgeConfirmationReadsForTest(a.service, confirmationWait)
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 21)}})
	second := r.writer.LastCopy()
	log.read(t, identity, second)
	requireApplied(t, a, identity, second)
	if err := catchup.ConfirmationTryForTest(testnats.Context(t), a.service); err != nil {
		t.Fatal(err)
	}
	if record, _, _ := newestConfirmation(t, r); record.Confirmed != first {
		t.Fatalf("the record names %d, want %d, the newest copy read L + M before; %d was read since", record.Confirmed, first, second)
	}
	catchup.AgeConfirmationReadsForTest(a.service, confirmationWait)
	if err := catchup.ConfirmationTryForTest(testnats.Context(t), a.service); err != nil {
		t.Fatal(err)
	}
	if record, _, _ := newestConfirmation(t, r); record.Confirmed != second {
		t.Fatalf("the record names %d, want %d once its read is L + M old", record.Confirmed, second)
	}
}

// On a ENVOY_CONTROL whose MaxAge is scaled down, while copies that change no line keep coming,
// the record goes on naming a copy that the stream holds.
func TestTheStoreNamesACopyStillHeldPastTheMaxAge(t *testing.T) {
	const maxAge = 8 * time.Second
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Name() == native.ControlStream {
			store.Stream.MaxAge, store.Stream.Duplicates = maxAge, time.Second
		}
	}})
	log := &confirmationLog{}
	r.launch("a", 0, replicaConfig{step: confirmationStepOff{}, hooks: log.hooks(catchup.Hooks{})})
	identity := r.writer.ControlIdentity()
	var first uint64
	for i := range 2 * int(maxAge/time.Second) {
		r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
		if i == 0 {
			first = r.writer.LastCopy()
		}
		log.read(t, identity, r.writer.LastCopy())
		testwait.Span(t, time.Second, "the copies that change no line come one second apart, as fan-out's passes would")
	}
	if _, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), native.ControlStream, first); !errors.Is(err, bus.ErrNoMessage) {
		t.Fatalf("the first copy has not aged out past the scaled MaxAge: %v", err)
	}
	record, _, stands := newestConfirmation(t, r)
	if !stands {
		t.Fatal("no record stands while copies keep coming")
	}
	requireHeldCopy(t, r, record)
}

// A replica that stores the record after a lower-revision copy names no copy below r's.
func TestALowerPassRecordIsNeverConfirmed(t *testing.T) {
	r := newRig(t, rigConfig{})
	log := &confirmationLog{}
	r.launch("a", 0, replicaConfig{step: confirmationStepOff{}, hooks: log.hooks(catchup.Hooks{})})
	identity := r.writer.ControlIdentity()
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
	closed := r.writer.LastCopy()
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 19)}})
	lower := r.writer.LastCopy()
	log.read(t, identity, lower)
	stored := log.confirmed(t, identity, closed)
	for _, event := range log.stores.all() {
		if event.err == nil && event.record.Confirmed < closed {
			t.Errorf("a record names copy %d, below the closing copy %d", event.record.Confirmed, closed)
		}
	}
	requireStoredRecord(t, r, stored)
}

// limitStream holds stream full: its MaxBytes at its bytes now, discarding new messages. The
// function it returns, which the test's end calls too, gives the stream its settings back.
func limitStream(t *testing.T, r *rig, stream string) (free func()) {
	t.Helper()
	handle, err := r.js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatal(err)
	}
	info, err := handle.Info(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	limited := info.Config
	limited.MaxBytes, limited.Discard = max(1, int64(info.State.Bytes)), jetstream.DiscardNew
	if _, err := r.js.UpdateStream(testnats.Context(t), limited); err != nil {
		t.Fatalf("hold %s full: %v", stream, err)
	}
	var once sync.Once
	free = func() {
		once.Do(func() {
			if _, err := r.js.UpdateStream(testnats.Context(t), info.Config); err != nil {
				t.Errorf("give %s room again: %v", stream, err)
			}
		})
	}
	t.Cleanup(free)
	return free
}

// Case (l)'s first run, for TestServingStopsWhenTheLastSendingConnectionCloses: with room, serving
// goes on across three renewals of each sending connection and a record of r's copy lands; then
// ENVOY_CONTROL is held full after the replica reads a newer copy and before L + M from that read.
// The record that falls due is refused, counted under store_refused from the first refusal, a new
// sending connection waits and sends nothing, and serving goes on until the replica closes each
// connection before its user's exp, then stops. Once room frees, a new witness lands, serving
// resumes, and a record of that newer copy lands within a second plus its store time.
func confirmationControlFull(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.cluster.Callout().SetSendingLife(confirmationLife)
	log := &confirmationLog{}
	type confirmationTry struct {
		started time.Time
		done    bool
	}
	var tries recorder[confirmationTry]
	var closed recorder[leaseSocket]
	h := log.hooks(catchup.Hooks{
		ConfirmTry: func(started time.Time, done bool) { tries.add(confirmationTry{started, done}) },
		SocketClosed: func(connection string, at time.Time) {
			closed.add(leaseSocket{connection, at})
		},
	})
	a := r.start("a", 0, replicaConfig{hooks: h})
	r.cover(a)
	identity := r.writer.ControlIdentity()
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
	log.confirmed(t, identity, r.writer.LastCopy())
	testwait.Until(t, "three renewals of the sending connection while ENVOY_CONTROL has room", func() (int64, bool) {
		n := counter(t, a.service, catchup.LeaseEventsSeries+`{event="renewal"}`)
		return n, n >= 3 && catchup.ServingForTest(a.service)
	})
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 21)}})
	newer := r.writer.LastCopy()
	read := log.read(t, identity, newer)
	free := limitStream(t, r, native.ControlStream)
	if time.Since(read.at) >= confirmationWait {
		t.Fatal("ENVOY_CONTROL filled only after the newer copy's record fell due")
	}
	storeBy := func(due time.Time, refused bool) confirmationStoreEvent {
		t.Helper()
		want := "stream-refused confirmation attempt while ENVOY_CONTROL is full"
		if !refused {
			want = "acknowledged confirmation after ENVOY_CONTROL has room again"
		}
		bound := due.Add(time.Second)
		return testwait.Until(t, want, func() (confirmationStoreEvent, bool) {
			now := time.Now()
			attempts := tries.all()
			for _, event := range log.stores.all() {
				if event.record.StreamID != identity || event.record.Confirmed < newer {
					continue
				}
				if refused && !errors.Is(event.err, bus.ErrStreamRefused) || !refused && (event.err != nil || event.acked.Before(due)) {
					continue
				}
				if slices.ContainsFunc(attempts, func(attempt confirmationTry) bool {
					return attempt.done && attempt.started.Equal(event.started)
				}) {
					return event, true
				}
			}
			if now.Before(bound) {
				return confirmationStoreEvent{}, false
			}
			if len(attempts) > 0 {
				last := attempts[len(attempts)-1]
				if !last.done && !last.started.After(bound) {
					return confirmationStoreEvent{}, false
				}
			}
			t.Fatalf("no %s for copy %d of %s. No confirmation try started by %s remains in flight", want, newer, identity, bound.Format(time.RFC3339Nano))
			return confirmationStoreEvent{}, false
		})
	}
	refused := storeBy(read.at.Add(confirmationWait), true)
	requireWaitedFrom(t, read, refused)
	if n := counter(t, a.service, catchup.LeaseEventsSeries+`{event="store_refused"}`); n < 1 {
		t.Fatalf("the refused store counted %d under store_refused, want at least 1 from the first", n)
	}
	renewals := counter(t, a.service, catchup.LeaseEventsSeries+`{event="renewal"}`)
	testwait.Until(t, "the replica to stop once it has closed its last sending connection", func() (bool, bool) {
		if n := counter(t, a.service, catchup.LeaseEventsSeries+`{event="renewal"}`); n != renewals {
			t.Fatalf("%d sending connections became usable while ENVOY_CONTROL refused every witness store", n-renewals)
		}
		serving := catchup.ServingForTest(a.service)
		return serving, !serving
	})
	requireNoAnswer(t, r, "with ENVOY_CONTROL full and the last sending connection closed")
	if n := counter(t, a.service, catchup.SlotsHeldSeries); n != 0 {
		t.Errorf("the stopped replica holds %d slots", n)
	}
	if n := counter(t, a.service, catchup.StartWaitingSeries); n != 0 {
		t.Errorf("the stopped replica exports %s %d, want 0", catchup.StartWaitingSeries, n)
	}
	requireLocalSendingCloses(t, &closed, r.cluster.Callout().Requests())
	freed := time.Now()
	free()
	stored := storeBy(freed, false)
	if storeTime := stored.acked.Sub(stored.started); stored.acked.After(freed.Add(time.Second + storeTime)) {
		t.Errorf("the record landed %s after room freed, later than a second plus its store time %s", stored.acked.Sub(freed), storeTime)
	}
	requireStoredRecord(t, r, stored)
	testwait.Until(t, "a new witness and serving once ENVOY_CONTROL has room", func() (bool, bool) {
		serving := catchup.ServingForTest(a.service)
		return serving, serving
	})
	r.cover(a)
}

// Case (l)'s fourth run, notifications_full: ENVOY_NOTIFICATIONS is held full while ENVOY_CONTROL
// has room, and the test stores copy k+1 alone into ENVOY_CONTROL, its covered pair at the frozen
// newest message and its line naming P private at r, while pass k names P public at a lower
// revision. Serving goes on across renewals, each new witness landing in ENVOY_CONTROL; once the
// replica has applied copy k+1, no copy of P reaches N while M gets it, and a record of copy k+1
// lands within a second plus its store time after L + M from the read.
func confirmationNotificationsFull(t *testing.T) {
	cc := newClosingCase(t)
	cc.r.cluster.Callout().SetSendingLife(confirmationLife)
	log := &confirmationLog{}
	a := cc.r.start("a", 0, replicaConfig{hooks: log.hooks(catchup.Hooks{})})
	cc.pass(line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPublic, 10))
	free := limitStream(t, cc.r, bus.Stream)
	defer free()
	renewals := counter(t, a.service, catchup.LeaseEventsSeries+`{event="renewal"}`)
	k1 := cc.r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPrivate, 20)}})
	identity := cc.r.writer.ControlIdentity()
	read := log.read(t, identity, k1)
	cc.completes("N's read with copy k+1 applied while ENVOY_NOTIFICATIONS is full", cc.n, cc.a)
	cc.completes("M's read with copy k+1 applied while ENVOY_NOTIFICATIONS is full", cc.m, cc.a, cc.p)
	stored := log.confirmed(t, identity, k1)
	requireWaitedFrom(t, read, stored)
	requireStoredRecord(t, cc.r, stored)
	testwait.Until(t, "renewals with their witnesses in ENVOY_CONTROL while ENVOY_NOTIFICATIONS is full", func() (int64, bool) {
		n := counter(t, a.service, catchup.LeaseEventsSeries+`{event="renewal"}`)
		return n, n >= renewals+3 && catchup.ServingForTest(a.service)
	})
}

// Case (s): on ENVOY_CONTROL with its MaxAge and duplicates window scaled down, ENVOY_NOTIFICATIONS
// held full until the newest copy ages out, the first run leaves the pass subject empty and the
// second a lone validation record whose predecessor has aged out. The running replica's next witness
// attempt stops and it serves nothing within L; a replica started later sends nothing that a
// public visibility alone permits where the subject is empty, and nothing at all where the
// validation record is left alone; no record is stored; the later replica's own-mailbox read waits
// under cause control_empty, in its gauge and its log line. A last copy brings a new witness and
// serving back with no restart.
func controlStoresAgeOut(t *testing.T, validation bool, maxAge time.Duration) {
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Name() == native.ControlStream {
			store.Stream.MaxAge, store.Stream.Duplicates = maxAge, time.Second
		}
	}})
	r.cluster.Callout().SetSendingLife(confirmationLife)
	log := &confirmationLog{}
	var parkWriter atomic.Bool
	writerParked, releaseWriter := make(chan struct{}, 1), make(chan struct{})
	hooks := log.hooks(catchup.Hooks{WriterTurn: func(ctx context.Context) {
		if parkWriter.Load() {
			select {
			case writerParked <- struct{}{}:
			default:
			}
			select {
			case <-releaseWriter:
			case <-ctx.Done():
			}
		}
	}})
	a := r.start("a", 0, replicaConfig{hooks: hooks})
	parkWriter.Store(true)
	testwait.Receive(t, "the writer to park before the age-out fixture copy", writerParked)
	n := r.client(1, r.publicContext(rigSession, closingListed))
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: n.ctx, OriginSubject: contracts.AgentSubject(closingQ, rigSession), Data: []byte("Q's copy")})
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingQ, native.ProjectVisibilityPublic, 20)}})
	last := r.writer.LastCopy()
	read := log.read(t, r.writer.ControlIdentity(), last)
	free := limitStream(t, r, bus.Stream)
	var validationSeq uint64
	if validation {
		held, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), native.ControlStream, last)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Span(t, max(0, time.Until(held.Time.Add(maxAge-time.Second))), "the validation record goes in a second before the copy it names ages out, so it stands alone for nearly MaxAge")
		validationSeq = r.writer.ValidationRecord(native.ControlPassSubject, last)
	}
	testwait.Until(t, "ENVOY_CONTROL's MaxAge to remove the last copy", func() (error, bool) {
		_, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), native.ControlStream, last)
		return err, errors.Is(err, bus.ErrNoMessage)
	})
	parkWriter.Store(false)
	close(releaseWriter)
	testwait.Until(t, "the running replica to serve nothing within L of the copy's age-out", func() (bool, bool) {
		serving := catchup.ServingForTest(a.service)
		return serving, !serving
	})
	if since := time.Since(read.at); since > maxAge+confirmationLife+time.Second {
		t.Errorf("the running replica stopped %s after its read, later than the age-out plus L", since)
	}
	logs := &logLines{}
	b := r.launch("b", 1, replicaConfig{hooks: log.hooks(catchup.Hooks{}), logger: slog.New(slog.NewJSONHandler(logs, nil))})
	if validation {
		const lone = "catch-up read a record that leads to a message its stream no longer holds"
		standing := func(what string) {
			if _, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), native.ControlStream, validationSeq); err != nil {
				t.Fatalf("the lone validation record no longer stands %s (%v), so the run shows nothing of it", what, err)
			}
		}
		testwait.Until(t, "the later replica to read the lone validation record", func() (bool, bool) {
			standing("before the later replica read it")
			found := strings.Contains(logs.String(), lone)
			return found, found
		})
		testwait.Span(t, confirmationLife, "a replica that never gets a witness shows it only by never serving")
		if catchup.ServingForTest(b.service) || catchup.SendingClientForTest(b.service) != nil {
			t.Fatal("a replica started after the age-out took the lone validation record as a found copy and got a sending connection")
		}
		standing("through the later replica's L")
	} else {
		testwait.Until(t, "the later replica to serve under an unknown visibility", func() (bool, bool) {
			serving := catchup.ServingForTest(b.service)
			return serving, serving
		})
		id := newRequestID()
		n.send(own(id, 0))
		answer, at := n.answerOf(id)
		if frames := n.framesOf(id, at); len(frames) != 0 {
			t.Errorf("the later replica sent %d frames of Q, whose visibility only an aged-out copy named", len(frames))
		}
		refusedUnavailable(t, "the own-mailbox read with no copy", id, answer)
		if _, present := waitGauge(t, b, "own", "control_empty"); !present {
			t.Error("the later replica's wait gauge shows no own-mailbox wait under cause control_empty")
		}
		if !strings.Contains(logs.String(), `"cause":"control_empty"`) {
			t.Error("the later replica's wait logged no cause control_empty")
		}
	}
	for _, event := range log.stores.all() {
		t.Errorf("a record was published with the newest copy aged out: %+v", event)
	}
	free()
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingQ, native.ProjectVisibilityPublic, 21)}})
	testwait.Until(t, "a new witness and serving on both replicas after a new copy", func() (bool, bool) {
		serving := catchup.ServingForTest(a.service) && catchup.ServingForTest(b.service)
		return serving, serving
	})
}

// Case (s)'s first run, in which the newest copy's age-out leaves the pass subject empty.
func TestTheControlStoresAgeOutToAnEmptySubjectStopsServingAndConfirming(t *testing.T) {
	controlStoresAgeOut(t, false, 8*time.Second)
}

// Case (s)'s second run, in which the newest copy's age-out leaves a lone validation record, which
// stands through the later replica's start and its L.
func TestTheControlStoresAgeOutToALoneValidationRecordStopsServingAndConfirming(t *testing.T) {
	controlStoresAgeOut(t, true, 12*time.Second)
}

// A bad record must itself stop the held send, rather than lease retirement: each row starts its
// request just after a fresh L=3s sending connection becomes usable and requires that exact
// connection to remain usable through the bad-record read and until release.
func badConfirmationStopsTheReplica(t *testing.T, record string, path closingPath) {
	const life = confirmationLife
	c := newConfirmationSendCase(t, path, life)
	ingress := recordConfirmationIngress(t, c.r)
	log := &confirmationLog{}
	held := newHeldSend()
	var parked atomic.Bool
	atWriter := make(chan struct{}, 1)
	hooks := log.hooks(catchup.Hooks{HandoverHeld: held.hook, WriterTurn: func(ctx context.Context) {
		if parked.Load() {
			select {
			case atWriter <- struct{}{}:
			default:
			}
			<-ctx.Done()
		}
	}})
	c.serve(hooks, catchup.ReadBoundSetting+"=60s")
	parked.Store(true)
	testwait.Receive(t, "the writer to park before the single explicit bad-record read", atWriter)
	c.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 11)}})
	public := c.r.writer.LastCopy()
	log.read(t, c.r.writer.ControlIdentity(), public)
	requireApplied(t, c.a, c.r.writer.ControlIdentity(), public)
	catchup.AgeConfirmationReadsForTest(c.a.service, confirmationWait)
	previous := catchup.SendingClientForTest(c.a.service)
	sender := testwait.Until(t, "a fresh witnessed L=3s sender before the causal held-send test", func() (*bus.Client, bool) {
		current := catchup.SendingClientForTest(c.a.service)
		return current, current != nil && current != previous && catchup.ConfirmationSenderUsableForTest(c.a.service, current)
	})
	readCtx, endRead := context.WithCancel(testnats.Context(t))
	defer endRead()
	held.armed.Store(true)
	sent := c.sendRead(readCtx)
	checked := testwait.Receive(t, "a content send checked before the bad record to wait", held.entered)
	requireCheckedPublicContent(t, c, checked)
	if current := catchup.SendingClientForTest(c.a.service); current != sender {
		t.Fatal("the request selected a different lease before reaching its held-send seam")
	}
	stores := len(log.stores.all())
	badAt := time.Now()
	if _, err := c.r.js.Publish(testnats.Context(t), native.CatchupVisibilitySubject, []byte(record)); err != nil {
		t.Fatal(err)
	}
	if err := catchup.ConfirmationTryForTest(testnats.Context(t), c.a.service); err != nil {
		t.Fatal(err)
	}
	witness := lastSequenceOn(t, c.r, native.CatchupWitnessSubject)
	dials := len(c.r.cluster.Callout().Requests())
	if !catchup.ConfirmationSenderUsableForTest(c.a.service, sender) {
		t.Fatal("the causal fixture lost or retired its fresh L=3s lease before release; the bad-record gate was not isolated")
	}
	close(held.release)
	recorder := httptest.NewRecorder()
	c.a.service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Errorf("/readyz answers %d after the bad record, want 503", recorder.Code)
	}
	requireNoAnswer(t, c.r, "after the bad record")
	testwait.Span(t, life+time.Second, "no dial, witness or record follows the bad record, which only their absence past L shows")
	for _, dial := range c.r.cluster.Callout().Requests()[dials:] {
		if strings.HasPrefix(dial.Name, catchup.ServiceName+"-send") {
			t.Errorf("the replica dialed a sending connection after the bad record: %+v", dial)
		}
	}
	if after := lastSequenceOn(t, c.r, native.CatchupWitnessSubject); after != witness {
		t.Errorf("the replica stored a witness after the bad record: %d, was %d", after, witness)
	}
	for _, event := range log.stores.all()[stores:] {
		t.Errorf("the replica published a record: %+v", event)
	}
	if catchup.ServingForTest(c.a.service) || counter(t, c.a.service, catchup.SlotsHeldSeries) != 0 {
		t.Error("the replica serves or holds a slot after the bad record")
	}
	if n := counter(t, c.a.service, catchup.RecordFormRefusedSeries); n != 1 {
		t.Errorf("%s counts %d, want 1", catchup.RecordFormRefusedSeries, n)
	}
	// After the bad record the replica sends nothing, an answer to N's read included: once
	// its stop under the drain limit has ended every handler it can send nothing more, and
	// N's read ends there.
	settings, err := catchup.ReadSettings(catchuptest.Environ(t, c.r.cluster, catchup.ReadBoundSetting+"=60s"))
	if err != nil {
		t.Fatal(err)
	}
	stopCtx, cancelStop := context.WithTimeout(testnats.Context(t), settings.DrainLimit)
	defer cancelStop()
	if err := c.a.service.Stop(stopCtx); err != nil {
		t.Errorf("the stop of the replica after the bad record: %v", err)
	}
	endRead()
	sent.requireUnanswered(t, c, "the read whose held send the bad record stopped")
	requireNoContentIngress(t, c, ingress, badAt)
}

func badConfirmationsPart(t *testing.T, part, parts int) {
	i := 0
	for _, bad := range []struct{ name, record string }{
		{"form_4", `{"form":4,"stream_id":"control","confirmed":1}`},
		{"wrong_type", `{"form":3,"stream_id":7}`},
	} {
		for _, path := range closingPaths {
			if i%parts == part-1 {
				t.Run(bad.name+"/"+path.name, func(t *testing.T) { badConfirmationStopsTheReplica(t, bad.record, path) })
			}
			i++
		}
	}
}

func TestAnUnknownOrUndecodableConfirmationStopsTheReplicaPart1Of4(t *testing.T) {
	badConfirmationsPart(t, 1, 4)
}

func TestAnUnknownOrUndecodableConfirmationStopsTheReplicaPart2Of4(t *testing.T) {
	badConfirmationsPart(t, 2, 4)
}

func TestAnUnknownOrUndecodableConfirmationStopsTheReplicaPart3Of4(t *testing.T) {
	badConfirmationsPart(t, 3, 4)
}

func TestAnUnknownOrUndecodableConfirmationStopsTheReplicaPart4Of4(t *testing.T) {
	badConfirmationsPart(t, 4, 4)
}

// sentRead is N's read of a closingPaths row, sent with no wait for its answer: id names a queued
// read, whose answer and frames come to N's log, and stored carries a stored read's answer, or the
// error its wait ended with.
type sentRead struct {
	id     string
	stored <-chan readAnswer
}

// sendRead sends N's read of c's path as the path's start does, with no wait for its answer; a
// stored read waits for its answer until ctx ends, on a goroutine of its own.
func (c *closingSendCase) sendRead(ctx context.Context) sentRead {
	c.t.Helper()
	switch c.path.name {
	case "own_mailbox", "merged_view":
		return sentRead{id: c.sendMail(c.n, c.path.name == "merged_view")}
	case "inherited_read":
		return sentRead{id: c.n.sendInherited("", nil)}
	case "stored_read":
		body := must(listenerwire.EncodeCatchup(readAfter(c.subject, c.r.writer.NotificationsIdentity(), 0, 100)))
		answers := make(chan readAnswer, 1)
		go func() {
			answer, _, err := c.n.storedReadBody(ctx, body)
			answers <- readAnswer{answer, err}
		}()
		return sentRead{stored: answers}
	}
	c.t.Fatalf("closingPaths has no row %s", c.path.name)
	return sentRead{}
}

// requireUnanswered fails t if N holds an answer to r or a frame of P's copies for it, once the
// stored read's wait has ended: the caller has ended everything that could still send them.
func (r sentRead) requireUnanswered(t *testing.T, c *closingSendCase, what string) {
	t.Helper()
	var got closingResult
	if r.stored != nil {
		read := testwait.Receive(t, what, r.stored)
		switch {
		case read.err == nil:
			got.stored = &read.answer
			raw, _ := json.Marshal(read.answer)
			t.Errorf("%s was answered %s, want no answer", what, raw)
		case !errors.Is(read.err, context.Canceled):
			t.Errorf("%s: %v", what, read.err)
		}
	} else {
		for _, d := range c.n.log.all() {
			if d.requestID == r.id {
				t.Errorf("%s was answered %s, want no answer", what, d.msg.Data)
			}
		}
		got.frames = c.n.framesOf(r.id, -1)
	}
	if sent := c.content(got); len(sent) != 0 {
		t.Errorf("the send held before the bad record reached N: %v", sent)
	}
}

// lastSequenceOn is the newest sequence on subject of ENVOY_CONTROL, 0 for none.
func lastSequenceOn(t *testing.T, r *rig, subject string) uint64 {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), native.ControlStream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return msg.Sequence
}

// Case (63), each run with the store's acknowledgement held back. ack_lost: the publish lands, and
// the next try finds the replica's own record and stores nothing. publish_dropped: the publish
// never reaches the server, and the next try stores the same confirmed again, which the proxy
// holds as a second publish. later_record_stands: another record of a later copy lands first, and
// the try stores nothing.
func TestAnUnansweredConfirmationIsStoredAgainOnlyWhereTheNewestRecordIsBelowIt(t *testing.T) {
	unansweredConfirmation(t, "ack_lost", "publish_dropped", "later_record_stands")
}

// Case (63)'s after_writer_hold run, with the store's acknowledgement held back: the callout's hold
// ends every connection and answers no connect while the test stores a newer copy; after it, the
// record names the newer copy, no sooner than L + M after the replica's read of it, and nothing
// names the record prepared before.
func TestAnUnansweredConfirmationAfterAWriterHoldNamesOnlyTheNewerCopy(t *testing.T) {
	unansweredConfirmation(t, "after_writer_hold")
}

func unansweredConfirmation(t *testing.T, rows ...string) {
	for _, row := range rows {
		t.Run(row, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			log := &confirmationLog{}
			h := log.hooks(catchup.Hooks{WriterTurn: func(ctx context.Context) { <-ctx.Done() }})
			a := r.launch("a", 0, replicaConfig{step: confirmationStepOff{}, hooks: h})
			r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
			seq, identity := r.writer.LastCopy(), r.writer.ControlIdentity()
			log.read(t, identity, seq)
			requireApplied(t, a, identity, seq)
			catchup.AgeConfirmationReadsForTest(a.service, confirmationWait)
			var held *testnats.Withheld
			if row == "publish_dropped" {
				held = a.pinned.Withhold(native.CatchupVisibilitySubject, `"confirmed":`+strconv.FormatUint(seq, 10))
			} else {
				held = a.pinned.WithholdPublishAck(native.ControlStream, r.streamInfo(native.ControlStream).State.LastSeq+1)
			}
			try := func() error {
				ctx, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
				defer cancel()
				return catchup.ConfirmationTryForTest(ctx, a.service)
			}
			if err := try(); !errors.Is(err, bus.ErrUnacknowledged) {
				t.Fatalf("the try whose store was held answered %v, want ErrUnacknowledged", err)
			}
			testwait.Receive(t, "the held publish or acknowledgement", held.Held())
			before := len(log.stores.all())
			switch row {
			case "ack_lost":
				if err := try(); err != nil {
					t.Fatal(err)
				}
				if stores := log.stores.all()[before:]; len(stores) != 0 {
					t.Fatalf("the replica stored again over its own record: %+v", stores)
				}
			case "publish_dropped":
				if err := try(); !errors.Is(err, bus.ErrUnacknowledged) {
					t.Fatalf("the second held try answered %v, want ErrUnacknowledged", err)
				}
				stores := log.stores.all()[before:]
				if len(stores) != 1 || stores[0].record.Confirmed != seq {
					t.Fatalf("the try after a dropped publish published %+v, want one more record of %d", stores, seq)
				}
				if _, _, stands := newestConfirmation(t, r); stands {
					t.Fatal("a dropped publish stored a record")
				}
			case "later_record_stands":
				r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 21)}})
				later := r.writer.LastCopy()
				copy, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), native.ControlStream, later)
				if err != nil {
					t.Fatal(err)
				}
				other := listenerwire.CatchupVisibilityConfirmation{StreamID: identity, Confirmed: later, ConfirmedAt: copy.Time, SendingLifeMs: 3000, MarginMs: 2000, WaitBegan: time.Now().Add(-confirmationWait).UTC(), WaitEnded: time.Now().UTC()}
				if _, err := r.js.Publish(testnats.Context(t), native.CatchupVisibilitySubject, encode(t, other)); err != nil {
					t.Fatal(err)
				}
				if err := try(); err != nil {
					t.Fatal(err)
				}
				if stores := log.stores.all()[before:]; len(stores) != 0 {
					t.Fatalf("the replica stored under a later record: %+v", stores)
				}
			case "after_writer_hold":
				r.cluster.Callout().SetAnswerMode(testnats.AnswerSilent)
				for member := range r.cluster.Servers {
					if err := r.cluster.ReloadCallout(t, member); err != nil {
						t.Fatal(err)
					}
				}
				testwait.Until(t, "the writer hold to end the pinned connection", func() (bool, bool) {
					_, err := catchup.PinnedForTest(a.service)
					return err != nil, err != nil
				})
				r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 21)}})
				newer := r.writer.LastCopy()
				r.cluster.Callout().SetAnswerMode(testnats.AnswerCapped)
				testwait.Until(t, "a new pinned connection after the hold", func() (bool, bool) {
					_, err := catchup.PinnedForTest(a.service)
					return err == nil, err == nil
				})
				installed := time.Now()
				read := waitFor(t, "a read of the newer copy made after the new pinned connection stood", &log.reads, func(events []confirmationReadEvent) (confirmationReadEvent, bool) {
					for _, event := range events {
						if event.seq == newer && event.before == identity && event.after == identity && !event.at.Before(installed) {
							return event, true
						}
					}
					return confirmationReadEvent{}, false
				})
				if err := try(); err != nil {
					t.Fatal(err)
				}
				if stores := log.stores.all()[before:]; len(stores) != 0 {
					t.Fatalf("the writer stored across the hold before L + M from its read after it: %+v", stores)
				}
				testwait.Span(t, time.Until(read.at.Add(confirmationWait)), "a record after the hold may land only L + M after the read made after it")
				if err := try(); err != nil {
					t.Fatal(err)
				}
				stores := log.stores.all()[before:]
				if len(stores) != 1 || stores[0].record.Confirmed != newer || stores[0].err != nil {
					t.Fatalf("after the hold the writer published %+v, want one record of the newer copy %d", stores, newer)
				}
				requireWaitedFrom(t, read, stores[0])
			}
		})
	}
}

// TestConfirmationPausedReplicaHelper is the replica of a stopped run of case (c)
// (confirmationStoppedProcess), in a process of its own, so a SIGSTOP stops its own close of the
// sending connection as well as its held send, and only the server's expiry can end that
// connection. It runs only as that run's helper.
func TestConfirmationPausedReplicaHelper(t *testing.T) {
	if os.Getenv("ENVOY_CONFIRMATION_HELPER") != "1" {
		return
	}
	values, err := catchup.ReadSettings(strings.Split(os.Getenv("ENVOY_CONFIRMATION_SETTINGS"), "\n"))
	if err != nil {
		t.Fatal(err)
	}
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), confirmationSender)...)
	atSend, release := os.Getenv("ENVOY_CONFIRMATION_AT_SEND"), os.Getenv("ENVOY_CONFIRMATION_RELEASE")
	var held atomic.Bool
	config := catchup.Config{Settings: values, ProfileHistory: catchuptest.NewHistories(), Chain: chains, Step: catchuptest.StepOn{}, Ownership: catchuptest.Owned{}, HubGate: catchuptest.HubGate(t)}
	catchup.SetHooks(&config, catchup.Hooks{
		SendingLife:   confirmationLife,
		ConfirmMargin: confirmationMargin,
		HandoverHeld: func(ctx context.Context, msg bus.SubjectWrite) {
			if !held.CompareAndSwap(false, true) {
				return
			}
			checked, err := json.Marshal(msg)
			if err != nil {
				t.Error(err)
				return
			}
			if err := os.WriteFile(atSend+".writing", checked, 0o600); err != nil {
				t.Errorf("write the held send: %v", err)
				return
			}
			if err := os.Rename(atSend+".writing", atSend); err != nil {
				t.Errorf("mark the complete held send: %v", err)
				return
			}
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				if _, err := os.Stat(release); err == nil {
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		},
	})
	run := catchuptest.NewRunClock()
	catchup.SetSlotHooks(&config, catchup.SlotHooks{Clock: run.Clock(1)})
	service, err := catchup.New(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the helper's replica to serve", func() (bool, bool) {
		serving := catchup.ServingForTest(service)
		return serving, serving
	})
	for counter(t, service, catchup.SlotsHeldSeries) == 0 {
		run.Step(t, time.Second)
	}
	// The stored-read bucket starts empty and refills only as the slot clock runs over a covered
	// slot: on a clock stopped at the take the read is refused, and the hold takes that refusal.
	run.Step(t, time.Second)
	fmt.Printf("%s%d\n", testnats.ProcessReady, os.Getpid())
	testnats.AwaitStop()
	// The stopped run's stored read ends at this process's exit, which the drain limit bounds as it
	// bounds the program's stop (serviceboot.Run).
	ctx, cancel := context.WithTimeout(testnats.Context(t), values.DrainLimit)
	defer cancel()
	if err := service.Stop(ctx); err != nil {
		t.Error(err)
	}
}

func confirmationReplicaCloses(t *testing.T, path closingPath) {
	c := newConfirmationSendCase(t, path, confirmationLife)
	ingress := recordConfirmationIngress(t, c.r)
	log := &confirmationLog{}
	held := newHeldSend()
	var closed recorder[leaseSocket]
	c.serve(log.hooks(catchup.Hooks{HandoverHeld: held.hook, SocketClosed: func(connection string, at time.Time) { closed.add(leaseSocket{connection, at}) }}), catchup.ReadBoundSetting+"=60s")
	result := make(chan closingResult, 1)
	held.armed.Store(true)
	go func() { result <- path.start(c, c.n) }()
	checked := testwait.Receive(t, "N's content send under the public copy to wait", held.entered)
	requireCheckedPublicContent(t, c, checked)
	admitted := c.r.cluster.Callout().Requests()
	other := &confirmationLog{}
	c.r.launch("b", 1, replicaConfig{step: confirmationStepOff{}, hooks: other.hooks(catchup.Hooks{})})
	c.pass(native.ProjectVisibilityPrivate, 20)
	seq, identity := c.r.writer.LastCopy(), c.r.writer.ControlIdentity()
	stored, read := confirmedBy(t, identity, seq, log, other)
	requireWaitedFrom(t, read, stored)
	close(held.release)
	got := testwait.Receive(t, "the read whose held send was released after the record", result)
	if sent := c.content(got); len(sent) != 0 {
		t.Fatalf("copies of P checked under the public copy reached N after the record: %v", sent)
	}
	requireLocalSendingCloses(t, &closed, admitted)
	requireStoredRecord(t, c.r, stored)
	requireNoContentIngress(t, c, ingress, stored.published)
}

// Case (c), for each row of closingPaths: a send of N's under the public copy is held between its
// check and its hand-over; the pass record of r is stored, copy first; a replica stores the record
// after its wait; the hook releases the send. It reaches no server: in the first run the replica
// closed its connection before exp, and in the stopped run the replica's process is stopped at the
// held send and resumed after the record, and its server closed the connection at expiry.
func heldSendsPart(t *testing.T, part, parts int) {
	i := 0
	for _, path := range closingPaths {
		for _, run := range []struct {
			name string
			run  func(*testing.T, closingPath)
		}{{"replica_closes", confirmationReplicaCloses}, {"process_stopped", confirmationStoppedProcess}} {
			if i%parts == part-1 {
				t.Run(path.name+"/"+run.name, func(t *testing.T) { run.run(t, path) })
			}
			i++
		}
	}
}

func TestAHeldSendReachesNoServerAfterTheConfirmationPart1Of4(t *testing.T) {
	heldSendsPart(t, 1, 4)
}

func TestAHeldSendReachesNoServerAfterTheConfirmationPart2Of4(t *testing.T) {
	heldSendsPart(t, 2, 4)
}

func TestAHeldSendReachesNoServerAfterTheConfirmationPart3Of4(t *testing.T) {
	heldSendsPart(t, 3, 4)
}

func TestAHeldSendReachesNoServerAfterTheConfirmationPart4Of4(t *testing.T) {
	heldSendsPart(t, 4, 4)
}

// confirmationStoppedProcess is the stopped run of case (c) for path: the serving replica runs in
// a helper process, stopped once its held send is entered, while a replica of this process that
// waits at its start stores the record; the helper resumes after it.
func confirmationStoppedProcess(t *testing.T, path closingPath) {
	t.Helper()
	c := newConfirmationSendCase(t, path, confirmationLife)
	ingress := recordConfirmationIngress(t, c.r)
	log := &confirmationLog{}
	c.a = c.r.launch("writer", 0, replicaConfig{step: confirmationStepOff{}, hooks: log.hooks(catchup.Hooks{})})
	dir := t.TempDir()
	atSend, release := filepath.Join(dir, "at-send"), filepath.Join(dir, "release")
	settings := catchuptest.Environ(t, c.r.cluster, catchup.ReadBoundSetting+"=60s")
	process, ready := testnats.StartProcess(t, os.Args[0], "TestConfirmationPausedReplicaHelper",
		"ENVOY_CONFIRMATION_HELPER=1", "ENVOY_CONFIRMATION_SETTINGS="+strings.Join(settings, "\n"),
		"ENVOY_CONFIRMATION_AT_SEND="+atSend, "ENVOY_CONFIRMATION_RELEASE="+release)
	pid, err := strconv.Atoi(strings.TrimSpace(ready))
	if err != nil {
		t.Fatalf("the helper's ready line %q names no process id: %v", ready, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGCONT) })
	interest := strings.NewReplacer("*", "interest", ">", "interest")
	for _, subject := range append(catchuptest.EndpointSubjects(), catchuptest.StoredReadSubjects()...) {
		c.r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, interest.Replace(subject))
	}
	result := make(chan closingResult, 1)
	answer := make(chan readAnswer, 1)
	readCtx, endRead := context.WithCancel(testnats.Context(t))
	defer endRead()
	if path.name == "stored_read" {
		body := must(listenerwire.EncodeCatchup(readAfter(c.subject, c.r.writer.NotificationsIdentity(), 0, 100)))
		go func() {
			read, _, err := c.n.storedReadBody(readCtx, body)
			answer <- readAnswer{read, err}
		}()
	} else {
		go func() { result <- path.start(c, c.n) }()
	}
	testwait.Until(t, "the helper's replica to hold N's content send", func() (bool, bool) {
		_, err := os.Stat(atSend)
		return err == nil, err == nil
	})
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(atSend)
	if err != nil {
		t.Fatal(err)
	}
	var checked bus.SubjectWrite
	if err := json.Unmarshal(data, &checked); err != nil {
		t.Fatal(err)
	}
	requireCheckedPublicContent(t, c, checked)
	c.pass(native.ProjectVisibilityPrivate, 20)
	seq, identity := c.r.writer.LastCopy(), c.r.writer.ControlIdentity()
	stored := log.confirmed(t, identity, seq)
	requireWaitedFrom(t, log.read(t, identity, seq), stored)
	var issued time.Time
	for _, dial := range c.r.cluster.Callout().Requests() {
		if dial.Admitted && strings.HasPrefix(dial.Name, catchup.ServiceName+"-send") && dial.IssuedAt.After(issued) {
			issued = dial.IssuedAt
		}
	}
	if issued.IsZero() {
		t.Fatal("the stopped replica holds no admitted sending connection")
	}
	// The server writes iat in whole seconds, so a cap of L from it has passed by L + 2 s after the
	// iat the callout read; the release comes after that whatever the callout capped.
	testwait.Span(t, max(0, time.Until(issued.Add(confirmationLife+2*time.Second))), "every sending user of the stopped replica is past L from its iat")
	if err := os.WriteFile(release, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	var got closingResult
	if path.name == "stored_read" {
		// The held send is the read's one answer: the server's close at expiry fences it and nothing
		// sends it again, so the read may stay unanswered. The helper can send nothing once it has
		// exited, and the read ends there.
		process.Stop(t)
		endRead()
		read := testwait.Receive(t, "the resumed replica's read, ended once the helper has exited", answer)
		switch {
		case read.err == nil:
			got.stored = &read.answer
		case !errors.Is(read.err, context.Canceled):
			t.Fatalf("the resumed replica's read: %v", read.err)
		}
	} else {
		got = testwait.Receive(t, "the resumed replica's read", result)
	}
	requireNoContentIngress(t, c, ingress, stored.published)
	if sent := c.content(got); len(sent) != 0 {
		t.Fatalf("copies of P checked under the public copy reached N from the resumed process after the record: %v", sent)
	}
	process.Stop(t)
	requireStoredRecord(t, c.r, stored)
	expired := false
	for _, server := range c.r.cluster.Servers {
		for _, connection := range server.Connections(t) {
			expired = expired || strings.HasPrefix(connection.Name, catchup.ServiceName+"-send") && connection.Reason == "Authentication Expired"
		}
	}
	if !expired {
		t.Error("no server closed the stopped replica's sending connection at its expiry")
	}
}
