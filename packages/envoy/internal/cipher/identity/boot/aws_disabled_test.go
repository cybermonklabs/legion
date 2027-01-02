//go:build cipher_no_aws_roles

package boot_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
)

const awsAccountsCompiled = false

func TestBuildWithoutAWSIgnoresItsSettingsAndRefusesItsAccounts(t *testing.T) {
	env := map[string]string{"BROKER_AWS_MACHINE_ROLES": "incomplete-entry"}
	_, err := boot.Load(func(key string) string { return env[key] })
	if err != nil {
		t.Errorf("boot.Load consulted an omitted AWS provider: %v", err)
	}

	const role = "arn:aws:iam::111122223333:role/workloads/example"
	_, err = boot.ParseAccount("BROKER_API_ACCOUNTS", "listener="+role, role)
	var refused *identity.FormError
	if !errors.As(err, &refused) {
		t.Errorf("boot.ParseAccount(%s) = %v, want an account form refusal", role, err)
	}
}
