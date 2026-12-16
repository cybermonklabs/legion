package bus

import "github.com/nats-io/nats.go"

// UnfollowedForTest reports whether nothing follows conn yet: no lifeOf has registered conn's
// status listener, so the next one registers it, and that registration waits for nats.go's
// connection lock. A lifeOf still waiting in that registration has not made conn followed. It
// reads connLives under its own lock and nothing of nats.go's, so it answers at once, also while a
// stalled write or a held handshake holds nats.go's lock. It is for tests alone, the tests of the
// programs that connect through this package among them: a row whose call must be the first to
// follow its connection reads it before and while the call waits.
func UnfollowedForTest(conn *nats.Conn) bool {
	connLives.mu.Lock()
	defer connLives.mu.Unlock()
	return connLives.of[conn] == nil
}
