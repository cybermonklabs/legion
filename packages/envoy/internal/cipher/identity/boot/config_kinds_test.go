package boot_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

func TestConfigKindsAreRegistered(t *testing.T) {
	if os.Getenv("CIPHER_BOOT_EXPECT_NO_AWS") == "1" && awsAccountsCompiled {
		t.Fatal("the no-AWS test target compiled the AWS-enabled test variant")
	}
	checkConfigAccountKinds(t)
}

func checkConfigAccountKinds(t *testing.T) {
	t.Helper()
	for _, c := range []struct {
		account string
		want    identity.Account
	}{
		{
			"system:serviceaccount:example-ns:example-worker",
			identity.Account{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-ns:example-worker"},
		},
		{
			"google:example-fleet@example-project.iam.gserviceaccount.com",
			identity.Account{Kind: google.Kind, Address: "example-fleet@example-project.iam.gserviceaccount.com"},
		},
	} {
		got, err := config.ParseAccount("BROKER_API_ACCOUNTS", "listener="+c.account, c.account)
		if err != nil || got != c.want {
			t.Errorf("ParseAccount(%s) = %+v, %v, want %+v", c.account, got, err, c.want)
		}
		if !slices.Contains(boot.Kinds(), got.Kind) {
			t.Errorf("ParseAccount(%s).Kind = %q, which boot.Kinds() %v does not hold", c.account, got.Kind, boot.Kinds())
		}
	}
	wantForms := []string{"system:serviceaccount:<namespace>:<name>", "google:<service account email>"}
	const awsForm = "<IAM role ARN>"
	if awsAccountsCompiled {
		wantForms = append(wantForms, awsForm)
	}
	forms := boot.AccountForms()
	slices.Sort(forms)
	slices.Sort(wantForms)
	if !slices.Equal(forms, wantForms) {
		t.Errorf("advertised account forms = %v, want %v", forms, wantForms)
	}
	const unknown = "unknown:fixture"
	got, err := config.ParseAccount("BROKER_API_ACCOUNTS", "listener="+unknown, unknown)
	if !errors.Is(err, boot.ErrAccountForm) || got != (identity.Account{}) {
		t.Fatalf("ParseAccount(%s) = %+v, %v, want no account and an account-form refusal", unknown, got, err)
	}
	for _, form := range wantForms {
		if !strings.Contains(err.Error(), form) {
			t.Errorf("ParseAccount(%s) refused without the supported form %q: %v", unknown, form, err)
		}
	}
	if !awsAccountsCompiled && strings.Contains(err.Error(), awsForm) {
		t.Errorf("ParseAccount(%s) advertised an IAM role form in a build without AWS: %v", unknown, err)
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
