//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The frames of a catch-up request go only to the live subject derived from its request subject,
// and its answer alone to its stored reply subject: the replica publishes one frame for each copy
// on that live subject, on no other live subject, and once on the reply subject, the answer, which
// carries no frame header; another context of the session receives nothing.
func TestFramesGoOnlyToTheLiveSubjectOfTheRequest(t *testing.T) {
	r := newRig(t, rigConfig{})
	var mu sync.Mutex
	var reply string
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Answering: func(_ context.Context, request listenerwire.CatchupQueuedRequest) {
		mu.Lock()
		defer mu.Unlock()
		reply = request.ReplySubject
	}}})
	ctx := r.ownContext()
	var copies []uint64
	for range 3 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	c := r.client(1, ctx)
	other := r.client(2, newContext())
	id := newRequestID()
	c.send(own(id, 0))
	answer, at := c.answerOf(id)
	resultOf(t, "the read", id, answer)
	if frames := c.framesOf(id, -1); len(frames) != len(copies) {
		t.Errorf("the client received %d frames on its live subject, want one for each of the %d copies", len(frames), len(copies))
	}
	if header := c.log.all()[at].msg.Header; header.Get(native.HeaderFrame) != "" || header.Get(native.HeaderNatsStream) != "" {
		t.Errorf("the answer carries frame headers %v", header)
	}
	mu.Lock()
	stored := reply
	mu.Unlock()
	live := 0
	for _, subject := range a.subjects(t) {
		switch {
		case subject == c.live:
			live++
		case strings.HasPrefix(subject, native.SessionLivePrefix):
			t.Errorf("the replica published on the live subject %s, not the request's %s", subject, c.live)
		case strings.HasPrefix(subject, "_R_.") || strings.HasPrefix(subject, "_INBOX"):
			if subject != stored {
				t.Errorf("the replica published on the reply subject %s, not the request's stored %s", subject, stored)
			}
		}
	}
	if live != len(copies) {
		t.Errorf("the replica published %d times on the request's live subject, want one frame for each of the %d copies", live, len(copies))
	}
	if n := a.count(t, stored); n != 1 {
		t.Errorf("the replica published %d times on the stored reply subject %s, want the answer alone", n, stored)
	}
	if log := other.log.all(); len(log) != 0 {
		t.Errorf("another context of the session received %d messages", len(log))
	}
}

// The session account takes catch-up's frames through the stream export the contracts declare,
// listenerwire.CatchupSessionStreamExports, and through no other: on every member the store account
// exports each subject of that list as a stream and no other subject as one, and the session
// account imports each of them from the store account as a stream and imports no other stream. One
// catch-up request then reaches the session user with one frame for each copy, each on
// envoy.live.session.<sid>.<ctx>, which one of those imports carries.
func TestTheSessionTakesFramesOnlyThroughTheDeclaredStreamExport(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	ctx := r.ownContext()
	live, err := native.SessionLiveSubject(rigSession, ctx)
	if err != nil {
		t.Fatalf("the live subject: %v", err)
	}
	declared := slices.Sorted(slices.Values(listenerwire.CatchupSessionStreamExports))
	for i, server := range r.cluster.Servers {
		var exports, imports []string
		for _, export := range accountDetail(t, server, testnats.CatchupStoreAccount).Exports {
			if export.Type == jwt.Stream {
				exports = append(exports, string(export.Subject))
			}
		}
		for _, imported := range accountDetail(t, server, testnats.CatchupSessionAccount).Imports {
			if imported.Type != jwt.Stream {
				continue
			}
			if imported.Account != testnats.CatchupStoreAccount || imported.Invalid {
				t.Errorf("member %s's session account imports the stream %s from account %q (invalid %t), want it from the store account %s", r.cluster.Name(i), imported.Subject, imported.Account, imported.Invalid, testnats.CatchupStoreAccount)
			}
			imports = append(imports, string(imported.Subject))
		}
		slices.Sort(exports)
		slices.Sort(imports)
		if !slices.Equal(exports, declared) || !slices.Equal(imports, declared) {
			t.Fatalf("member %s's store account exports the streams %q and its session account imports the streams %q, want each the declared stream exports %q", r.cluster.Name(i), exports, imports, declared)
		}
	}
	if !slices.ContainsFunc(declared, func(subject string) bool { return natsserver.SubjectMatchesFilter(live, subject) }) {
		t.Fatalf("no declared stream export of %q carries the live subject %s, so no import the rig renders takes a frame to the session", declared, live)
	}
	var copies []uint64
	for range 3 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	c := r.client(1, ctx)
	id := newRequestID()
	c.send(own(id, 0))
	answer, _ := c.answerOf(id)
	resultOf(t, "the read", id, answer)
	var framed []uint64
	for _, f := range c.framesOf(id, -1) {
		if f.msg.Subject != live {
			t.Errorf("the frame of %d reached the session on %s, want its live subject %s", f.frame.Sequence, f.msg.Subject, live)
		}
		framed = append(framed, f.frame.Sequence)
	}
	if !slices.Equal(framed, copies) {
		t.Errorf("the session received frames of %v, want one for each copy %v", framed, copies)
	}
}

