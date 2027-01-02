//go:build !cipher_no_aws_roles

package boot_test

import (
	"maps"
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

func TestAmazonMachineServicesFollowEachGeneration(t *testing.T) {
	const (
		kept = "arn:aws:iam::111122223333:role/workloads/kept"
		gone = "arn:aws:iam::111122223333:role/workloads/gone"
		next = "arn:aws:iam::111122223333:role/workloads/next"
	)
	read := func(roles string) boot.Settings {
		t.Helper()
		env := map[string]string{
			"BROKER_AWS_OIDC_ISSUER":   "https://issuer.example",
			"BROKER_AWS_OIDC_AUDIENCE": "broker",
			"BROKER_AWS_MACHINE_ROLES": roles,
		}
		settings, err := boot.Load(func(name string) string { return env[name] })
		if err != nil {
			t.Fatal(err)
		}
		return settings
	}
	served := read("worker=" + kept + " worker=" + gone)
	candidate := read("candidate=" + kept + " candidate=" + next)
	shared, omitted := served.WithMachinesOf(candidate)
	for _, check := range []struct {
		name     string
		settings boot.Settings
		want     map[string]string
	}{
		{"served", served, map[string]string{kept: "worker", gone: "worker"}},
		{"candidate", candidate, map[string]string{kept: "candidate", next: "candidate"}},
		{"shared verifier", shared, map[string]string{kept: "worker", gone: "worker", next: "candidate"}},
	} {
		if got := check.settings.MachineServices(); !maps.Equal(got, check.want) {
			t.Errorf("%s role services = %v, want %v", check.name, got, check.want)
		}
	}
	if len(omitted) != 0 {
		t.Errorf("shared verifier omitted roles %v", omitted)
	}
}
