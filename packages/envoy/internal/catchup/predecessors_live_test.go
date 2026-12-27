//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/sjawhar/envoy/topology"
)

func (c *client) inherit(from string, progress native.ProgressReport) (listenerwire.CatchupInheritedAnswer, []delivery) {
	c.t.Helper()
	c.awaitDequeued()
	id := c.sendInherited(from, progress)
	got := waitFor(c.t, "the inherited answer "+id, c.log, func(log []delivery) (delivery, bool) {
		for _, d := range log {
			if d.requestID == id {
				return d, true
			}
		}
		return delivery{}, false
	})
	if got.err != nil {
		c.t.Fatalf("inherited answer %s: %v", got.msg.Data, got.err)
	}
	if got.inherited.RequestID != id {
		c.t.Fatalf("inherited answer %s names another request", got.msg.Data)
	}
	frames := c.framesOf(id, -1)
	c.awaitDequeued()
	return got.inherited, frames
}

// sendInherited sends the inherited read that inherit sends, and returns its request id with no
// wait for its answer.
func (c *client) sendInherited(from string, progress native.ProgressReport) string {
	c.t.Helper()
	request := native.InheritedReadRequest{Request: newRequestID(), Progress: progress, From: from}
	body, err := native.EncodeInheritedReadRequest(request)
	if err != nil {
		c.t.Fatal(err)
	}
	subject, err := native.SessionServiceSubject("inherited", c.sid, c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := c.conn.PublishRequest(subject, c.catchups+".inherited."+request.Request, body); err != nil {
		c.t.Fatal(err)
	}
	return request.Request
}

// awaitDequeued waits until the context's subject of the catch-up queue holds no request. The
// service publishes a read's answer before it acknowledges the queued request, and a context has
// one request pending at a time, so a next request stored before that acknowledgement finds the
// subject held and is answered unavailable.
func (c *client) awaitDequeued() {
	c.t.Helper()
	stream, err := c.js.Stream(testnats.Context(c.t), topology.CatchupRequestsStream)
	if err != nil {
		c.t.Fatalf("open %s: %v", topology.CatchupRequestsStream, err)
	}
	subject := topology.CatchupRequestsSubjectPrefix + c.sid + "." + c.ctx
	testwait.Until(c.t, "the context's subject "+subject+" of the queue to empty after the answer", func() (error, bool) {
		_, err := stream.GetLastMsgForSubject(testnats.Context(c.t), subject)
		return err, errors.Is(err, jetstream.ErrMsgNotFound)
	})
}

func (c *client) tailProgress(report native.ProgressReport) listenerwire.CatchupTailAnswer {
	c.t.Helper()
	subject, err := native.SessionServiceSubject("tail", c.sid, c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	progress := listenerwire.CatchupProgressReport(report)
	request := listenerwire.CatchupTailRequest{RequestID: newRequestID(), Progress: &progress}
	body, err := listenerwire.EncodeCatchup(request)
	if err != nil {
		c.t.Fatal(err)
	}
	msg, err := c.conn.RequestWithContext(testnats.Context(c.t), subject, body)
	if err != nil {
		c.t.Fatal(err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](msg.Data)
	if err != nil {
		c.t.Fatal(err)
	}
	if answer.RequestID != request.RequestID {
		c.t.Fatalf("tail answered %s for another request", msg.Data)
	}
	return answer
}

// refuseCopy refuses the copy at seq of ENVOY_MAILBOXES as the stream names itself now.
func (c *client) refuseCopy(seq uint64) listenerwire.CatchupDeadLetterAnswer {
	c.t.Helper()
	mailboxes, err := c.js.Stream(testnats.Context(c.t), native.MailboxStream)
	if err != nil {
		c.t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	subject, _ := native.SessionServiceSubject("deadletter", c.sid, c.ctx)
	request := listenerwire.CatchupDeadLetterRequest{RequestID: newRequestID(), MailboxStreamID: mailboxes.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey], MailboxSeq: seq, StoredAt: stampOf(c.t, c.js, seq), Reason: "host_refused"}
	body, err := listenerwire.EncodeCatchup(request)
	if err != nil {
		c.t.Fatal(err)
	}
	msg, err := c.conn.RequestWithContext(testnats.Context(c.t), subject, body)
	if err != nil {
		c.t.Fatal(err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterAnswer](msg.Data)
	if err != nil {
		c.t.Fatalf("dead letter answer %s: %v", msg.Data, err)
	}
	return answer
}

func requireInherited(t *testing.T, answer listenerwire.CatchupInheritedAnswer, frames []delivery, want ...uint64) native.InheritedReadAnswer {
	t.Helper()
	if answer.Result == nil {
		t.Fatalf("inherited read refused %+v", answer.Refusal)
	}
	var seqs []uint64
	last := uint64(0)
	for _, d := range frames {
		if d.err != nil {
			t.Fatal(d.err)
		}
		if d.frame.Kind != native.FrameKindCatchup || d.frame.CatchupRequestID != answer.RequestID || d.frame.LastSequence != last {
			t.Fatalf("inherited frame does not chain from %d: %+v", last, d.frame)
		}
		if d.msg.Header.Get(native.HeaderNatsTTL) != "" {
			t.Fatal("inherited frame carries TTL")
		}
		seqs = append(seqs, d.frame.Sequence)
		last = d.frame.Sequence
	}
	if !slices.Equal(seqs, want) {
		t.Fatalf("inherited read sent %v, want %v", seqs, want)
	}
	return native.InheritedReadAnswer(*answer.Result)
}

// copyMailbox is the session mailbox a copy was stored in: its session and context.
type copyMailbox struct{ session, context string }

// requireMailboxes fails t unless each of frames names, as its mailbox, the session mailbox that
// mailboxes holds for its copy's sequence.
func requireMailboxes(t *testing.T, frames []delivery, mailboxes map[uint64]copyMailbox) {
	t.Helper()
	for _, d := range frames {
		want, ok := mailboxes[d.frame.Sequence]
		if !ok || d.frame.Mailbox != native.MailboxKindSession || d.frame.MailboxSession != want.session || d.frame.MailboxContext != want.context {
			t.Fatalf("the inherited frame of %d names the %s mailbox of session %q context %q, want the session mailbox of session %q context %q",
				d.frame.Sequence, d.frame.Mailbox, d.frame.MailboxSession, d.frame.MailboxContext, want.session, want.context)
		}
	}
}

func requirePredecessorMail(t *testing.T, answer listenerwire.CatchupTailAnswer, want bool) {
	t.Helper()
	if answer.Result == nil || bool(answer.Result.PredecessorMail) != want {
		t.Fatalf("tail answered %+v, refusal %+v, want predecessor_mail %t", answer.Result, answer.Refusal, want)
	}
}

func (r *rig) predecessorProgress(sid, cid, pred string) listenerwire.CatchupPredecessorProgress {
	r.t.Helper()
	subject, err := native.PredecessorProgressKeySubject(sid, cid, pred)
	if err != nil {
		r.t.Fatal(err)
	}
	msg, err := catchup.LastBySubject(testnats.Context(r.t), r.js, "KV_"+native.PositionsBucket, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.CatchupPredecessorProgress{}
	}
	if err != nil {
		r.t.Fatal(err)
	}
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupPredecessorProgress](msg.Data)
	if err != nil {
		r.t.Fatal(err)
	}
	return value
}

// sameProgress reports whether a and b are one predecessor progress, field by field and range by
// range; a key with no value reads as the zero value.
func sameProgress(a, b listenerwire.CatchupPredecessorProgress) bool {
	return a.MailboxStreamID == b.MailboxStreamID && a.Progress == b.Progress && a.SentThrough == b.SentThrough && slices.Equal(a.Unsent, b.Unsent)
}

func chainRows(sid string, state catchup.PredecessorState, end time.Time, preds ...string) []catchup.ChainRow {
	rows := make([]catchup.ChainRow, len(preds))
	for i, pred := range preds {
		rows[i] = catchup.ChainRow{Successor: sid, Predecessor: pred, State: state, EffectiveEnd: end}
		sid = pred
	}
	return rows
}

type predecessorLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *predecessorLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *predecessorLog) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, r.Message)
	return nil
}
func (l *predecessorLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *predecessorLog) WithGroup(string) slog.Handler      { return l }
func (l *predecessorLog) count(text string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, text) {
			n++
		}
	}
	return n
}

