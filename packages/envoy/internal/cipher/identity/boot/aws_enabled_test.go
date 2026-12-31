//go:build !cipher_no_aws

package boot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
)

const awsAccountsCompiled = true

func TestBuildWithAWSRegistersIAMRoles(t *testing.T) {
	const role = "arn:aws:iam::111122223333:role/workloads/example"
	account, err := config.ParseAccount("BROKER_API_ACCOUNTS", "listener="+role, role)
	if want := (identity.Account{Kind: "aws", Address: role}); err != nil || account != want {
		t.Fatalf("ParseAccount(%s) = %+v, %v, want %+v", role, account, err, want)
	}
	if !slices.Contains(boot.Kinds(), account.Kind) {
		t.Errorf("ParseAccount(%s) returned a kind that is not registered: %q", role, account.Kind)
	}
}
