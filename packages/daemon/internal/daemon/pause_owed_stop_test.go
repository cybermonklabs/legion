package daemon

import (
	"fmt"
)

// The rig helpers the pause-stop tests share. sg6's owed-stop cases (a)-(g), which checked a stop
// that the claim's machine owes the store (supervise.ClaimView.OwedStops) holding the round's pod
// while a pause stands, are not on A: A has no machine-side pause-stop transaction and no
// during-pause hold of a pod. A stop covers a pod once the store holds its row, open or ended
// `stopped` (store's pauseStopPodsQuery), as pause_stopped_work_test.go and
// pause_stop_record_fence_test.go check.

// pauseLegion opens a pause of LEGION at the rig's clock, as the operator's pause writes its row
// (insertLegionPause), raises flag to it, and answers its id. It answers an error rather than
// failing the test, so a hook on a machine's goroutine may call it.
func (r *podUpdateRig) pauseLegion(flag *orderPause) (int64, error) {
	id, err := insertLegionPause(r.pool, r.clock.Now())
	if err != nil {
		return 0, fmt.Errorf("pause LEGION: %w", err)
	}
	flag.id.Store(id)
	return id, nil
}

// mustPause is pauseLegion on the test's goroutine.
func (r *podUpdateRig) mustPause(flag *orderPause) int64 {
	r.t.Helper()
	pause, err := r.pauseLegion(flag)
	if err != nil {
		r.t.Fatal(err)
	}
	return pause
}

// resumeLegion ends pause at the rig's clock, as the operator's resume ends it (endLegionPause),
// and drops flag.
func (r *podUpdateRig) resumeLegion(flag *orderPause, pause int64) {
	r.t.Helper()
	endLegionPause(r.t, r.pool, pause, r.clock.Now())
	flag.id.Store(0)
}

// readScopes is each read of the pod's workspace the runtime was asked for, in order: "through" a
// role's process (WorkspaceWork, named by the slot of the claim it reads through), or by the pod's
// launcher (PodWorkspaceWork). On A every launcher read counts every head of the disk, so the
// launcher's reads are one kind; which scope the daemon asked of a read its lines name
// (workspaceReadScope).
func (r *podUpdateRig) readScopes() []string {
	var scopes []string
	for _, call := range r.rt.Calls() {
		switch call.Method {
		case "WorkspaceWork":
			agent, _ := call.Token.Slot()
			scopes = append(scopes, "through the "+string(agent))
		case "PodWorkspaceWork":
			scopes = append(scopes, "launcher")
		}
	}
	return scopes
}

// podDeletions is the method of every deletion of the pod the runtime made, in order: a
// replacement through a process (ReplacePod), one by issue (ReplaceIssuePod), and a launch's
// replacement of the round's pod (ReplaceRoundPodAtLaunch). A call a last word refused deletes
// nothing and is not one.
func (r *podUpdateRig) podDeletions() []string {
	var made []string
	for _, call := range r.rt.Calls() {
		switch call.Method {
		case "ReplacePod", "ReplaceIssuePod", "ReplaceRoundPodAtLaunch":
			made = append(made, call.Method)
		}
	}
	return made
}
