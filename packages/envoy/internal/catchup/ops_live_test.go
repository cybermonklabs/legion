//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// replayOperator is the operator identity the replay subject of these tests names.
const replayOperator = "operator-replay"

// unseenProject is a project no context of these tests sees: catchuptest.CopyProject and the
// projects of contextOf are all they see.
const unseenProject = "UNSEEN"

// The operator's replay of a context reads the context's own mailbox from the sequence it names:
// one frame for each copy after it, on the context's live subject and not another context's copy,
// each a catch-up frame of the replay's request id that the contracts' frame decoder reads, chained
// from that sequence and marked Envoy-Replay with the operator identity its subject names; the
// answer names the last frame. It moves no position: the context's position key holds the same
// value at the same revision, and the replica publishes on no bucket, record or queue subject. A
// session gets no replay: its publish on the operator's subject is refused by its grant, and a
// replay request on the session form of the verb, which the session export covers, reaches no
// endpoint and sends no frame.
func TestOnlyTheOperatorGetsReplayFramesWithAMarkerAndNoPositionMoves(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	ctx := catchuptest.ContextID(t, rigSession, catchuptest.CopyProject)
	registration := r.register(rigSession, ctx)
	identity := r.writer.MailboxIdentity()
	mailbox, err := native.SessionMailboxSubject(rigSession, ctx)
	if err != nil {
		t.Fatalf("the mailbox: %v", err)
	}
	var copies []uint64
	for range 3 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: newContext()})
	r.writer.Position(rigSession, ctx, native.NativePosition{MailboxStreamID: identity, MailboxSeq: copies[0], RegistrationSeq: registration, ReadSeq: copies[0]})
	position := r.positionOf(rigSession, ctx)
	c := r.client(1, ctx)
	subject, err := listenerwire.CatchupReplaySubject(replayOperator)
	if err != nil {
		t.Fatalf("the replay subject: %v", err)
	}
	operator := r.cluster.Connect(t, 2, r.cluster.Operator, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))

	before := len(a.subjects(t))
	id := newRequestID()
	msg, err := operator.RequestWithContext(testnats.Context(t), subject, encode(t, listenerwire.CatchupReplayRequest{RequestID: id, SessionID: rigSession, ContextID: ctx, AfterSeq: copies[0]}))
	if err != nil {
		t.Fatalf("ask the replay as the operator: %v", err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReplayAnswer](msg.Data)
	if err != nil {
		t.Fatalf("the replay's answer %q does not decode: %v", msg.Data, err)
	}
	if answer.RequestID != id || answer.Result == nil {
		t.Fatalf("the operator's replay was answered %s, want a result for request %s", msg.Data, id)
	}
	if result := *answer.Result; result.LastFrameSeq != copies[2] || result.MailboxStreamID != identity || result.BoundEnded || result.Gap != nil {
		t.Errorf("the replay's result is %+v, want the last frame %d under %q, no bound and no gap", result, copies[2], identity)
	}
	waitFor(t, "the replay's frames on the context's live subject", c.log, func(log []delivery) (int, bool) {
		n := 0
		for _, d := range log {
			if d.isFrame() && d.msg.Header.Get(native.HeaderFrameRequest) == id {
				n++
			}
		}
		return n, n >= len(copies)-1
	})
	last := copies[0]
	var sent []uint64
	for _, f := range c.framesOf(id, -1) {
		frame := f.frame
		if frame.Kind != native.FrameKindCatchup || frame.Subject != mailbox || frame.MailboxStreamID != identity {
			t.Errorf("the replay frame of %d decodes as a %s frame of %s under %q, want a catch-up frame of %s under %q", frame.Sequence, frame.Kind, frame.Subject, frame.MailboxStreamID, mailbox, identity)
		}
		if marker := f.msg.Header.Values(listenerwire.CatchupReplayHeader); !slices.Equal(marker, []string{replayOperator}) {
			t.Errorf("the replay frame of %d carries %s %v, want the operator identity %q", frame.Sequence, listenerwire.CatchupReplayHeader, marker, replayOperator)
		}
		if frame.LastSequence != last {
			t.Errorf("the replay frame of %d names the predecessor %d, want %d", frame.Sequence, frame.LastSequence, last)
		}
		last = frame.Sequence
		sent = append(sent, last)
	}
	if !slices.Equal(sent, copies[1:]) {
		t.Errorf("the replay from %d sent the frames %v, want the context's own copies after it %v", copies[0], sent, copies[1:])
	}
	if after := r.positionOf(rigSession, ctx); after != position {
		t.Errorf("after the replay the position key holds %q at revision %d, want %q at revision %d", after.value, after.revision, position.value, position.revision)
	}
	for _, published := range a.subjects(t)[before:] {
		if strings.HasPrefix(published, "$KV.") || strings.HasPrefix(published, "notifications.") || strings.HasPrefix(published, topology.CatchupRequestsSubjectPrefix) {
			t.Errorf("the replay published on %s: a replay writes no position, record or queued request", published)
		}
	}

	requirePublishRefused(t, c.conn, subject, nil)
	sessionForm, err := native.SessionServiceSubject(listenerwire.CatchupReplayVerb, rigSession, ctx)
	if err != nil {
		t.Fatalf("the session form of the replay verb: %v", err)
	}
	attempt := newRequestID()
	reply, err := c.conn.RequestWithContext(testnats.Context(t), sessionForm, encode(t, listenerwire.CatchupReplayRequest{RequestID: attempt, SessionID: rigSession, ContextID: ctx, AfterSeq: 0}))
	if !errors.Is(err, natsgo.ErrNoResponders) {
		data := []byte(nil)
		if reply != nil {
			data = reply.Data
		}
		t.Errorf("a session's replay request on %s was answered %q (%v), want no responder", sessionForm, data, err)
	}
	if frames := c.framesOf(attempt, -1); len(frames) != 0 {
		t.Errorf("a session's replay request sent %d frames", len(frames))
	}
}

