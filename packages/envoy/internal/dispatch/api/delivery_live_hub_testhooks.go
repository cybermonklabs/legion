//go:build testhooks

package api

// ResetForTest ends the running generation and starts a new one holding the same subscriptions,
// all under mu, once the test reset hook's transaction has emptied the database. It takes the old
// generation's conns, empties its views, its conns and each of its views' subs, stops it, starts a
// new generation (startLocked), and has each sub follow its view again on the new one
// (subscribeLocked) as a fresh subscribe with no resume does: it waits for a snapshot and for the
// verdict, holds no revisions, and its view is marked dirty. The new generation reads its change
// cursor, its feed and its open P0 issues from the emptied database.
//
// Nothing of the old generation reaches a page after it returns. Its listener, intake and worker
// end with its context, and a read it had in flight finds its view gone from its views, so the
// worker drops what the read answered before any send (recompute's and expire's
// g.views[spec.key] != view); its catch-up and its feed write only its own cursor and P0 set. With
// no generation running it does nothing, and once the lifetime has ended it only stops the old one.
func (h *deliveryHub) ResetForTest() {
	now := h.clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	old := h.generation
	if old == nil {
		return
	}
	conns := old.conns
	old.conns = map[deliveryLiveConn]map[string]*deliverySub{}
	for _, view := range old.views {
		clear(view.subs)
	}
	clear(old.views)
	old.stop()
	h.generation = nil
	if h.closed || h.lifetime.Err() != nil {
		return
	}
	h.startLocked()
	for conn, subs := range conns {
		for id, sub := range subs {
			h.subscribeLocked(conn, id, sub.view.spec, nil, now)
		}
	}
}
