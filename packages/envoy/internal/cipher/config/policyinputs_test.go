package config

import (
	"bytes"
	"maps"
	"slices"
	"testing"
)

// TestPolicyInputsAndLoadShareOneResolvedDescriptor: Load keeps the descriptor of the one parse it
// shares with LoadPolicyInputs, byte for byte; the settings given no value are named as defaulted;
// and the identity-only parts of the settings, which account proves a service and the audience a
// provider checks, leave the descriptor as it is.
// If this test fails because it is brittle, delete it.
func TestPolicyInputsAndLoadShareOneResolvedDescriptor(t *testing.T) {
	values := validEnv()
	values["BROKER_SERVICES"] = "worker=system:serviceaccount:fixture:worker"
	values["BROKER_SERVICE_LOGINS"] = "launcher=system:serviceaccount:fixture:launcher"
	values["BROKER_SERVICE_ENROLLERS"] = "launcher=worker"
	values["BROKER_VM_SERVICES"] = "vm-worker=fixture-reader@fixture-project.iam.gserviceaccount.com"
	values["BROKER_GOOGLE_OIDC_AUDIENCE"] = "fixture-audience"
	values["BROKER_K8S_OIDC_ISSUER"] = "https://cluster.example"
	values["BROKER_K8S_OIDC_AUDIENCE"] = "fixture-pod-audience"
	inputs, err := LoadPolicyInputs(env(values))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	got, digest, err := cfg.PolicyConfiguration.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	want, wantDigest, err := inputs.Configuration.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) || digest != wantDigest {
		t.Fatalf("Load's descriptor and LoadPolicyInputs' differ:\n%s\n%s", got, want)
	}
	if services := inputs.Configuration.RegisteredServices; !slices.Equal(services, []string{"vm-worker", "worker"}) {
		t.Fatalf("registered services = %v, want BROKER_SERVICES' and BROKER_VM_SERVICES' services", services)
	}
	if enrollers := inputs.Configuration.ServiceEnrollers; !maps.Equal(enrollers, map[string]string{"launcher": "worker"}) {
		t.Fatalf("service enrollers = %v, want the enroller service to its pod service's name", enrollers)
	}
	for _, name := range []string{"BROKER_SECRETS_STORE", "BROKER_UPPERCASE_NAMES", "BROKER_GITHUB_APP_FIELD"} {
		if !slices.Contains(inputs.Defaulted, name) {
			t.Errorf("defaulted lacks %s: %v", name, inputs.Defaulted)
		}
	}
	moved := maps.Clone(values)
	moved["BROKER_SERVICES"] = "worker=system:serviceaccount:another:worker"
	moved["BROKER_GOOGLE_OIDC_AUDIENCE"] = "another-audience"
	other, err := LoadPolicyInputs(env(moved))
	if err != nil {
		t.Fatal(err)
	}
	if _, otherDigest, err := other.Configuration.Descriptor(); err != nil || otherDigest != digest {
		t.Fatalf("an account moved to another namespace for the same service, and another audience, changed the descriptor: %v", err)
	}
}

// TestAnImageDefaultChangesTheSharedPolicyDescriptor: BROKER_UPPERCASE_NAMES left unset takes the
// image's default (uppercaseNamesDefault), and a changed default changes the descriptor, in
// LoadPolicyInputs and in Load alike, since both read the one parse.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it writes the package variable uppercaseNamesDefault.
func TestAnImageDefaultChangesTheSharedPolicyDescriptor(t *testing.T) {
	previous := uppercaseNamesDefault
	t.Cleanup(func() { uppercaseNamesDefault = previous })
	values := validEnv()
	uppercaseNamesDefault = uppercaseNamesOnValue
	first, err := LoadPolicyInputs(env(values))
	if err != nil {
		t.Fatal(err)
	}
	_, before, _ := first.Configuration.Descriptor()
	uppercaseNamesDefault = uppercaseNamesOffValue
	second, err := LoadPolicyInputs(env(values))
	if err != nil {
		t.Fatal(err)
	}
	_, after, _ := second.Configuration.Descriptor()
	cfg, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	_, loaded, _ := cfg.PolicyConfiguration.Descriptor()
	if before == after || after != loaded || !cfg.PolicyConfiguration.UppercaseNamesOff {
		t.Fatalf("the image default was not one default of Load and the descriptor: before %s, after %s, Load's %s, UppercaseNamesOff %t", before, after, loaded, cfg.PolicyConfiguration.UppercaseNamesOff)
	}
}