// A replay body that a writer stores in ENVOY_NOTIFICATIONS and a push consumer delivers to the
// operator's replay subject, with the $JS.ACK. reply of its acknowledgement, is outside the operator
// kind's reply family: the replica logs its refusal and starts no replay read, so it sends no
// request that names ENVOY_MAILBOXES, no replay frame reaches the context's live subject within a
// span after the refusal, and its active-reader gauge reads 0 at the span's end. A replay read of
// that request holds after its first frame until the replica stops, so one that started at any
// time before the span ended still counts in the gauge.
func TestAReplayThatAPushConsumerDeliversStartsNoRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	logs := &logLines{}
	id := newRequestID()
	held := func(ctx context.Context, request listenerwire.CatchupQueuedRequest, _ uint64) {
		if request.Request != nil && request.Request.RequestID == id {
			<-ctx.Done()
		}
	}
	a := r.start("a", 0, replicaConfig{logger: slog.New(slog.NewJSONHandler(logs, nil)), hooks: catchup.Hooks{Framed: held}})
	ctx := r.ownContext()
	for range 2 {
		r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx})
	}
	c := r.client(1, ctx)
	subject, err := listenerwire.CatchupReplaySubject(replayOperator)
	if err != nil {
		t.Fatalf("the replay subject: %v", err)
	}
	mark := r.mark(a)
	delivery := deliverByPushConsumer(t, r, listenerwire.CatchupOperatorKind, subject, encode(t, listenerwire.CatchupReplayRequest{RequestID: id, SessionID: rigSession, ContextID: ctx, AfterSeq: 0}))
	requireDropped(t, logs, mark, func(subject string) bool { return strings.Contains(subject, native.MailboxStream) }, delivery)
	testwait.Span(t, time.Second, "a replay read that the refusal did not stop sends its first frame within this span and stays held; nothing marks a read that never starts")
	if frames := c.framesOf(id, -1); len(frames) != 0 {
		t.Errorf("the delivered replay sent %d frames to the context's live subject", len(frames))
	}
	if readers := scrape(t, a.service).values["envoy_catchup_active_readers"]; readers != 0 {
		t.Errorf("the replica's active-reader gauge reads %d after the delivered replay, want 0", readers)
	}
}

// A session's request on a Legion daemon's trusted read subject reaches nothing. The server refuses
// the session's publish there by its grant, and the replica publishes nothing on the reply subject
// the request named. A user of the session account whose grant names every catch-up subject
// publishes the same request and then a tail request of the session's context, and the store
// account hears no request on any daemon read subject before that tail request: the session
// account's import alone keeps the request out of the store account.
func TestASessionRequestOnTheDaemonEndpointReachesNothing(t *testing.T) {
	const token = "infra"
	r := newRig(t, rigConfig{daemonTokens: []string{token}})
	a := r.start("a", 0, replicaConfig{})
	ctx := newContext()
	r.register(rigSession, ctx)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx})
	read, err := native.DaemonReadSubject(token)
	if err != nil {
		t.Fatalf("the daemon's read subject: %v", err)
	}
	daemonReads := strings.TrimSuffix(read, token)
	// The listener connects to the member the session-account users connect to, so it hears each
	// request that crosses the session account's import there without waiting for its interest to
	// travel.
	heard := &recorder[string]{}
	listener := r.cluster.Connect(t, 1, r.cluster.Operator)
	if _, err := listener.Subscribe(native.CatchupPrefix+">", func(msg *natsgo.Msg) { heard.add(msg.Subject) }); err != nil {
		t.Fatalf("subscribe to every catch-up request of the store account: %v", err)
	}
	if err := listener.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the listener's subscription: %v", err)
	}
	c := r.client(1, ctx)
	tail, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), rigSession, ctx)
	if err != nil {
		t.Fatalf("the tail subject: %v", err)
	}
	zero := uint64(0)
	body := encode(t, listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), SessionID: rigSession, ContextID: ctx, StreamID: r.writer.MailboxIdentity(), AfterSeq: &zero, Max: 10})
	reply := c.catchups + ".daemon"
	requirePublishRefused(t, c.conn, read, body, reply)
	unbound := r.cluster.Connect(t, 1, r.cluster.UnboundSession)
	if err := unbound.PublishRequest(read, "_INBOX.unbound.daemon", body); err != nil {
		t.Fatalf("publish the daemon read as the unbound session-account user: %v", err)
	}
	if err := unbound.Publish(tail, encode(t, listenerwire.CatchupTailRequest{RequestID: newRequestID()})); err != nil {
		t.Fatalf("publish the tail request as the unbound session-account user: %v", err)
	}
	if err := unbound.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the unbound session-account user's publishes: %v", err)
	}
	if err := unbound.LastError(); err != nil {
		t.Fatalf("the server refused a publish of the unbound session-account user: %v", err)
	}
	before := waitFor(t, "the tail request in the store account", heard, func(subjects []string) ([]string, bool) {
		at := slices.Index(subjects, tail)
		if at < 0 {
			return nil, false
		}
		return subjects[:at], true
	})
	for _, subject := range before {
		if strings.HasPrefix(subject, daemonReads) {
			t.Errorf("the store account heard a request on the daemon read subject %s from the session account", subject)
		}
	}
	for _, d := range c.log.all() {
		if d.msg.Subject == reply {
			t.Errorf("the session's daemon read was answered %q on %s", d.msg.Data, reply)
		}
	}
	if n := a.count(t, reply); n != 0 {
		t.Errorf("the replica published %d times on %s, the reply subject of the session's daemon read", n, reply)
	}
}

