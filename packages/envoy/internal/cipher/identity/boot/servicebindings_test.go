package boot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
)

func TestPolicyServiceBindingsNeedNoIdentityLoader(t *testing.T) {
	vmOnly := func(name string) string {
		if name == "BROKER_VM_SERVICES" {
			return "worker=fixture-reader@fixture-project.iam.gserviceaccount.com"
		}
		return ""
	}
	bindings, err := boot.LoadServiceBindings(vmOnly)
	if err != nil || !slices.Equal(bindings.Services(), []string{"worker"}) {
		t.Fatalf("bindings = %v, %v; want the one service worker", bindings.Services(), err)
	}
	settings, err := boot.LoadWithServiceBindings(func(name string) string {
		if name == "BROKER_GOOGLE_OIDC_AUDIENCE" {
			return "fixture-audience"
		}
		return ""
	}, bindings)
	if err != nil || !slices.Equal(settings.Services(), bindings.Services()) {
		t.Fatalf("the full load with the bindings = %v, %v; want the bindings' services", settings.Services(), err)
	}
	_, err = boot.LoadWithServiceBindings(vmOnly, bindings)
	requireRefusal(t, err, "BROKER_VM_SERVICES", "BROKER_GOOGLE_OIDC_AUDIENCE")
	_, err = boot.LoadServiceBindings(func(string) string { return "worker=not-an-account" })
	requireRefusal(t, err, "BROKER_VM_SERVICES")
}

func TestServiceBindingsRecognizeOnlyListedMachineSubjects(t *testing.T) {
	const account = "fixture-reader@fixture-project.iam.gserviceaccount.com"
	bindings, err := boot.LoadServiceBindings(func(name string) string {
		if name != "BROKER_VM_SERVICES" {
			t.Fatalf("loaded unrelated setting %s", name)
		}
		return "worker=" + account
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ subject, service string }{
		{account + "#key", "worker"},
		{account + "@fixture-project/zone/123#key", "worker"},
		{account, ""},
		{"unlisted@fixture-project.iam.gserviceaccount.com#key", ""},
		{"signin:ada@example.com|" + account + "#key", ""},
	} {
		if got := bindings.MachineService(tc.subject); got != tc.service {
			t.Errorf("MachineService(%q) = %q, want %q", tc.subject, got, tc.service)
		}
	}
}