func TestPredecessorMailSurvivesActivationRestartAndChangedChains(t *testing.T) {
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	chains.PageSize = 1
	const p1, p2, p0 = "ses_predecessor_one", "ses_predecessor_two", "ses_predecessor_zero"
	end := time.Now().Add(time.Hour)
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorLive, end, p2, p1)...)
	logs := &predecessorLog{}
	a := r.start("a", 0, replicaConfig{chain: chains, logger: slog.New(logs)})
	r.start("b", 1, replicaConfig{chain: chains, logger: slog.New(logs)})
	c1, c2, cP2 := newContext(), newContext(), newContext()
	n, cut := r.registerContext(rigSession)
	r.writer.RegistrationMarker(rigSession, n, cut)
	c := r.client(2, n)
	identity := r.writer.MailboxIdentity()
	mailboxes := map[uint64]copyMailbox{}
	copyIn := func(sid, cid, origin string) uint64 {
		seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: sid, ContextID: cid, OriginSubject: origin})
		mailboxes[seq] = copyMailbox{session: sid, context: cid}
		return seq
	}
	copyAt := func(sid, cid, origin string, at uint64) uint64 {
		for r.writer.MailboxTail()+1 < at {
			copyIn("ses_padding", c1, "")
		}
		return copyIn(sid, cid, origin)
	}
	sixty := copyAt(p1, c2, "", 60)
	eighty := copyAt(p1, c1, "", 80)
	floor := copyAt(p1, c1, alphaTopic, 100)
	r.writer.Position(p1, c1, native.NativePosition{MailboxStreamID: identity, MailboxSeq: floor, RegistrationSeq: 1})
	r.writer.Position(p1, c2, native.NativePosition{MailboxStreamID: identity, RegistrationSeq: 1})
	oneTwenty := copyAt(p1, c1, "", 120)
	copyIn(p1, c2, contracts.AgentSubject("OTHER", p1))
	copyIn(p1, c2, alphaTopic)
	p2below := copyIn(p2, cP2, "")
	p2floor := copyIn(p2, cP2, alphaTopic)
	r.writer.Position(p2, cP2, native.NativePosition{MailboxStreamID: identity, MailboxSeq: p2floor, RegistrationSeq: 1})
	p2copy := copyIn(p2, cP2, "")
	copyIn(p2, cP2, contracts.AgentSubject("OTHER", p2))
	copyIn(p2, cP2, alphaTopic)
	requirePredecessorMail(t, c.tailProgress(nil), false)
	answer, frames := c.inherit("", nil)
	requireInherited(t, answer, frames)
	r.idle(n)
	if v := r.predecessorProgress(rigSession, n, p1); v.SentThrough != 0 || v.Progress != 0 {
		t.Fatalf("live predecessor progress moved: %+v", v)
	}
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorUnresponsive, end, p2, p1)...)
	requirePredecessorMail(t, c.tailProgress(nil), true)
	answer, frames = c.inherit("", nil)
	for _, d := range frames {
		if d.frame.Sequence == p2below {
			t.Fatalf("the inherited read sent %d, below the floor %d of P2's context", p2below, p2floor)
		}
	}
	read := requireInherited(t, answer, frames, sixty, oneTwenty, p2copy)
	requireMailboxes(t, frames, mailboxes)
	if want := []native.PredecessorSeq{{Session: p2, LastSeq: p2copy}, {Session: p1, LastSeq: oneTwenty}}; !slices.Equal(read.Covered, want) {
		t.Fatalf("the inherited read covered %+v, want %+v", read.Covered, want)
	}
	r.idle(n)
	// The host handled 60 but not 120 before its restart; C1's own floor still excludes 80.
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: p1, LastSeq: sixty}, {Session: p2, LastSeq: p2copy}}), true)
	c.conn.Close()
	c = r.client(1, n)
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames, oneTwenty)
	requireMailboxes(t, frames, mailboxes)
	for _, d := range frames {
		if d.frame.Sequence == eighty {
			t.Fatal("copy below C1's floor returned after restart")
		}
	}
	r.idle(n)
	// The report and selection made while P1 was unresponsive cannot move while it is live.
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorLive, end, p2, p1)...)
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: p1, LastSeq: oneTwenty}}), false)
	if got := r.predecessorProgress(rigSession, n, p1).Progress; got != sixty {
		t.Fatalf("live progress = %d, want %d", got, sixty)
	}
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorUnresponsive, end, p2, p1)...)
	late := copyIn(p1, c1, "")
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: p1, LastSeq: oneTwenty}}), true)
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames, late)
	requireMailboxes(t, frames, mailboxes)
	r.idle(n)
	zero := copyIn(p0, newContext(), "")
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, end, p2, p1, p0)...)
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: p1, LastSeq: late}}), true)
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames, zero)
	requireMailboxes(t, frames, mailboxes)
	r.idle(n)
	cutoff := time.Now()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, cutoff, p2, p1, p0)...)
	extended := copyIn(p1, c1, "")
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: p0, LastSeq: zero}}), false)
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, end, p2, p1, p0)...)
	requirePredecessorMail(t, c.tailProgress(nil), true)
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames, extended)
	requireMailboxes(t, frames, mailboxes)
	r.idle(n)
	if err := a.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.start("restarted", 0, replicaConfig{chain: chains, logger: slog.New(logs)})
	over := extended + 1000
	between := copyIn(p1, c1, "")
	for range 2 {
		requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: p1, LastSeq: over}}), true)
	}
	if got := r.predecessorProgress(rigSession, n, p1); got.Progress != extended || got.SentThrough != extended {
		t.Fatalf("over-report stored %+v, want %d", got, extended)
	}
	if n := logs.count("capped at the last sequence"); n != 1 {
		t.Fatalf("cap logged %d times, want once", n)
	}
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames, between)
	requireMailboxes(t, frames, mailboxes)
	r.idle(n)
	refusalSubject, _ := native.SessionServiceSubject("deadletter", c.sid, c.ctx)
	dropped, err := listenerwire.EncodeCatchup(listenerwire.CatchupDeadLetterRequest{RequestID: newRequestID(), MailboxStreamID: identity, MailboxSeq: between, StoredAt: r.storedAt(between), Reason: "host_refused"})
	if err != nil {
		t.Fatal(err)
	}
	replyPrefix, _ := native.SessionReplyPrefix(c.sid, c.ctx)
	// The host drops this answer; the test reads it to see the refusal acknowledged.
	droppedReply := replyPrefix + "dropped-refusal"
	droppedAnswers, err := c.conn.SubscribeSync(droppedReply)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := c.conn.PublishRequest(refusalSubject, droppedReply, dropped); err != nil {
		t.Fatal(err)
	}
	droppedMsg, err := droppedAnswers.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatalf("the answer to the refusal of %d: %v", between, err)
	}
	if err := droppedAnswers.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	acknowledged, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterAnswer](droppedMsg.Data)
	if err != nil || acknowledged.Result == nil {
		t.Fatalf("N's refusal of P1's direct copy %d was answered %s (%v), want it recorded", between, droppedMsg.Data, err)
	}
	letterSubject, _ := native.DeadLetterSubject(c.sid, c.ctx)
	first := testwait.Until(t, "the refusal whose acknowledgement is lost to become durable", func() (uint64, bool) {
		letters := r.messagesOn(letterSubject)
		if len(letters) != 1 {
			return 0, false
		}
		return letters[0].Sequence, true
	})
	if acknowledged.Result.RecordSeq != first {
		t.Fatalf("the refusal of %d was answered with the record at %d, want the record at %d", between, acknowledged.Result.RecordSeq, first)
	}
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames, between)
	requireMailboxes(t, frames, mailboxes)
	r.idle(n)
	second := c.refuseCopy(between)
	if second.Result == nil || second.Result.RecordSeq != first {
		t.Fatalf("repeated refusal was not already recorded: %+v / %+v", first, second)
	}
	unseen := copyIn(p1, c1, "")
	foreign := copyIn("ses_unrelated", newContext(), "")
	unsendable := copyIn(p1, c1, alphaTopic)
	for _, seq := range []uint64{unseen, unsendable, foreign} {
		got := c.refuseCopy(seq)
		if got.Refusal == nil || got.Refusal.Code != listenerwire.CatchupRefusalCopyNotFound {
			t.Fatalf("unsent/foreign %d accepted: %+v", seq, got)
		}
	}
	answer, frames = c.inherit("ses_unrelated", nil)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalBadRequest || len(frames) != 0 {
		t.Fatalf("foreign mailbox inherited: %+v, %d frames", answer, len(frames))
	}
	r.idle(n)
	subject, _ := native.DeadLetterSubject(rigSession, n)
	letters := r.messagesOn(subject)
	if len(letters) != 1 {
		t.Fatalf("%d dead-letter records, want one", len(letters))
	}
	letter, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](letters[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	mailbox, _ := native.SessionMailboxSubject(p1, c1)
	if letter.RecipientSessionID != rigSession || letter.RecipientContextID != n || letter.MailboxSubject != mailbox || letter.MailboxSeq != between || letter.MailboxStreamID != identity {
		t.Fatalf("wrong inherited refusal identity: %+v", letter)
	}
	p1key, _ := native.NativePositionKeySubject(p1, c1)
	p1position, err := catchup.LastBySubject(testnats.Context(t), r.js, "KV_"+native.PositionsBucket, p1key)
	if err != nil {
		t.Fatal(err)
	}
	position, err := native.DecodeNativePosition(p1position.Data)
	if err != nil || position.MailboxSeq != floor {
		t.Fatalf("predecessor position moved: %+v (%v)", position, err)
	}
	nkey, _ := native.NativePositionKeySubject(rigSession, n)
	if _, err := catchup.LastBySubject(testnats.Context(t), r.js, "KV_"+native.PositionsBucket, nkey); !errors.Is(err, bus.ErrNoMessage) {
		t.Fatalf("refusal wrote N's position: %v", err)
	}
}

func TestInheritedReadsPageLongChainsAndRestartTheWholeWalk(t *testing.T) {
	const limit = 4096
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Name() == bus.Stream {
			store.Stream.MaxMsgSize = limit
		}
	}})
	chains := catchuptest.NewChains()
	chains.PageSize = 5
	budget, err := native.StoredReadPageBudgetBytes(limit)
	if err != nil {
		t.Fatal(err)
	}
	var preds []string
	var entries []native.PredecessorSeq
	for i := 0; ; i++ {
		pred := fmt.Sprintf("p%04d", i) + strings.Repeat("s", native.NativeSessionIDMaxBytes-5)
		preds = append(preds, pred)
		entries = append(entries, native.PredecessorSeq{Session: pred, LastSeq: uint64(i + 1)})
		whole, err := native.EncodeInheritedReadAnswer(native.InheritedReadAnswer{Request: newRequestID(), Covered: entries})
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(whole)) > budget {
			break
		}
	}
	if budget >= r.operator.MaxPayload() {
		t.Fatalf("test answer budget %d does not fit max_payload %d", budget, r.operator.MaxPayload())
	}
	end := time.Now().Add(time.Hour)
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, end, preds...)...)
	extra := "extra" + strings.Repeat("x", native.NativeSessionIDMaxBytes-5)
	all := append([]string{preds[0], extra}, preds[1:]...)
	var once sync.Once
	chains.BeforePage = func(_ context.Context, _ string, continuation string) {
		if continuation != "" {
			once.Do(func() { chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, end, all...)...) })
		}
	}
	r.start("a", 0, replicaConfig{chain: chains, env: []string{catchup.PageBytesSetting + "=1048576"}})
	cid, _ := r.registerContext(rigSession)
	c := r.client(1, cid)
	want := map[uint64]bool{}
	for _, sid := range all {
		seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: sid, ContextID: newContext()})
		want[seq] = true
	}
	var report native.ProgressReport
	from := ""
	pages := 0
	for {
		answer, frames := c.inherit(from, report)
		if answer.Result == nil {
			t.Fatalf("page refused: %+v", answer.Refusal)
		}
		raw, err := native.EncodeInheritedReadAnswer(native.InheritedReadAnswer(*answer.Result))
		if err != nil || int64(len(raw)) > budget {
			t.Fatalf("page of %d bytes past %d (%v)", len(raw), budget, err)
		}
		var seqs []uint64
		for _, d := range frames {
			if !want[d.frame.Sequence] {
				t.Fatalf("repeated/unexpected copy %d", d.frame.Sequence)
			}
			delete(want, d.frame.Sequence)
			seqs = append(seqs, d.frame.Sequence)
		}
		read := requireInherited(t, answer, frames, seqs...)
		report = nil
		for _, entry := range read.Covered {
			if entry.LastSeq > 0 {
				report = append(report, entry)
			}
		}
		pages++
		r.idle(cid)
		if read.Next == "" {
			break
		}
		from = read.Next
	}
	if pages < 2 || len(want) != 0 {
		t.Fatalf("chain covered in %d pages, %d copies missed", pages, len(want))
	}
}