// The service registers each series of observed delivery its one list names, under the type each
// is: the refused and dead-lettered counters and the oldest-owed gauge. Each series matches the
// scripted events: a refusal counts one refusal and one dead letter, so does a refusal of a copy
// whose body names no sender; the same refusal sent again counts a refusal and no second dead
// letter, since the record it finds was stored once; a refusal of a sequence that holds no data
// copy counts neither; and a dead letter whose record's acknowledgement was dropped, which the
// service finds by reading the subject, counts its one record once. The frame builder's refusals,
// envoy_catchup_copies_refused_total, count none of these.
func TestTheRefusedAndDeadLetteredSeriesMatchTheScriptedEvents(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	kinds := map[string]string{catchup.RefusedSeries: "counter", catchup.DeadLetteredSeries: "counter", catchup.OldestOwedSeries: "gauge"}
	served := scrape(t, a.service)
	listed := map[string]bool{}
	for _, name := range catchup.ObservedSeries {
		listed[name] = true
		kind, ok := kinds[name]
		if !ok {
			t.Errorf("the list of observed series names %s, which is none of the refused, dead-lettered and oldest-owed series", name)
			continue
		}
		if served.types[name] != kind {
			t.Errorf("the metrics serve %s as a %q, want a %s", name, served.types[name], kind)
		}
	}
	for name := range kinds {
		if !listed[name] {
			t.Errorf("the list of observed series %v leaves out %s", catchup.ObservedSeries, name)
		}
	}
	expect := func(what string, refused, deadLettered int64) {
		t.Helper()
		served := scrape(t, a.service)
		if got := served.values[catchup.RefusedSeries]; got != refused {
			t.Errorf("%s %s reads %d, want %d", what, catchup.RefusedSeries, got, refused)
		}
		if got := served.values[catchup.DeadLetteredSeries]; got != deadLettered {
			t.Errorf("%s %s reads %d, want %d", what, catchup.DeadLetteredSeries, got, deadLettered)
		}
		if got := served.values["envoy_catchup_copies_refused_total"]; got != 0 {
			t.Errorf("%s envoy_catchup_copies_refused_total reads %d, want none of the scripted refusals", what, got)
		}
	}
	c := r.contextOf(1, rigSession, 0)
	expect("before any refusal", 0, 0)
	first, _ := r.letterCopy(c.ctx, "", "a refused message")
	c.deadLettered(c.refusal(first))
	expect("after a refusal", 1, 1)
	plain := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: c.ctx})
	c.deadLettered(c.refusal(plain))
	expect("after a refusal of a copy whose body names no sender", 2, 2)
	c.deadLettered(c.refusal(first))
	expect("after the first refusal sent again", 3, 2)
	marker := r.writer.Marker(rigSession, c.ctx, native.MarkerRebuildComplete, "", "")
	if answer := c.deadLetter(c.refusal(marker)); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalCopyNotFound {
		t.Fatalf("the refusal of the marker at %d was answered %+v, want copy_not_found", marker, answer)
	}
	expect("after a refusal of a sequence that holds no data copy", 3, 2)
	dropped, _ := r.letterCopy(c.ctx, "", "a refused message whose record's acknowledgement is dropped")
	next := r.streamInfo(bus.Stream).State.LastSeq + 1
	withheld := a.pinned.WithholdPublishAck(bus.Stream, next)
	t.Cleanup(withheld.Release)
	c.deadLettered(c.refusal(dropped))
	select {
	case <-withheld.Held():
	default:
		t.Fatalf("the dead letter's acknowledgement at %d was not held back, so nothing was dropped", next)
	}
	expect("after a refusal whose record's acknowledgement was dropped", 4, 3)
}

func TestOldestOwedBeforeActivationUsesTheEligibleMergedItem(t *testing.T) {
	for _, name := range []string{"direct", "undecided_github"} {
		t.Run(name, func(t *testing.T) {
			clock := &fixedClock{}
			v := newSiblingCase(t, replicaConfig{now: clock.now})
			r := v.r
			storeOlder := func() uint64 { return v.direct(v.x) }
			if name == "undecided_github" {
				subject := contracts.GithubSubject("acme", "waiting", "push.branch.main")
				data := repositoryEvent(t, subject, "acme/waiting")
				source := r.writer.Notification(subject, data)
				v.n = must(native.ContextID(rigSession, native.NewContextAuthority(native.ProjectScopePublic, false, []string{catchuptest.CopyProject}, "", 0)))
				record := v.registration(v.n, subject)
				record.Scope = native.ProjectScopePublic
				v.cut = r.writer.ContextRecord(record)
				v.c = r.client(1, v.n)
				r.writer.AuthorityRecord("acme", "waiting", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "waiting", Projects: []string{waitW}}}})
				r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{{Project: waitW, Outcome: listenerwire.CatchupPassFailed}}})
				requireApplied(t, v.a, r.writer.ControlIdentity(), r.writer.LastCopy())
				storeOlder = func() uint64 {
					return v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: subject, SourceSeq: source, Data: data})
				}
			} else {
				v.registerN()
			}
			excluded := v.excludedSet()
			r.apart(excluded[len(excluded)-1])
			older := storeOlder()
			r.apart(older)
			newer := v.own()
			activation := r.writer.RegistrationMarker(rigSession, v.n, v.cut)
			r.writer.Position(rigSession, v.n, native.NativePosition{MailboxStreamID: v.identity, RegistrationSeq: v.cut, RegistrationStream: r.writer.RegistrationStream()})
			at := r.storedAt(activation).Add(time.Hour)
			clock.set(at)
			v.c.tail()
			if got, want := owedAge(t, v.a.service), ageAt(at, r.storedAt(older)); got != want {
				t.Errorf("before activation the oldest-owed age is %d s, want %d s, that of the eligible copy %d of the earlier context's mailbox; N's own newer copy %d is %d s old, the oldest excluded item %d s",
					got, want, older, newer, ageAt(at, r.storedAt(newer)), ageAt(at, r.storedAt(excluded[0])))
			}
			r.writer.Position(rigSession, v.n, native.NativePosition{MailboxStreamID: v.identity, RegistrationSeq: v.cut, RegistrationStream: r.writer.RegistrationStream(), ReadSeq: older})
			v.c.tail()
			if got, want := owedAge(t, v.a.service), ageAt(at, r.storedAt(newer)); got != want {
				t.Errorf("with read_seq at the earlier copy %d the oldest-owed age is %d s, want %d s, that of N's own copy %d", older, got, want, newer)
			}
		})
	}
}

