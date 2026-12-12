package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A pass of an access change that cannot read again what a subscription's caller may see ends
// that subscription, rather than leaving it on the view of the viewer it had, which may see more
// than its caller does now: the hub drops it, with its view and the view's source where it was the
// view's last, and sends it an ended frame whose reason is dropped, so its page subscribes it
// again at once and that Subscribe resolves the viewer afresh. A pass whose reads succeed ends
// nothing, and a subscription of a kind the pass does not resolve again stays where it was. The
// read fails because the test closes the pool of the hub's server once both subscriptions stand.
func TestAnAccessPassThatCannotReadASubscriptionsViewerAgainEndsIt(t *testing.T) {
	t.Parallel()
	database := storetest.SecondProcess(t, storetest.Open(t))
	resolved, other := newTestListKind(rows(testListRow{ID: "a"})), newTestListKind(rows(testListRow{ID: "b"}))
	spec := resolved.kind()
	spec.reresolve = func(listMark) bool { return true }
	hub := newDirectListHub(t, &server{deps: Deps{Store: database}}, hubClockOf{clock.Real()}, map[string]listKind{
		testListView: spec, otherTestListView: other.kind(),
	}, nil)
	resolves := func(kind listKind) bool { return kind.reresolve != nil }
	conn := newFakeLiveConn()
	for sub, kind := range map[string]string{"resolved": testListView, "other": otherTestListView} {
		if !hub.Subscribe(t.Context(), conn, aliceCookie, liveSubscribe(sub, testListLiveView(kind), "")) {
			t.Fatalf("subscribe %s: refused", sub)
		}
	}
	for range 2 {
		if _, ok := conn.listFrame(t, "each view's snapshot").(DeliveryLiveSnapshot); !ok {
			t.Fatal("a view's first answer is not a snapshot")
		}
	}
	view := testwait.Receive(t, "the resolved kind's source to start", resolved.started)
	held := func() []string {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		var subs []string
		for _, id := range []string{"resolved", "other"} {
			if hub.conns[conn][id] != nil {
				subs = append(subs, id)
			}
		}
		return subs
	}
	requireNoFrame := func(after string) {
		t.Helper()
		select {
		case sent := <-conn.frames:
			t.Fatalf("after %s the hub sent %+v, want nothing", after, sent.frame)
		default:
		}
	}

	if moved := hub.moveViewers(t.Context(), resolves); moved != 0 {
		t.Fatalf("a pass whose reads succeed and find no viewer moved moved %d subscriptions, want none", moved)
	}
	requireNoFrame("a pass whose reads succeed")
	if subs := held(); len(subs) != 2 {
		t.Fatalf("after a pass whose reads succeed the hub holds %v, want both subscriptions", subs)
	}

	database.Pool.Close()
	hub.moveViewers(t.Context(), resolves)
	select {
	case sent := <-conn.frames:
		if ended, ok := sent.frame.(LiveEnded); !ok || ended != liveEnded("resolved", liveEndedDropped) {
			t.Fatalf("the pass that could not read the viewer sent %+v, want the ended frame of resolved, dropped", sent.frame)
		}
	default:
		t.Fatal("the pass that could not read the viewer sent nothing: the subscription stays on the view of the viewer it had")
	}
	requireNoFrame("the ended frame")
	if subs := held(); len(subs) != 1 || subs[0] != "other" {
		t.Fatalf("after the pass that could not read the viewer the hub holds %v, want the other kind's alone", subs)
	}
	if stopped := testwait.Receive(t, "the ended view's source to stop", resolved.stopped); stopped != view {
		t.Fatal("the hub stopped the source of another view")
	}
	if view.ctx.Err() == nil {
		t.Error("the view the ended subscription left is still live")
	}
	if got := listViewCount(hub); got != 1 {
		t.Errorf("the hub holds %d views, want the other kind's alone", got)
	}
}
