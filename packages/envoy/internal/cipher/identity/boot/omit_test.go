package boot

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
)

// WithoutKind is withoutKind for the package's external test files (boot_test), which drive
// config.Load and so cannot live in this package: config imports boot. It is declared in a test
// file, so it is compiled into this package's test binary alone and exists in no build of the
// broker.
var WithoutKind = withoutKind

// withoutKind takes kind's provider out of this build's registry for the rest of t and puts the
// whole list back afterwards, so a test can read what a build made with -tags cipher_no_<kind>
// reads: the forms, the refusals and the settings of the providers that are left. It is in the
// package rather than exported, so no production caller can reach it; the registry itself stays
// what each provider's init built.
func withoutKind(t *testing.T, kind string) {
	t.Helper()
	whole := slices.Clone(entries)
	left := make([]entry, 0, len(whole))
	for _, e := range whole {
		if string(e.kind) != kind {
			left = append(left, e)
		}
	}
	if len(left) == len(whole) {
		t.Fatalf("this build holds no %s provider to leave out; it holds %v", kind, Kinds())
	}
	entries = left
	t.Cleanup(func() { entries = whole })
}

// TestABuildWithoutTheGoogleProviderReadsNoGoogleAccount is the acceptance of a build made with
// -tags cipher_no_google, read through the settings an operator writes: with Google's
// registration left out, a google: account is of no form this build reads, and the unknown-form
// refusal names the Kubernetes form alone. A build that kept an omitted provider's account form
// would admit an account no verifier of this build could ever answer.
func TestABuildWithoutTheGoogleProviderReadsNoGoogleAccount(t *testing.T) {
	const account = "google:example-fleet@example-project.iam.gserviceaccount.com"
	if _, err := ParseAccount("BROKER_API_ACCOUNTS", "listener="+account, account); err != nil {
		t.Fatalf("the whole build refuses %s (%v); this test needs it taken", account, err)
	}
	withoutKind(t, "google")
	if forms := AccountForms(); len(forms) != 1 || forms[0] != "system:serviceaccount:<namespace>:<name>" {
		t.Fatalf("without the google provider the forms are %v, want the Kubernetes form alone", forms)
	}
	refusal := AccountFormError()
	if got, want := refusal.Error(), "config: an account is system:serviceaccount:<namespace>:<name>"; got != want {
		t.Errorf("the unknown-form refusal reads\n  %q\nwant\n  %q", got, want)
	}
	if _, err := ParseAccount("BROKER_API_ACCOUNTS", "listener="+account, account); err == nil || err.Error() != refusal.Error() {
		t.Errorf("ParseAccount(%s) without the google provider = %v, want %q", account, err, refusal)
	}
}

// TestOnlyThePodProvidersKindIsAPodsKind holds the rule a proof-frontier entry of
// BROKER_NATS_SERVICES and the NATS auth service admit a pod's account by (IsPodKind): the whole
// build takes the kubernetes kind alone, never the empty kind or another provider's, and a build
// made with -tags cipher_no_kubernetes takes no kind at all, so an account of no kind is refused
// there too.
func TestOnlyThePodProvidersKindIsAPodsKind(t *testing.T) {
	others := []identity.Kind{"", "google", "github"}
	if !IsPodKind("kubernetes") {
		t.Fatal("IsPodKind(kubernetes) is false in the whole build, want true")
	}
	for _, kind := range others {
		if IsPodKind(kind) {
			t.Errorf("IsPodKind(%q) is true in the whole build, want true for kubernetes alone", kind)
		}
	}
	withoutKind(t, "kubernetes")
	for _, kind := range append(others, "kubernetes") {
		if IsPodKind(kind) {
			t.Errorf("IsPodKind(%q) is true without the kubernetes provider, want false for every kind", kind)
		}
	}
}
