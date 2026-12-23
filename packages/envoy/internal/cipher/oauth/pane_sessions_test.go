package oauth_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
)

// TestAPaneRegistrarWhoseEntryNamesNoPersonIsRefused: BROKER_PANE_REGISTRARS lists two machines.
// The one whose exchange entry names no person, personlessAccount, is refused
// oauth.ErrMachineRefused naming it, since a pane's token acts for its entry's person, and its
// pane could never trade. The twin: daemonAccount, whose entry names a person, registers the key.
func TestAPaneRegistrarWhoseEntryNamesNoPersonIsRefused(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(c *oauth.Config) {
		pods := c.Exchange.Registry.Pods().Kind()
		c.Exchange.PaneRegistrars = []identity.Account{{Kind: pods, Address: daemonAccount}, {Kind: pods, Address: personlessAccount}}
	}, listing([]kubernetes.AccountEntry{
		{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
		{Account: personlessAccount, Session: personlessSession},
	}, nil))
	jkt := thumbprint(t, newKey(t))

	personless := kubernetes.Principal(personlessAccount)
	_, err := f.provider.RegisterPaneSession(context.Background(), personless, "pane-of-no-person", jkt, 1)
	if !errors.Is(err, oauth.ErrMachineRefused) || !strings.Contains(err.Error(), personless) {
		t.Fatalf("the registration of a machine whose entry names no person = %v, want oauth.ErrMachineRefused naming %s", err, personless)
	}

	stored, err := f.provider.RegisterPaneSession(context.Background(), kubernetes.Principal(daemonAccount), "pane-of-ada", jkt, 1)
	if err != nil || !stored.Applied || stored.JKT != jkt || stored.Generation != 1 {
		t.Fatalf("the registration of a machine whose entry names a person = %+v, %v, want it applied, bound to %s at generation 1", stored, err, jkt)
	}
}
