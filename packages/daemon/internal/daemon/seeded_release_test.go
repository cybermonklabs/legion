package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The fixtures below write the rows and the mark that an automatic release of an earlier daemon
// left behind, so the retained teardown, cancel and recovery paths can be tested. They decide
// nothing: the caller names the claims that release stopped.

// historicalIdleReleaseRows is a live-idle release as that daemon wrote it: the workspace check, one
// `release` stop for each of claims, the first of which is the boundary, and the teardown.
func historicalIdleReleaseRows(view pods.IdleView, claims []store.ReleasedClaim, now time.Time) (store.IdleReleaseMark, error) {
	roles := make([]claim.Role, len(claims))
	for i, c := range claims {
		roles[i] = c.Role
	}
	check, err := checkOf(view, roles)
	if err != nil {
		return store.IdleReleaseMark{}, err
	}
	rows := markRows{issue: view.Issue, act: "release", now: now}
	if err := rows.add(check, false); err != nil {
		return store.IdleReleaseMark{}, err
	}
	for i, c := range claims {
		named, err := record.SuperviseClaimNamed(view.Project, view.Issue, c.Role, c.Token)
		if err != nil {
			return store.IdleReleaseMark{}, fmt.Errorf("name the claim %s's release suspends for its %s: %w", view.Issue, c.Role, err)
		}
		if err := rows.add(record.SuperviseRequest{Op: "release", Tree: view.Tree, Role: c.Role, Claim: named,
			Generation: view.Generation, Reason: "the issue's pod has been idle for the release period"}, i == 0); err != nil {
			return store.IdleReleaseMark{}, err
		}
	}
	if err := rows.add(record.IssueRelease{Tree: view.Tree, Generation: view.Generation,
		TreeGeneration: view.Root.Generation, PodUID: view.PodUID}, false); err != nil {
		return store.IdleReleaseMark{}, err
	}
	return store.IdleReleaseMark{Generation: view.Generation, Role: check.Role, Rows: rows.rows}, nil
}

// historicalUnownedReleaseRows is a release of a pod whose claims had all stopped: the teardown,
// which is its boundary, behind the launcher's workspace check where reads is true. Such a release
// read the disk it deleted and skipped the read of a volume the Sandbox kept.
func historicalUnownedReleaseRows(view pods.IdleView, reads bool, now time.Time) (store.IdleReleaseMark, error) {
	rows := markRows{issue: view.Issue, act: "release", now: now}
	pod := ""
	if reads {
		check := launcherCheck(view)
		check.AllHeads = view.PauseHeld
		pod = check.PodUID
		if err := rows.add(check, false); err != nil {
			return store.IdleReleaseMark{}, err
		}
	}
	if err := rows.add(record.IssueRelease{Tree: view.Tree, Generation: view.Generation,
		TreeGeneration: view.Root.Generation, PodUID: pod}, true); err != nil {
		return store.IdleReleaseMark{}, err
	}
	return store.IdleReleaseMark{Generation: view.Generation, SuspendsNoRole: true, Rows: rows.rows}, nil
}

// seedHistoricalIdleRelease marks a live-idle release of issue that stops each claim of it live now.
func seedHistoricalIdleRelease(t *testing.T, w *workflowRuntime, issue string) {
	t.Helper()
	seedHistoricalRelease(t, w, issue, func(view pods.IdleView, now time.Time) (store.IdleReleaseMark, error) {
		var claims []store.ReleasedClaim
		for _, c := range view.Claims {
			if c.Live() {
				claims = append(claims, store.ReleasedClaim{Token: c.Token, Role: c.Role})
			}
		}
		if len(claims) == 0 {
			return store.IdleReleaseMark{}, fmt.Errorf("%s has no live claim for a live-idle release to stop", issue)
		}
		return historicalIdleReleaseRows(view, claims, now)
	})
}

// seedHistoricalUnownedRelease marks a release of issue that stopped no claim and reads the disk it
// deletes through the pod's launcher.
func seedHistoricalUnownedRelease(t *testing.T, w *workflowRuntime, issue string) {
	t.Helper()
	seedHistoricalRelease(t, w, issue, func(view pods.IdleView, now time.Time) (store.IdleReleaseMark, error) {
		return historicalUnownedReleaseRows(view, true, now)
	})
}

// seedHistoricalKeptVolumeRelease marks a release of issue that stopped no claim and reads nothing,
// as for a Sandbox that keeps the issue's volume.
func seedHistoricalKeptVolumeRelease(t *testing.T, w *workflowRuntime, issue string) {
	t.Helper()
	seedHistoricalRelease(t, w, issue, func(view pods.IdleView, now time.Time) (store.IdleReleaseMark, error) {
		return historicalUnownedReleaseRows(view, false, now)
	})
}

func seedHistoricalRelease(t *testing.T, w *workflowRuntime, issue string, rows func(pods.IdleView, time.Time) (store.IdleReleaseMark, error)) {
	t.Helper()
	now := w.clockNow().UTC()
	pod := w.runningPod(issue)
	marked, err := w.idleStore.ReleaseIdleIssue(context.Background(), w.projectID, issue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		view.PodUID = pod
		return rows(view, now)
	}, nil)
	if err != nil || !marked {
		t.Fatalf("seed the historical release of %s = %t, %v", issue, marked, err)
	}
	w.wakeOutbox(issue, record.OutboxKindSupervise)
}

// newReleasedWithoutProvenanceRig is the idle rig with its implementer suspended `released` and
// no release mark, record or give-up naming it. Historical recovery selects claims by that
// provenance (store's recoveryCandidates), so only a wake brings this claim back: the delivery
// wake and ask tests read that path without a teardown that owes a recovery start of its own.
func newReleasedWithoutProvenanceRig(t *testing.T) *idleRig {
	t.Helper()
	rig := newIdleRig(t)
	if err := rig.machine.Handle(context.Background(), supervise.RequestSuspend{Claim: rig.token, By: supervise.SuspendedByReleased}); err != nil {
		t.Fatalf("suspend the implementer as released: %v", err)
	}
	return rig
}