// accountDetail is server's own account of the account named account, as its monitoring endpoint
// answers /accountz for it.
func accountDetail(t *testing.T, server *testnats.Server, account string) *natsserver.AccountInfo {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.MonitorURL()+"/accountz?acc="+url.QueryEscape(account), nil)
	if err != nil {
		t.Fatalf("the /accountz request of %s: %v", account, err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read member %s's /accountz of %s: %v", server.Name(), account, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("member %s answered /accountz of %s with %s %q (%v)", server.Name(), account, response.Status, body, err)
	}
	var accountz natsserver.Accountz
	if err := json.Unmarshal(body, &accountz); err != nil || accountz.Account == nil {
		t.Fatalf("member %s's /accountz of %s, %q, names no account (%v)", server.Name(), account, body, err)
	}
	return accountz.Account
}

// After a restore of ENVOY_MAILBOXES, recorded by a test-written recovery record that names the
// previous identity and restored_through, a catch-up read covers restored copies whose stored
// Envoy-Mailbox-Stream-Id names the old identity and copies written after the restore. The tail
// answer names the current identity and the record's restored_through, and every frame names the
// current identity, restored copies included; each frame carries Nats-Stream ENVOY_MAILBOXES, the
// copy's mailbox subject, sequence and stored time, Envoy-Frame catchup and the request id;
// Nats-Last-Sequence chains from the request's start cursor through each previous frame; and the
// answer names the current identity and the last frame.
func TestCatchupFramesAfterARestoreNameTheCurrentIdentity(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	ctx := r.ownContext()
	mailbox, err := native.SessionMailboxSubject(rigSession, ctx)
	if err != nil {
		t.Fatalf("the mailbox: %v", err)
	}
	old := r.writer.MailboxIdentity()
	var copies []uint64
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	const restored = "restored-identity"
	r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-restore", PreviousStreamID: old, StreamID: restored, RestoredThrough: copies[1]})
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	c := r.client(1, ctx)
	if tail := c.tail(); tail.MailboxStreamID != restored || tail.RestoredThrough == nil || *tail.RestoredThrough != copies[1] {
		t.Errorf("the tail answer names the identity %q and restored_through %s, want the restored stream's %q and the recovery record's %d",
			tail.MailboxStreamID, sequenceOrNone(tail.RestoredThrough), restored, copies[1])
	}
	got := c.catchUp(0)
	if len(got.attempts) != 1 {
		t.Fatalf("the read took %d attempts, want one", len(got.attempts))
	}
	if !slices.Equal(got.handled, copies) {
		t.Errorf("the read handled %v, want the restored and later copies %v", got.handled, copies)
	}
	last := uint64(0)
	for _, f := range c.framesOf(got.attempts[0], -1) {
		frame, header := f.frame, f.msg.Header
		if frame.MailboxStreamID != restored {
			t.Errorf("the frame of %d names the identity %q (the copy was stored under %q), want the current %q", frame.Sequence, frame.MailboxStreamID, old, restored)
		}
		stamp, err := native.FormatNatsTimeStamp(r.storedAt(frame.Sequence))
		if err != nil {
			t.Fatalf("the stored time of %d: %v", frame.Sequence, err)
		}
		if header.Get(native.HeaderNatsStream) != native.MailboxStream || frame.Subject != mailbox || header.Get(native.HeaderNatsTimeStamp) != stamp ||
			frame.Kind != native.FrameKindCatchup || header.Get(native.HeaderFrame) != native.FrameKindCatchup || frame.CatchupRequestID != got.attempts[0] {
			t.Errorf("the frame of %d carries %v, want Nats-Stream %s, Nats-Subject %s, Nats-Time-Stamp %s, Envoy-Frame catchup and the request id %s", frame.Sequence, header, native.MailboxStream, mailbox, stamp, got.attempts[0])
		}
		if frame.LastSequence != last {
			t.Errorf("the frame of %d names the predecessor %d, want %d", frame.Sequence, frame.LastSequence, last)
		}
		last = frame.Sequence
	}
	if got.result.MailboxStreamID != restored || got.result.LastFrameSeq != copies[len(copies)-1] {
		t.Errorf("the answer names the identity %q and the last frame %d, want %q and %d", got.result.MailboxStreamID, got.result.LastFrameSeq, restored, copies[len(copies)-1])
	}
}

