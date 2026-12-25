//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAFirstWatermarkKeepsADisplacedOwnRegistrationBeforeImage(t *testing.T) {
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
	var armed atomic.Bool
	held, resume := make(chan struct{}, 1), make(chan struct{})
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	d := startDispatchCase(t, r, replicaConfig{hooks: catchup.Hooks{HeadsListed: heldEnumeration(&armed, held, resume)}})
	c := r.contextOf(1, rigSession, 0)
	confirmedRegistration(t, d.a, c)
	ageOutThrough(t, r, r.streamInfo(bus.Stream).State.LastSeq)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx})
	request := c.registerRequest(betaTopic)
	armed.Store(true)
	pending := askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, request))
	testwait.Receive(t, "the changed registration's first-watermark enumeration", held)
	captured := r.writer.Head(c.sid, c.ctx).Value.Registration.Watermark
	removal := removal(c.sid, newChangeID(), betaTopic)
	answer := d.remove(removal)
	if answer.Result == nil || answer.Result.Contexts != 1 {
		t.Fatalf("the interposed Dispatch removal answered %+v, want one changed context", answer)
	}
	if head := r.writer.Head(c.sid, c.ctx); head.Value.Change.Kind != listenerwire.CatchupChangeUnfollow || head.Value.Change.ID == request.Change {
		t.Fatalf("the interposed removal left %+v, want a later unfollow", head)
	}
	close(resume)
	got := testwait.Receive(t, "the displaced registration's first answer", pending)
	if got.err != nil || got.answer.Result == nil {
		t.Fatalf("the displaced registration answered %+v, %v", got.answer, got.err)
	}
	for _, result := range []listenerwire.CatchupRegisterResult{*got.answer.Result, admitted(t, "the displaced registration's retry", c.registerWith(retryOf(request)))} {
		if result.AccountedSeq != 0 || !result.AccountedAt.IsZero() {
			t.Errorf("the displaced registration answered %d at %s, want zero with no time", result.AccountedSeq, result.AccountedAt)
		}
		if result.MailboxStreamID != captured.MailboxStreamID || result.Commit.Watermark.Seq != captured.Seq || !result.Commit.Watermark.At.Equal(captured.At) {
			t.Errorf("the displaced registration changed its captured triple: %+v under %s, want %+v", result.Commit.Watermark, result.MailboxStreamID, captured)
		}
	}
	tail := registeredTail(t, "the displaced registration's heartbeat", c.tailCheck()).Registration
	if tail.AccountedSeq != 0 || !tail.AccountedAt.IsZero() || tail.Watermark.MailboxStreamID != captured.MailboxStreamID ||
		tail.Watermark.Seq != captured.Seq || !tail.Watermark.At.Equal(captured.At) {
		t.Errorf("the displaced registration's heartbeat answered %+v, want zero with no time and the original capture %+v", tail, captured)
	}
}

func TestAFirstWatermarkStaysRegisteredAfterItsSourceExpiresAndMailboxesRestore(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx})
	first, _ := confirmedRegistration(t, a, c)
	c.followed(betaTopic)
	r.writer.Position(c.sid, c.ctx, native.NativePosition{MailboxStreamID: first.MailboxStreamID, AccountedSeq: first.AccountedSeq, AccountedAt: first.AccountedAt})
	ageOutThrough(t, r, r.streamInfo(bus.Stream).State.LastSeq)
	syncNow(t, r)
	awaitSourcedSync(t, r)
	r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "watermark-expired-source", PreviousStreamID: first.MailboxStreamID,
		StreamID: "watermark-restored-mailboxes", RestoredThrough: r.writer.MailboxTail(),
	})
	r.writer.Position(c.sid, c.ctx, native.NativePosition{MailboxStreamID: "watermark-restored-mailboxes", AccountedSeq: r.writer.MailboxTail(), AccountedAt: time.Now().UTC()})
	for range 2 {
		tail := registeredTail(t, "the heartbeat after the own source expired and mailboxes restored", c.tailCheck())
		result := tail.Registration
		if result.AccountedSeq != 0 || !result.AccountedAt.IsZero() {
			t.Errorf("the expired own source answered %d at %s, want zero with no time", result.AccountedSeq, result.AccountedAt)
		}
		if tail.MailboxStreamID != "watermark-restored-mailboxes" || result.Watermark.MailboxStreamID != first.MailboxStreamID ||
			result.Seq != first.Commit.RegistrationSeq || result.Stream != first.Commit.RegistrationStream ||
			result.Watermark.Seq != first.Commit.Watermark.Seq || !result.Watermark.At.Equal(first.Commit.Watermark.At) {
			t.Errorf("the heartbeat changed its registration capture or lost the current mailbox identity: %+v", tail)
		}
	}
}

