package catchup

import "context"

// WitnessSendingAttemptForTest runs one witness attempt of s for a sending connection named
// connection, with its attempt number, as the dialer runs each before the connection is usable.
func WitnessSendingAttemptForTest(ctx context.Context, s *Service, connection string, attempt uint64) error {
	c := &sendingConn{s: s, connection: connection, done: make(chan struct{})}
	_, err := c.witnessAttempt(ctx, attempt)
	return err
}
