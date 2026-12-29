package runtime

import (
	"slices"
	"testing"
)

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
