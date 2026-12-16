package secrets_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/kmssign"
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

// TestACheckedBindingLogsItsKeyVersionsFingerprint: a binding's passing check logs its line, and
// then a line with the fingerprint of its key version's public key, the one GitHub shows for the
// App's key (kmssign.Client.Fingerprint). Where Cloud KMS refuses the public key, the release still
// mints, the check's line is still written, and a WARN line names the key version and the refusal
// in place of the fingerprint's: GET /app is the proof, and the fingerprint only names the key.
// Named revert: fail the release on a public key it cannot read, and the second row mints nothing;
// log no fingerprint, and the first row waits for it in vain.
//
// It runs alone, not beside the package's other tests: the lines it reads are the process's
// default log, which the other github-app-kms tests write the same lines to.
func TestACheckedBindingLogsItsKeyVersionsFingerprint(t *testing.T) {
	for _, refused := range []bool{false, true} {
		var logged logtest.Buffer
		logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
		r := newKMSRig(t)
		if refused {
			r.kms.RefusePublicKey(codes.PermissionDenied)
		}
		minted, err := r.mint(t.Context(), kmsVersion(1), t)
		mintedAcme(t, minted, err)
		want := secrets.KMSPublicKeyFingerprintMessage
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

// TestAPublicKeyReadThatHangsDoesNotHoldTheRelease: a release whose binding's check passes while
// Cloud KMS does not answer the public key mints within its own deadline: the read runs beside the
// release, on a bound of its own. Named revert: read the public key on the release's own context
// before it goes on, and the release spends its deadline waiting and then fails.
func TestAPublicKeyReadThatHangsDoesNotHoldTheRelease(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	r.app.KMS.Signers.(*kmssign.Client).Timeout = 20 * time.Second
	r.kms.SetPublicKeyFault(kmssigntest.Hang)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	minted, err := r.mint(ctx, kmsVersion(1), t)
	mintedAcme(t, minted, err)
}
