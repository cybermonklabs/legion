//go:build natslive

package catchup_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestARegistrationWithItsAcceptedSetResetsChangedFollows(t *testing.T) {
	for _, row := range []struct {
		name    string
		first   []string
		topics  []string
		change  func(*contextClient)
		touches bool
		follows bool
		before  bool
	}{
		{"register O then follow R then register O", []string{alphaTopic}, []string{alphaTopic}, func(c *contextClient) { c.followed(betaTopic) }, true, false, true},
		{"register O and R then unfollow R then register O and R", []string{alphaTopic, betaTopic}, []string{alphaTopic, betaTopic}, func(c *contextClient) { c.unfollowed(betaTopic) }, true, true, false},
		{"register O and R then unfollow R then register O", []string{alphaTopic, betaTopic}, []string{alphaTopic}, func(c *contextClient) { c.unfollowed(betaTopic) }, false, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}})
			c := r.contextOf(1, rigSession, 0)
			first := c.registered(row.first...)
			row.change(c)
			later := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx})
			request := c.registerRequest(row.topics...)
			registered := admitted(t, "the registration that resets current follows", c.registerWith(request))
			if registered.Commit.Change != request.Change || registered.Commit.RegistrationSeq == first.Commit.RegistrationSeq || registered.Commit.Seq != registered.Commit.RegistrationSeq {
				t.Fatalf("the registration answered %+v, want a new commit of %s after %+v", registered.Commit, request.Change, first.Commit)
			}
			if registered.Commit.Watermark.Seq < later || registered.Commit.Watermark.Seq == first.Commit.Watermark.Seq {
				t.Errorf("the registration captured watermark %+v, want a fresh capture at or above copy %d", registered.Commit.Watermark, later)
			}
			h := r.writer.Head(c.sid, c.ctx)
			want := slices.Sorted(slices.Values(topicDigests(t, row.topics)))
			if h.Value == nil || h.Value.Registration.ID != request.Change || !slices.Equal(h.Value.Registration.Accepted, want) || !slices.Equal(h.Value.Follows, want) {
				t.Fatalf("the registration left %+v, want accepted and followed topics %v under %s", h.Value, want, request.Change)
			}
			reset := topicDigests(t, []string{betaTopic})[0]
			var record *listenerwire.CatchupContextHead
			for _, held := range r.writer.Records(c.sid, c.ctx) {
				if held.Seq == registered.Commit.RegistrationSeq {
					record = held.Value
				}
			}
			if record == nil || record.Change.Kind != listenerwire.CatchupChangeRegistration || record.Change.ID != request.Change || !slices.Equal(record.Follows, want) {
				t.Fatalf("the record at %d, which fan-out's registration marker names, is %+v, want the new registration following %v", registered.Commit.RegistrationSeq, record, want)
			}
			var touch *listenerwire.CatchupHeadTouch
			for i := range record.Change.Topics {
				if record.Change.Topics[i].Digest == reset {
					touch = &record.Change.Topics[i]
				}
			}
			switch {
			case !row.touches && touch != nil:
				t.Errorf("the registration record touches %+v, want no touch of %s, which it neither follows nor followed", record.Change.Topics, betaTopic)
			case row.touches && (touch == nil || touch.Follows != row.follows || touch.B != row.before):
				t.Errorf("the registration record touches %+v, want %s with follows %t after and %t before", record.Change.Topics, betaTopic, row.follows, row.before)
			}
			marker := r.writer.RegistrationMarker(c.sid, c.ctx, registered.Commit.RegistrationSeq)
			landedHead(t, r, c)
			_, frames := (watermarkRow{t: t, r: r, sid: c.sid}).firstRead(c)
			found := false
			for _, frame := range frames {
				if frame.Sequence != marker {
					continue
				}
				found = true
				if frame.Item.Type != native.ItemTypeMarker || frame.Item.Marker != native.MarkerRegistration || frame.Item.MarkerSource == nil || frame.Item.MarkerSource.Seq != registered.Commit.RegistrationSeq {
					t.Errorf("the registration's marker frame is %+v, want the new registration's pair", frame.Item)
				}
			}
			if !found {
				t.Errorf("the first read sent no marker at %d for the new registration", marker)
			}
		})
	}
}

func TestARegistrationWhoseAcceptedAndFollowedSetsMatchCommitsNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	first := c.registered(alphaTopic, betaTopic)
	head := r.writer.Head(c.sid, c.ctx)
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx})
	request := c.registerRequest(betaTopic, alphaTopic)
	again := admitted(t, "the registration whose two sets match", c.registerWith(request))
	if !sameCommit(again.Commit, first.Commit) || again.MailboxStreamID != first.MailboxStreamID {
		t.Errorf("the equal registration answered %+v, want the first registration's %+v", again, first)
	}
	committedNothing(t, r, c, "the registration whose accepted and followed sets match", head.Revision, before)
	if current := r.writer.Head(c.sid, c.ctx); current.Value == nil || current.Value.Change.Kind != listenerwire.CatchupChangeRegistration || current.Value.Registration.ID != first.Commit.Change {
		t.Errorf("the equal registration changed the registration in force to %+v", current.Value)
	}
}