func TestAFailedOldestOwedReadLeavesTheAgeItHad(t *testing.T) {
	t.Parallel()
	clock := &fixedClock{}
	v := newViewCase(t, replicaConfig{now: clock.now})
	first := v.own()
	v.r.apart(first)
	v.own()
	at := v.r.storedAt(first).Add(time.Hour)
	clock.set(at)
	v.c.tail()
	want := ageAt(at, v.r.storedAt(first))
	if got := owedAge(t, v.a.service); got != want || want == 0 {
		t.Fatalf("before the fault the oldest-owed age is %d s, want %d s", got, want)
	}
	clock.set(at.Add(time.Second))
	open := blockUnreadable(t, v.a, native.MailboxStream, first, false, passedEvery)
	before := mailboxMisses(t, v.a.service)
	v.c.tail()
	testwait.Until(t, "the failed observation to end", func() (int64, bool) {
		n, _ := catchup.OwedObservationsRunning(v.a.service)
		return n, n == 0
	})
	requireMisses(t, "the failed oldest-owed read", v.a.service, before, linkMisses{persisting: 1})
	if got := owedAge(t, v.a.service); got != want {
		t.Errorf("after a read that failed the oldest-owed age is %d s, want the %d s it had: a failed read records no age", got, want)
	}
	open()
}

// After activation, once N's position says activated under its registration in force, the oldest-owed
// age follows N's own mailbox after mailbox_seq: the first outstanding own data copy counts, not the
// copy at mailbox_seq, not an older copy of another mailbox that the merged view would hold after
// read_seq, and not an own gap marker after mailbox_seq.
func TestOldestOwedAfterActivationUsesTheOwnMailbox(t *testing.T) {
	clock := &fixedClock{}
	v := newViewCase(t, replicaConfig{now: clock.now})
	r := v.r
	handled := v.own()
	r.apart(handled)
	viewed := v.direct(v.x)
	gap := r.writer.Marker(rigSession, v.n, native.MarkerGap, native.GapKindStreamReplaced, "")
	r.apart(gap)
	outstanding := v.own()
	v.own()
	r.writer.Position(rigSession, v.n, native.NativePosition{MailboxStreamID: v.identity, MailboxSeq: handled, RegistrationSeq: v.cut, RegistrationStream: r.writer.RegistrationStream(), ReadSeq: handled, Activated: true})
	at := r.storedAt(outstanding).Add(time.Hour)
	clock.set(at)
	v.c.tail()
	if got, want := owedAge(t, v.a.service), ageAt(at, r.storedAt(outstanding)); got != want {
		t.Errorf("after activation the oldest-owed age is %d s, want %d s, that of the first outstanding own copy %d; the handled copy %d is %d s old, the other mailbox's copy %d %d s, the own gap marker %d %d s",
			got, want, outstanding, handled, ageAt(at, r.storedAt(handled)), viewed, ageAt(at, r.storedAt(viewed)), gap, ageAt(at, r.storedAt(gap)))
	}
}

// A position under another registration stream is void ((24g) fourth run): N's position says
// activated and holds its registration's sequence with another identity's registration_stream, and a
// read_seq past an eligible older copy of the earlier context's mailbox. Only a position of the pair
// that names the registration in force keeps its read_seq and its activation, so N's merged view
// counts from its first item: the age is the older copy's.
func TestAPositionUnderAnotherRegistrationStreamIsVoid(t *testing.T) {
	clock := &fixedClock{}
	v := newViewCase(t, replicaConfig{now: clock.now})
	r := v.r
	older := v.direct(v.x)
	r.apart(older)
	newer := v.own()
	r.writer.Position(rigSession, v.n, native.NativePosition{MailboxStreamID: v.identity, RegistrationSeq: v.cut, RegistrationStream: resolutionStream(t, "another-identity"), ReadSeq: newer, Activated: true})
	at := r.storedAt(newer).Add(time.Hour)
	clock.set(at)
	v.c.tail()
	if got, want := owedAge(t, v.a.service), ageAt(at, r.storedAt(older)); got != want {
		t.Errorf("under another registration_stream the oldest-owed age is %d s, want %d s, that of the earlier context's copy %d; N's own copy %d is %d s old",
			got, want, older, newer, ageAt(at, r.storedAt(newer)))
	}
}

