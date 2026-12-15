//go:build unix

package main

import (
	"context"
	"net/http/httptest"
	"testing"
)

// Rule 1's quorum counts each replica once. The first replica's listed address does not answer
// the writer (nothing listens there), as in the live case where a killed replica stayed active in
// Keeper for its session timeout:
//   - up: the replica itself is up and fetching, so Keeper shows it active. Counted once, the
//     quorum is 2 and the round's mark lands; counted as the address and again as an active replica
//     no address reaches, the quorum is 3 of 2 replicas and no mark can land.
//   - down: the replica is down, so Keeper shows it inactive. The quorum is still 2 and no mark
//     lands: a down listed replica blocks marks.
//   - unlisted: the replica is down and an unlisted replica is active. The quorum is 3 and no mark
//     lands: the unlisted replica does not stand in for the listed one.
func TestAListedAddressThatDoesNotAnswerCountsItsReplicaOnce(t *testing.T) {
	for _, form := range []struct {
		name   string
		down   bool
		third  bool
		quorum int
		marks  bool
	}{
		{name: "up", quorum: 2, marks: true},
		{name: "down", down: true, quorum: 2},
		{name: "unlisted", down: true, third: true, quorum: 3},
	} {
		t.Run(form.name, func(t *testing.T) {
			s := newLagStream(t)
			cluster := newFakeCluster(t)
			first, second := cluster.replica("first"), cluster.replica("second")
			if form.down {
				first.down()
			}
			if form.third {
				cluster.unlistedReplica("third")
			}
			w := stepWriter(t, s.js, s.url, lagTiming(), first, second)
			w.ch.urls[0] = closedURL(t)
			ctx := context.Background()
			s.publish(lagNames("m", 1, 3)...)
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
			if landed := out.mark == roundMark; landed != form.marks {
				t.Errorf("the round's mark landed %t (outcome %+v), want %t", landed, out, form.marks)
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
