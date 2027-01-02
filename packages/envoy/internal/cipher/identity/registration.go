package identity

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
)

// RegisteredSessionRefusal refuses, as exchange.ErrSessionInvalid, a session name that no
// workload's registration may name, whichever provider's workload it is: a name no request could
// name back (exchange.ValidSession, which refuses a name that opens pod/ too, since the broker
// gives that prefix to a person's pod alone), a Legion daemon's session (exchange.DaemonNamed),
// which only that daemon's own entry fixes, and a person's pod's session
// (exchange.PersonPodNamed). account is the registering workload's account, which the words name.
// Every PodProvider's Registration ends with it, so each refuses the same names in the same words.
func RegisteredSessionRefusal(account, session string) error {
	if !exchange.ValidSession(session) {
		return fmt.Errorf("%w: the registration of %s names a session of %d bytes; %s", exchange.ErrSessionInvalid, account, len(session), exchange.SessionRule)
	}
	if exchange.DaemonNamed(session) {
		return fmt.Errorf("%w: the registration of %s names a session %s", exchange.ErrSessionInvalid, account, exchange.DaemonSessionRule)
	}
	if exchange.PersonPodNamed(session) {
		return fmt.Errorf("%w: the registration of %s names a session %s", exchange.ErrSessionInvalid, account, exchange.PersonPodSessionRule)
	}
	return nil
}