// A context whose merged view after read_seq holds no eligible data item reports no debt: with an
// eligible copy of a third context's mailbox outstanding the gauge reads its age, and once read_seq
// passes it, only copies and markers the view passes over remain after read_seq, and the next check
// of the same context reads 0, its earlier age replaced.
func TestAnEmptyEligibleViewReportsNoDebt(t *testing.T) {
	clock := &fixedClock{}
	v := newViewCase(t, replicaConfig{now: clock.now})
	r := v.r
	eligible := v.direct(newContext())
	excluded := v.excludedSet()
	r.writer.Position(rigSession, v.n, native.NativePosition{MailboxStreamID: v.identity, RegistrationSeq: v.cut, RegistrationStream: r.writer.RegistrationStream()})
	at := r.storedAt(excluded[len(excluded)-1]).Add(time.Hour)
	clock.set(at)
	v.c.tail()
	if got, want := owedAge(t, v.a.service), ageAt(at, r.storedAt(eligible)); got != want {
		t.Fatalf("with the eligible copy %d outstanding the oldest-owed age is %d s, want %d s", eligible, got, want)
	}
	r.writer.Position(rigSession, v.n, native.NativePosition{MailboxStreamID: v.identity, RegistrationSeq: v.cut, RegistrationStream: r.writer.RegistrationStream(), ReadSeq: eligible})
	v.c.tail()
	if got := owedAge(t, v.a.service); got != 0 {
		t.Errorf("with only the excluded items %v after read_seq the oldest-owed age is %d s, want no debt", excluded, got)
	}
}

// The oldest-owed age is read by the tail check with no reader: the check of a context behind its
// tail sets the gauge to its debt's age, the replica publishes no consumer create and
// ENVOY_MAILBOXES holds no consumer. The gauge is the largest age over the contexts checked in the
// last heartbeat period (contracts.SessionHeartbeat): a second context with a younger debt leaves
// it at the first one's age; once a heartbeat period has passed since both checks it reads 0; and
// the second context's next check sets it to that context's age then.
func TestTheOldestOwedCheckCreatesNoReader(t *testing.T) {
	const second = "ses_catchup_second"
	clock := &fixedClock{}
	r := newRig(t, rigConfig{sessions: []string{second}})
	a := r.start("a", 0, replicaConfig{now: clock.now})
	// The debt is read through the context's merged view, which takes its scope from the authority
	// parts, so each context's id is their hash.
	first, _ := r.registerContext(rigSession)
	other, _ := r.registerContext(second)
	older := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: first})
	r.apart(older)
	newer := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: second, ContextID: other})
	c := r.client(1, first)
	d := r.clientOf(2, second, other)
	at := r.storedAt(newer).Add(time.Hour)
	clock.set(at)
	c.tail()
	oldest := ageAt(at, r.storedAt(older))
	if got := owedAge(t, a.service); got != oldest {
		t.Errorf("after the first context's check the oldest-owed age is %d s, want %d s, that of its copy %d", got, oldest, older)
	}
	if n := readerCreates(a.subjects(t)); n != 0 {
		t.Errorf("the tail check made %d readers, want none", n)
	}
	if readers := r.readers(); len(readers) != 0 {
		t.Errorf("ENVOY_MAILBOXES holds the consumers %v after a tail check, want none", readers)
	}
	d.tail()
	if got := owedAge(t, a.service); got != oldest {
		t.Errorf("after the second context's check the oldest-owed age is %d s, want the larger %d s of the first context (the second owes %d s)", got, oldest, ageAt(at, r.storedAt(newer)))
	}
	later := at.Add(contracts.SessionHeartbeat + time.Second)
	clock.set(later)
	if got := owedAge(t, a.service); got != 0 {
		t.Errorf("a heartbeat period after both checks the oldest-owed age is %d s, want 0: no context was checked within it", got)
	}
	d.tail()
	if got, want := owedAge(t, a.service), ageAt(later, r.storedAt(newer)); got != want {
		t.Errorf("after the second context's next check the oldest-owed age is %d s, want %d s, that of its copy %d", got, want, newer)
	}
	if n := readerCreates(a.subjects(t)); n != 0 {
		t.Errorf("the tail checks made %d readers, want none", n)
	}
}

// fixedClock is a replica's clock that reads time.Now until a test stops it at an instant (set), so
// the age a tail check takes of a copy is that instant less the copy's stored time, which the test
// computes too.
type fixedClock struct{ at atomic.Pointer[time.Time] }

func (c *fixedClock) now() time.Time {
	if at := c.at.Load(); at != nil {
		return *at
	}
	return time.Now()
}

func (c *fixedClock) set(at time.Time) { c.at.Store(&at) }

// ageAt is the age a gauge of whole seconds reads at at of a copy stored at stored.
func ageAt(at, stored time.Time) int64 { return int64(at.Sub(stored) / time.Second) }

// apart waits until the wall clock, by which the in-process servers stamp each message they store,
// is more than a second past the stored time of seq, so a message stored next is at least a whole
// second younger in the gauge's whole seconds.
func (r *rig) apart(seq uint64) {
	r.t.Helper()
	stored := r.storedAt(seq)
	testwait.Until(r.t, "a second to pass since the stored time of "+strconv.FormatUint(seq, 10), func() (time.Duration, bool) {
		passed := time.Since(stored)
		return passed, passed > 1100*time.Millisecond
	})
}

func (v *viewCase) excludedSet() []uint64 {
	v.t.Helper()
	floor := v.direct(v.x)
	v.r.writer.Position(rigSession, v.x, native.NativePosition{MailboxStreamID: v.identity, MailboxSeq: floor})
	return []uint64{
		floor,
		v.excluded(),
		v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: contracts.AgentSubject(unseenProject, rigSession), SourceSeq: v.cut + 1}),
		v.r.writer.Marker(rigSession, v.x, native.MarkerGap, native.GapKindStreamReplaced, ""),
		v.r.writer.Marker(rigSession, v.x, native.MarkerRegistration, "", ""),
		v.r.writer.Marker(rigSession, v.n, native.MarkerRebuildComplete, "", ""),
	}
}

