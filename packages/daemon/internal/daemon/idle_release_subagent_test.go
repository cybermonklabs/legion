package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	idleRigSubagent       = "running-subagent"
	idleRigNothingRunning = "nothing-running"
)

const idleRigHeldPasses = 4

// A session whose host runs a `task` subagent keeps its pod: R1 of dispatch://INFRA-3276, over
// the rig of TestIdleReleaseAndWake (idle_rig_test.go says where each part comes from). The
// role process reports the subagent as the Oh My Pi extension does, `subagent` among the
// background work of its activity report, through the daemon's own route
// (`POST /legion/v1/claims/activity`) into the claim row the idle rule reads; the
// extension's own test pins on the real binary that a running `task` subagent is reported so
// (packages/pi-legion/extensions/legion-session-activity-omp.test.ts).
//
// The session takes its start task's turn, and then its host starts a subagent between turns,
// which the session reports as soon as it reads it. The pod is made quiet past the idle bound and
// the daemon's own idle tick decides it pass after pass: each pass holds it for `background_work`
// with the detail `subagent`, and the release records count those passes as one streak, read
// through the route the `legion` tool's read_release_records posts to. The claim stays live and
// the pod stands for every one of them. When the subagent ends, the session reports that nothing
// runs, and the next pass that reads the pod quiet releases it: the hold stood exactly as long as
// the report did.
func TestIdleReleaseHoldsForARunningSubagent(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, nil, idleRigSubagent)
	issue := rig.issue(idleRigSubagent)
	token := rig.token(issue)
	rig.awaitStartTask(issue)
	rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, Background: []string{"subagent"}})
	rig.awaitReported(token, "subagent")

	held := rig.awaitHeld(issue, idleRigHeldPasses)
	if held.Detail != "subagent" {
		t.Fatalf("the hold of %s is %+v, want the detail subagent: the kinds the session's report named", issue.key, held)
	}
	if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil {
		t.Fatalf("the pod of %s is gone after %d passes that held it", issue.key, held.Passes)
	}
	for _, release := range rig.releaseRecords(issue).Releases {
		if release.Issue == issue.key {
			t.Fatalf("a release of %s was recorded (%+v) while its session reported a running subagent", issue.key, release)
		}
	}

	rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true})
	rig.awaitReported(token, "")
	rig.awaitReleased(issue)

	records := rig.awaitReleaseRecords(issue)
	release := idleRigReleaseOf(t, records, issue)
	streak := false
	for _, hold := range records.Holds {
		if hold.Issue != issue.key || hold.Reason != workflow.IdleHoldBackgroundWork.String() {
			continue
		}
		if hold.Detail != "subagent" {
			t.Errorf("the hold %+v of %s names %q, want subagent: the session reported no other work", hold, issue.key, hold.Detail)
		}
		if hold.At.After(release.At) {
			t.Errorf("the hold %+v of %s was read after its pod was released at %s", hold, issue.key, release.At)
		}
		if hold.ID == held.ID {
			streak = true
			if hold.Passes < held.Passes {
				t.Errorf("the streak of %s counts %d passes, fewer than the %d it had counted while the subagent ran", issue.key, hold.Passes, held.Passes)
			}
		}
	}
	if !streak {
		t.Errorf("the release records of %s no longer hold the streak %+v that kept its pod", issue.key, held)
	}
	rig.kube.requireServed(t)
}

// The control of TestIdleReleaseHoldsForARunningSubagent: the same rig and the same session,
// reporting through the same route after the same turn, with nothing running. Once the pod is
// quiet past the idle bound the daemon's idle tick releases it, and nothing held it for
// background work on the way.
func TestIdleReleaseReleasesASessionWithNothingRunning(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, nil, idleRigNothingRunning)
	issue := rig.issue(idleRigNothingRunning)
	token := rig.token(issue)
	rig.awaitStartTask(issue)
	rig.awaitReported(token, "")

	rig.awaitReleased(issue)

	records := rig.awaitReleaseRecords(issue)
	release := idleRigReleaseOf(t, records, issue)
	if len(release.Roles) != 1 || release.Roles[0] != string(issue.role) {
		t.Errorf("the release of %s suspended %v, want its one role %s", issue.key, release.Roles, issue.role)
	}
	for _, hold := range records.Holds {
		if hold.Issue == issue.key && hold.Reason == workflow.IdleHoldBackgroundWork.String() {
			t.Errorf("the pod of %s was held for background work (%+v), want no such hold: its session reported nothing running", issue.key, hold)
		}
	}
	rig.kube.requireServed(t)
}

func (r *idleWakeRig) awaitStartTask(issue idleRigIssue) {
	r.t.Helper()
	idleRigEventually(r.t, "the start task of "+issue.key+"'s role", func() bool {
		return len(r.agents.prompts(issue.key, string(issue.role))) > 0
	})
}

func (r *idleWakeRig) awaitHeld(issue idleRigIssue, passes int64) api.HoldRecord {
	r.t.Helper()
	token := r.token(issue)
	var held api.HoldRecord
	var quieted time.Time
	idleRigEventually(r.t, "the pod of "+issue.key+" held for background work over passes of the idle tick", func() bool {
		if time.Since(quieted) > 2*time.Second {
			quieted = time.Now()
			r.quiet()
		}
		if state := r.api.claim(token); !idleRigWorking(state.State) {
			r.t.Fatalf("%s is %s (suspended by %q) while its session reports background work, want it live and its pod kept",
				issue.key, state.State, state.SuspendedBy)
		}
		for _, hold := range r.releaseRecords(issue).Holds {
			if hold.Issue == issue.key && hold.Reason == workflow.IdleHoldBackgroundWork.String() && hold.Passes >= passes {
				held = hold
				return true
			}
		}
		return false
	})
	return held
}

func (r *idleWakeRig) awaitReported(token claim.Token, kinds string) {
	r.t.Helper()
	idleRigEventually(r.t, fmt.Sprintf("the report of %s naming background work %q", token, kinds), func() bool {
		var background bool
		var held string
		err := r.pool.QueryRow(context.Background(),
			`select activity_background, activity_kinds from claims where token = $1 and activity_at is not null`,
			string(token)).Scan(&background, &held)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			r.t.Fatalf("read the activity report of %s: %v", token, err)
		}
		return background == (kinds != "") && held == kinds
	})
}

func (r *idleWakeRig) awaitReleaseRecords(issue idleRigIssue) store.PodReleaseRecords {
	r.t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, r.cfg.PostgresDSN)
	if err != nil {
		r.t.Fatalf("open the store to read the release records: %v", err)
	}
	defer st.Close()
	var records store.PodReleaseRecords
	idleRigEventually(r.t, "the record of the release of "+issue.key+"'s pod", func() bool {
		read, err := st.PodReleaseRecords(ctx, r.project, time.Time{})
		if err != nil {
			r.t.Fatalf("read the release records: %v", err)
		}
		records = read
		return slices.ContainsFunc(read.Releases, func(release store.PodRelease) bool { return release.Issue == issue.key })
	})
	return records
}

func idleRigReleaseOf(t *testing.T, records store.PodReleaseRecords, issue idleRigIssue) store.PodRelease {
	t.Helper()
	var releases []store.PodRelease
	for _, release := range records.Releases {
		if release.Issue == issue.key {
			releases = append(releases, release)
		}
	}
	if len(releases) != 1 {
		t.Fatalf("the releases of %s are %+v, want the one the idle tick made", issue.key, releases)
	}
	return releases[0]
}
