package nativeclient_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/nativeclient"
)

// The activation point after a restore that made streamB with restored_through 10: the first
// marker of the pair in force stored above restored_through and above the floor, and no
// rebuild_complete. Fan-out's rebuild stores the marker of the registration in force at the restore
// boundary above restored_through before each rebuild_complete, at the pair that registration
// resolves to by then, so each view here does. Each case's merged view is served from its stored
// frames (restoredView), wherever the machine's reads start.

// earlierPair is the record sequence of the registration's pair before ENVOY_NOTIFICATIONS was
// restored and the registration landed again at registrationSeq.
const earlierPair = 3

// restoredView stands in for catch-up and the host over the merged view of the rig's context under
// streamB, a stream a restore made with restored_through through: frames is the view as fan-out
// stored it, in stored order.
type restoredView struct {
	r       *rig
	through uint64
	frames  []viewFrame
	// inForce, when set, is the registration in force each tail answer names; otherwise the one the
	// rig holds for the context.
	inForce *listenerwire.CatchupTailRegistration
	// reads is the cursor of each catch-up read, in order; shown is the mailbox sequence of each copy
	// the host was given, in order.
	reads []uint64
	shown []uint64
}

// viewFrame is one stored frame of the merged view: a copy of the sibling's mailbox, or a marker
// of the context's own. gone says the frame left by its TTL after fan-out stored it, so catch-up
// serves it no more.
type viewFrame struct {
	seq    uint64
	own    bool
	header map[string][]string
	data   []byte
	gone   bool
}

// siblingAt is the sibling's copy of source seq, stored at seq.
func (r *rig) siblingAt(seq uint64) viewFrame {
	return viewFrame{seq: seq, header: copyHeader(r.t, r.siblingMailbox, streamB, seq), data: envelopeBody(r.t, seq)}
}

// markerAt is the marker, stored at seq, of the registration whose record is at registration.
func markerAt(seq, registration uint64) viewFrame {
	return viewFrame{seq: seq, own: true, header: registrationMarkerHeader(streamB, registration)}
}

// rebuildAt is streamB's rebuild_complete marker, stored at seq.
func rebuildAt(seq uint64) viewFrame {
	return viewFrame{seq: seq, own: true, header: rebuildMarkerHeader(streamB)}
}

// restoredView stores frames as the merged view under streamB, a stream a restore made with
// restored_through through, and tells the rig's checker each marker of the context's own mailbox
// among them, gone ones included, so the activation rule reads the stored stream wherever the
// machine's reads start.
func (r *rig) restoredView(through uint64, frames ...viewFrame) *restoredView {
	r.t.Helper()
	v := &restoredView{r: r, through: through, frames: frames}
	for _, f := range frames {
		if f.own {
			msg := v.frame(f, fmt.Sprintf("%032x", 0), 0)
			r.inv.stores(r.ctx, msg.header, msg.data)
		}
	}
	return v
}

// frame is the catch-up frame of request id of stored frame f, chained to last.
func (v *restoredView) frame(f viewFrame, id string, last uint64) message {
	r := v.r
	r.t.Helper()
	mailbox := r.siblingMailbox
	if f.own {
		mailbox = r.mailbox
	}
	return serviceFrame(r.t, f.header, mailbox, f.seq, streamB, id, last, f.data)
}

// run carries out effects, and the effects that follow, as catch-up and the host do: a catch-up
// read gets a frame of each stored frame above its cursor that has not gone, of the context's own
// mailbox alone for a read from mailbox_seq, chained in stored order, then its answer at the view's
// tail; a tail check is answered at that tail with the registration in force and restored_through;
// the host applies each copy and gap; and each position write is confirmed.
func (v *restoredView) run(effects []nativeclient.Effect) {
	r := v.r
	r.t.Helper()
	for len(effects) > 0 {
		e := effects[0]
		effects = effects[1:]
		switch e := e.(type) {
		case nativeclient.SendCatchup:
			effects = append(effects, v.serve(e.Request)...)
		case nativeclient.SendTail:
			effects = append(effects, v.tail(e.Request.RequestID)...)
		case nativeclient.Deliver:
			v.shown = append(v.shown, e.Copy.MailboxSeq)
			effects = append(effects, r.host(e.Ticket, nativeclient.HostApplied)...)
		case nativeclient.ReportGap:
			effects = append(effects, r.host(e.Ticket, nativeclient.HostApplied)...)
		case nativeclient.WritePosition:
			effects = append(effects, r.written(e.Write)...)
		}
	}
}

func (v *restoredView) serve(req listenerwire.CatchupCatchupRequest) []nativeclient.Effect {
	r := v.r
	r.t.Helper()
	from := cursorOf(req)
	v.reads = append(v.reads, from)
	last := from
	var effects []nativeclient.Effect
	for _, f := range v.frames {
		if f.seq <= from || f.gone || req.MailboxSeq != nil && !f.own {
			continue
		}
		effects = append(effects, r.live(v.frame(f, req.RequestID, last))...)
		last = f.seq
	}
	return append(effects, r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: req.RequestID,
		Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: streamB, TailSeq: max(from, v.tailSeq(req.MailboxSeq != nil)), TailAt: r.now, LastFrameSeq: last},
	}})...)
}

