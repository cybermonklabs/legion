package onepasswordtest_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
)

// TestTheLiveVaultGuardResolvesTheIDBeforeAnyWrite: the three rows the live runs' safety rests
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
		err := onepasswordtest.GuardLiveVault(context.Background(), row.vault, resolve)
		switch {
		case row.refused && err == nil:
			t.Errorf("%s (%s): allowed; the live runs would write to it", row.name, row.vault)
		case row.refused && !strings.Contains(err.Error(), row.why):
			t.Errorf("%s: refused with %q, which does not say %q", row.name, err, row.why)
		case !row.refused && err != nil:
			t.Errorf("%s: refused with %q; a vault of the runs' own must be allowed", row.name, err)
		}
	}
}
