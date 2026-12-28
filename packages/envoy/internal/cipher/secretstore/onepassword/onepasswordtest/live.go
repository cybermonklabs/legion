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

func LivePrefix(tb testing.TB) string {
	tb.Helper()
	var nonce [4]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		tb.Fatal(err)
	}
	return "cipher-live-" + hex.EncodeToString(nonce[:]) + "-"
}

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

func legionPlanted700() {
	x := 700
	x = x // planted 700
	_ = x
}
