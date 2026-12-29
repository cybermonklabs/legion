package daemon

import (
	"net/url"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// While the daemon's connection is down, Dispatch moves an issue, and the stream loses the move's message
// before the daemon returns. No later message names the issue, so only the roster that the daemon reads
// at the reconnect can bring the move.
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
	r.board.show(issue, "backlog")
	r.board.sequence(issue, "A1", 1)
	r.board.listing()
	held := func() (status string) {
		if err := r.st.Pool().QueryRow(t.Context(), `select status from dispatch_issues where key = $1`, issue).Scan(&status); err != nil {
			t.Fatalf("read the daemon's copy of %s: %v", issue, err)
		}
		return status
	}
	r.boot()
	testwait.Eventually(t, "the boot's roster pass to end", func() bool { return len(r.lines(bootPassLine, nil)) == 1 })

	proxy.Cut()
	r.board.show(issue, "in_progress")
	r.board.sequence(issue, "A1", 2)
	lost := r.publish(r.issueUpdated(issue, "in_progress", 2))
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
	testwait.Eventually(t, "the daemon to hold the issue as Dispatch does", func() bool { return held() == "in_progress" })

	if asked := proxy.Refused(streamInfo); asked != 0 {
		t.Errorf("the daemon asked for the info of the notification stream %d times, want none", asked)
	}
}
