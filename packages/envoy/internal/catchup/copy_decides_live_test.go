//go:build natslive

package catchup_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// copyDecidesW is case (t)'s public project W, which N's token does not list.
const copyDecidesW = "PROJW"

// copyCase is a visibility case for case (t): N, whose public scope lists A alone, the direct copies
// of A and of W in x's mailbox, and a replica that tells each copy it applies.
type copyCase struct {
	*visibilityCase
	c         *client
	passes    *passesApplied
	listed, w uint64
}

func newCopyCase(t *testing.T) *copyCase {
	t.Helper()
	v := newVisibilityCase(t)
	cc := &copyCase{visibilityCase: v, passes: &passesApplied{}, listed: v.direct(visibilityListed), w: v.direct(copyDecidesW)}
	v.r.start("a", 0, cc.passes.config("a", &logLines{}))
	cc.c = v.r.client(1, v.n)
	return cc
}

// wPublic stores a copy alone (copyAlone) that names W read and public and covers a message stored
// at coveredAt, or ENVOY_NOTIFICATIONS' newest message where coveredAt is zero, and waits until the
// replica has applied it.
func (cc *copyCase) wPublic(coveredAt time.Time) {
	cc.t.Helper()
	seq := cc.copyAlone(coveredAt, passLine(copyDecidesW, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	cc.passes.await(cc.t, "a", cc.r.writer.ControlIdentity(), seq)
}

// Case (t)'s rows for originVisibility, through N's merged read: N has public scope, and its token
// does not list the public project W. A copy decides W's visibility only while both identities that
// it names, ENVOY_CONTROL's and ENVOY_NOTIFICATIONS's, are current and its covered stored time is at
// most 60 seconds before the newest message of ENVOY_NOTIFICATIONS; when it landed decides nothing.
//
// In the first run, after a message is stored, a copy alone names W public and covers a message 61
// seconds before it, landing within 60 seconds after it: W's copy is not sent. The next copy covers a
// message 59 seconds before it: W's copy is sent. In each later run a fresh copy names W public and
// W's copy is sent, and then the copy names an identity that is not current, so it decides nothing
// and W's copy is not sent: after ENVOY_CONTROL takes another identity, and after
// ENVOY_NOTIFICATIONS is restored in place under another identity.
func TestACopyDecidesOnlyWhileFreshAndUnderBothIdentities(t *testing.T) {
	t.Run("covered stored time", func(t *testing.T) {
		cc := newCopyCase(t)
		newest, newestAt := cc.notification(1)
		cc.wPublic(newestAt.Add(-61 * time.Second))
		if landed := lastCopyAt(cc.r).Sub(newestAt); landed <= 0 || landed > 60*time.Second {
			t.Fatalf("the copy landed %s after the newest message, want within 60 seconds after it", landed)
		}
		if got := cc.view(cc.c, newest); !slices.Equal(got, []uint64{cc.listed}) {
			t.Errorf("under a copy covering a message 61 seconds before the newest, N's merged view handled %v, want the copy of A %d alone, not the copy of W %d", got, cc.listed, cc.w)
		}
		cc.wPublic(newestAt.Add(-59 * time.Second))
		if got, want := cc.view(cc.c, newest), []uint64{cc.listed, cc.w}; !slices.Equal(got, want) {
			t.Errorf("under a copy covering a message 59 seconds before the newest, N's merged view handled %v, want the copies of A and W %v", got, want)
		}
	})

	t.Run("an earlier identity of ENVOY_CONTROL", func(t *testing.T) {
		cc := newCopyCase(t)
		newest, _ := cc.notification(1)
		cc.wPublic(time.Time{})
		if got, want := cc.view(cc.c, newest), []uint64{cc.listed, cc.w}; !slices.Equal(got, want) {
			t.Fatalf("under a fresh copy naming W public, N's merged view handled %v, want the copies of A and W %v", got, want)
		}
		cc.r.writer.SetControlIdentity(id.New())
		cc.passes.await(t, "a", cc.r.writer.ControlIdentity(), cc.r.writer.LastCopy())
		if got := cc.view(cc.c, newest); !slices.Equal(got, []uint64{cc.listed}) {
			t.Errorf("under a copy naming an earlier identity of %s, N's merged view handled %v, want the copy of A %d alone, not the copy of W %d", native.ControlStream, got, cc.listed, cc.w)
		}
	})

	t.Run("an earlier identity of ENVOY_NOTIFICATIONS", func(t *testing.T) {
		cc := newCopyCase(t)
		newest, _ := cc.notification(1)
		cc.wPublic(time.Time{})
		if got, want := cc.view(cc.c, newest), []uint64{cc.listed, cc.w}; !slices.Equal(got, want) {
			t.Fatalf("under a fresh copy naming W public, N's merged view handled %v, want the copies of A and W %v", got, want)
		}
		cc.r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
			RecoveryID: "test-written-restore-after-the-copy", PreviousStreamID: cc.r.writer.NotificationsIdentity(),
			StreamID: "notifications-after-the-copy", RestoredThrough: cc.r.streamInfo(bus.Stream).State.LastSeq,
		})
		if got := cc.view(cc.c, newest); !slices.Equal(got, []uint64{cc.listed}) {
			t.Errorf("under a copy naming an earlier identity of %s, N's merged view handled %v, want the copy of A %d alone, not the copy of W %d", bus.Stream, got, cc.listed, cc.w)
		}
	})
}
