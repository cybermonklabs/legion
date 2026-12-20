//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	got := waitFor(c.t, "the inherited answer "+request.Request, c.log, func(log []delivery) (delivery, bool) {
		for _, d := range log {
			if d.requestID == request.Request {
				return d, true
			}
		}
		return delivery{}, false
	})
	if got.err != nil {
		c.t.Fatalf("inherited answer %s: %v", got.msg.Data, got.err)
	}
	if got.inherited.RequestID != request.Request {
		c.t.Fatalf("inherited answer %s names another request", got.msg.Data)
	}
	return got.inherited, c.framesOf(request.Request, -1)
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

func (c *client) refuseCopy(seq uint64) listenerwire.CatchupDeadLetterAnswer {
	c.t.Helper()
	subject, _ := native.SessionServiceSubject("deadletter", c.sid, c.ctx)
	request := listenerwire.CatchupDeadLetterRequest{RequestID: newRequestID(), MailboxSeq: seq, Reason: "host_refused"}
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
	copyIn := func(sid, cid, origin string) uint64 {
		return r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: sid, ContextID: cid, OriginSubject: origin})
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
	read := requireInherited(t, answer, frames, sixty, oneTwenty, p2copy)
	if len(read.Covered) != 2 || read.Covered[0].Session != p2 || read.Covered[1].LastSeq != oneTwenty {
		t.Fatalf("wrong covered predecessors: %+v", read)
	}
	for _, d := range frames {
		if d.frame.MailboxSession != p1 && d.frame.MailboxSession != p2 {
			t.Fatalf("wrong mailbox: %+v", d.frame)
		}
	}
	r.idle(n)
	// The host handled 60 but not 120 before its restart; C1's own floor still excludes 80.
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: p1, LastSeq: sixty}, {Session: p2, LastSeq: p2copy}}), true)
	c.conn.Close()
	c = r.client(1, n)
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames, oneTwenty)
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
	r.idle(n)
	zero := copyIn(p0, newContext(), "")
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, end, p2, p1, p0)...)
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: p1, LastSeq: late}}), true)
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames, zero)
	r.idle(n)
	cutoff := time.Now()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, cutoff, p2, p1, p0)...)
	extended := copyIn(p1, c1, "")
	requirePredecessorMail(t, c.tailProgress(native.ProgressReport{{Session: p0, LastSeq: zero}}), false)
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, end, p2, p1, p0)...)
	requirePredecessorMail(t, c.tailProgress(nil), true)
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames, extended)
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
	r.idle(n)
	refusalSubject, _ := native.SessionServiceSubject("deadletter", c.sid, c.ctx)
	dropped, err := listenerwire.EncodeCatchup(listenerwire.CatchupDeadLetterRequest{RequestID: newRequestID(), MailboxSeq: between, Reason: "host_refused"})
	if err != nil {
		t.Fatal(err)
	}
	replyPrefix, _ := native.SessionReplyPrefix(c.sid, c.ctx)
	if err := c.conn.PublishRequest(refusalSubject, replyPrefix+"dropped-refusal", dropped); err != nil {
		t.Fatal(err)
	}
	letterSubject, _ := native.DeadLetterSubject(c.sid, c.ctx)
	first := testwait.Until(t, "the refusal whose acknowledgement is lost to become durable", func() (uint64, bool) {
		letters := r.messagesOn(letterSubject)
		if len(letters) != 1 {
			return 0, false
		}
		return letters[0].Sequence, true
	})
	answer, frames = c.inherit("", nil)
	requireInherited(t, answer, frames, between)
	r.idle(n)
	second := c.refuseCopy(between)
	if second.Result == nil || second.Result.RecordSeq != first {
		t.Fatalf("repeated refusal was not already recorded: %+v / %+v", first, second)
	}
	unseen := copyIn(p1, c1, "")
	foreign := copyIn("ses_unrelated", newContext(), "")
	for _, seq := range []uint64{unseen, foreign} {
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

func TestPredecessorProgressUsesTheGrantedKeyAcrossReplicasAndIdentities(t *testing.T) {
	sid := strings.Repeat("n", native.NativeSessionIDMaxBytes)
	pred := strings.Repeat("p", native.NativeSessionIDMaxBytes)
	r := newRig(t, rigConfig{sessions: []string{sid}})
	chains := catchuptest.NewChains()
	chains.Set(sid, chainRows(sid, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	a := r.start("a", 0, replicaConfig{chain: chains})
	pcid := newContext()
	cid, _ := r.registerContext(sid)
	c := r.clientOf(1, sid, cid)
	seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: pcid})
	answer, frames := c.inherit("", nil)
	requireInherited(t, answer, frames, seq)
	r.idleOf(sid, cid)
	subject, err := native.PredecessorProgressKeySubject(sid, cid, pred)
	if err != nil || len(subject) != 94 || !strings.HasPrefix(subject, "$KV."+native.PositionsBucket+".p.") {
		t.Fatalf("progress key %q (%d bytes): %v", subject, len(subject), err)
	}
	foundWrite := false
	for _, published := range a.subjects(t) {
		if published == subject {
			foundWrite = true
		}
	}
	if !foundWrite {
		t.Fatal("replica made no write under the rendered predecessor-progress grant")
	}
	if err := a.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.start("b", 2, replicaConfig{chain: chains})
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

func TestAFailedPredecessorProgressWriteQueuesNothingAndSendsNoFrame(t *testing.T) {
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	const pred = "ses_progress_failure"
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	r.start("a", 0, replicaConfig{chain: chains})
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
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || len(frames) > 0 {
		t.Fatalf("failed sent_through write returned %+v and %d frames", answer, len(frames))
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
	if got := r.predecessorProgress(rigSession, cid, pred); got != beforeValue {
		t.Fatalf("reapplied report changed progress: %+v", got)
	}
}

func TestAnUnboundChainReaderAnswersTailUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	logs := &predecessorLog{}
	a := r.start("unbound", 0, replicaConfig{noChain: true, logger: slog.New(logs)})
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
	if n := logs.count("no chain reader bound"); n != 1 {
		t.Fatalf("unbound log occurs %d times", n)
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
	if tail.Result == nil || tail.Result.MailboxStreamID != replaced || tail.Result.TailSeq != copied || tail.Result.RestoredThrough == nil || *tail.Result.RestoredThrough != copied || !tail.Result.PredecessorMail {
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

// Another context's refusal of an inherited copy is refused (the seventh run): N's first context
// takes a direct copy of the gone predecessor P1 through its inherited read, and another registered
// context N2 of N's session, which has run no inherited read, refuses that copy. The refusal is
// refused as a copy catch-up never sent N2, and nothing is recorded under N2.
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
		t.Errorf("N2's refusal of the copy %d sent to N's first context was answered %+v, want copy_not_found", sent, got)
	}
	subject, err := native.DeadLetterSubject(rigSession, second.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if letters := r.messagesOn(subject); len(letters) != 0 {
		t.Errorf("N2's refusal recorded %d dead letters under N2, want none", len(letters))
	}
}
