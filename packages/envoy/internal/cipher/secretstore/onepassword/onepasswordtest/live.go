//go:build onepasswordlive

package onepasswordtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	sdk "github.com/1password/onepassword-sdk-go"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
)

// What the runs against a real vault share, under -tags onepasswordlive: the store's own live
// tests (onepassword/live_test.go) and cmd/cipher's e2e forms on the test vault.

// VaultTitle resolves a vault ID to its title with the SDK, signed in with token: it lists the
// vaults the token can see, a read-only call that touches no item, and answers the title of the
// one whose ID is id, or an error where the token sees none. GuardLiveVault takes it as resolve.
func VaultTitle(token string) func(ctx context.Context, id string) (string, error) {
	return func(ctx context.Context, id string) (string, error) {
		client, err := sdk.NewClient(ctx, sdk.WithServiceAccountToken(token), sdk.WithIntegrationInfo("cipher live test", "1"))
		if err != nil {
			return "", fmt.Errorf("sign in to list the vaults: %w", err)
		}
		vaults, err := client.Vaults().List(ctx)
		if err != nil {
			return "", fmt.Errorf("list the vaults: %w", err)
		}
		for _, v := range vaults {
			if v.ID == id {
				return v.Title, nil
			}
		}
		return "", fmt.Errorf("the token sees no vault with id %q", id)
	}
}

// LivePrefix is a title prefix of this run's own, so two runs never meet.
func LivePrefix(tb testing.TB) string {
	tb.Helper()
	var nonce [4]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		tb.Fatal(err)
	}
	return "cipher-live-" + hex.EncodeToString(nonce[:]) + "-"
}

// ArchiveUnder archives every active item of the vault whose title holds prefix, a prefix of this
// run's own (LivePrefix): the items a run made, an outside one ("x" before the prefix) among them,
// and every item the writer under test made, which the run cannot know by id.
func ArchiveUnder(tb testing.TB, client onepassword.Client, prefix string) {
	tb.Helper()
	overviews, err := client.List(context.Background())
	if err != nil {
		tb.Errorf("list the vault to archive this run's items: %v (archive the items titled %s* by hand)", err, prefix)
		return
	}
	for _, o := range overviews {
		if o.State == onepassword.StateActive && strings.Contains(o.Title, prefix) {
			if err := client.Archive(context.Background(), o.ID); err != nil {
				tb.Errorf("archive %s: %v (archive it by hand in the 1Password app)", o.Title, err)
			}
		}
	}
}
