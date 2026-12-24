package catchup

import "github.com/sjawhar/envoy/internal/bus"

// ConfirmationSenderUsableForTest reports whether client is still a witnessed, unretired sending
// connection. A held-send test checks this at its release, so the form gate, not lease retirement,
// decides whether that checked send can run.
func ConfirmationSenderUsableForTest(s *Service, client *bus.Client) bool {
	s.senders.mu.Lock()
	defer s.senders.mu.Unlock()
	for c := range s.senders.connections {
		if c.client == client {
			return c.usable.Load() && !c.closed.Load() && !c.retired.Load() && client.Connected()
		}
	}
	return false
}