// A refused item on a predecessor whose row the inherited answer's byte budget leaves out is
// outside the read's page and is passed with no count: the long chain's last predecessor holds,
// after its copy, a marker of a kind no build knows. Each read whose answer covers only rows before
// it answers its page, names the predecessor to go on from and counts no mailbox miss; the read
// whose answer covers that row sends its copies and answers unavailable, counting mailbox persisting
// once. Across the reads every predecessor's copy is sent once.
func TestARefusedItemOnARowPastTheInheritedAnswersBudgetIsPassedWithNoCount(t *testing.T) {
	r, preds := longChainRig(t, "r")
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), preds...)...)
	a := r.start("a", 0, replicaConfig{chain: chains, env: []string{catchup.PageBytesSetting + "=1048576"}})
	cid, _ := r.registerContext(rigSession)
	c := r.client(1, cid)
	mailbox := newContext()
	want := map[uint64]bool{}
	for _, sid := range preds {
		want[r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: sid, ContextID: mailbox})] = true
	}
	last := preds[len(preds)-1]
	refused := r.writer.Marker(last, mailbox, unknownMarker, "", "")
	before := mailboxMisses(t, a.service)
	pages, answer := inheritedPagesUntilRefused(t, r, c, cid, want)
	what := fmt.Sprintf("the inherited reads of the long chain whose last predecessor %s holds the refused item at %d", last, refused)
	if pages < 2 {
		t.Errorf("%s were answered %s at the first read, whose answer covers no row of the item, want its page", what, encoded(answer))
	}
	if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil {
		t.Errorf("%s ended with %s at read %d, want unavailable with its retry interval", what, encoded(answer), pages)
	}
	requireMisses(t, what, a.service, before, linkMisses{persisting: 1})
	if len(want) != 0 {
		t.Errorf("%s sent no frame of %d of the predecessors' copies", what, len(want))
	}
}

// An undecided copy on a predecessor whose row the inherited answer's byte budget leaves out is
// outside the read's page and does not end it: the long chain's last predecessor holds, after its
// copy, a merge-state copy whose project's pass line names no visibility. Each read whose answer
// covers only rows before it answers its page and names the predecessor to go on from, logging no
// wait; the read whose answer covers that row sends its copies, answers unavailable and logs the
// wait once. Across the reads every predecessor's copy but the undecided one is sent once.
func TestAnUndecidedCopyOnARowPastTheInheritedAnswersBudgetDoesNotEndTheRead(t *testing.T) {
	r, preds := longChainRig(t, "w")
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), preds...)...)
	logs := &predecessorLog{}
	r.start("a", 0, replicaConfig{chain: chains, env: []string{catchup.PageBytesSetting + "=1048576"}, logger: slog.New(logs)})
	n := r.publicContext(rigSession, closingListed)
	c := r.client(1, n)
	mailbox := newContext()
	want := map[uint64]bool{}
	for _, pred := range preds {
		want[r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: mailbox, OriginSubject: must(native.NoticeSubject("_", pred)), Data: []byte("lane body")})] = true
	}
	last := preds[len(preds)-1]
	subject := must(native.MergeStateSubject("acme", "wonly", "9", last))
	undecided := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: last, ContextID: mailbox, OriginSubject: subject, Data: repositoryEvent(t, subject, "acme/wonly")})
	r.writer.AuthorityRecord("acme", "wonly", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "wonly", Projects: []string{"PROJW"}}}})
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		line(closingListed, native.ProjectVisibilityPublic, 1),
		{Project: "PROJW", Outcome: listenerwire.CatchupPassFailed},
	}})
	pages, answer := inheritedPagesUntilRefused(t, r, c, n, want)
	what := fmt.Sprintf("the inherited reads of the long chain whose last predecessor %s holds the undecided copy %d", last, undecided)
	if pages < 2 {
		t.Errorf("%s were answered %s at the first read, whose answer covers no row of the copy, want its page", what, encoded(answer))
	}
	if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil {
		t.Errorf("%s ended with %s at read %d, want unavailable with its retry interval", what, encoded(answer), pages)
	}
	if got := logs.count("catch-up waits before an undecided copy"); got != 1 {
		t.Errorf("%s logged the wait before the undecided copy %d times, want once, by the read that covers its row", what, got)
	}
	if len(want) != 0 {
		t.Errorf("%s sent no frame of %d of the predecessors' copies", what, len(want))
	}
}