// sequenceOrNone is the sequence seq names, or "none" where it names none.
func sequenceOrNone(seq *uint64) string {
	if seq == nil {
		return "none"
	}
	return strconv.FormatUint(*seq, 10)
}

// Every frame of a catch-up read decodes with the contracts' frame decoder as a catch-up frame of
// the request: a data copy as a copy with its own digest, origin and source, fan-out's registration
// and rebuild markers as markers, and a stream_replaced gap marker as a gap, each copy with its
// stored body and each marker with none.
func TestEveryCatchupFrameDecodesWithTheContractsDecoder(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	ctx := r.ownContext()
	type stored struct {
		seq  uint64
		item string
		data []byte
	}
	var items []stored
	add := func(seq uint64, item string, data []byte) { items = append(items, stored{seq, item, data}) }
	add(r.writer.Marker(rigSession, ctx, native.MarkerRegistration, "", ""), native.ItemTypeMarker, nil)
	body := []byte(`{"copy":"first"}`)
	add(r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx, Data: body}), native.ItemTypeCopy, body)
	add(r.writer.Marker(rigSession, ctx, native.MarkerGap, native.GapKindStreamReplaced, ""), native.ItemTypeGap, nil)
	add(r.writer.Marker(rigSession, ctx, native.MarkerRebuildComplete, "", ""), native.ItemTypeMarker, nil)
	c := r.client(1, ctx)
	got := c.catchUp(0)
	frames := c.framesOf(got.attempts[len(got.attempts)-1], -1)
	if len(frames) != len(items) {
		t.Fatalf("the read sent %d frames, want one for each of the %d stored items", len(frames), len(items))
	}
	for i, f := range frames {
		want := items[i]
		frame := f.frame
		if f.err != nil || frame.Kind != native.FrameKindCatchup || frame.Mailbox != native.MailboxKindSession || frame.Sequence != want.seq || frame.Item.Type != want.item {
			t.Errorf("frame %d decodes as %+v (%v), want a catch-up frame of the session mailbox item %d of type %s", i, frame, f.err, want.seq, want.item)
		}
		if want.item == native.ItemTypeCopy && (frame.Item.Copy == nil || frame.Item.Copy.PublicationDigest == "" || frame.Item.Copy.SourceSeq == nil) {
			t.Errorf("the copy's frame carries the item %+v, want its digest and source", frame.Item)
		}
		if want.item == native.ItemTypeGap && (frame.Item.Gap == nil || frame.Item.Gap.Kind != native.GapKindStreamReplaced) {
			t.Errorf("the gap marker's frame carries the item %+v, want a stream_replaced gap", frame.Item)
		}
		if !bytes.Equal(f.msg.Data, want.data) {
			t.Errorf("the frame of %d carries the body %q, want the stored %q", want.seq, f.msg.Data, want.data)
		}
	}
}