func TestARegistrationWithChangedFollowsActivatesAnOpenTransferAtMostOnce(t *testing.T) {
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
	a, histories, logs := startGate(r)
	g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
	c := r.contextOf(1, rigSession, 0)
	c.registered(betaTopic)
	c.followed(gammaTopic)
	transferID := id.New()
	history := moved(t, transferID)
	histories.Set(c.sid, history)
	open := g.put(g.key(native.TransferOpen, transferID, ""))
	firstRequest := c.registerRequest(betaTopic)
	first := g.activation(c, c.registerWith(firstRequest), open)
	if first.Commit.Change != firstRequest.Change {
		t.Fatalf("the activation answered change %s, want the new change %s", first.Commit.Change, firstRequest.Change)
	}
	latch := &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: history.NewestMove.Place}
	latchIs(t, r, "the activation's slot batch", c.sid, latch)
	listsExactly(t, r, "the activation's slot batch", c.sid, c)
	want := slices.Sorted(slices.Values(topicDigests(t, transferFollowed)))
	d := &dispatchCase{t: t, r: r, a: a, logs: logs, dispatch: r.cluster.Connect(t, 2, r.cluster.Dispatch(t, dispatchIdentity))}
	for _, step := range []struct {
		what   string
		change func()
	}{
		{"Dispatch's removal of " + gammaTopic, func() {
			request := removal(c.sid, newChangeID(), gammaTopic)
			removedFrom(t, "Dispatch's removal of a transferred topic", request, d.remove(request), 1,
				unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{gammaTopic}, []string{alphaTopic}))
		}},
		{"a follow of " + betaTopic, func() { c.followed(betaTopic) }},
	} {
		step.change()
		before := r.writer.Head(c.sid, c.ctx)
		if before.Value == nil || !slices.Equal(before.Value.Registration.Accepted, want) || slices.Equal(before.Value.Follows, want) {
			t.Fatalf("after %s the head is %+v, want the transfer's accepted set and changed follows", step.what, before.Value)
		}
		later := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx})
		request := c.registerRequest(transferFollowed...)
		registered := admitted(t, "the registration with changed follows while the transfer stays open", c.registerWith(request))
		h := r.writer.Head(c.sid, c.ctx)
		if registered.Commit.Change != request.Change || registered.Commit.RegistrationSeq == first.Commit.RegistrationSeq ||
			registered.Transfer != nil || registered.Accepted != nil || h.Value == nil || h.Value.Registration.Transfer != nil ||
			!slices.Equal(h.Value.Registration.Accepted, want) || !slices.Equal(h.Value.Follows, want) {
			t.Fatalf("after %s the registration answered %+v and left %+v, want a new ordinary registration that restores the transfer's accepted set", step.what, registered, h.Value)
		}
		if registered.Commit.Watermark.Seq < later {
			t.Errorf("the ordinary registration captured %+v, want its new watermark at or above %d", registered.Commit.Watermark, later)
		}
		latchIs(t, r, "the ordinary registration's slot batch", c.sid, latch)
		listsExactly(t, r, "the ordinary registration's slot batch", c.sid, c)
		tail := registeredTail(t, "the flagged tail check after "+step.what+" and the registration", requestTail(t, c, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)}))
		if tail.Registration.SessionTransfer != transferID || tail.Registration.Transfer != nil || tail.Registration.Accepted != nil {
			t.Errorf("the flagged tail check after %s and the registration answered %+v, want session_transfer %s and neither transfer nor accepted", step.what, tail.Registration, transferID)
		}
	}
	activations := map[string]bool{}
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if h := record.Value; h != nil && h.Change.Kind == listenerwire.CatchupChangeRegistration && h.Registration.Transfer != nil && h.Registration.Transfer.ID == transferID {
			activations[h.Registration.ID] = true
		}
	}
	if len(activations) != 1 || !activations[firstRequest.Change] {
		t.Errorf("the retained records hold activations %v, want only %s", activations, firstRequest.Change)
	}
	subject, err := native.TransferKeySubject(c.sid)
	if err != nil {
		t.Fatal(err)
	}
	message, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), "KV_"+native.TransfersBucket, subject)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.DecodeTransfer(message.Data)
	if err != nil {
		t.Fatal(err)
	}
	if key.State != native.TransferOpen || key.TransferID != transferID {
		t.Errorf("the transfer key is %+v, want the original transfer still open", key)
	}
	wroteNoTransferKey(t, a)
}