func longChainRig(t *testing.T, prefix string) (*rig, []string) {
	t.Helper()
	const limit = 4096
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Name() == bus.Stream {
			store.Stream.MaxMsgSize = limit
		}
	}})
	budget, err := native.StoredReadPageBudgetBytes(limit)
	if err != nil {
		t.Fatal(err)
	}
	var preds []string
	var entries []native.PredecessorSeq
	for i := 0; ; i++ {
		pred := prefix + fmt.Sprintf("%04d", i) + strings.Repeat("s", native.NativeSessionIDMaxBytes-len(prefix)-4)
		preds = append(preds, pred)
		entries = append(entries, native.PredecessorSeq{Session: pred, LastSeq: uint64(i + 1)})
		whole, err := native.EncodeInheritedReadAnswer(native.InheritedReadAnswer{Request: newRequestID(), Covered: entries})
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(whole)) > budget {
			return r, preds
		}
	}
}

func inheritedPagesUntilRefused(t *testing.T, r *rig, c *client, cid string, want map[uint64]bool) (int, listenerwire.CatchupInheritedAnswer) {
	t.Helper()
	var report native.ProgressReport
	from := ""
	for pages := 1; ; pages++ {
		answer, frames := c.inherit(from, report)
		var seqs []uint64
		for _, d := range frames {
			if !want[d.frame.Sequence] {
				t.Fatalf("the inherited read %d sent the repeated or unexpected copy %d", pages, d.frame.Sequence)
			}
			delete(want, d.frame.Sequence)
			seqs = append(seqs, d.frame.Sequence)
		}
		if answer.Result == nil {
			return pages, answer
		}
		read := requireInherited(t, answer, frames, seqs...)
		if read.Next == "" {
			t.Fatalf("the inherited read %d, from %q, covered every predecessor and answered its page", pages, from)
		}
		report = nil
		for _, entry := range read.Covered {
			if entry.LastSeq > 0 {
				report = append(report, entry)
			}
		}
		from = read.Next
		r.idle(cid)
	}
}

// An inherited read orders a copy that a re-read heals among the copies it selected before it
// chooses its page: predecessor P's mailbox A holds copy X and then copy Z naming X, and its mailbox
// B holds copy Y between them, each with a body of three fifths of the page. With X passed over
// once, the read meets Y and then Z, whose re-read heals X below Y. The page holds one copy, so the
// read sends X, answers X as P's last sequence and counts mailbox healed once; the next read sends
// Y, and the one after it Z.
func TestAnInheritedReadSendsACopyAReReadHealsBelowAnotherMailboxsCopyFirst(t *testing.T) {
	const successor, predecessor = "ses_heal_page_successor", "ses_heal_page_predecessor"
	chains := catchuptest.NewChains()
	lr := newLinkRig(t, replicaConfig{chain: chains}, successor)
	chains.Set(successor, chainRows(successor, catchup.PredecessorGone, time.Now().Add(time.Hour), predecessor)...)
	lc := lr.scopedContext(successor)
	budget, err := native.StoredReadPageBudgetBytes(lr.r.operator.MaxPayload())
	if err != nil {
		t.Fatalf("the page budget of the servers' max_payload: %v", err)
	}
	body := []byte(strings.Repeat("b", int(budget*3/5)))
	x, y := newContext(), newContext()
	healed := lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: predecessor, ContextID: x, Data: body})
	other := lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: predecessor, ContextID: y, Data: body})
	naming := lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: predecessor, ContextID: x, Data: body, Predecessor: lr.r.named(healed)})
	passed := skipMailboxRecord(t, lr.r, lr.a, healed, passedOnce)
	before := mailboxMisses(t, lr.a.service)
	answer, frames := lc.c.inherit("", nil)
	read := requireInherited(t, answer, frames, healed)
	if got := coveredThrough(read, predecessor); got != healed {
		t.Errorf("the inherited read answered %d as %s's last sequence, want %d, the healed copy it sent", got, predecessor, healed)
	}
	requirePassed(t, passed, false)
	requireMisses(t, "the inherited read that healed a copy below another mailbox's", lr.a.service, before, linkMisses{healed: 1})
	for _, want := range []uint64{other, naming} {
		lr.r.idleOf(lc.sid, lc.n)
		answer, frames = lc.c.inherit("", native.ProgressReport{{Session: predecessor, LastSeq: coveredThrough(read, predecessor)}})
		read = requireInherited(t, answer, frames, want)
	}
}

// An inherited read takes the copies a re-read recovers into its page whole before its byte budget
// cuts it: predecessor P's mailbox A holds copies at a1, a2 and a3, each naming the one before, and
// its mailbox B copies at b1 and b2 between a2 and a3, each with a body of two fifths of the page.
// With a1 and a2 passed over once, the read meets b1 and b2, then a3, whose re-read recovers a1 and
// a2. The page holds two copies, so the read sends a1 and a2 and answers a2 as P's last sequence;
// the next read sends b1 and b2, and the one after it a3: no copy is passed over.
func TestAnInheritedReadKeepsEachRecoveredCopyBelowItsByteLimit(t *testing.T) {
	const successor, predecessor = "ses_heal_limit_successor", "ses_heal_limit_predecessor"
	chains := catchuptest.NewChains()
	lr := newLinkRig(t, replicaConfig{chain: chains}, successor)
	chains.Set(successor, chainRows(successor, catchup.PredecessorGone, time.Now().Add(time.Hour), predecessor)...)
	lc := lr.scopedContext(successor)
	budget, err := native.StoredReadPageBudgetBytes(lr.r.operator.MaxPayload())
	if err != nil {
		t.Fatalf("the page budget of the servers' max_payload: %v", err)
	}
	body := []byte(strings.Repeat("b", int(budget*2/5)))
	mailboxA, mailboxB := newContext(), newContext()
	stored := func(mailbox string, named *native.MailboxPredecessor) uint64 {
		return lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: predecessor, ContextID: mailbox, Data: body, Predecessor: named})
	}
	a1 := stored(mailboxA, nil)
	a2 := stored(mailboxA, lr.r.named(a1))
	b1 := stored(mailboxB, nil)
	b2 := stored(mailboxB, lr.r.named(b1))
	a3 := stored(mailboxA, lr.r.named(a2))
	operator := &bus.Client{Conn: lr.r.operator}
	var mu sync.Mutex
	passed := map[uint64]bool{}
	passOnce := func(seq uint64) bool {
		mu.Lock()
		defer mu.Unlock()
		if (seq != a1 && seq != a2) || passed[seq] {
			return false
		}
		passed[seq] = true
		return true
	}
	t.Cleanup(catchup.AnswerStoreReadsForTest(lr.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		for err == nil && read.Stream == native.MailboxStream && read.Subject != "" && passOnce(msg.Sequence) {
			msg, err = operator.NextBySubject(testnats.Context(t), native.MailboxStream, read.Subject, msg.Sequence+1)
		}
		return msg, err
	}))
	answer, frames := lc.c.inherit("", nil)
	read := requireInherited(t, answer, frames, a1, a2)
	if got := coveredThrough(read, predecessor); got != a2 {
		t.Errorf("the inherited read answered %d as %s's last sequence, want %d, the last recovered copy it sent", got, predecessor, a2)
	}
	for _, want := range [][]uint64{{b1, b2}, {a3}} {
		lr.r.idleOf(lc.sid, lc.n)
		answer, frames = lc.c.inherit("", native.ProgressReport{{Session: predecessor, LastSeq: coveredThrough(read, predecessor)}})
		read = requireInherited(t, answer, frames, want...)
	}
}

// A stop found while an inherited read selects one predecessor's copies holds every later copy of
// the read, another predecessor's too: the first predecessor's mailbox holds copies at early and
// late, and the second's a marker of a kind no build knows between them. The read sends early
// alone, answers unavailable, and raises the first predecessor's sent bound to early, never to late.
func TestAStopOnOnePredecessorHoldsTheLaterCopiesOfAnother(t *testing.T) {
	const first, second = "ses_stop_first", "ses_stop_second"
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), first, second)...)
	r.start("a", 0, replicaConfig{chain: chains})
	cid, _ := r.registerContext(rigSession)
	c := r.client(1, cid)
	mailbox := newContext()
	early := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: first, ContextID: mailbox})
	r.writer.Marker(second, mailbox, unknownMarker, "", "")
	late := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: first, ContextID: mailbox})
	answer, frames := c.inherit("", nil)
	var sent []uint64
	for _, d := range frames {
		sent = append(sent, d.frame.Sequence)
	}
	if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || !slices.Equal(sent, []uint64{early}) {
		t.Fatalf("the inherited read sent %v and answered %s, want %d alone, held before %d, and unavailable", sent, encoded(answer), early, late)
	}
	r.idleOf(rigSession, cid)
	if got := r.predecessorProgress(rigSession, cid, first); got.SentThrough != early {
		t.Errorf("%s's sent bound is %d after the read, want %d, never the later copy %d", first, got.SentThrough, early, late)
	}
}

