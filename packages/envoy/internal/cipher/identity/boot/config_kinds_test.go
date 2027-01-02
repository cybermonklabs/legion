package boot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
)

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
	if len(boot.AccountForms()) == 0 || len(boot.AccountForms()) > len(boot.Kinds()) {
		t.Errorf("boot.AccountForms() = %v and boot.Kinds() = %v: each form belongs to a kind this build holds", boot.AccountForms(), boot.Kinds())
	}
}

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
