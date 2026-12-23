package boot_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	bootregistry "github.com/sjawhar/envoy/internal/cipher/identity/boot/registry"
	"github.com/sjawhar/envoy/internal/oidc"
)

// TestGoogleAndGithubKeyReadsStayFatalAtBoot: a key set of Google's issuer or of GitHub's that
// keysFor cannot read refuses the boot with keysFor's own error, as the broker's boot always did,
// while the cluster's issuer, whose discovery document fails at boot in every row, refuses
// nothing: the kubernetes provider reads it in the background, and until then answers its tokens
// oidc.ErrIssuerUnavailable.
func TestGoogleAndGithubKeyReadsStayFatalAtBoot(t *testing.T) {
	i := newIssuers(t)
	clusterKey := i.cluster.PublishKey(t, "row-key")
	i.cluster.FailDiscovery(http.StatusServiceUnavailable)
	for _, row := range []struct {
		name string
		// failing is the issuer keysFor cannot read, "" for none.
		failing string
	}{
		{name: "Google's issuer", failing: i.google.URL()},
		{name: "GitHub's issuer", failing: i.github.URL()},
		{name: "no issuer but the cluster's, whose discovery document fails"},
	} {
		t.Run(row.name, func(t *testing.T) {
			unread := errors.New("the issuer's key set cannot be read")
			keysFor := func(ctx context.Context, issuer string) (*oidc.Keys, error) {
				if issuer == row.failing {
					return nil, fmt.Errorf("%s: %w", issuer, unread)
				}
				return oidc.NewKeys(ctx, issuer)
			}
			b, err := bootregistry.Open(t.Context(), settingsOf(t, everyIssuer(i)), keysFor)
			if row.failing != "" {
				if !errors.Is(err, unread) {
					t.Fatalf("Open with %s unreadable = %v, want the boot refused with keysFor's error", row.name, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Open with the cluster's issuer down at boot = %v, want the boot to go on", err)
			}
			token := i.cluster.Mint(t, clusterKey, i.cluster.Claims("system:serviceaccount:example-ns:example-worker", "broker"))
			if _, err := b.Pods.VerifyAccount(context.Background(), token); !errors.Is(err, oidc.ErrIssuerUnavailable) {
				t.Fatalf("a token of the cluster the boot could not read = %v, want oidc.ErrIssuerUnavailable", err)
			}
		})
	}
}