// A read's frames chain from its start cursor: the first frame's Nats-Last-Sequence is the cursor
// the request names, each later one the previous frame's sequence, and the answer names the last
// frame's sequence; a read with nothing after its cursor sends no frame, and its answer names the
// cursor.
func TestTheAnswerNamesTheLastFramesSequence(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	ctx := r.ownContext()
	var copies []uint64
	for range 3 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	c := r.client(1, ctx)
	id := newRequestID()
	c.send(own(id, copies[0]))
	answer, at := c.answerOf(id)
	result := resultOf(t, "a read from the first copy", id, answer)
	last := copies[0]
	var seqs []uint64
	for _, f := range c.framesOf(id, at) {
		if f.frame.LastSequence != last {
			t.Errorf("the frame of %d names the predecessor %d, want %d", f.frame.Sequence, f.frame.LastSequence, last)
		}
		last = f.frame.Sequence
		seqs = append(seqs, last)
	}
	if !slices.Equal(seqs, copies[1:]) || result.LastFrameSeq != copies[2] {
		t.Errorf("the read from %d sent %v and named the last frame %d, want %v and %d", copies[0], seqs, result.LastFrameSeq, copies[1:], copies[2])
	}
	testwait.Until(t, "the first read to leave the queue", func() (uint64, bool) {
		msgs := r.requests().State.Msgs
		return msgs, msgs == 0
	})
	current := newRequestID()
	c.send(own(current, copies[2]))
	answer, _ = c.answerOf(current)
	result = resultOf(t, "a read from the last copy", current, answer)
	if frames := c.framesOf(current, -1); len(frames) != 0 || result.LastFrameSeq != copies[2] {
		t.Errorf("the read from the last copy sent %d frames and named the last frame %d, want none and its cursor %d", len(frames), result.LastFrameSeq, copies[2])
	}
}

// A merged read's frames chain from its start cursor through each frame it sent, across the
// session's mailboxes: the first frame's Nats-Last-Sequence is the read_seq the request names, each
// later one the previous frame's sequence, whichever mailbox either is in and whatever excluded copy
// lies between them, never the copy's predecessor on its own mailbox subject; each frame is a
// catch-up frame of the request under the current identity; and the answer names the last frame's
// sequence.
func TestCatchupFramesChainFromTheStartCursorOnAMergedRead(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	start := v.own()
	want := []uint64{v.own(), v.direct(v.x)}
	v.excluded()
	want = append(want, v.own(), v.direct(v.x))
	id := newRequestID()
	v.c.send(merged(id, v.identity, start))
	answer, at := v.c.answerOf(id)
	result := resultOf(t, "the merged read", id, answer)
	last := start
	var sent []uint64
	for _, f := range v.c.framesOf(id, at) {
		frame := f.frame
		if frame.Kind != native.FrameKindCatchup || frame.CatchupRequestID != id || frame.MailboxStreamID != v.identity {
			t.Errorf("the frame of %d decodes as a %s frame of request %q under %q, want a catch-up frame of %s under %q", frame.Sequence, frame.Kind, frame.CatchupRequestID, frame.MailboxStreamID, id, v.identity)
		}
		if frame.LastSequence != last {
			t.Errorf("the frame of %d (%s) names the predecessor %d, want %d, the request's previous frame or its start cursor", frame.Sequence, frame.Subject, frame.LastSequence, last)
		}
		last = frame.Sequence
		sent = append(sent, last)
	}
	if !slices.Equal(sent, want) || result.LastFrameSeq != want[len(want)-1] {
		t.Errorf("the merged read from %d sent %v and named the last frame %d, want %v and %d", start, sent, result.LastFrameSeq, want, want[len(want)-1])
	}
}

