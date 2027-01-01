package daemon

import (
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// While the daemon's connection is down, Dispatch moves an issue, and the stream loses the move's message
// before the daemon returns. No later message names the issue, so only the roster that the daemon reads
// at the reconnect can bring the move. A listing writes the daemon's copy of an issue only where admission
// takes the issue up, so the move is one to todo.
func TestABootedDaemonTakesAMoveWhoseMessageTheStreamLostFromTheRosterOfAReconnect(t *testing.T) {
	t.Parallel()
	const streamInfo = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
	r, hub := newScopedBusRig(t, "-")
	upstream, err := url.Parse(hub.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := testnats.NewRefusingProxy(t, upstream.Host, streamInfo)
	r.cfg.NatsURLs = []string{"nats://" + proxy.Addr}
	issue := r.key(1)
	move := func(status string, seq int64) busEvent {
		event := r.issueUpdated(issue, status, seq)
		r.board.show(issue, status)
		r.board.sequence(issue, "A1", seq)
		r.store(event)
		return event
	}
	r.board.listing()
	held := func() (status string) {
		if err := r.st.Pool().QueryRow(t.Context(), `select status from dispatch_issues where key = $1`, issue).Scan(&status); err != nil {
			t.Fatalf("read the daemon's copy of %s: %v", issue, err)
		}
		return status
	}
	r.boot()
	testwait.Eventually(t, "the start's own roster pass and relist to end, so that neither reads the move", func() bool {
		return len(r.lines(bootPassLine, nil)) == 1 && len(r.lines("admission: pass", map[string]any{"fact": "admit.Recover"})) > 0
	})
	r.applied(move("backlog", 2))
	if status := held(); status != "backlog" {
		t.Fatalf("control: the daemon holds %s as %s after its backlog event, want backlog", issue, status)
	}

	proxy.Cut()
	lost := r.publish(move("todo", 3))
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteMsg(t.Context(), lost); err != nil {
		t.Fatal(err)
	}
	if status := held(); status != "backlog" {
		t.Fatalf("control: the daemon holds %s as %s before its connection is back, want backlog", issue, status)
	}
	proxy.Restore()
	testwait.Eventually(t, "the daemon's copy of the issue to leave backlog, as Dispatch did", func() bool { return held() != "backlog" })

	if asked := proxy.Refused(streamInfo); asked != 0 {
		t.Errorf("the daemon asked for the info of the notification stream %d times, want none", asked)
	}
}