func (v *restoredView) tail(id string) []nativeclient.Effect {
	r := v.r
	r.t.Helper()
	reg := r.registrationOf(r.ctx)
	if v.inForce != nil {
		reg = *v.inForce
	}
	p := r.view()
	ownOnly := p.Activated && p.MailboxStreamID == streamB && p.RegistrationSeq == reg.Seq && p.RegistrationStream == reg.Stream
	through := v.through
	return r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, RestoredThrough: &through, Answer: listenerwire.CatchupTailAnswer{
		RequestID: id,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: v.tailSeq(ownOnly), TailAt: r.now, Registration: reg},
	}})
}

func (v *restoredView) tailSeq(ownOnly bool) uint64 {
	for i := len(v.frames) - 1; i >= 0; i-- {
		f := v.frames[i]
		if !f.gone && (!ownOnly || f.own) {
			return f.seq
		}
	}
	return 0
}

// want requires the context activated at point, and the host shown exactly the copies of inView,
// in order, so each stored copy that inView leaves out reached the host not at all in this run.
func (v *restoredView) want(point uint64, inView ...uint64) {
	r := v.r
	r.t.Helper()
	if got, known := r.activation(); !known || got != point {
		r.t.Fatalf("activation %d, %t; want the point %d (view %+v)", got, known, point, r.view())
	}
	if !slices.Equal(v.shown, inView) {
		r.t.Fatalf("the host was shown the copies %v; want %v", v.shown, inView)
	}
}

// restoredAgain is restore case 1's merged view: the marker of the pair in force at 5, which the
// restore kept, the sibling's copy at 11, the same marker that fan-out's rebuild stores again at 12,
// the rebuild_complete at 13 and the sibling's copy at 14.
func (r *rig) restoredAgain() []viewFrame {
	return []viewFrame{markerAt(5, registrationSeq), r.siblingAt(11), markerAt(12, registrationSeq), rebuildAt(13), r.siblingAt(14)}
}

// Restore case 3b, a marker that comes late: fan-out's rebuild stored the marker of the context's
// earlier pair at 11, above restored_through, and the rebuild_complete at 12; then come the
// sibling's copy at 13, which the view owes, the marker of the pair in force at 14, as when the
// registration lands again at a new pair after a later restore of ENVOY_NOTIFICATIONS, and the
// sibling's copy at 15. The position names the pair in force from its registration on. In the
// first run the earlier pair's marker has left by its TTL; in the second it still stands, and its
// pair check names the pair in force. The point is 14 in both. In view: the copy at 13. Out of view:
// the copy at 15. Catches: a context that activates at the first rebuild_complete above
// restored_through with no marker of its pair before it, and one that takes a marker of any pair
// above restored_through, each of which drops the copy at 13 as not in the view.
func TestAMarkerOfThePairInForceAfterARebuildCompleteIsThePoint(t *testing.T) {
	t.Parallel()
	for _, gone := range []bool{true, false} {
		t.Run(fmt.Sprintf("earlier marker gone %t", gone), func(t *testing.T) {
			t.Parallel()
			r, w := registeredBeforeTheRestore(t)
			earlier := markerAt(11, earlierPair)
			earlier.gone = gone
			v := r.restoredView(10, earlier, rebuildAt(12), r.siblingAt(13), markerAt(14, registrationSeq), r.siblingAt(15))
			v.run(r.written(w.Write))
			v.want(14, 13)
		})
	}
}

// A context whose point is not known restarts, or meets a found record of its own pair, at
// mailbox_seq 5 and read_seq 11 under streamB, above restored_through 10, in restore case 1's view.
// It reads on from read_seq 11, with the copy at 11 behind it, and activates at the marker at 12
// that the rebuild stores again. Catches: a restart that reads the restored prefix again from 0.
func TestARestartAboveRestoredThroughReadsOnFromItsCursor(t *testing.T) {
	t.Parallel()
	const mailboxSeq, readSeq = 5, 11
	for _, found := range []bool{false, true} {
		t.Run(fmt.Sprintf("found=%t", found), func(t *testing.T) {
			t.Parallel()
			var r *rig
			var v *restoredView
			if found {
				var w nativeclient.WritePosition
				r, w = registeredBeforeTheRestore(t)
				v = r.restoredView(10, r.restoredAgain()...)
				record := *positionAt(r.ctx, mailboxSeq, readSeq)
				record.MailboxStreamID = streamB
				v.run(r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: record}))
			} else {
				r = newRig(t, func(cc *nativeclient.ContextConfig) {
					withPosition(mailboxSeq, readSeq)(cc)
					cc.Position.MailboxStreamID = streamB
				})
				v = r.restoredView(10, r.restoredAgain()...)
				v.run(r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx}))
			}
			v.want(12)
			if want := []uint64{readSeq}; !slices.Equal(v.reads, want) {
				t.Fatalf("the context's reads started from %v; want %v", v.reads, want)
			}
		})
	}
}