func TestAMergedReadStopsBeforeASiblingCopyOrGapTheBuilderRefuses(t *testing.T) {
	t.Parallel()
	refusedCopy := func(w *catchuptest.Writer, sid, ctx string) uint64 {
		return w.SessionCopy(catchuptest.SessionCopy{SessionID: sid, ContextID: ctx, SecondOriginSubject: contracts.AgentSubject(catchuptest.CopyProject, "ses_merged_second_origin")})
	}
	refusedGap := func(w *catchuptest.Writer, sid, ctx string) uint64 {
		return w.Marker(sid, ctx, native.MarkerGap, "never-a-gap-kind", "")
	}
	unknownItem := func(w *catchuptest.Writer, sid, ctx string) uint64 {
		return w.Marker(sid, ctx, unknownMarker, "", "")
	}
	runs := []struct {
		name, header, reason string
		store                func(w *catchuptest.Writer, sid, ctx string) uint64
	}{
		{"copy", native.HeaderOriginSubject, native.RefusalDuplicateHeader, refusedCopy},
		{"unknown_gap_kind", native.HeaderGapKind, native.RefusalInvalidHeader, refusedGap},
		{"unknown_marker_kind", "", "", unknownItem},
	}
	var sessions []string
	for _, run := range runs {
		sessions = append(sessions, "ses_merged_"+run.name)
	}
	log := &refusalLog{}
	base := newLinkRig(t, replicaConfig{logger: slog.New(log)}, sessions...)
	for i, run := range runs {
		t.Run(run.name, func(t *testing.T) {
			lr := base.on(t)
			lc := lr.scopedContext(sessions[i])
			w, sibling := lr.r.writer, newContext()
			refusedCopy(w, lc.sid, sibling)
			floor := refusedGap(w, lc.sid, sibling)
			w.Position(lc.sid, sibling, native.NativePosition{MailboxStreamID: w.MailboxIdentity(), MailboxSeq: floor})
			before := []uint64{lc.copy(nil), lr.linkCopy(lc.sid, sibling, nil)}
			item := run.store(w, lc.sid, sibling)
			after := []uint64{lr.linkCopy(lc.sid, sibling, nil), lc.copy(nil)}
			w.Position(lc.sid, lc.n, native.NativePosition{MailboxStreamID: w.MailboxIdentity(), MailboxSeq: after[1], AccountedSeq: w.MailboxTail(), AccountedAt: time.Now()})
			const series = "envoy_catchup_copies_refused_total"
			misses, refusals := mailboxMisses(t, lr.a.service), counter(t, lr.a.service, series)
			requireRefusals := func(what string, want int64) {
				t.Helper()
				requireMisses(t, what, lr.a.service, misses, linkMisses{persisting: want})
				if got := counter(t, lr.a.service, series) - refusals; got != want {
					t.Errorf("%s counted %s %d times, want %d", what, series, got, want)
				}
			}
			what := fmt.Sprintf("the merged read of the sibling's item %d, above the sibling's floor %d and below the context's own mailbox_seq %d", item, floor, after[1])
			read := lc.merged(0)
			if run.header == "" {
				result := read.delivered(t, what, slices.Concat(before, after))
				if result.LastFrameSeq != after[1] || result.TailSeq != after[1] || result.BoundEnded {
					t.Errorf("%s answered %+v, want its last frame and tail at %d", what, result, after[1])
				}
				requireRefusals(what, 0)
				return
			}
			read.refused(t, what, before)
			requireRefusals(what, 1)
			if !log.names(item, run.header, run.reason) {
				t.Errorf("%s logged no line naming %s, the sequence %d and the builder's %s refusal for %s", what, native.MailboxStream, item, run.reason, run.header)
			}
			next := fmt.Sprintf("the merged read from %d, the last frame before the sibling's item %d", before[1], item)
			lc.merged(before[1]).refused(t, next, nil)
			requireRefusals(next, 2)
		})
	}
}

func (lr *linkRig) gapMarkerWithBody(sid, ctx, kind string, body []byte) (uint64, native.FrameGap) {
	lr.t.Helper()
	mailbox, identity := must(native.SessionMailboxSubject(sid, ctx)), lr.r.writer.MailboxIdentity()
	marker := native.FanoutMarker{Kind: kind, MailboxSubject: mailbox, MailboxStreamID: identity}
	if kind == native.GapKindContextUnknown {
		marker.GapContext, marker.GapLoss = newContext(), newContext()
	} else {
		marker.GapStreamID, marker.GapFirstSeq = identity, lr.r.writer.MailboxTail()+1
	}
	header := natsgo.Header(must(native.BuildFanoutMarkerHeader(marker)).Map())
	header.Del(native.HeaderNatsExpectedLastSubjectSequence)
	header.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	ack, err := lr.r.js.PublishMsg(testnats.Context(lr.t), &natsgo.Msg{Subject: mailbox, Header: header, Data: body})
	if err != nil {
		lr.t.Fatalf("store a %s marker with a body of %d bytes on %s: %v", kind, len(body), mailbox, err)
	}
	return ack.Sequence, native.FrameGap{Kind: kind, Context: marker.GapContext, Loss: marker.GapLoss}
}

