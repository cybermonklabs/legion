package secrets_test

import (
	"log/slog"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
		logtest.AwaitLogged(t, &logged, "the log line about the key version's public key", want)
		line := lineOf(logged.String(), want)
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
	var minted secrets.Minted
	var err error
	testwait.Returns(t, "the release, whose key version's public key is never read, to answer", func() {
		minted, err = r.mint(t.Context(), kmsVersion(1), t)
	})
	mintedAcme(t, minted, err)
}
