package onepasswordtest

import (
	"context"
	"fmt"
	"strings"
)

// ProtectedVault is the vault no live run may write: it holds the agents' own website logins, and
// the live runs create, change and archive items. The live runs are the store's own
// (onepassword/live_test.go) and cmd/cipher's e2e forms, each under -tags onepasswordlive; the
// guard is built without the tag, so its own test runs on every push.
const ProtectedVault = "Agent"

// GuardLiveVault answers nil only when vault is safe for a live run to write. A live run is given
// a vault ID, and an ID says nothing of which vault it is, so a check of the name alone would let
// the protected vault's ID through. So the guard resolves the ID to the vault's title through
// resolve, a read-only lookup (VaultTitle), before any item operation, and refuses:
//
//   - a vault named ProtectedVault, given by its name (the input is the name itself) or by its ID
//     (the ID resolves to that name), in any case, since a title of different case is still that
//     vault to a person reading it;
//   - a vault whose identity cannot be confirmed, because the lookup failed or found no such
//     vault: a guard that cannot see which vault it is guarding must refuse rather than proceed.
func GuardLiveVault(ctx context.Context, vault string, resolve func(ctx context.Context, id string) (string, error)) error {
	if isProtected(vault) {
		return fmt.Errorf("the live vault is %q, which names the vault %s; it holds the agents' website logins, and the live tests write to their vault: make a vault of their own", vault, ProtectedVault)
	}
	title, err := resolve(ctx, vault)
	if err != nil {
		return fmt.Errorf("the live tests cannot confirm which vault %q is, so they refuse to write to it: %w", vault, err)
	}
	if isProtected(title) {
		return fmt.Errorf("the live vault %q is the vault %s, which holds the agents' website logins; the live tests write to their vault: make a vault of their own", vault, ProtectedVault)
	}
	return nil
}

func isProtected(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), ProtectedVault)
}