// positionEntry is a position key's value and its revision as the bucket's stream holds them.
type positionEntry struct {
	value    string
	revision uint64
}

// positionOf is the position key of session sid's context ctx as the leader of the positions
// bucket's stream holds it.
func (r *rig) positionOf(sid, ctx string) positionEntry {
	r.t.Helper()
	subject, err := native.NativePositionKeySubject(sid, ctx)
	if err != nil {
		r.t.Fatalf("the position key's subject: %v", err)
	}
	msg, err := catchup.LastBySubject(testnats.Context(r.t), r.js, "KV_"+native.PositionsBucket, subject)
	if err != nil {
		r.t.Fatalf("read the position key %s: %v", subject, err)
	}
	return positionEntry{value: string(msg.Data), revision: msg.Sequence}
}

// requirePublishRefused publishes body on subject as conn, with reply as its reply subject where
// one is given, and fails t unless the server refused the publish with its permissions violation:
// the server reads a connection's operations in order and sends its refusal of one before its
// answer to the flush after it, and nats.go keeps that refusal as the connection's last error.
func requirePublishRefused(t *testing.T, conn *natsgo.Conn, subject string, body []byte, reply ...string) {
	t.Helper()
	msg := &natsgo.Msg{Subject: subject, Data: body}
	if len(reply) > 0 {
		msg.Reply = reply[0]
	}
	if err := conn.PublishMsg(msg); err != nil {
		t.Fatalf("send the publish on %s: %v", subject, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush after the publish on %s: %v", subject, err)
	}
	if err := conn.LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
		t.Fatalf("after the publish on %s the connection's last error is %v, want the server's permissions violation for it", subject, err)
	}
}

// served is what the service's metrics handler serves: each sample's value by its series name,
// for series of no label, and each series' type.
type served struct {
	values map[string]int64
	types  map[string]string
}

// scrape reads the service's /metrics, the handler the program serves on its health port.
func scrape(t *testing.T, service *catchup.Service) served {
	t.Helper()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	out := served{values: map[string]int64{}, types: map[string]string{}}
	for line := range strings.Lines(recorder.Body.String()) {
		line = strings.TrimSpace(line)
		if typed, ok := strings.CutPrefix(line, "# TYPE "); ok {
			if name, kind, found := strings.Cut(typed, " "); found {
				out.types[name] = kind
			}
			continue
		}
		name, value, found := strings.Cut(line, " ")
		if !found || strings.HasPrefix(line, "#") || strings.Contains(name, "{") {
			continue
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			continue
		}
		out.values[name] = n
	}
	return out
}

// owedAge is the oldest-owed age, in seconds, that the service's metrics serve once every
// oldest-owed observation its tail checks started has ended (catchup.OwedObservationsRunning): a
// tail check observes the age after its answer.
func owedAge(t *testing.T, service *catchup.Service) int64 {
	t.Helper()
	if _, counted := catchup.OwedObservationsRunning(service); !counted {
		t.Fatal("the service counts no oldest-owed observation: its Config took no hooks (catchup.SetHooks)")
	}
	testwait.Until(t, "the tail check's oldest-owed observation to end", func() (int64, bool) {
		n, _ := catchup.OwedObservationsRunning(service)
		return n, n == 0
	})
	value, ok := scrape(t, service).values[catchup.OldestOwedSeries]
	if !ok {
		t.Fatalf("the metrics serve no sample of %s", catchup.OldestOwedSeries)
	}
	return value
}

func TestAStreamStateThatReportsLostMessagesRaisesTheLostSeries(t *testing.T) {
	r := newRig(t, rigConfig{})
	p := r.start("loss-signals", 0, replicaConfig{hooks: catchup.Hooks{
		StreamStatus: func(_ context.Context, stream string, status bus.StreamStatus) (bus.StreamStatus, error) {
			switch stream {
			case bus.Stream:
				status.LostMessages = 3
			case native.MailboxStream:
				status.LostMessages = 7
			}
			return status, nil
		},
	}})
	ctx, _ := r.registerContext(rigSession)
	r.client(0, ctx).tail()
	testwait.Until(t, "both streams' leader observations to reach /metrics", func() (string, bool) {
		text := metricsText(t, p.service)
		notifications, n := metricSample(text, `envoy_catchup_stream_lost_messages{stream="ENVOY_NOTIFICATIONS"}`)
		mailboxes, m := metricSample(text, `envoy_catchup_stream_lost_messages{stream="ENVOY_MAILBOXES"}`)
		return text, n && m && notifications == 3 && mailboxes == 7
	})
}