// A predecessor's progress is written under the granted 94-byte key, on the replica's pinned
// connection, which ends rather than reconnects, so each write rests on a read of its key made on
// the same connection: an inherited read's raise of the sent bound and the progress an inherited
// request reports both go there, and none on the reconnecting storage connection. The progress
// survives a restart, and a mailbox identity change starts it again.
func TestPredecessorProgressUsesTheGrantedKeyAcrossReplicasAndIdentities(t *testing.T) {
	sid := strings.Repeat("n", native.NativeSessionIDMaxBytes)
	pred := strings.Repeat("p", native.NativeSessionIDMaxBytes)
	r := newRig(t, rigConfig{sessions: []string{sid}})
	chains := catchuptest.NewChains()
	chains.Set(sid, chainRows(sid, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	// A progress write the rendered grant refuses is attempted again until the read bound D ends
	// the run, five minutes by default.
	shortBound := []string{catchup.ReadBoundSetting + "=5s"}
	a := r.start("a", 0, replicaConfig{chain: chains, env: shortBound})
	pcid := newContext()
	cid, _ := r.registerContext(sid)
	c := r.clientOf(1, sid, cid)
	seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: pcid})
	answer, frames := c.inherit("", nil)
	requireInherited(t, answer, frames, seq)
	r.idleOf(sid, cid)
	answer, frames = c.inherit("", native.ProgressReport{{Session: pred, LastSeq: seq}})
	requireInherited(t, answer, frames)
	subject, err := native.PredecessorProgressKeySubject(sid, cid, pred)
	if err != nil || len(subject) != 94 || !strings.HasPrefix(subject, "$KV."+native.PositionsBucket+".p.") {
		t.Fatalf("progress key %q (%d bytes): %v", subject, len(subject), err)
	}
	positions := func(subjects []string) []string {
		var written []string
		for _, published := range subjects {
			if strings.HasPrefix(published, "$KV."+native.PositionsBucket+".") {
				written = append(written, published)
			}
		}
		return written
	}
	written := positions(a.pinnedSubjects(t))
	if len(written) < 2 || slices.ContainsFunc(written, func(published string) bool { return published != subject }) {
		t.Fatalf("the replica wrote the predecessor progress on its pinned connection on %q, want the raise and the report written only on %s, the 94-byte key under the rendered predecessor-progress grant", written, subject)
	}
	if stored := positions(a.subjects(t)); len(stored) != 0 {
		t.Fatalf("the replica wrote the predecessor progress on %q through its reconnecting storage connection, want every write on its pinned connection", stored)
	}
	r.idleOf(sid, cid)
	if err := a.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.start("b", 2, replicaConfig{chain: chains, env: shortBound})
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: pred, LastSeq: seq + 1000}}), false)
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: pred, LastSeq: 1}}), false)
	if got := r.predecessorProgress(sid, cid, pred); got.Progress != seq || got.SentThrough != seq {
		t.Fatalf("progress did not survive restart: %+v", got)
	}
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames)
	r.idleOf(sid, cid)
	old := r.predecessorProgress(sid, cid, pred)
	r.writer.SetMailboxIdentity("restored-mailbox-for-predecessors")
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: pred, LastSeq: seq}}), true)
	if got := r.predecessorProgress(sid, cid, pred); got.MailboxStreamID == old.MailboxStreamID || got.Progress != 0 || got.SentThrough != 0 {
		t.Fatalf("a tail raised sent_through under another identity: %+v", got)
	}
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames, seq)
	r.idleOf(sid, cid)
	if got := r.predecessorProgress(sid, cid, pred); got.MailboxStreamID == old.MailboxStreamID || got.Progress != 0 || got.SentThrough != seq {
		t.Fatalf("identity reset progress: %+v", got)
	}
}

func TestAnUnavailableChainPageServesNoPartialTailOrInheritedRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	chains.PageSize = 1
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), "ses_first", "ses_second")...)
	chains.FailPage(rigSession, 1, errors.New("chain temporarily unavailable"))
	r.start("a", 0, replicaConfig{chain: chains})
	cid, _ := r.registerContext(rigSession)
	c := r.client(1, cid)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_first", ContextID: newContext()})
	tail := c.tailProgress(nil)
	if tail.Refusal == nil || tail.Refusal.Code != listenerwire.CatchupRefusalUnavailable || tail.Refusal.RetryAfterMs == nil {
		t.Fatalf("partial tail answered %+v", tail)
	}
	answer, frames := c.inherit("", nil)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil || len(frames) > 0 {
		t.Fatalf("partial inherited result %+v, %d frames", answer, len(frames))
	}
}

func TestAFailedPredecessorSentBoundRetriesFramesAndAReportFailureQueuesNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	const pred = "ses_progress_failure"
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	a := r.start("a", 0, replicaConfig{chain: chains})
	cid, _ := r.registerContext(rigSession)
	c := r.client(1, cid)
	seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: newContext()})
	stream, err := r.js.Stream(testnats.Context(t), "KV_"+native.PositionsBucket)
	if err != nil {
		t.Fatal(err)
	}
	cfg := stream.CachedInfo().Config
	original := cfg
	cfg.MaxMsgSize = 1
	if _, err = r.js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatal(err)
	}
	answer, frames := c.inherit("", nil)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || len(frames) != 1 || frames[0].frame.Sequence != seq {
		t.Fatalf("failed sent_through write returned %+v and %d frames, want unavailable after the copy", answer, len(frames))
	}
	if progress := r.predecessorProgress(rigSession, cid, pred); progress.SentThrough != 0 {
		t.Fatalf("failed raise advanced sent bound: %+v", progress)
	}
	r.idle(cid)
	if _, err = r.js.UpdateStream(testnats.Context(t), original); err != nil {
		t.Fatal(err)
	}
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames, seq)
	r.idle(cid)
	cfg = original
	cfg.MaxMsgSize = 1
	if _, err = r.js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatal(err)
	}
	before := r.requests().State.LastSeq
	answer, frames = c.inherit("", native.ProgressReport{{Session: pred, LastSeq: seq}})
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || len(frames) > 0 || r.requests().State.LastSeq != before {
		t.Fatalf("failed progress report queued a read: %+v, %d frames", answer, len(frames))
	}
	if _, err = r.js.UpdateStream(testnats.Context(t), original); err != nil {
		t.Fatal(err)
	}
	answer, frames = c.inherit("", native.ProgressReport{{Session: pred, LastSeq: seq}})
	requireInherited(t, answer, frames)
	r.idle(cid)
	beforeValue := r.predecessorProgress(rigSession, cid, pred)
	answer, frames = c.inherit("", native.ProgressReport{{Session: pred, LastSeq: seq}})
	requireInherited(t, answer, frames)
	if got := r.predecessorProgress(rigSession, cid, pred); !sameProgress(got, beforeValue) {
		t.Fatalf("reapplied report changed progress: %+v", got)
	}
	pinned := must(catchup.PinnedForTest(a.service))
	subject := must(native.PredecessorProgressKeySubject(rigSession, cid, pred))
	stored := progressKey(t, r, rigSession, cid, pred)
	before = r.requests().State.LastSeq
	var unanswered atomic.Int64
	restore := pinned.AnswerStoresForTest(func(write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if write.Subject == subject {
			unanswered.Add(1)
			return bus.StoredAck{}, bus.ErrUnacknowledged
		}
		return real()
	})
	t.Cleanup(restore)
	answer, frames = c.inherit("", native.ProgressReport{{Session: pred, LastSeq: seq + 1}})
	restore()
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || len(frames) != 0 || r.requests().State.LastSeq != before || unanswered.Load() != 1 {
		t.Fatalf("unacknowledged unchanged report answered %+v with %d frames, queue %d -> %d, writes %d; want unavailable without queueing after one write", answer, len(frames), before, r.requests().State.LastSeq, unanswered.Load())
	}
	after := progressKey(t, r, rigSession, cid, pred)
	if !bytes.Equal(stored.Data, after.Data) || stored.Sequence != after.Sequence {
		t.Fatalf("uncommitted report changed progress: revision %d -> %d, bytesEqual=%t", stored.Sequence, after.Sequence, bytes.Equal(stored.Data, after.Data))
	}
	unanswered.Store(0)
	restoreLost := pinned.AnswerStoresForTest(func(write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		ack, err := real()
		if write.Subject == subject && err == nil {
			unanswered.Add(1)
			return ack, bus.ErrUnacknowledged
		}
		return ack, err
	})
	t.Cleanup(restoreLost)
	answer, frames = c.inherit("", native.ProgressReport{{Session: pred, LastSeq: seq + 1}})
	restoreLost()
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || len(frames) != 0 || r.requests().State.LastSeq != before || unanswered.Load() != 1 {
		t.Fatalf("lost acknowledgement of the same-byte proof answered %+v with %d frames and %d writes; want unavailable without queueing", answer, len(frames), unanswered.Load())
	}
	after = progressKey(t, r, rigSession, cid, pred)
	if !bytes.Equal(stored.Data, after.Data) || after.Sequence <= stored.Sequence {
		t.Fatalf("the lost acknowledgement schedule stored revision %d -> %d, bytesEqual=%t; want an actual identical-byte write", stored.Sequence, after.Sequence, bytes.Equal(stored.Data, after.Data))
	}
	stored = after
	answer, frames = c.inherit("", native.ProgressReport{{Session: pred, LastSeq: seq + 1}})
	requireInherited(t, answer, frames)
	after = progressKey(t, r, rigSession, cid, pred)
	if !bytes.Equal(stored.Data, after.Data) || after.Sequence <= stored.Sequence {
		t.Fatalf("acknowledged unchanged report left revision %d -> %d, bytesEqual=%t; want a checked revision with unchanged bytes", stored.Sequence, after.Sequence, bytes.Equal(stored.Data, after.Data))
	}
}

