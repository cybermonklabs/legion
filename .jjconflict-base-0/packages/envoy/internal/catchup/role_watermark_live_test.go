//go:build natslive

package catchup_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A replica reads a role mailbox subject's sweep watermark through the reader its Config binds.
// With none bound it answers errNoSweepWatermarkReader, so a role predecessor that only the
// watermark explains answers unavailable rather than pass as swept. With the stand-in bound it
// answers, for a subject set to 40, 40, and for a subject set to fail, the stand-in's error.
func TestASweepWatermarkReadAnswersTheBoundReaderOrNone(t *testing.T) {
	r := newRig(t, rigConfig{storeRoom: 8 << 20})
	set, failing := roleMailbox(t, "watermarked"), roleMailbox(t, "failing")
	unbound := r.start("unbound", 0, replicaConfig{})
	if watermark, err := catchup.SweepWatermarkForTest(unbound.service, testwait.Context(t), set); !errors.Is(err, catchup.ErrNoSweepWatermarkReader) {
		t.Errorf("a replica with no sweep-watermark reader read %s's watermark as %d (%v), want %v", set, watermark, err, catchup.ErrNoSweepWatermarkReader)
	}

	watermarks := catchuptest.NewSweepWatermarks()
	watermarks.Set(set, 40)
	refused := errors.New("the role service refused the sweep-watermark request")
	watermarks.Fail(failing, refused)
	bound := r.start("bound", 0, replicaConfig{sweepWatermarks: watermarks})
	if watermark, err := catchup.SweepWatermarkForTest(bound.service, testwait.Context(t), set); err != nil || watermark != 40 {
		t.Errorf("a replica with the stand-in bound read %s's watermark as %d (%v), want 40", set, watermark, err)
	}
	if watermark, err := catchup.SweepWatermarkForTest(bound.service, testwait.Context(t), failing); !errors.Is(err, refused) {
		t.Errorf("a replica with the stand-in bound read %s's watermark as %d (%v), want the stand-in's error %v", failing, watermark, err, refused)
	}
}

// roleMailbox is the role mailbox subject of role under catchuptest.CopyProject.
func roleMailbox(t *testing.T, role string) string {
	t.Helper()
	subject, err := native.RoleMailboxSubject(catchuptest.CopyProject, role)
	if err != nil {
		t.Fatalf("the role mailbox subject of %s: %v", role, err)
	}
	return subject
}
