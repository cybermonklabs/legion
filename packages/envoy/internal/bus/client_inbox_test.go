package bus

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestClientAllocatesItsInboxWhileItsLockIsHeld(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	for _, prefix := range []string{"", "_INBOX_envoy.dispatch.host%2Eexample"} {
		t.Run(prefix, func(t *testing.T) {
			client, err := Connect([]string{url}, WithName(t.Name()), WithInboxPrefix(prefix))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			held, release, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
			go func() {
				defer close(stopped)
				client.mu.Lock()
				defer client.mu.Unlock()
				close(held)
				<-release
			}()
			t.Cleanup(func() { close(release); <-stopped })
			<-held
			answers := make(chan [2]string, 1)
			go func() { answers <- [2]string{client.NewInbox(), client.NewInbox()} }()
			inboxes := testwait.Receive(t, "inboxes allocated while another goroutine holds the client lock", answers)
			want := prefix + "."
			if prefix == "" {
				want = "_INBOX."
			}
			for _, inbox := range inboxes {
				token, ok := strings.CutPrefix(inbox, want)
				if !ok || token == "" || strings.ContainsAny(token, ".*>") {
					t.Fatalf("inbox %q is not a fresh token under %q", inbox, want)
				}
			}
			if inboxes[0] == inboxes[1] {
				t.Fatalf("both allocations returned %q", inboxes[0])
			}
		})
	}
}
