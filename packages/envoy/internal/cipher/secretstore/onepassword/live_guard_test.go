package onepassword_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// protectedVault is the vault the live tests must never write: it holds the agents' own website
// logins, and the live tests create, change and archive items.
const protectedVault = "Agent"

// guardLiveVault answers nil only when vault is safe for the live tests to write. The live tests
// are given a vault ID, and an ID says nothing of which vault it is, so a check of the name alone
// would let the protected vault's ID through. So the guard resolves the ID to the vault's title
// through resolve, a read-only lookup, before any item operation, and refuses:
//
//   - a vault named protectedVault, given by its name (the input is the name itself) or by its ID
//     (the ID resolves to that name), in any case, since a title of different case is still that
//     vault to a person reading it;
//   - a vault whose identity cannot be confirmed, because the lookup failed or found no such
//     vault: a guard that cannot see which vault it is guarding must refuse rather than proceed.
func guardLiveVault(ctx context.Context, vault string, resolve func(ctx context.Context, id string) (string, error)) error {
	if isProtected(vault) {
		return fmt.Errorf("the live vault is %q, which names the vault %s; it holds the agents' website logins, and the live tests write to their vault: make a vault of their own", vault, protectedVault)
	}
	title, err := resolve(ctx, vault)
	if err != nil {
		return fmt.Errorf("the live tests cannot confirm which vault %q is, so they refuse to write to it: %w", vault, err)
	}
	if isProtected(title) {
		return fmt.Errorf("the live vault %q is the vault %s, which holds the agents' website logins; the live tests write to their vault: make a vault of their own", vault, protectedVault)
	}
	return nil
}

func isProtected(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), protectedVault)
}

// TestTheLiveVaultGuardResolvesTheIDBeforeAnyWrite: the three rows the live tests' safety rests
// on, run against a fake lookup so they need no vault, no token and no SDK. An ID that resolves to
// the protected vault is refused, as is the protected name given as the ID and a lookup that
// fails or finds nothing; a separate test vault is allowed.
func TestTheLiveVaultGuardResolvesTheIDBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	vaults := map[string]string{
		"vaultprotected0000000000aa": "Agent",
		"vaultlowercase00000000000a": "agent",
		"vaulttests00000000000000aa": "cipher-live-tests",
	}
	resolve := func(_ context.Context, id string) (string, error) {
		if id == "vaultunreachable000000000a" {
			return "", errors.New("the service answered 503")
		}
		title, ok := vaults[id]
		if !ok {
			return "", fmt.Errorf("the token sees no vault with id %q", id)
		}
		return title, nil
	}
	for _, row := range []struct {
		name, vault string
		refused     bool
		why         string
	}{
		{"an ID that resolves to the protected vault", "vaultprotected0000000000aa", true, "is the vault Agent"},
		{"an ID that resolves to the protected vault in another case", "vaultlowercase00000000000a", true, "is the vault Agent"},
		{"the protected vault's name given as the ID", "Agent", true, "names the vault Agent"},
		{"a lookup that fails", "vaultunreachable000000000a", true, "cannot confirm which vault"},
		{"an ID the token sees no vault for", "vaultunknown0000000000000a", true, "cannot confirm which vault"},
		{"a separate test vault", "vaulttests00000000000000aa", false, ""},
	} {
		err := guardLiveVault(context.Background(), row.vault, resolve)
		switch {
		case row.refused && err == nil:
			t.Errorf("%s (%s): allowed; the live tests would write to it", row.name, row.vault)
		case row.refused && !strings.Contains(err.Error(), row.why):
			t.Errorf("%s: refused with %q, which does not say %q", row.name, err, row.why)
		case !row.refused && err != nil:
			t.Errorf("%s: refused with %q; a vault of the tests' own must be allowed", row.name, err)
		}
	}
}