func TestALostRefundLogsOneLineNamingItsContextChargeAndLastSentNonce(t *testing.T) {
	f := newBudgetFaultRig(t, catchup.ContextCapSetting+"=3")
	standbyBudgetReplica(t, f.r, replicaConfig{})
	contexts := []*contextClient{f.c, f.r.contextOf(1, rigSession, 1), f.r.contextOf(1, rigSession, 2)}
	for _, c := range contexts[1:] {
		c.registered()
		setBudget(t, f.r, c, 1000000, f.clock.now())
	}
	var mu sync.Mutex
	attempts := make(map[string]int)
	nonces := make(map[string][]string)
	subjects := make(map[string]int)
	charges := []int64{101, 202, 303}
	for i, c := range contexts {
		subject, err := native.ContextBudgetKeySubject(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		subjects[subject] = i
		sub, err := f.r.operator.Subscribe(subject, func(msg *natsgo.Msg) {
			value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextByteBudget](msg.Data)
			if err != nil || value.Nonce == "0123456789abcdef" {
				return
			}
			mu.Lock()
			nonces[msg.Subject] = append(nonces[msg.Subject], value.Nonce)
			mu.Unlock()
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	if err := f.r.operator.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	firstLost := make(chan struct{})
	f.arm(func(client *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		i, ok := subjects[write.Subject]
		if !ok {
			return real()
		}
		mu.Lock()
		attempts[write.Subject]++
		n := attempts[write.Subject]
		mu.Unlock()
		if n == 1 {
			setBudget(t, f.r, contexts[i], 999000, f.clock.now())
			return real()
		}
		if i == 0 {
			ack, err := real()
			if err != nil {
				return ack, err
			}
			close(firstLost)
			return ack, bus.ErrUnacknowledged
		}
		if i == 2 {
			<-firstLost
			client.Close()
			return real()
		}
		return real()
	}, func(ctx context.Context, api string, body []byte, next guardRequests) (*natsgo.Msg, error) {
		for subject, i := range subjects {
			if !budgetReadNames(body, subject) {
				continue
			}
			mu.Lock()
			n := attempts[subject]
			mu.Unlock()
			if i == 0 && n >= 2 || i == 1 && n >= 1 || i == 2 && n >= 2 {
				return nil, context.DeadlineExceeded
			}
		}
		return next.RequestWithContext(ctx, api, body)
	})
	for i, c := range contexts {
		catchup.StartContextRefundForTest(f.a.service, c.sid, c.ctx, charges[i], time.Now())
	}
	testwait.Until(t, "all three refunds to reach their final read", func() (map[string]int, bool) {
		mu.Lock()
		defer mu.Unlock()
		copy := make(map[string]int)
		ready := true
		for subject, i := range subjects {
			copy[subject] = attempts[subject]
			if i == 1 {
				ready = ready && attempts[subject] >= 1
			} else {
				ready = ready && attempts[subject] >= 2
			}
		}
		return copy, ready
	})
	logtest.AwaitLogged(t, f.logs, "the unknown refund's second sent nonce", `"kind":"refund_unknown"`)
	ctx, cancel := context.WithTimeout(testnats.Context(t), time.Second)
	defer cancel()
	if err := f.a.service.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stop = %v", err)
	}
	f.a.service.DiscardPendingRefunds()
	f.a.service.DiscardPendingRefunds()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, f.logs.String()) {
		if line["msg"] == "budget refund lost" {
			lines = append(lines, line)
		}
	}
	if len(lines) != 3 {
		t.Fatalf("lost refunds logged %d lines, want three: %s", len(lines), f.logs.String())
	}
	for subject, i := range subjects {
		wantSends := 1
		if i == 0 {
			wantSends = 2
		}
		seen := testwait.Until(t, "the operator's copies of actually sent refund nonces", func() ([]string, bool) {
			mu.Lock()
			defer mu.Unlock()
			copy := append([]string(nil), nonces[subject]...)
			return copy, len(copy) >= wantSends
		})
		if len(seen) != wantSends {
			t.Errorf("context %d sent %d refunds, want %d", i, len(seen), wantSends)
		}
		wantKind := "refund_dropped"
		if i == 0 {
			wantKind = "refund_unknown"
		}
		var found int
		for _, line := range lines {
			if line["ctx"] != contexts[i].ctx {
				continue
			}
			found++
			if line["kind"] != wantKind || line["sid"] != contexts[i].sid || line["charge"] != float64(charges[i]) || line["nonce"] != seen[len(seen)-1] {
				t.Errorf("context %d lost refund = %+v, want %s, charge %d, nonce %s", i, line, wantKind, charges[i], seen[len(seen)-1])
			}
		}
		if found != 1 {
			t.Errorf("context %d logged %d lost refunds", i, found)
		}
	}
	if strings.Count(f.logs.String(), `"msg":"budget refund lost"`) != 3 {
		t.Error("finalizing twice logged duplicate dropped refunds")
	}
	f.fault("refund_unknown", 1)
	f.fault("refund_dropped", 2)
}

func TestOldestOwedSkipsAnOwnMailboxCopyThatR9Withholds(t *testing.T) {
	for _, name := range []string{"before_activation", "after_activation", "visibility_unapplied"} {
		t.Run(name, func(t *testing.T) {
			clock := &fixedClock{}
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, replicaConfig{now: clock.now})
			n := must(native.ContextID(rigSession, native.NewContextAuthority(native.ProjectScopePublic, false, []string{closingListed}, "", 0)))
			cut := r.writer.ContextRecord(listenerwire.CatchupContextRecord{
				SessionID: rigSession, ContextID: n, Kind: listenerwire.CatchupContextRegistration,
				Change: newChangeID(), Scope: native.ProjectScopePublic, Projects: []string{closingListed}, Topics: []string{},
				MailboxStreamID: r.writer.MailboxIdentity(), TailSeq: r.writer.MailboxTail(), TailAt: time.Now(),
			})
			c := r.client(1, n)
			activation := r.writer.RegistrationMarker(rigSession, n, cut)
			position := native.NativePosition{MailboxStreamID: r.writer.MailboxIdentity(), RegistrationSeq: cut, RegistrationStream: r.writer.RegistrationStream()}
			if name != "before_activation" {
				position.ReadSeq, position.Activated = activation, true
			}
			r.writer.Position(rigSession, n, position)
			older := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: n, OriginSubject: contracts.AgentSubject(closingP, rigSession)})
			r.apart(older)
			newer := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: n, OriginSubject: contracts.AgentSubject(closingListed, rigSession)})
			lineP := line(closingP, native.ProjectVisibilityPrivate, 10)
			if name == "visibility_unapplied" {
				lineP = listenerwire.CatchupPassProject{Project: closingP, Outcome: listenerwire.CatchupPassFailed}
			}
			r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{lineP}})
			requireApplied(t, a, r.writer.ControlIdentity(), r.writer.LastCopy())
			at := r.storedAt(newer).Add(time.Hour)
			clock.set(at)
			c.tail()
			wantSeq := newer
			if name == "visibility_unapplied" {
				wantSeq = older
			}
			if got, want := owedAge(t, a.service), ageAt(at, r.storedAt(wantSeq)); got != want {
				t.Fatalf("oldest owed age %d, want %d for sequence %d", got, want, wantSeq)
			}
		})
	}
}

