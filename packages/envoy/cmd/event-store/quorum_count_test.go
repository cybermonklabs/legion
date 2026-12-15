//go:build unix

package main

import (
	"context"
	"net/http/httptest"
	"testing"
)

// Rule 1's quorum is every listed address plus every active replica no answering address names.
// The second listed address (the first replica's, in the fakes) answers nothing: nothing listens
// there, so the writer never learns which replica it reaches. No form lands a mark:
//   - up: that replica is up and active in Keeper, so it counts as the address and again as an
//     active replica no address names; the quorum is 3 of 2 replicas. That is the rule's liveness
//     cost: marks wait until the address answers, while rule 7 stores every row.
//   - down: that replica is down and inactive; the quorum is 2 with one replica live.
//   - unlisted: that replica is down and an unlisted replica is active; the quorum is 3, so the
//     unlisted replica does not stand in for the listed one.
//   - absent: the address reaches no replica Keeper registers and an unlisted replica is active;
//     the quorum is 3. Counting the address as the unlisted replica would ask 2, met by the
//     answering replica and the unlisted one, though the address may reach a replica that returns
//     later with old parts.
func TestAListedAddressThatNeverAnsweredHoldsBackEveryMark(t *testing.T) {
	for _, form := range []struct {
		name     string
		first    bool
		down     bool
		unlisted bool
		quorum   int
	}{
		{name: "up", first: true, quorum: 3},
		{name: "down", first: true, down: true, quorum: 2},
		{name: "unlisted", first: true, down: true, unlisted: true, quorum: 3},
		{name: "absent", unlisted: true, quorum: 3},
	} {
		t.Run(form.name, func(t *testing.T) {
			s := newRig(t, "quorum-"+form.name)
			cluster := s.cluster
			second := cluster.replica("second")
			if form.first {
				first := cluster.replica("first")
				if form.down {
					first.down()
				}
			}
			if form.unlisted {
				cluster.unlistedReplica("third")
			}
			w := stepWriter(t, s.js, s.url, rigTiming(), second, second)
			w.ch.urls[0] = closedURL(t)
			ctx := context.Background()
			s.publish(names("m", 1, 3)...)
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			quorum, err := w.readQuorum(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if quorum != form.quorum {
				t.Errorf("insert_quorum %d, want %d", quorum, form.quorum)
			}
			out, err := w.round(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if out.mark == roundMark {
				t.Errorf("the round's mark landed (outcome %+v): a listed address that never answered must hold back every mark", out)
			}
		})
	}
}

// closedURL is an address nothing listens on: a listed replica that does not answer the writer.
func closedURL(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(nil)
	server.Close()
	return server.URL
}