func TestAFirstWatermarkUsesAnAmbiguousOlderSiblingsCurrentPosition(t *testing.T) {
	for _, usable := range []bool{true, false} {
		name := "fresh_position"
		if !usable {
			name = "missing_position"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, replicaConfig{})
			e, b := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
			confirmedRegistration(t, a, e)
			r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: e.sid, ContextID: e.ctx})
			positionSeq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: e.sid, ContextID: e.ctx})
			ePosition := native.NativePosition{MailboxStreamID: r.writer.MailboxIdentity(), AccountedSeq: positionSeq, AccountedAt: time.Now().UTC()}
			if usable {
				r.writer.Position(e.sid, e.ctx, ePosition)
			}
			ownCopy := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: b.sid, ContextID: b.ctx})
			first, request := confirmedRegistration(t, a, b)
			r.writer.Position(b.sid, b.ctx, native.NativePosition{MailboxStreamID: first.MailboxStreamID, AccountedSeq: first.Commit.Watermark.Seq, AccountedAt: first.Commit.Watermark.At})
			ageOutThrough(t, r, r.streamInfo(bus.Stream).State.LastSeq)
			e.registered(betaTopic)
			wantSeq, wantAt := uint64(0), time.Time{}
			if usable {
				wantSeq, wantAt = positionSeq, first.Commit.Watermark.At
				r.writer.Position(e.sid, e.ctx, native.NativePosition{MailboxStreamID: first.MailboxStreamID, AccountedSeq: wantSeq, AccountedAt: time.Now().UTC()})
			}
			result := admitted(t, "B's retry beside the ambiguous older sibling", b.registerWith(retryOf(request)))
			if result.AccountedSeq != wantSeq || !result.AccountedAt.Equal(wantAt) || !sameCommit(result.Commit, first.Commit) {
				t.Errorf("B answered %d at %s with %+v, want %d at %s and its original commit %+v", result.AccountedSeq, result.AccountedAt, result.Commit, wantSeq, wantAt, first.Commit)
			}
			tail := registeredTail(t, "B's heartbeat beside the ambiguous older sibling", b.tailCheck()).Registration
			if tail.AccountedSeq != wantSeq || !tail.AccountedAt.Equal(wantAt) {
				t.Errorf("B's heartbeat answered %d at %s, want %d at %s", tail.AccountedSeq, tail.AccountedAt, wantSeq, wantAt)
			}
			if usable {
				row := watermarkRow{t: t, r: r, sid: b.sid}
				row.adopt(b, result)
				result, frames := row.firstRead(b)
				retentionRow{t: t, r: r}.noGap("B's first read with E's fresh position", result, frames)
				if !slices.Equal(sequences(frames), []uint64{positionSeq - 1, positionSeq, ownCopy}) {
					t.Errorf("B's first read sent %v, want the retained sibling and own copies %v", sequences(frames), []uint64{positionSeq - 1, positionSeq, ownCopy})
				}
			}
		})
	}
}

