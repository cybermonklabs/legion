package proof

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/jws/jwstest"
)

func TestAJSONSerializedProofIsRefused(t *testing.T) {
	base, compact, thumbprint := fixture(t)
	ctx := context.Background()
	now := time.Now()
	verify := func(t *testing.T, text string) (Subject, error) {
		t.Helper()
		// Each serialization gets an independent replay store. A compact control must not
		// make the same signed JSON proof fail only because its jti was already spent.
		seen := map[string]bool{}
		v := *base
		v.Replay = func(_ context.Context, jti string, _ time.Time) (bool, error) {
			fresh := !seen[jti]
			seen[jti] = true
			return fresh, nil
		}
		return v.Verify(ctx, text, "POST", "https://secrets.test/v1/requests", now)
	}
	for name, text := range jwstest.CompactControls(t, compact) {
		t.Run(name, func(t *testing.T) {
			subject, err := verify(t, text)
			if err != nil || subject.EnrollmentID != "enr-1" || subject.LauncherID != "" || subject.Thumbprint != thumbprint {
				t.Fatalf("compact proof did not authenticate its enrollment: %+v, %v", subject, err)
			}
		})
	}
	for name, text := range jwstest.JSONSerializations(t, compact) {
		t.Run(name, func(t *testing.T) {
			_, err := verify(t, text)
			if err == nil {
				t.Fatal("accepted a JSON-serialized proof with the compact control's signed bytes")
			}
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("JSON proof refusal = %v, want ErrInvalid", err)
			}
		})
	}
}