func newWithholdingCase(t *testing.T, config replicaConfig) *viewCase {
	t.Helper()
	v := newViewCase(t, config)
	v.r.writer.AuthorityRecord("acme", "site", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "site", Projects: []string{unseenProject}}}})
	v.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(unseenProject, native.ProjectVisibilityPrivate, 1)}})
	requireApplied(t, v.a, v.r.writer.ControlIdentity(), v.r.writer.LastCopy())
	return v
}

func (v *viewCase) withhold(copied catchuptest.SessionCopy) uint64 {
	v.t.Helper()
	var last uint64
	for _, payload := range []string{`{"repo":"acme/site"}`, `{"repo":"acme/site","Repo":"acme/other"}`, `{"repo":"acme/site","__proto__":{}}`} {
		copied.Data = githubEvent(v.t, copied.OriginSubject, payload)
		last = v.r.writer.SessionCopy(copied)
	}
	return last
}

func (v *viewCase) withheldCounts() [3]int64 {
	v.t.Helper()
	return [3]int64{
		githubWithheld(v.t, v.a.service, "not_in_project"),
		githubWithheld(v.t, v.a.service, "ambiguous_key"),
		githubWithheld(v.t, v.a.service, "prototype_key"),
	}
}

func (v *viewCase) requireWithholdsCounted(read string, before [3]int64) {
	v.t.Helper()
	after := v.withheldCounts()
	for i := range after {
		if after[i] <= before[i] {
			v.t.Fatalf("%s moved the withheld counts [not_in_project ambiguous_key prototype_key] from %v to %v, want each reason counted", read, before, after)
		}
	}
}

func TestATailCheckCountsNoWithheldGitHubCopy(t *testing.T) {
	clock := &fixedClock{}
	v := newWithholdingCase(t, replicaConfig{now: clock.now})
	r := v.r
	withhold := func(ctx string, contexts ...string) {
		t.Helper()
		var last uint64
		for _, subject := range []string{contracts.GithubSubject("acme", "site", "push.branch.main"), must(native.MergeStateSubject("acme", "site", "7", rigSession))} {
			last = v.withhold(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx, OriginSubject: subject, SessionContexts: contexts})
		}
		r.apart(last)
	}

	before := v.withheldCounts()
	withhold(v.x, v.x, v.n)
	afterSibling := v.own()
	v.read(0)
	v.requireWithholdsCounted("the merged read of the sibling's copies", before)

	before = v.withheldCounts()
	withhold(v.n, v.n)
	afterOwn := v.own()
	r.idle(v.n)
	id := newRequestID()
	v.c.send(own(id, afterSibling))
	answer, _ := v.c.answerOf(id)
	resultOf(t, "the own-mailbox read", id, answer)
	v.requireWithholdsCounted("the own-mailbox read", before)
	r.idle(v.n)

	for i, check := range []struct {
		name     string
		position native.NativePosition
		owed     uint64
	}{
		{"sibling mailbox before activation", native.NativePosition{}, afterSibling},
		{"own mailbox before activation", native.NativePosition{ReadSeq: afterSibling}, afterOwn},
		{"own mailbox after activation", native.NativePosition{MailboxSeq: afterSibling, ReadSeq: afterSibling, Activated: true}, afterOwn},
	} {
		check.position.MailboxStreamID, check.position.RegistrationSeq, check.position.RegistrationStream = v.identity, v.cut, r.writer.RegistrationStream()
		r.writer.Position(rigSession, v.n, check.position)
		held := v.withheldCounts()
		at := r.storedAt(check.owed).Add(time.Hour + time.Duration(i)*time.Minute)
		clock.set(at)
		v.c.tail()
		if got, want := owedAge(t, v.a.service), ageAt(at, r.storedAt(check.owed)); got != want {
			t.Errorf("%s: the oldest-owed age is %d s, want %d s, that of the first copy N may read, %d", check.name, got, want, check.owed)
		}
		if got := v.withheldCounts(); got != held {
			t.Errorf("%s: the tail check moved the withheld counts [not_in_project ambiguous_key prototype_key] from %v to %v, want no change", check.name, held, got)
		}
	}
}

func TestATailCheckCountsNoWithheldPredecessorCopy(t *testing.T) {
	const pred = "ses_catchup_withheld_pred"
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	v := newWithholdingCase(t, replicaConfig{chain: chains})
	mailbox := newContext()
	v.withhold(catchuptest.SessionCopy{SessionID: pred, ContextID: mailbox, OriginSubject: must(native.MergeStateSubject("acme", "site", "7", pred))})
	inherited := v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: mailbox})

	before := v.withheldCounts()
	answer, frames := v.c.inherit("", nil)
	requireInherited(t, answer, frames, inherited)
	v.requireWithholdsCounted("the inherited read", before)

	held := v.withheldCounts()
	if result := v.c.tail(); !bool(result.PredecessorMail) {
		t.Errorf("the tail check answered %+v, want predecessor_mail true for the copy %d after the withheld ones", result, inherited)
	}
	if got := v.withheldCounts(); got != held {
		t.Errorf("the tail check moved the withheld counts [not_in_project ambiguous_key prototype_key] from %v to %v, want no change", held, got)
	}
}