func TestAGapMarkersStoredBodyIsNeitherSentNorChargedToThePage(t *testing.T) {
	const mergedSession = "ses_merged_gap_bodies"
	base := newLinkRig(t, replicaConfig{}, mergedSession)
	requireBodies := func(t *testing.T, lr *linkRig, frames []delivery, body []byte, gaps map[uint64]native.FrameGap) {
		t.Helper()
		operator := &bus.Client{Conn: lr.r.operator}
		for _, d := range frames {
			frame := d.frame
			stored := must(operator.MessageAt(testnats.Context(t), native.MailboxStream, frame.Sequence))
			if !bytes.Equal(stored.Data, body) {
				t.Fatalf("the stored item %d holds %d body bytes, want the %d the test wrote", frame.Sequence, len(stored.Data), len(body))
			}
			if frame.Subject != stored.Subject || !frame.StoredAt().Equal(stored.Time) {
				t.Errorf("the frame of %d names %s at %s, want the stored %s at %s", frame.Sequence, frame.Subject, frame.StoredAt(), stored.Subject, stored.Time)
			}
			gap, marker := gaps[frame.Sequence]
			if !marker {
				if frame.Item.Type != native.ItemTypeCopy || !bytes.Equal(d.msg.Data, body) {
					t.Errorf("the frame of the copy %d carries the item %+v and %d body bytes, want a copy with its %d stored bytes", frame.Sequence, frame.Item, len(d.msg.Data), len(body))
				}
				continue
			}
			if frame.Item.Type != native.ItemTypeGap || frame.Item.Gap == nil || *frame.Item.Gap != gap {
				t.Errorf("the frame of the %s marker %d carries the item %+v, want the stored gap %+v", gap.Kind, frame.Sequence, frame.Item, gap)
			}
			if len(d.msg.Data) != 0 {
				t.Errorf("the frame of the %s marker %d carries %d body bytes, want none", gap.Kind, frame.Sequence, len(d.msg.Data))
			}
		}
	}
	t.Run("own_mailbox", func(t *testing.T) {
		lr := base.on(t)
		lc := lr.context(rigSession)
		body := []byte("a stored body")
		stored := func() uint64 {
			return lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: lc.sid, ContextID: lc.n, Data: body})
		}
		first := stored()
		marker, gap := lr.gapMarkerWithBody(lc.sid, lc.n, native.GapKindRetention, body)
		last := stored()
		read := lc.own(0)
		read.delivered(t, "the own-mailbox read of a gap marker with a stored body", []uint64{first, marker, last})
		requireBodies(t, lr, lc.c.framesOf(read.id, -1), body, map[uint64]native.FrameGap{marker: gap})
	})
	t.Run("merged_view", func(t *testing.T) {
		lr := base.on(t)
		lc := lr.scopedContext(mergedSession)
		sibling := newContext()
		budget := must(native.StoredReadPageBudgetBytes(lr.r.operator.MaxPayload()))
		body := bytes.Repeat([]byte("b"), int(budget*2/5))
		stored := func(ctx string) uint64 {
			return lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: lc.sid, ContextID: ctx, Data: body})
		}
		want := []uint64{stored(lc.n)}
		gaps := map[uint64]native.FrameGap{}
		for _, kind := range []string{native.GapKindRetention, native.GapKindRepositoryWithheld, native.GapKindStreamReplaced, native.GapKindContextUnknown} {
			marker, gap := lr.gapMarkerWithBody(lc.sid, sibling, kind, body)
			gaps[marker] = gap
			want = append(want, marker)
		}
		last := stored(sibling)
		want = append(want, last)
		what := fmt.Sprintf("the merged read of two copies and a sibling's four gap markers, each with a stored body of two fifths of the page's %d bytes", budget)
		read := lc.merged(0)
		result := read.delivered(t, what, want)
		if result.BoundEnded || result.LastFrameSeq != last || result.TailSeq != last {
			t.Errorf("%s answered %+v, want one page that reaches its tail %d: the two copies fit it and the markers' bodies are not sent", what, result, last)
		}
		requireBodies(t, lr, lc.c.framesOf(read.id, -1), body, gaps)
	})
}