func TestAnOvertakenPredecessorProgressWriteReadsTheKeyAgainAndLowersNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	const pred = "ses_progress_race"
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	logs := &predecessorLog{}
	a := r.start("a", 0, replicaConfig{chain: chains, logger: slog.New(logs)})
	cid, _ := r.registerContext(rigSession)
	c := r.client(1, cid)
	identity := r.writer.MailboxIdentity()
	pcid := newContext()
	first := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: pcid})
	second := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: pcid})
	key, err := native.PredecessorProgressKey(rigSession, cid, pred)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.PredecessorProgressKeySubject(rigSession, cid, pred)
	if err != nil {
		t.Fatal(err)
	}
	positions, err := r.js.KeyValue(testnats.Context(t), native.PositionsBucket)
	if err != nil {
		t.Fatal(err)
	}
	encodeProgress := func(v listenerwire.CatchupPredecessorProgress) []byte {
		t.Helper()
		raw, err := listenerwire.EncodeCatchup(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	requireStored := func(race string, want listenerwire.CatchupPredecessorProgress, writes int) {
		t.Helper()
		if got := r.predecessorProgress(rigSession, cid, pred); !sameProgress(got, want) {
			t.Fatalf("after the %s race the progress key holds %+v, want %+v", race, got, want)
		}
		if n := a.count(t, subject); n != writes {
			t.Fatalf("after the %s race the replica has written the progress key %d times, want %d: each race's write the other writer refused, and one after it read the key again", race, n, writes)
		}
	}

	type inheritedRead struct {
		answer listenerwire.CatchupInheritedAnswer
		frames []delivery
	}
	created := a.pinned.Withhold(subject, "")
	defer created.Release()
	read := make(chan inheritedRead, 1)
	go func() {
		answer, frames := c.inherit("", nil)
		read <- inheritedRead{answer, frames}
	}()
	testwait.Receive(t, "the replica's create of the progress key", created.Held())
	if _, err := positions.Create(testnats.Context(t), key, encodeProgress(listenerwire.CatchupPredecessorProgress{MailboxStreamID: identity, Progress: first, SentThrough: first})); err != nil {
		t.Fatalf("create the progress key as another writer: %v", err)
	}
	older := progressKey(t, r, rigSession, cid, pred)
	created.Release()
	got := testwait.Receive(t, "the inherited read", read)
	requireInherited(t, got.answer, got.frames, first, second)
	r.idle(cid)
	requireStored("create", listenerwire.CatchupPredecessorProgress{MailboxStreamID: identity, Progress: first, SentThrough: second}, 2)

	third := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: pcid})
	updated := a.pinned.Withhold(subject, "")
	defer updated.Release()
	tail := make(chan listenerwire.CatchupTailAnswer, 1)
	go func() { tail <- c.tailProgress(native.ProgressReport{{Session: pred, LastSeq: second}}) }()
	testwait.Receive(t, "the replica's update of the progress key", updated.Held())
	entry, err := positions.Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("read the progress key as another writer: %v", err)
	}
	if _, err := positions.Update(testnats.Context(t), key, encodeProgress(listenerwire.CatchupPredecessorProgress{MailboxStreamID: identity, Progress: first, SentThrough: third}), entry.Revision()); err != nil {
		t.Fatalf("update the progress key as another writer: %v", err)
	}
	updated.Release()
	requirePredecessorMail(t, testwait.Receive(t, "the tail check", tail), true)
	requireStored("update", listenerwire.CatchupPredecessorProgress{MailboxStreamID: identity, Progress: second, SentThrough: third}, 4)
	var stale atomic.Bool
	stale.Store(true)
	t.Cleanup(must(catchup.PinnedForTest(a.service)).AnswerStreamReadsForTest(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Subject == subject && stale.CompareAndSwap(true, false) {
			return older, nil
		}
		return leader()
	}))
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: pred, LastSeq: third}}), false)
	if stale.Load() {
		t.Fatal("the progress report did not read the older capped record")
	}
	requireStored("unchanged stale cap", listenerwire.CatchupPredecessorProgress{MailboxStreamID: identity, Progress: third, SentThrough: third}, 6)
	if got := c.refuseCopy(third); got.Refusal == nil || got.Refusal.Code != listenerwire.CatchupRefusalCopyNotFound {
		t.Fatalf("the stale-capped report left the handled copy refusable: %+v", got)
	}
	if n := logs.count("progress report capped"); n != 0 {
		t.Fatalf("a stale cap that did not advance progress logged %d capped advances, want none", n)
	}
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: pred, LastSeq: third + 1}}), false)
	if n := logs.count("progress report capped"); n != 0 {
		t.Fatalf("an unchanged capped report logged %d capped advances, want none", n)
	}
	revision := progressKey(t, r, rigSession, cid, pred).Sequence
	if _, err := positions.Update(testnats.Context(t), key, encodeProgress(listenerwire.CatchupPredecessorProgress{MailboxStreamID: identity, Progress: second, SentThrough: third}), revision); err != nil {
		t.Fatal(err)
	}
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: pred, LastSeq: third + 1}}), false)
	if n := logs.count("progress report capped"); n != 1 {
		t.Fatalf("a capped advance logged %d warnings, want one", n)
	}
}

func TestAnUnboundChainReaderAnswersTailUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	logs := &predecessorLog{}
	a := r.start("unbound", 0, replicaConfig{noChain: true, logger: slog.New(logs)})
	if n := logs.count("no chain reader bound"); n != 1 {
		t.Fatalf("after its start and before any request the unbound replica logged that no chain reader is bound %d times, want once", n)
	}
	cid, _ := r.registerContext(rigSession)
	c := r.client(1, cid)
	for range 2 {
		tail := c.tailProgress(nil)
		if tail.Refusal == nil || tail.Refusal.Code != listenerwire.CatchupRefusalUnavailable || tail.Refusal.RetryAfterMs == nil {
			t.Fatalf("unbound tail answered %+v", tail)
		}
		answer, frames := c.inherit("", nil)
		if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || len(frames) > 0 {
			t.Fatalf("unbound inherited answered %+v with %d frames", answer, len(frames))
		}
		r.idle(cid)
	}
	retired := r.contextOf(1, rigSession, 2)
	retired.registered(alphaTopic)
	retired.retired()
	for _, contextID := range []string{contextIDOf(t, rigSession, 1), retired.ctx} {
		client := r.client(1, contextID)
		before := r.requests().State.LastSeq
		tail := client.tailProgress(nil)
		if tail.Refusal == nil || tail.Refusal.Code != listenerwire.CatchupRefusalUnavailable || tail.Refusal.RetryAfterMs == nil {
			t.Fatalf("an unbound context without a live registration answered %+v, want unavailable", tail)
		}
		answer, frames := client.inherit("", nil)
		if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil || len(frames) != 0 || r.requests().State.LastSeq != before {
			t.Fatalf("an unbound empty-report inherited read answered %+v with %d frames, queue %d -> %d; want unavailable before queueing", answer, len(frames), before, r.requests().State.LastSeq)
		}
		queued := listenerwire.CatchupQueuedRequest{
			SessionID: rigSession, ContextID: contextID,
			Inherited: &listenerwire.CatchupInheritedRequest{Request: newRequestID(), Progress: native.ProgressReport{}},
		}
		if err := catchup.InheritedRunForTest(testnats.Context(t), a.service, queued); err == nil || !strings.Contains(err.Error(), "no chain reader") {
			t.Fatalf("the queued unbound read decided scope before its chain: %v", err)
		}
	}
	if n := logs.count("no chain reader bound"); n != 1 {
		t.Fatalf("after its requests the unbound replica has logged that no chain reader is bound %d times, want still once", n)
	}
	if got := a.service.Health(); got.Status != listenerwire.HealthHealthy {
		t.Fatalf("unbound reader changed health: %+v", got)
	}
	for _, path := range []string{"/healthz", "/readyz"} {
		response := httptest.NewRecorder()
		a.service.Handler().ServeHTTP(response, httptest.NewRequest("GET", path, nil))
		if response.Code != 200 {
			t.Fatalf("unbound %s: %d %s", path, response.Code, response.Body.String())
		}
	}
}

