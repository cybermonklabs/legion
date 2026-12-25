package signedrecord_test

import (
	"crypto/ed25519"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
)

func TestTheRetirementWindowsSignatureCoversEachFieldTheOperatorSets(t *testing.T) {
	public, key := newKey(t)
	keys := []ed25519.PublicKey{public}
	signedAt := time.Date(2026, 12, 25, 1, 2, 3, 456789000, time.UTC)
	sig := sign(t, key, signedrecord.RetirementWindow(7, "open", signedAt))
	if err := signedrecord.Verify(keys, sig, signedrecord.RetirementWindow(7, "open", signedAt.In(time.FixedZone("", 3600)))); err != nil {
		t.Fatalf("the row the operator signed does not verify: %v", err)
	}
	for name, lines := range map[string][]string{
		"another gen":          signedrecord.RetirementWindow(8, "open", signedAt),
		"another state":        signedrecord.RetirementWindow(7, "closed", signedAt),
		"another signing time": signedrecord.RetirementWindow(7, "open", signedAt.Add(time.Microsecond)),
		"the hold row's lines": signedrecord.HoldRow(7, "open", "", signedAt),
	} {
		if err := signedrecord.Verify(keys, sig, lines); !errors.Is(err, signedrecord.ErrBadSignature) {
			t.Errorf("the window's signature over %s answers %v, want ErrBadSignature", name, err)
		}
	}
}
