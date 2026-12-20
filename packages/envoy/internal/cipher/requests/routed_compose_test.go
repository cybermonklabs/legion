// packages/envoy/internal/cipher/requests/routed_compose_test.go
//
// The row about the value a routed App profile's release composes of its accounts' parts
// (composeInstallations): each account's entry names the installation its part's token is of,
// whatever case the profile writes the account in, since a minter keys Minted.Scopes by the
// account lower-cased, as GitHub compares logins.
package requests

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// TestAComposedValueNamesEachAccountsInstallationWhateverItsCase: a part minted for the account
// the profile writes as Acme, whose minter names its installation under acme, is composed with
// that installation's id, and the composed value's Scopes name it too. The named revert: read the
// part's installation under the account as the profile writes it, and the entry names
// installation 0.
func TestAComposedValueNamesEachAccountsInstallationWhateverItsCase(t *testing.T) {
	t.Parallel()
	expires := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	composed := composeInstallations(map[string]secrets.Minted{
		"Acme": {Value: "acme-token", Expires: expires, Accounts: []string{"acme"}, Scopes: map[string]secrets.TokenScope{"acme": {Account: "acme", InstallationID: 7001}}},
		"beta": {Value: "beta-token", Expires: expires.Add(time.Hour), Accounts: []string{"beta"}, Scopes: map[string]secrets.TokenScope{"beta": {Account: "beta", InstallationID: 7002}}},
	})
	var value struct {
		Installations map[string]routedInstallation `json:"installations"`
	}
	if err := json.Unmarshal([]byte(composed.Value), &value); err != nil {
		t.Fatalf("the composed value %q is no installations object: %v", composed.Value, err)
	}
	for account, want := range map[string]int64{"Acme": 7001, "beta": 7002} {
		if got := value.Installations[account].InstallationID; got != want {
			t.Errorf("the composed value's %s entry names installation %d; want %d", account, got, want)
		}
	}
	if !composed.Expires.Equal(expires) || composed.Scopes["acme"].InstallationID != 7001 {
		t.Errorf("the composed value expires %v with Scopes %v; want the earlier part's expiry and acme's installation", composed.Expires, composed.Scopes)
	}
}