func TestAFirstWatermarkExcludesANewSiblingBeforeSourceAndAfterALaterChange(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	b, e := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: b.sid, ContextID: b.ctx})
	first, request := confirmedRegistration(t, a, b)
	r.writer.Position(b.sid, b.ctx, native.NativePosition{MailboxStreamID: first.MailboxStreamID, AccountedSeq: first.AccountedSeq, AccountedAt: first.AccountedAt})
	r.writer.Position(e.sid, e.ctx, native.NativePosition{MailboxStreamID: first.MailboxStreamID, AccountedSeq: 0, AccountedAt: first.AccountedAt.Add(-time.Hour)})
	eRequest := e.registerRequest()
	challenge := challenged(t, "the genuinely new sibling", e.registerWith(eRequest))
	eRequest = acknowledging(eRequest, challenge.Challenge)
	parts, err := listenerwire.EncodeCatchupAuthorityParts(e.sid, e.scope, false, e.projects)
	if err != nil {
		t.Fatal(err)
	}
	for i, part := range parts {
		key, err := native.ContextAuthorityKey(e.sid, e.ctx, uint64(i))
		if err != nil {
			t.Fatal(err)
		}
		r.writer.WriteKey(key, part, 0)
	}
	pauseHeadSource(t, r, 1)
	creation := r.writer.WriteHead(e.sid, e.ctx, listenerwire.CatchupContextCreation{Create: true}, 0)
	identity := listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}
	value := listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
		Registration: listenerwire.CatchupHeadRegistration{ID: eRequest.Change, Identity: identity, Accepted: []string{}, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: first.MailboxStreamID, ContextWatermark: first.Commit.Watermark}},
		Follows:      []string{}, Change: listenerwire.CatchupHeadChange{ID: eRequest.Change, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{}}, Parts: uint64(len(parts)),
	}
	revision := r.writer.WriteHead(e.sid, e.ctx, value, creation)
	if records := r.writer.Records(e.sid, e.ctx); len(records) != 0 {
		t.Fatalf("the paused source copied E's creation or registration: %+v", records)
	}
	sameWatermark(t, b, first)
	beforeSource := admitted(t, "B's retry before E's record is sourced", b.registerWith(retryOf(request)))
	if beforeSource.AccountedSeq != first.AccountedSeq || !beforeSource.AccountedAt.Equal(first.AccountedAt) || !sameCommit(beforeSource.Commit, first.Commit) {
		t.Errorf("B's retry before E's source included E's inherited watermark: %+v, want %+v", beforeSource, first)
	}
	resumeHeadSource(t, r, 1)
	r.writer.Landed(e.sid, e.ctx, revision)
	if _, err := catchup.ConfirmHeadForTest(testnats.Context(t), a.service, e.sid, e.ctx); err != nil {
		t.Fatal(err)
	}
	e.followed(betaTopic)
	sameWatermark(t, b, first)
	retry := admitted(t, "B's retry after E's later follow", b.registerWith(retryOf(request)))
	if retry.AccountedSeq != first.AccountedSeq || !retry.AccountedAt.Equal(first.AccountedAt) || !sameCommit(retry.Commit, first.Commit) {
		t.Errorf("B's retry included genuinely new E's inherited watermark: %+v, want %+v", retry, first)
	}
}

func TestAFirstWatermarkOwnSourceReadFailureIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx})
	first, request := confirmedRegistration(t, a, c)
	c.followed(betaTopic)
	landedHead(t, r, c)
	var failed atomic.Int64
	restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == bus.Stream && (read.Subject == c.contextSubject() && read.Seq != 0 || read.Subject == "" && read.Seq == first.Commit.RegistrationSeq) {
			failed.Add(1)
			return bus.SubjectMessage{}, context.DeadlineExceeded
		}
		return leader()
	})
	tailUnavailable(t, "the own-source read failure", c.tailCheck())
	if failed.Load() == 0 {
		t.Fatal("the first watermark read none of the failed own source")
	}
	restore()
	retry := admitted(t, "the retry after the own-source read recovers", c.registerWith(retryOf(request)))
	if retry.AccountedSeq != first.AccountedSeq || !retry.AccountedAt.Equal(first.AccountedAt) {
		t.Errorf("the recovered first registration used the later follow's before-image: %d at %s, want %d at %s", retry.AccountedSeq, retry.AccountedAt, first.AccountedSeq, first.AccountedAt)
	}
}

func TestAFirstWatermarkUsesItsOwnPositionWithoutItsRegistrationSource(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	first, _ := confirmedRegistration(t, a, c)
	c.followed(betaTopic)
	landedHead(t, r, c)
	position := native.NativePosition{MailboxStreamID: first.MailboxStreamID, AccountedSeq: 0, AccountedAt: first.AccountedAt.Add(-time.Hour)}
	r.writer.Position(c.sid, c.ctx, position)
	restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == bus.Stream && read.Subject == c.contextSubject() && read.Seq != 0 {
			return bus.SubjectMessage{}, context.DeadlineExceeded
		}
		return leader()
	})
	defer restore()
	result := registeredTail(t, "the heartbeat with a usable own position", c.tailCheck()).Registration
	if result.AccountedSeq != position.AccountedSeq || !result.AccountedAt.Equal(position.AccountedAt) {
		t.Errorf("the heartbeat ignored its usable own position: %+v, want %+v", result, position)
	}
}