func TestTailReportsOnlyTheCurrentMailboxRestoresBoundary(t *testing.T) {
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	a := r.start("a", 0, replicaConfig{chain: chains})
	cid, _ := r.registerContext(rigSession)
	c := r.client(1, cid)
	if tail := c.tailProgress(nil); tail.Result == nil || tail.Result.RestoredThrough != nil {
		t.Fatalf("unrestored tail: %+v", tail)
	}
	old := r.writer.MailboxIdentity()
	seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	stream, err := r.js.Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	cfg := stream.CachedInfo().Config
	identity := "mailbox-restored-for-tail"
	raw, err := listenerwire.EncodeCatchup(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-restore", PreviousStreamID: old, StreamID: identity, RestoredThrough: seq})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = string(raw)
	cfg.Metadata[bus.StreamIDMetadataKey] = identity
	if _, err = r.js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatal(err)
	}
	tail := c.tailProgress(nil)
	if tail.Result == nil || tail.Result.MailboxStreamID != identity || tail.Result.RestoredThrough == nil || *tail.Result.RestoredThrough != seq {
		t.Fatalf("restored tail: %+v", tail)
	}
	cfg.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = strings.Replace(string(raw), fmt.Sprintf(`"restored_through":%d`, seq), fmt.Sprintf(`"restored_through":%d`, seq+1), 1)
	if _, err = r.js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatal(err)
	}
	if tail = c.tailProgress(nil); tail.Refusal == nil || tail.Refusal.Code != listenerwire.CatchupRefusalUnavailable {
		t.Fatalf("boundary above tail accepted: %+v", tail)
	}
	cfg.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = "{"
	if _, err = r.js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatal(err)
	}
	if tail = c.tailProgress(nil); tail.Refusal == nil || tail.Refusal.Code != listenerwire.CatchupRefusalUnavailable || tail.Refusal.RetryAfterMs == nil {
		t.Fatalf("malformed recovery metadata answered success: %+v", tail)
	}
	zero, err := listenerwire.EncodeCatchup(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-zero-restore", PreviousStreamID: old, StreamID: identity})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = string(zero)
	if _, err = r.js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatal(err)
	}
	if tail = c.tailProgress(nil); tail.Result == nil || tail.Result.RestoredThrough == nil || *tail.Result.RestoredThrough != 0 {
		t.Fatalf("zero restore boundary omitted: %+v", tail)
	}
	const pred = "ses_tail_changes_identity"
	pcid := newContext()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	copied := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: pcid})
	floorSubject, err := native.NativePositionKeySubject(pred, pcid)
	if err != nil {
		t.Fatal(err)
	}
	blocked := a.pinned.Withhold("$JS.API.STREAM.MSG.GET.KV_"+native.PositionsBucket, floorSubject)
	defer blocked.Release()
	got := make(chan listenerwire.CatchupTailAnswer, 1)
	go func() { got <- c.tailProgress(nil) }()
	testwait.Receive(t, "the predecessor floor lookup after the tail capture", blocked.Held())
	const replaced = "mailbox-restored-during-tail"
	recovery, err := listenerwire.EncodeCatchup(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-racing-restore", PreviousStreamID: identity, StreamID: replaced, RestoredThrough: copied})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+replaced] = string(recovery)
	cfg.Metadata[bus.StreamIDMetadataKey] = replaced
	if _, err = r.js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatal(err)
	}
	blocked.Release()
	tail = testwait.Receive(t, "the tail to retry under the new recovery identity", got)
	if tail.Result == nil || tail.Result.MailboxStreamID != replaced || tail.Result.TailSeq != seq || tail.Result.RestoredThrough == nil || *tail.Result.RestoredThrough != copied || !tail.Result.PredecessorMail {
		t.Fatalf("tail used facts from different mailbox identities: %+v", tail)
	}
}

func TestInheritedAgentInputsReachOnlyTheSuccessorsPermanentRefusalIntake(t *testing.T) {
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	const pred = "ses_inherited_agent_input"
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	r.start("a", 0, replicaConfig{chain: chains})
	cid, _ := r.registerContext(rigSession)
	c := r.client(1, cid)
	pcid := newContext()
	direct := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: pcid})
	want := []uint64{direct}
	for _, kind := range []string{native.AgentInputInstruction, native.AgentInputControl} {
		origin, err := native.AgentInputSubject("infra", pred, kind)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: pcid, OriginSubject: origin}))
	}
	unrelated, err := native.AgentInputSubject("infra", "ses_unrelated_input", native.AgentInputInstruction)
	if err != nil {
		t.Fatal(err)
	}
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: pcid, OriginSubject: unrelated})
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: pcid, OriginSubject: alphaTopic})
	requirePredecessorMail(t, c.tailProgress(nil), true)
	answer, frames := c.inherit("", nil)
	requireInherited(t, answer, frames, want...)
	r.idle(cid)
	for _, seq := range want[1:] {
		first := c.refuseCopy(seq)
		second := c.refuseCopy(seq)
		if first.Result == nil || second.Result == nil || first.Result.RecordSeq != second.Result.RecordSeq {
			t.Fatalf("inherited family refusal was not durable and idempotent: %+v; %+v", first, second)
		}
	}
	subject, _ := native.DeadLetterSubject(rigSession, cid)
	letters := r.messagesOn(subject)
	if len(letters) != 2 {
		t.Fatalf("inherited instruction/control refusals stored %d records, want two", len(letters))
	}
	mailbox, _ := native.SessionMailboxSubject(pred, pcid)
	for i, msg := range letters {
		record, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](msg.Data)
		if err != nil || record.RecipientSessionID != rigSession || record.RecipientContextID != cid || record.MailboxSubject != mailbox || record.MailboxSeq != want[i+1] || record.MailboxStreamID != r.writer.MailboxIdentity() {
			t.Fatalf("wrong inherited family refusal record: %+v (%v)", record, err)
		}
	}
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: pred, LastSeq: want[len(want)-1]}}), false)
}

// A public scope inherits only the predecessor copies its visibility permits (the sixth run): N's
// context has a public scope that lists A, and the gone predecessor P1's mailbox holds direct copies
// of A, of public project C, of private project D and of project E. The fresh newest pass record
// names C public, D private and no visibility for E. N's inherited read sends the A and C copies,
// and neither the D copy nor the E copy.
func TestAPublicScopeInheritsOnlyThePredecessorCopiesItsVisibilityPermits(t *testing.T) {
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	const p1 = "ses_predecessor_one"
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), p1)...)
	r.start("a", 0, replicaConfig{chain: chains})
	n := r.contextClient(1, rigSession, native.ProjectScopePublic, visibilityListed).ctx
	r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID:       rigSession,
		ContextID:       n,
		Kind:            listenerwire.CatchupContextRegistration,
		Change:          newChangeID(),
		Scope:           native.ProjectScopePublic,
		Projects:        []string{visibilityListed},
		Topics:          []string{},
		MailboxStreamID: r.writer.MailboxIdentity(),
		TailSeq:         r.writer.MailboxTail(),
		TailAt:          time.Now(),
	})
	pcid := newContext()
	direct := func(project string) uint64 {
		return r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: p1, ContextID: pcid, OriginSubject: contracts.AgentSubject(project, p1)})
	}
	listed := direct(visibilityListed)
	public := direct(visibilityFresh)
	direct(visibilityPrivate)
	direct(visibilityUnread)
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		{Project: visibilityFresh, Outcome: listenerwire.CatchupPassSucceeded, Visibility: native.ProjectVisibilityPublic},
		{Project: visibilityPrivate, Outcome: listenerwire.CatchupPassSucceeded, Visibility: native.ProjectVisibilityPrivate},
		{Project: visibilityUnread, Outcome: listenerwire.CatchupPassSucceeded},
	}})
	c := r.client(1, n)
	answer, frames := c.inherit("", nil)
	requireInherited(t, answer, frames, listed, public)
}

