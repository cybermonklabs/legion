package boot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
)

// TestThePodProviderAsksTheDecisionEnrollmentAsks: WithPersonPods hands the pod provider the very
// decision of whom a person's pod acts for (podperson.Persons) that it is given, rather than a
// copy, so the value cipherd builds once and hands to enrollment is the one the provider's token
// exchange asks: its roster check, and the settings that name an account (Persons.Named, which
// cipherd fills in newPersons), included. It drives boot alone, not cipherd, which
// cmd/cipherd's TestAPersonsPodActsForItsOwnerWithNoEntry does on the compiled broker. The case
// fails where the provider holds no decision or another.
func TestThePodProviderAsksTheDecisionEnrollmentAsks(t *testing.T) {
	settings, err := boot.Load(func(string) string { return "" })
	if err != nil {
		t.Fatalf("boot.Load: %v", err)
	}
	persons := &podperson.Persons{Issuer: "central", Rosters: map[string]string{"engineering": "engineering@example.com"}}
	settings = settings.WithShared(identity.Shared{}).WithPersonPods(persons)

	pods, held := boot.ConfigOf[kubernetes.Config](settings, kubernetes.Kind)
	if !held {
		t.Fatal("this build holds no pod provider")
	}
	if held, ok := pods.PersonPods.(*podperson.Persons); !ok || held != persons {
		t.Fatalf("the pod provider asks %#v; want the decision enrollment asks, %p", pods.PersonPods, persons)
	}
}
