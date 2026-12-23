package boot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
)

// TestPolicyServiceBindingsNeedNoIdentityLoader: the providers' service bindings parse from
// BROKER_VM_SERVICES alone, with no audience and no other identity setting read; the full load
// takes that parse rather than parsing the setting again, and keeps the refusal that needs the
// audience; and a binding the provider's parser refuses is refused naming the setting.
func TestPolicyServiceBindingsNeedNoIdentityLoader(t *testing.T) {
	const vm = "worker=fixture-reader@fixture-project.iam.gserviceaccount.com"
	if got := boot.ServiceBindingSettings(); !slices.Equal(got, []string{"BROKER_VM_SERVICES"}) {
		t.Fatalf("the service-binding settings are %v, want BROKER_VM_SERVICES alone", got)
	}
	bindings, err := boot.LoadServiceBindings(func(name string) string {
		if name != "BROKER_VM_SERVICES" {
			t.Fatalf("the service-binding parse read the identity setting %s", name)
		}
		return vm
	})
	if err != nil || !slices.Equal(bindings.Services(), []string{"worker"}) {
		t.Fatalf("bindings = %v, %v", bindings.Services(), err)
	}
	settings, err := boot.LoadWithServiceBindings(func(name string) string {
		if name == "BROKER_VM_SERVICES" {
			t.Fatal("the full load parsed the VM services again")
		}
		if name == "BROKER_GOOGLE_OIDC_AUDIENCE" {
			return "fixture-audience"
		}
		return ""
	}, bindings)
	if err != nil || !slices.Equal(settings.Services(), bindings.Services()) {
		t.Fatalf("the full load did not take the bindings: %v %v", settings.Services(), err)
	}
	_, err = boot.LoadWithServiceBindings(func(name string) string {
		if name == "BROKER_VM_SERVICES" {
			return vm
		}
		return ""
	}, bindings)
	if err == nil || !strings.Contains(err.Error(), "BROKER_VM_SERVICES needs BROKER_GOOGLE_OIDC_AUDIENCE") {
		t.Fatalf("the audience refusal changed: %v", err)
	}
	if _, err := boot.LoadServiceBindings(func(string) string { return "worker=not-an-account" }); err == nil || !strings.Contains(err.Error(), "BROKER_VM_SERVICES") {
		t.Fatalf("a binding the provider refuses was taken: %v", err)
	}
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
