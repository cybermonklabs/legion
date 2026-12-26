package secrets_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/logtest"
)

func lineOf(logged, message string) string {
	for line := range strings.Lines(logged) {
		if strings.Contains(line, message) {
			return line
		}
	}
	return ""
}

// If this test fails because it is brittle, delete it.
func TestACheckedBindingLogsItsKeyVersionsFingerprint(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		var logged logtest.Buffer
		r := newKMSRig(t)
		r.app.Log = slog.New(slog.NewTextHandler(&logged, nil))
		if refused {
			r.kms.RefusePublicKey(codes.PermissionDenied)
		}
		minted, err := r.mint(t.Context(), kmsVersion(1), t)
		mintedAcme(t, minted, err)
		want := secrets.KMSBindingMessage
		if refused {
			want = secrets.KMSPublicKeyUnreadMessage
		}
		var line string
		for deadline := time.Now().Add(10 * time.Second); line == ""; time.Sleep(10 * time.Millisecond) {
			if line = lineOf(logged.String(), want); line == "" && time.Now().After(deadline) {
				t.Fatalf("no line %q was logged within 10 s of the release; the log reads:\n%s", want, logged.String())
			}
		}
		if lineOf(logged.String(), secrets.KMSAppCheckedMessage) == "" {
			t.Fatalf("the check's line was not logged; the log reads:\n%s", logged.String())
		}
		if !refused {
			fingerprint, err := r.kms.Client().Fingerprint(t.Context(), kmsVersion(1))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(line, "level=INFO") || !strings.Contains(line, "public_key_fingerprint="+fingerprint) && !strings.Contains(line, `public_key_fingerprint="`+fingerprint+`"`) || !strings.Contains(line, kmsVersion(1)) {
				t.Fatalf("the fingerprint's line is %q; want an INFO line naming %s and carrying public_key_fingerprint=%s", line, kmsVersion(1), fingerprint)
			}
			continue
		}
		if !strings.Contains(line, kmsVersion(1)) || !strings.Contains(line, "PermissionDenied") || !strings.Contains(line, "level=WARN") {
			t.Fatalf("with the public key refused, the unread line is %q; want a WARN line naming %s and PermissionDenied", line, kmsVersion(1))
		}
	}
}

func TestAPublicKeyReadThatHangsDoesNotHoldTheRelease(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	r.kms.SetPublicKeyFault(kmssigntest.Hang)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	minted, err := r.mint(ctx, kmsVersion(1), t)
	mintedAcme(t, minted, err)
}