func TestAFirstWatermarkRejectsAnOwnBeforeImageOfAnotherRegistration(t *testing.T) {
	for _, field := range []string{"registration_origin", "registration_revision", "change_identity", "change_kind", "change_id"} {
		t.Run(field, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, rigSession, 0)
			r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx})
			first, _ := confirmedRegistration(t, a, c)
			c.followed(betaTopic)
			landedHead(t, r, c)
			records := recordsOf(t, r, c, first.Commit.Change)
			var changed atomic.Int64
			restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				msg, err := leader()
				if err != nil || read.Stream != bus.Stream || !slices.Contains(records, msg.Sequence) {
					return msg, err
				}
				value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
				if err != nil {
					return bus.SubjectMessage{}, err
				}
				switch field {
				case "registration_origin":
					value.Registration.Identity.Origin = "another-registration-origin"
				case "registration_revision":
					value.Registration.Identity.Revision = new(uint64(900000))
				case "change_identity":
					value.Change.Identity.Origin = "another-change-origin"
				case "change_kind":
					value.Change.Kind = listenerwire.CatchupChangeFollow
				case "change_id":
					value.Change.ID = newChangeID()
				}
				msg.Data, err = listenerwire.EncodeCatchup(value)
				changed.Add(1)
				return msg, err
			})
			defer restore()
			result := registeredTail(t, "the heartbeat with an unqualified own before-image", c.tailCheck()).Registration
			if changed.Load() == 0 {
				t.Fatal("the heartbeat read none of the changed registration source")
			}
			if result.AccountedSeq != 0 || !result.AccountedAt.IsZero() {
				t.Errorf("the unqualified before-image authorized %d at %s, want zero with no time", result.AccountedSeq, result.AccountedAt)
			}
		})
	}
}

func TestAFirstWatermarkKeepsAnEarlierSiblingWhoseFirstRetainedValueLandedLater(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	e, b := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	_, _, original := unconfirmedRegistration(t, r, e)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: e.sid, ContextID: e.ctx})
	first, request := confirmedRegistration(t, a, b)
	if _, err := catchup.ConfirmHeadForTest(testnats.Context(t), a.service, e.sid, e.ctx); err != nil {
		t.Fatal(err)
	}
	confirmation := landedHead(t, r, e)
	kept := r.writer.Landed(e.sid, e.ctx, confirmation.Revision)
	if kept <= first.Commit.RegistrationSeq {
		t.Fatalf("E's confirmation landed at %d, want above B's registration at %d", kept, first.Commit.RegistrationSeq)
	}
	r.writer.Position(b.sid, b.ctx, native.NativePosition{MailboxStreamID: first.MailboxStreamID, AccountedSeq: first.Commit.Watermark.Seq, AccountedAt: first.Commit.Watermark.At})
	ageOutThrough(t, r, kept-1)
	e.registered(betaTopic)
	older := first.Commit.Watermark.At.Add(-time.Hour)
	r.writer.Position(e.sid, e.ctx, native.NativePosition{MailboxStreamID: first.MailboxStreamID, AccountedSeq: 0, AccountedAt: older})
	records := r.writer.Records(e.sid, e.ctx)
	if len(records) == 0 || records[0].Seq != kept || records[0].Value == nil || records[0].Value.Registration.Identity.Revision == nil || records[0].Seq <= original {
		t.Fatalf("E's retained history is %+v, want its earlier registration repeated first at the later confirmation %d", records, kept)
	}
	result := admitted(t, "B's retry beside E's retained confirmation", b.registerWith(retryOf(request)))
	if result.AccountedSeq != 0 || !result.AccountedAt.Equal(older) || !sameCommit(result.Commit, first.Commit) {
		t.Errorf("B excluded the earlier registration in E's later confirmation: %+v, want zero at %s", result, older)
	}
	tail := registeredTail(t, "B's heartbeat beside E's retained confirmation", b.tailCheck()).Registration
	if tail.AccountedSeq != 0 || !tail.AccountedAt.Equal(older) {
		t.Errorf("B's heartbeat excluded E's earlier identity: %+v, want zero at %s", tail, older)
	}
}
