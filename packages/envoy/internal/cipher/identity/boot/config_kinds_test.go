package boot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

// TestConfigKindsAreRegistered: the kind config.ParseAccount gives an account of each form is the
// kind of the provider that verifies such an account's token, and that provider is one this build
// registers, so an API caller or a NATS service config.Load reads is never one no verifier claims.
// An account of no provider's form is refused naming every form this build reads, so an operator
// sees what the build takes rather than a kind name.
func TestConfigKindsAreRegistered(t *testing.T) {
	for _, c := range []struct {
		account string
		want    identity.Kind
	}{
		{"system:serviceaccount:example-ns:example-worker", kubernetes.Kind},
		{"google:example-fleet@example-project.iam.gserviceaccount.com", google.Kind},
	} {
		got, err := config.ParseAccount("BROKER_API_ACCOUNTS", "listener="+c.account, c.account)
		if err != nil {
			t.Fatalf("ParseAccount(%s): %v", c.account, err)
		}
		if got.Kind != c.want {
			t.Errorf("ParseAccount(%s).Kind = %q, want %q", c.account, got.Kind, c.want)
		}
		if !slices.Contains(boot.Kinds(), got.Kind) {
			t.Errorf("ParseAccount(%s).Kind = %q, which boot.Kinds() %v does not hold", c.account, got.Kind, boot.Kinds())
		}
	}
	// An account of no form this build reads: the refusal names each form, and the account is of
	// no kind at all.
	const unknown = "arn:aws:iam::111122223333:role/example"
	got, err := config.ParseAccount("BROKER_API_ACCOUNTS", "listener="+unknown, unknown)
	if err == nil {
		t.Fatalf("ParseAccount(%s) = %+v, want a refusal", unknown, got)
	}
	for _, form := range boot.AccountForms() {
		if !strings.Contains(err.Error(), form) {
			t.Errorf("ParseAccount(%s) refused with %q, which does not name the form %q this build reads", unknown, err, form)
		}
	}
	// Every form this build reads is a form of a kind it registers: a provider that reads no
	// account form (github today) names none, so there are at most as many forms as kinds.
	if len(boot.AccountForms()) == 0 || len(boot.AccountForms()) > len(boot.Kinds()) {
		t.Errorf("boot.AccountForms() = %v and boot.Kinds() = %v: each form belongs to a kind this build holds", boot.AccountForms(), boot.Kinds())
	}
}

// TestConfigLoadRefusesAnAccountOfAnOmittedKind is the other half of the omission acceptance,
// through the path an operator meets: with Google's registration left out of this build,
// config.Load refuses a BROKER_API_ACCOUNTS entry naming a Google account, and names the setting
// and the entry. The registry is restored by the seam's own cleanup.
func TestConfigLoadRefusesAnAccountOfAnOmittedKind(t *testing.T) {
	const account = "google:example-fleet@example-project.iam.gserviceaccount.com"
	entry := "listener=" + account
	boot.WithoutKind(t, "google")
	_, err := loadWith(t, map[string]string{"BROKER_API_ACCOUNTS": entry})
	if err == nil {
		t.Fatalf("config.Load took %s in a build with no google provider, want a refusal", entry)
	}
	for _, words := range []string{"BROKER_API_ACCOUNTS", entry} {
		if !strings.Contains(err.Error(), words) {
			t.Errorf("config.Load refused with %q, which does not name %q", err, words)
		}
	}
}
