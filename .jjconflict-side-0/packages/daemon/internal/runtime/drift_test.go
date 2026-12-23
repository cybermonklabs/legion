package runtime

import (
	"slices"
	"testing"
)

// A round's reasons are read by kind and logged by kind: Breaks is whether any reason is of a kind
// that breaks, Kinds names each reason's kind in order, once, and String is the phrases as a
// round's terms record them: each reason of a kind that breaks first, starting with BreakingDrift,
// then each reason of a kind that drains, carrying no mark (RoundReasons), so the terms open on the
// mark exactly where a reason breaks (Breaks).
func TestDriftReasonsAreReadByKind(t *testing.T) {
	draining := DriftReasons{{Kind: DriftImage, Text: "image a, now b"}, {Kind: DriftLeakCheck, Text: "leak check x, now y"}}
	if draining.Breaks() {
		t.Errorf("reasons %v break, want none to: each drains", draining)
	}
	if got, want := draining.String(), "image a, now b, leak check x, now y"; got != want {
		t.Errorf("terms of reasons that only drain = %q, want %q, with no marker", got, want)
	}
	mixed := append(slices.Clone(draining), DriftReason{Kind: DriftAccount, Text: "account a, now b"}, DriftReason{Kind: DriftImage, Text: "image c, now d"})
	if !mixed.Breaks() {
		t.Errorf("reasons %v do not break, want them to: the account breaks", mixed)
	}
	if got, want := mixed.Kinds(), []DriftKind{DriftImage, DriftLeakCheck, DriftAccount}; !slices.Equal(got, want) {
		t.Errorf("kinds = %v, want %v", got, want)
	}
	if got, want := mixed.String(), "[breaks the pod] account a, now b, image a, now b, leak check x, now y, image c, now d"; got != want {
		t.Errorf("terms = %q, want %q", got, want)
	}
	if !Breaks(mixed.String()) || Breaks(draining.String()) {
		t.Errorf("Breaks(%q) = %t and Breaks(%q) = %t, want the terms to open on the mark exactly where a reason breaks",
			mixed.String(), Breaks(mixed.String()), draining.String(), Breaks(draining.String()))
	}
	if BreakingDrift != "[breaks the pod] " {
		t.Errorf("BreakingDrift = %q, want the marker the round's terms read, %q", BreakingDrift, "[breaks the pod] ")
	}
}

// One phrase is one reason: Union adds each reason whose phrase the reasons do not hold yet, in
// order, and a phrase held under a kind that drains takes the kind that breaks where a later read
// gives it one, since the pod breaks for the role that read gave it (the exchange identity read
// for two roles, one of whose launches is refused). A phrase held under a kind that breaks keeps it.
func TestDriftReasonsUnionKeepsOnePhraseOnce(t *testing.T) {
	const exchange = "agent-secrets-exchange (unset), now audience=a expiry=3600s path=token"
	served := DriftReason{Kind: DriftExchangeIdentityServed, Text: exchange}
	refused := DriftReason{Kind: DriftExchangeIdentity, Text: exchange}
	image := DriftReason{Kind: DriftImage, Text: "image a, now b"}
	got := DriftReasons{image, served}.Union(image, refused)
	if want := (DriftReasons{image, refused}); !slices.Equal(got, want) {
		t.Errorf("union = %+v, want %+v", got, want)
	}
	if again := got.Union(served); !slices.Equal(again, got) {
		t.Errorf("union of a breaking phrase with its draining read = %+v, want it kept breaking, %+v", again, got)
	}
}