// Another context's refusal of an inherited copy is not recorded (the seventh run): N's first
// context takes a direct copy of the gone predecessor P1 through its inherited read, and another
// registered context N2 of N's session, which has run no inherited read, refuses that copy.
// Catch-up never sent N2 the copy, so the refusal is answered copy_not_found, and nothing is recorded
// under N2.
func TestAnotherContextsRefusalOfAnInheritedCopyIsRefused(t *testing.T) {
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	const p1 = "ses_predecessor_one"
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), p1)...)
	r.start("a", 0, replicaConfig{chain: chains})
	n, _ := r.registerContext(rigSession)
	second := r.contextOf(1, rigSession, 1)
	second.registered()
	sent := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: p1, ContextID: newContext()})
	c := r.client(1, n)
	answer, frames := c.inherit("", nil)
	requireInherited(t, answer, frames, sent)
	r.idle(n)
	if got := r.client(1, second.ctx).refuseCopy(sent); got.Refusal == nil || got.Refusal.Code != listenerwire.CatchupRefusalCopyNotFound {
		t.Errorf("N2's refusal of the copy %d sent to N's first context was answered %+v, %+v, want copy_not_found", sent, got.Result, got.Refusal)
	}
	subject, err := native.DeadLetterSubject(rigSession, second.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if letters := r.messagesOn(subject); len(letters) != 0 {
		t.Errorf("N2's refusal recorded %d dead letters under N2, want none", len(letters))
	}
}

func TestAPredecessorsLanesAreInheritedAsDirectMail(t *testing.T) {
	for _, pred := range []string{"ses_lane_predecessor", "ci", "stream", "pr"} {
		t.Run(pred, func(t *testing.T) {
			chains := catchuptest.NewChains()
			chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
			r := newRig(t, rigConfig{})
			r.start("a", 0, replicaConfig{chain: chains})
			n := r.publicContext(rigSession, closingListed)
			c := r.client(1, n)
			x := r.publicContext(pred, closingP)
			r.writer.AuthorityRecord("acme", "a.b.c", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{
				{Owner: "acme", Repo: "a.b.c", Projects: []string{closingListed}},
				{Owner: "acme", Repo: "a.b_c", Projects: []string{closingP}},
			}})
			r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
				line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPrivate, 1),
			}})
			put := func(subject, repo string) uint64 {
				data := []byte("lane body")
				if repo != "" {
					data = repositoryEvent(t, subject, repo)
				}
				return r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: x, OriginSubject: subject, Data: data})
			}
			below := put(must(native.NoticeSubject(closingListed, pred)), "")
			r.writer.Position(pred, x, native.NativePosition{MailboxStreamID: r.writer.MailboxIdentity(), MailboxSeq: below})
			var want []uint64
			for _, project := range []string{closingListed, "_"} {
				want = append(want, put(must(native.NoticeSubject(project, pred)), ""))
			}
			want = append(want, put(must(native.BrokerWakeSubject(pred)), ""))
			for _, project := range []string{closingListed, "_"} {
				want = append(want, put(must(native.DispatchAgentSubject(project, pred)), ""))
			}
			subject := must(native.MergeStateSubject("acme", "a.b.c", "7", pred))
			want = append(want, put(subject, "acme/a.b.c"))
			put(subject, "acme/a.b_c")
			put(subject, "acme/a_b_c")
			put(must(native.NoticeSubject(closingP, pred)), "")
			put(must(native.DispatchAgentSubject(closingP, pred)), "")
			put(must(native.DispatchAgentSubject(closingListed, "ses_other")), "")
			for _, foreign := range []string{must(native.NoticeSubject(closingListed, "ses_other")), must(native.BrokerWakeSubject("ses_other")), must(native.MergeStateSubject("acme", "a.b.c", "7", "ses_other"))} {
				put(foreign, "acme/a.b.c")
			}
			put("notifications.team.PROJA."+pred, "")
			requirePredecessorMail(t, c.tailProgress(nil), true)
			answer, frames := c.inherit("", nil)
			requireInherited(t, answer, frames, want...)
		})
	}
	for _, row := range []struct {
		name              string
		gapBefore, marker bool
	}{
		{name: "gap_before_wait", gapBefore: true},
		{name: "no_gap_before_wait"},
		{name: "marker_after_wait", marker: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			chains := catchuptest.NewChains()
			const pred = "ses_gap_wait"
			chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
			ahead := func(_ context.Context, _ string, status bus.StreamStatus) (bus.StreamStatus, error) {
				status.ServerTime = time.Now().Add(80 * time.Hour)
				return status, nil
			}
			run := catchuptest.NewRunClock()
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, replicaConfig{chain: chains, hooks: catchup.Hooks{EvidenceStatus: ahead, WaitClock: run}})
			n := r.publicContext(rigSession, closingListed)
			c := r.client(1, n)
			x := newContext()
			var predecessor *native.MailboxPredecessor
			if row.gapBefore {
				missing := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: x})
				predecessor = r.named(missing)
				claimDelete(r, native.MailboxStream, missing)
			}
			subject := must(native.MergeStateSubject("acme", "wonly", "9", pred))
			seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: x, OriginSubject: subject, Data: repositoryEvent(t, subject, "acme/wonly"), Predecessor: predecessor})
			want := []uint64{seq}
			if row.marker {
				want = append(want, r.writer.ContextUnknownMarker(pred, x, newContext(), newContext()))
			}
			r.writer.AuthorityRecord("acme", "wonly", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "wonly", Projects: []string{"PROJW"}}}})
			r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{{Project: "PROJW", Outcome: listenerwire.CatchupPassFailed}}})
			requireApplied(t, a, r.writer.ControlIdentity(), r.writer.LastCopy())
			for retry := range 2 {
				requirePredecessorMail(t, c.tailProgress(nil), true)
				answer, frames := c.inherit("", nil)
				if answer.Result != nil || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil || len(frames) != 0 {
					t.Fatalf("undecided predecessor copy sent %d frames and answered %+v, want unavailable before the copy and any later marker", len(frames), answer)
				}
				requireWaitGauge(t, a, "inherited", "no_line", int64(retry*30))
				if retry == 0 {
					run.Step(t, 30*time.Second)
				}
			}
			if progress := r.predecessorProgress(rigSession, n, pred); progress.Progress >= seq || progress.SentThrough >= seq {
				t.Fatalf("undecided predecessor copy advanced progress: %+v", progress)
			}
			if letters := r.messagesOn(must(native.DeadLetterSubject(rigSession, n))); len(letters) != 0 {
				t.Fatalf("undecided predecessor copy stored %d dead letters", len(letters))
			}
			r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line("PROJW", native.ProjectVisibilityPublic, 10)}})
			requireApplied(t, a, r.writer.ControlIdentity(), r.writer.LastCopy())
			requirePredecessorMail(t, c.tailProgress(nil), true)
			answer, frames := c.inherit("", nil)
			requireInherited(t, answer, frames, want...)
			if got := frames[0].frame.GapBefore; row.gapBefore && (got == nil || got.Kind != native.GapKindRetention) || !row.gapBefore && got != nil {
				t.Fatalf("decided merge-state copy has retention gap %+v, want present=%t", got, row.gapBefore)
			}
			requireNoWaitGauge(t, a, "inherited", "no_line")
			if !row.gapBefore && !row.marker {
				r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line("PROJW", native.ProjectVisibilityPrivate, 11)}})
				requireApplied(t, a, r.writer.ControlIdentity(), r.writer.LastCopy())
				requirePredecessorMail(t, c.tailProgress(nil), false)
			}
		})
	}
	t.Run("unknown_gap_kind_first", func(t *testing.T) {
		chains := catchuptest.NewChains()
		const pred = "ses_unknown_gap_first"
		chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
		r := newRig(t, rigConfig{})
		r.start("a", 0, replicaConfig{chain: chains})
		c := r.client(1, r.publicContext(rigSession, closingListed))
		r.writer.Marker(pred, newContext(), native.MarkerGap, unknownMarker, "")
		requirePredecessorMail(t, c.tailProgress(nil), true)
		answer, frames := c.inherit("", nil)
		if answer.Result != nil || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || len(frames) != 0 {
			t.Fatalf("a predecessor's first record of an unknown gap kind sent %d frames and answered %+v, want none and unavailable", len(frames), answer)
		}
	})
}
