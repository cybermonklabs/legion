package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestBlockedIssuesAreNotStartedAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r := startBlockersRig(t)
	cfg, d, rt, baseURL, token, client, fixture, pool, planning, implementation := r.cfg, r.d, r.rt, r.baseURL, r.token, r.client, r.fixture, r.pool, r.planning, r.implementation
	selectPlan, verifyClose, verifiedCloseEvent, launches, workerLaunches := r.selectPlan, r.verifyClose, r.verifiedCloseEvent, r.launches, r.workerLaunches

	blocker := createBlockersIssue(t, baseURL, cfg.Project, "The blocker", "", nil)
	blocked := createBlockersIssue(t, baseURL, cfg.Project, "The blocked root", "", []string{blocker})
	free := createBlockersIssue(t, baseURL, cfg.Project, "The root behind it", "", nil)
	selectPlan(blocker, planning)
	selectPlan(blocked, planning)
	selectPlan(free, planning, implementation)
	testwait.Eventually(t, "Dispatch to read the configured design gate of "+free, func() bool {
		view, err := client.WorkflowSnapshot(t.Context(), free)
		if err != nil {
			t.Fatalf("read the design approval of %s: %v", free, err)
		}
		return view.Approval.Required && !view.Approval.Approved
	})
	for _, key := range []string{blocker, blocked, free} {
		setDispatchStatus(t, baseURL, key, "todo")
	}

	state, body := settled(t, d, "admit the roots nothing blocks and take in the blocked root's todo", func(s api.State) bool {
		_, named := blockedOn(s, blocked)
		return slices.Contains(s.Admission.Active, blocker) && slices.Contains(s.Admission.Active, free) &&
			(slices.Contains(s.Admission.Waiting, blocked) && named || slices.Contains(s.Admission.Active, blocked))
	})
	r.step("a blocked root passed over while a slot stood free:\n%s", body)
	if slices.Contains(state.Admission.Active, blocked) {
		t.Fatalf("Legion admitted %s although %s, the issue it waits on, is not done; active = %v\nstate %s",
			blocked, blocker, state.Admission.Active, body)
	}
	if !slices.Contains(state.Admission.Waiting, blocked) {
		t.Fatalf("Legion dropped %s out of the waiting line %v; a blocked root keeps its place\nstate %s",
			blocked, state.Admission.Waiting, body)
	}
	if waits, ok := blockedOn(state, blocked); !ok || !slices.Equal(waits, []string{blocker}) {
		t.Fatalf("the state's admission.blocked is %v; want %s named as waiting on %s\nstate %s",
			state.Admission.Blocked, blocked, blocker, body)
	}
	if len(state.Admission.Active) >= state.Admission.Cap {
		t.Fatalf("Legion took all %d slots with %v, so no slot stood free while %s was passed over\nstate %s",
			state.Admission.Cap, state.Admission.Active, blocked, body)
	}
	if got := launches(blocked); len(got) != 0 {
		t.Fatalf("Legion launched %v on %s while %s, the issue it waits on, is open; want nothing started before the close\nstate %s",
			got, blocked, blocker, body)
	}

	testwait.Eventually(t, "the daemon to launch the planner of the unblocked control "+blocker, func() bool {
		return slices.Contains(workerLaunches(blocker), claim.RolePlanner)
	})
	awaitDispatchStatus(t, baseURL, blocker, "in_progress")
	setDispatchStatus(t, baseURL, blocker, "backlog")
	state, body = settled(t, d, "release the slot of the blocker moved to backlog", func(s api.State) bool {
		return !slices.Contains(s.Admission.Active, blocker)
	})
	r.step("the blocker moved to backlog is not finished, so the root is still passed over:\n%s", body)
	if slices.Contains(state.Admission.Active, blocked) {
		t.Fatalf("Legion admitted %s when %s went to backlog; only done finishes a blocker\nstate %s", blocked, blocker, body)
	}
	if waits, ok := blockedOn(state, blocked); !ok || !slices.Equal(waits, []string{blocker}) {
		t.Fatalf("the state's admission.blocked is %v after %s went to backlog; want %s still waiting on it\nstate %s",
			state.Admission.Blocked, blocker, blocked, body)
	}
	if got := launches(blocked); len(got) != 0 {
		t.Fatalf("Legion launched %v on %s once %s went to backlog; want nothing started before the close\nstate %s",
			got, blocked, blocker, body)
	}

	setDispatchStatus(t, baseURL, blocker, "in_progress")
	verifyClose(blocker)
	state, body = settled(t, d, "admit the blocked root once its blocker closed", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, blocked)
	})
	r.step("the blocker closed through Dispatch, so the root is admitted:\n%s", body)
	if waits, ok := blockedOn(state, blocked); ok {
		t.Fatalf("%s is admitted and the state still lists it blocked by %v\nstate %s", blocked, waits, body)
	}
	testwait.Eventually(t, "the daemon to launch the planner of "+blocked+" once "+blocker+" closed", func() bool {
		return slices.Contains(launches(blocked), claim.RolePlanner)
	})
	if got := workerLaunches(blocked); !slices.Equal(got, []claim.Role{claim.RolePlanner}) {
		t.Fatalf("%s started workers %v after verified close, want one planner", blocked, got)
	}

	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatalf("the project token of %s: %v", cfg.Project, err)
	}
	architect, err := claim.NewToken(project, free, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect claim token of %s: %v", free, err)
	}
	testwait.Eventually(t, "the daemon to launch the architect of "+free, func() bool {
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect {
				return true
			}
		}
		return false
	})
	registerLaunch(t, d, lastLaunch(t, rt, architect))

	awaitDispatchStatus(t, baseURL, free, "in_progress")
	// The native task path starts the planner at admission (task_reconcile.go's start of the issue's first task), so
	// the planner of free runs before the link below is made. The link then holds what free has not started.
	testwait.Eventually(t, "the daemon to launch the planner of "+free+" at its admission", func() bool {
		return slices.Contains(workerLaunches(free), claim.RolePlanner)
	})
	state, body = settled(t, d, "show the slot Dispatch committed to "+free, func(s api.State) bool {
		return slices.Contains(s.Admission.Active, free) && s.Issues[free].Slot != nil
	})
	committed := *state.Issues[free].Slot
	startedBeforeLink := workerLaunches(free)
	if !slices.Equal(startedBeforeLink, []claim.Role{claim.RolePlanner}) {
		t.Fatalf("%s started %v before the design gate opened, want only its planner", free, startedBeforeLink)
	}
	slotWriter := func() string {
		t.Helper()
		var writer string
		if err := pool.QueryRow(t.Context(), `select xmin::text from slots where issue = $1`, free).Scan(&writer); err != nil {
			t.Fatalf("read the grant transaction of %s: %v", free, err)
		}
		return writer
	}
	committedBy := slotWriter()
	pending := createUnhandedIssue(t, baseURL, cfg.Project, "Database index rollout")
	setDispatchStatus(t, baseURL, pending, "in_progress")
	holdsCommittedSlot := func(when string, s api.State, body string) {
		t.Helper()
		slot := s.Issues[free].Slot
		if !slices.Contains(s.Admission.Active, free) || slot == nil || slot.Index != committed.Index || !slot.AdmittedAt.Equal(committed.AdmittedAt) {
			t.Fatalf("Legion shows %s in active = %v with slot %+v %s; want it to keep slot %d, admitted at %s, which Dispatch "+
				"committed to it: a slot reserves capacity for its issue through its waits\nstate %s",
				free, s.Admission.Active, slot, when, committed.Index, committed.AdmittedAt.Format(time.RFC3339Nano), body)
		}
		if got := slotWriter(); got != committedBy {
			t.Fatalf("%s's slot row was written again %s by transaction %s, want the original grant %s", free, when, got, committedBy)
		}
	}
	keepsCommittedSlot := func(when string, s api.State, body string) {
		t.Helper()
		holdsCommittedSlot(when, s, body)
		if waits, listed := blockedOn(s, free); listed {
			t.Fatalf("Legion lists %s blocked by %v %s while it holds its slot; want it in admission.active alone\nstate %s",
				free, waits, when, body)
		}
	}
	startsNothingNew := func(when string, body string) {
		t.Helper()
		if got := workerLaunches(free); !slices.Equal(got, startedBeforeLink) {
			t.Fatalf("Legion launched the workers %v on %s %s; want only %v, the ones it started at admission, before its link "+
				"to %s: the link holds what %s has not started, and a kept slot needs no second start\nstate %s",
				got, free, when, startedBeforeLink, pending, free, body)
		}
	}
	var linked struct {
		BlockedBy []string `json:"blocked_by"`
		LastSeq   int64    `json:"last_seq"`
	}
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+free, map[string]any{"blocked_by": []string{pending}}, &linked)
	if !slices.Equal(linked.BlockedBy, []string{pending}) {
		t.Fatalf("Dispatch answered the link of %s to %s with blocked_by %v", free, pending, linked.BlockedBy)
	}
	var namedGateClosed []api.BlockedIssue
	judgeGateClosed := func(s api.State) {
		if _, ok := blockedOn(s, free); ok && namedGateClosed == nil {
			namedGateClosed = s.Admission.Blocked
		}
	}
	var shown record.VisibleBlockers
	settled(t, d, "consume the event of "+free+"'s link to "+pending, func(s api.State) bool {
		judgeGateClosed(s)
		shown = keptBlockers(t, pool, cfg.Project)[free]
		return shown.Revision >= linked.LastSeq
	})
	state, body = settled(t, d, "answer its own state", func(api.State) bool { return true })
	judgeGateClosed(state)
	r.step("the daemon consumed the link of %s, in its slot, to %s, keeping Dispatch's answer at revision %d as waiting on %v:\n%s",
		free, pending, shown.Revision, shown.Keys, body)
	if !slices.Equal(shown.Keys, []string{pending}) {
		t.Fatalf("the daemon keeps Dispatch's answer for %s at revision %d as waiting on %v; want %s, the link Dispatch made at sequence %d\nstate %s",
			free, shown.Revision, shown.Keys, pending, linked.LastSeq, body)
	}
	if !slices.Contains(state.Admission.Active, free) || state.Issues[free].Phase != phase.Admitted {
		t.Fatalf("Legion shows %s at %s with active = %v once it consumed the link; want it in its slot at %s, its gate not yet "+
			"registered and its architect writing the design\nstate %s",
			free, state.Issues[free].Phase, state.Admission.Active, phase.Admitted, body)
	}
	if namedGateClosed != nil {
		t.Fatalf("Legion named %s in admission.blocked = %v while its design gate was closed; its architect holds that tree's "+
			"whole work, so the link holds nothing yet\nstate %s", free, namedGateClosed, body)
	}

	if err := registerGateFact(t.Context(), r.daemonFacts, baseURL, token, free, record.DesignStepSpec, dispatchPrimaryArtifact(t, baseURL, free), 1); err != nil {
		t.Fatal(err)
	}
	fixture.approve(dispatchPrimaryArtifact(t, baseURL, free))
	state, body = settled(t, d, "record the design gate of "+free+" open", func(s api.State) bool {
		gate := s.Issues[free].DesignGate
		return gate != nil && gate.ApprovedVersion != nil
	})
	r.step("the state once the design gate of %s, in its slot and linked to %s after its admission, opened:\n%s", free, pending, body)
	if got := state.Issues[free].Phase; got != phase.Admitted {
		t.Fatalf("Legion opened the design gate of %s and left it at %s; want it still at %s with implementation held by %s\nstate %s",
			free, got, phase.Admitted, pending, body)
	}
	keepsCommittedSlot("once its gate opened while it waits on "+pending, state, body)
	startsNothingNew("once its gate opened", body)
	if kept := keptBlockers(t, pool, cfg.Project)[free]; !slices.Equal(kept.Keys, []string{pending}) {
		t.Fatalf("the daemon keeps Dispatch's answer for %s at revision %d as waiting on %v once its gate opened; want %s\nstate %s",
			free, kept.Revision, kept.Keys, pending, body)
	}

	checkImplementerHeld := func(linked bool) {
		t.Helper()
		view, err := client.WorkflowSnapshot(t.Context(), free)
		if err != nil {
			t.Fatalf("read %s's blocked workflow: %v", free, err)
		}
		if !view.Approval.Required || !view.Approval.Approved || linked && !slices.Equal(view.Admission.BlockedBy, []string{pending}) {
			t.Fatalf("%s has approval %+v and admission %+v, want approval and a hold on %s", free, view.Approval, view.Admission, pending)
		}
		action := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "implementer" })
		if action < 0 || view.Tasks[action].Ready || view.Tasks[action].LaunchReady || view.Tasks[action].Attempt != "" {
			t.Fatalf("%s's implementer is missing or can start while it waits on %s: %+v", free, pending, view.Tasks)
		}
	}
	checkImplementerHeld(true)
	setDispatchStatus(t, baseURL, pending, "done")
	state, body = settled(t, d, "mirror the ordinary close of "+pending+" while "+free+" keeps its slot", func(api.State) bool {
		var status string
		if err := pool.QueryRow(t.Context(), `select status from dispatch_issues where key = $1`, pending).Scan(&status); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return false
			}
			t.Fatalf("read the daemon's mirror of %s: %v", pending, err)
		}
		return status == "done"
	})
	checkImplementerHeld(false)
	keepsCommittedSlot("after ordinary close of "+pending, state, body)
	startsNothingNew("after ordinary close of "+pending, body)
	setDispatchStatus(t, baseURL, pending, "in_progress")
	verifyClose(pending)
	closeEvent := verifiedCloseEvent(pending)
	testwait.Eventually(t, "the daemon to start the held implementer in "+free+"'s existing slot once "+pending+" closed", func() bool {
		return slices.Contains(workerLaunches(free), claim.RoleImplementer)
	})
	state, body = settled(t, d, "observe the slot after the implementer starts", func(api.State) bool { return true })
	r.step("the issue %s waited on closed through Dispatch, so %s runs on in the slot it kept:\n%s", pending, free, body)
	keepsCommittedSlot("after the implementer started once "+pending+" closed", state, body)
	if want := append(slices.Clone(startedBeforeLink), claim.RoleImplementer); !slices.Equal(workerLaunches(free), want) {
		t.Fatalf("worker starts after release = %v, want exactly %v", workerLaunches(free), want)
	}
	view, err := client.WorkflowSnapshot(t.Context(), free)
	if err != nil {
		t.Fatalf("read %s's workflow once its implementer started: %v", free, err)
	}
	implementerAttempt := slices.IndexFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.Task == "implementer" && a.Current })
	if implementerAttempt < 0 || !slices.ContainsFunc(view.Attempts[implementerAttempt].Definition.DependencyInputs,
		func(input dispatch.WorkflowDependencyInput) bool {
			return input.Issue == pending && input.Evidence == closeEvent
		}) {
		t.Fatalf("%s's implementer started with attempts %+v; want its current attempt granted on the verified close %s of %s",
			free, view.Attempts, closeEvent, pending)
	}
	granted := view.Revision

	settled(t, d, "keep Dispatch's answer that "+free+" waits on nothing once "+pending+" closed", func(api.State) bool {
		kept := keptBlockers(t, pool, cfg.Project)[free]
		return kept.Revision >= granted && len(kept.Keys) == 0
	})
	state, body = settled(t, d, "answer its state once admission read that "+pending+" closed", func(api.State) bool { return true })
	holdsCommittedSlot("once admission read that "+pending+" closed", state, body)
	if waits, _ := blockedOn(state, free); slices.Contains(waits, pending) {
		t.Fatalf("Legion lists %s blocked by %v once admission read that %s closed; want %s gone from its blockers\nstate %s",
			free, waits, pending, pending, body)
	}
}

// Children that wait on an open issue are held in their tree without a slot while a sibling that waits on nothing
// starts; the close of that issue through Dispatch starts them, in the run their release recorded, and asks nothing
// of the tree's architect.
func TestChildrenHeldOnAnOpenIssueStartAtItsCloseThroughDispatch(t *testing.T) {
	t.Parallel()
	r := startBlockersRig(t)
	cfg, d, rt, baseURL, token, client, fixture, pool, planning, implementation := r.cfg, r.d, r.rt, r.baseURL, r.token, r.client, r.fixture, r.pool, r.planning, r.implementation
	selectPlan, verifyClose, workerLaunches, plannerStarted, noPlannerYet := r.selectPlan, r.verifyClose, r.workerLaunches, r.plannerStarted, r.noPlannerYet

	var state api.State
	var body string
	blocked := createBlockersIssue(t, baseURL, cfg.Project, "Open work the children wait on", "", nil)
	free := createBlockersIssue(t, baseURL, cfg.Project, "The root behind it", "", nil)
	selectPlan(blocked, planning)
	selectPlan(free, planning, implementation)
	testwait.Eventually(t, "Dispatch to read the configured design gate of "+free, func() bool {
		view, err := client.WorkflowSnapshot(t.Context(), free)
		if err != nil {
			t.Fatalf("read the design approval of %s: %v", free, err)
		}
		return view.Approval.Required && !view.Approval.Approved
	})
	for _, key := range []string{blocked, free} {
		setDispatchStatus(t, baseURL, key, "todo")
	}
	settled(t, d, "admit "+blocked+" and "+free, func(s api.State) bool {
		return slices.Contains(s.Admission.Active, blocked) && slices.Contains(s.Admission.Active, free)
	})
	testwait.Eventually(t, "the daemon to launch the planner of "+blocked, func() bool {
		return slices.Contains(workerLaunches(blocked), claim.RolePlanner)
	})
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatalf("the project token of %s: %v", cfg.Project, err)
	}
	architect, err := claim.NewToken(project, free, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect claim token of %s: %v", free, err)
	}
	testwait.Eventually(t, "the daemon to launch the architect of "+free, func() bool {
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect {
				return true
			}
		}
		return false
	})
	registerLaunch(t, d, lastLaunch(t, rt, architect))

	awaitDispatchStatus(t, baseURL, free, "in_progress")
	testwait.Eventually(t, "the daemon to launch the planner of "+free+" at its admission", func() bool {
		return slices.Contains(workerLaunches(free), claim.RolePlanner)
	})
	if err := registerGateFact(t.Context(), r.daemonFacts, baseURL, token, free, record.DesignStepSpec, dispatchPrimaryArtifact(t, baseURL, free), 1); err != nil {
		t.Fatal(err)
	}
	fixture.approve(dispatchPrimaryArtifact(t, baseURL, free))
	_, body = settled(t, d, "record the design gate of "+free+" open", func(s api.State) bool {
		gate := s.Issues[free].DesignGate
		return gate != nil && gate.ApprovedVersion != nil
	})
	r.step("the design gate of %s opened, with %s admitted in a slot of its own:\n%s", free, blocked, body)

	child := createBlockersIssue(t, baseURL, cfg.Project, "The held child", free, []string{blocked})
	dispatchCallAs(t, baseURL, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}, nil, asSession)
	_, body = settled(t, d, "record the child's wait on "+blocked, func(s api.State) bool {
		waits, held := blockedOn(s, child)
		issue := s.Issues[child]
		return held && slices.Equal(waits, []string{blocked}) && issue.Phase == phase.Admitted && issue.Slot == nil && issue.Tree == free
	})
	r.step("the child is recorded and held at %s:\n%s", phase.Admitted, body)

	stalled := createBlockersIssue(t, baseURL, cfg.Project, "Parked schema cleanup", free, []string{blocked})
	ready := createBlockersIssue(t, baseURL, cfg.Project, "Queued logging refactor", free, nil)
	for _, key := range []string{stalled, ready} {
		setDispatchStatus(t, baseURL, key, "backlog")
	}
	state, body = settled(t, d, "mirror "+stalled+" and "+ready+" in backlog", func(api.State) bool {
		for _, key := range []string{stalled, ready} {
			var status string
			if err := pool.QueryRow(t.Context(), `select status from dispatch_issues where key = $1`, key).Scan(&status); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return false
				}
				t.Fatalf("read the daemon's mirror of %s: %v", key, err)
			}
			if status != "backlog" {
				return false
			}
		}
		return true
	})
	for _, key := range []string{stalled, ready} {
		if recorded, ok := state.Issues[key]; ok {
			t.Fatalf("Legion keeps a record of %s at %s while Dispatch shows it in backlog; want none before its release\nstate %s",
				key, recorded.Phase, body)
		}
	}
	r.step("the daemon mirrors %s and %s in backlog and keeps no record of either before the release:\n%s", stalled, ready, body)

	for _, key := range []string{stalled, ready} {
		setDispatchStatus(t, baseURL, key, "todo")
	}
	state, body = settled(t, d, "start the ready child and hold the blocked child", func(s api.State) bool {
		waits, held := blockedOn(s, stalled)
		issue := s.Issues[stalled]
		return held && slices.Equal(waits, []string{blocked}) && issue.Phase == phase.Admitted && issue.Slot == nil &&
			issue.Tree == free && s.Issues[ready].Tree == free && plannerStarted(ready, s)
	})
	if waits, ok := blockedOn(state, ready); ok {
		t.Fatalf("%s started and the state lists it blocked by %v\nstate %s", ready, waits, body)
	}
	releasedRun := map[string]uint64{stalled: state.Issues[stalled].Generation, ready: state.Issues[ready].Generation}

	noPlannerYet("before "+blocked+" closed", child, stalled)
	awaitDispatchStatus(t, baseURL, blocked, "in_progress")
	verifyClose(blocked)
	state, body = settled(t, d, "start the held child once its blocker closed", func(s api.State) bool {
		return plannerStarted(child, s)
	})
	r.step("the released child started once its blocker closed:\n%s", body)
	if waits, ok := blockedOn(state, child); ok {
		t.Fatalf("%s started its planner and the state still lists it blocked by %v\nstate %s", child, waits, body)
	}
	if notices := childStatusNotices(t, pool, child); len(notices) != 0 {
		t.Fatalf("Legion started the held child %s once %s closed and queued its tree's architect the child-status notices %q; "+
			"want none: the start asks nothing of it\nstate %s", child, blocked, notices, body)
	}

	state, body = settled(t, d, "start the held child "+stalled+" once its blocker closed", func(s api.State) bool {
		return plannerStarted(stalled, s)
	})
	for key, run := range releasedRun {
		if got := state.Issues[key].Generation; got != run {
			t.Fatalf("the released child %s is in run %d once its todo event landed; want run %d, the one its release recorded\nstate %s",
				key, got, run, body)
		}
	}
	if !plannerStarted(ready, state) {
		t.Fatalf("the free child %s is no longer admitted with its planner started after the other child's todo\nstate %s", ready, body)
	}
	for _, key := range []string{stalled, ready} {
		setDispatchStatus(t, baseURL, key, "done")
	}
	settled(t, d, "record "+stalled+" and "+ready+" done once a person closed them", func(s api.State) bool {
		return s.Issues[stalled].Phase == phase.Done && s.Issues[ready].Phase == phase.Done
	})
}

// A root that waits on an open issue starts at that issue's close through Dispatch and at nothing else: not when
// a person takes it off the board and back, and not at a controller tick when Legion keeps no record of the
// issue it waits on.
func TestARootWaitingOnAnOpenIssueStartsAtItsCloseAlone(t *testing.T) {
	t.Parallel()
	r := startBlockersRig(t)
	cfg, d, baseURL, pool, planning := r.cfg, r.d, r.baseURL, r.pool, r.planning
	selectPlan, verifyClose, plannerStarted, noPlannerYet := r.selectPlan, r.verifyClose, r.plannerStarted, r.noPlannerYet
	var state api.State
	var body string

	late := createBlockersIssue(t, baseURL, cfg.Project, "Prerequisite work in flight", "", nil)
	selectPlan(late, planning)
	setDispatchStatus(t, baseURL, late, "todo")
	settled(t, d, "admit "+late, func(s api.State) bool {
		return slices.Contains(s.Admission.Active, late)
	})
	awaitDispatchStatus(t, baseURL, late, "in_progress")

	returned := createBlockersIssue(t, baseURL, cfg.Project, "Taken off the board and back", "", []string{late})
	held := func(when string, state api.State, body string) {
		t.Helper()
		if slices.Contains(state.Admission.Active, returned) {
			t.Fatalf("Legion admitted %s %s, though %s, the issue it waits on, is not done and %s never held a slot or ran a "+
				"phase, which is all that would start it whatever its links say; active = %v\nstate %s",
				returned, when, late, returned, state.Admission.Active, body)
		}
		if !slices.Contains(state.Admission.Waiting, returned) {
			t.Fatalf("Legion left %s out of the waiting line %v %s; a blocked root keeps its place\nstate %s",
				returned, state.Admission.Waiting, when, body)
		}
		if waits, ok := blockedOn(state, returned); !ok || !slices.Equal(waits, []string{late}) {
			t.Fatalf("the state's admission.blocked is %v %s; want %s named as waiting on %s\nstate %s",
				state.Admission.Blocked, when, returned, late, body)
		}
		if len(state.Admission.Active) >= state.Admission.Cap {
			t.Fatalf("Legion took all %d slots with %v %s, so its blocker was not all that held %s\nstate %s",
				state.Admission.Cap, state.Admission.Active, when, returned, body)
		}
	}
	setDispatchStatus(t, baseURL, returned, "todo")
	state, body = settled(t, d, "take "+returned+" into its waiting line or a slot", func(s api.State) bool {
		_, named := blockedOn(s, returned)
		return slices.Contains(s.Admission.Active, returned) || (slices.Contains(s.Admission.Waiting, returned) && named)
	})
	r.step("the state once %s, waiting on %s, was handed to Legion:\n%s", returned, late, body)
	held("when it was handed to Legion", state, body)

	setDispatchStatus(t, baseURL, returned, "backlog")
	state, body = settled(t, d, "take "+returned+" out of the waiting line once it went to backlog", func(s api.State) bool {
		return !slices.Contains(s.Admission.Waiting, returned)
	})
	r.step("the waiting root moved to backlog has left the line:\n%s", body)
	if slices.Contains(state.Admission.Active, returned) {
		t.Fatalf("Legion admitted %s when a person moved it to backlog; active = %v\nstate %s", returned, state.Admission.Active, body)
	}
	if waits, ok := blockedOn(state, returned); ok {
		t.Fatalf("%s left the waiting line for backlog and the state still lists it blocked by %v\nstate %s", returned, waits, body)
	}

	setDispatchStatus(t, baseURL, returned, "todo")
	state, body = settled(t, d, "take "+returned+" back once a person set it to todo again", func(s api.State) bool {
		_, named := blockedOn(s, returned)
		return slices.Contains(s.Admission.Active, returned) || (slices.Contains(s.Admission.Waiting, returned) && named)
	})
	r.step("the state once %s, taken off the board, was set back to todo while %s is unfinished:\n%s", returned, late, body)
	held("once a person set it back to todo", state, body)

	noPlannerYet("before "+late+" closed", returned)
	verifyClose(late)
	state, body = settled(t, d, "admit "+returned+" once "+late+" closed", func(s api.State) bool {
		return plannerStarted(returned, s)
	})
	r.step("the late blocker closed through Dispatch, so the root taken off the board and back is admitted:\n%s", body)
	if waits, ok := blockedOn(state, returned); ok {
		t.Fatalf("%s is admitted and the state still lists it blocked by %v\nstate %s", returned, waits, body)
	}

	outside := createUnhandedIssue(t, baseURL, cfg.Project, "External library patch")
	setDispatchStatus(t, baseURL, outside, "in_progress")
	awaiting := createBlockersIssue(t, baseURL, cfg.Project, "Adopt newer dependency release", "", []string{outside})
	setDispatchStatus(t, baseURL, awaiting, "todo")
	state, body = settled(t, d, "take "+awaiting+" into its waiting line or a slot", func(s api.State) bool {
		_, named := blockedOn(s, awaiting)
		return slices.Contains(s.Admission.Active, awaiting) || (slices.Contains(s.Admission.Waiting, awaiting) && named)
	})
	r.step("the state once %s, waiting on %s, which nobody handed to Legion, was handed to Legion:\n%s", awaiting, outside, body)
	if slices.Contains(state.Admission.Active, awaiting) {
		t.Fatalf("Legion admitted %s though %s, the issue it waits on, is in progress; active = %v\nstate %s",
			awaiting, outside, state.Admission.Active, body)
	}
	if waits, ok := blockedOn(state, awaiting); !ok || !slices.Equal(waits, []string{outside}) {
		t.Fatalf("the state's admission.blocked is %v; want %s named as waiting on %s\nstate %s",
			state.Admission.Blocked, awaiting, outside, body)
	}
	if len(state.Admission.Active) >= state.Admission.Cap {
		t.Fatalf("Legion took all %d slots with %v, so its blocker is not all that holds %s\nstate %s",
			state.Admission.Cap, state.Admission.Active, awaiting, body)
	}
	if _, recorded := state.Issues[outside]; recorded {
		t.Fatalf("Legion keeps a record of %s, which nobody handed to it\nstate %s", outside, body)
	}

	ticks := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(t.Context(), `select count(*) from processed_events where source = 'controller' and event_id like 'controller-tick:%'`).
			Scan(&n); err != nil {
			t.Fatalf("read the controller ticks the daemon applied: %v", err)
		}
		return n
	}
	noPlannerYet("before "+outside+" closed", awaiting)
	ticked := ticks()
	closed := time.Now()
	verifyClose(outside)
	state, body = settled(t, d, "admit "+awaiting+" once "+outside+", which Legion keeps no record of, closed", func(s api.State) bool {
		return plannerStarted(awaiting, s)
	})
	took := time.Since(closed)
	r.step("%s closed through Dispatch, and %s was admitted %s after the close:\n%s",
		outside, awaiting, took, body)
	if now := ticks(); now != ticked {
		t.Fatalf("%d controller ticks were applied between the close of %s and the admission of %s, %s after it: the tick, not "+
			"the close, may have admitted it\nstate %s", now-ticked, outside, awaiting, took, body)
	}
	if waits, ok := blockedOn(state, awaiting); ok {
		t.Fatalf("%s is admitted and the state still lists it blocked by %v\nstate %s", awaiting, waits, body)
	}
	if _, recorded := state.Issues[outside]; recorded {
		t.Fatalf("Legion recorded %s on its close, though nobody handed it to Legion\nstate %s", outside, body)
	}

	for _, key := range []string{returned, awaiting} {
		awaitDispatchStatus(t, baseURL, key, "in_progress")
		setDispatchStatus(t, baseURL, key, "done")
	}
	_, body = settled(t, d, "release the slots of "+returned+" and "+awaiting+" once they closed", func(s api.State) bool {
		return !slices.Contains(s.Admission.Active, returned) && !slices.Contains(s.Admission.Active, awaiting)
	})
	r.step("the roots of steps 5 and 6 closed through Dispatch, leaving their slots free:\n%s", body)
}

// Children held on an issue outside their tree wait on it as roots of their own once the tree closes, and a
// reopened parent waits on it too; a held child that a person unlinks starts at once.
func TestChildrenHeldOnAnIssueOutsideTheirTreeWaitForItThroughTheTreesCloseAndReopen(t *testing.T) {
	t.Parallel()
	r := startBlockersRig(t)
	cfg, d, rt, baseURL, token, client, fixture, pool, planning, implementation := r.cfg, r.d, r.rt, r.baseURL, r.token, r.client, r.fixture, r.pool, r.planning, r.implementation
	selectPlan, verifyClose, workerLaunches, plannerStarted, noPlannerYet := r.selectPlan, r.verifyClose, r.workerLaunches, r.plannerStarted, r.noPlannerYet

	free := createBlockersIssue(t, baseURL, cfg.Project, "The root behind it", "", nil)
	selectPlan(free, planning, implementation)
	testwait.Eventually(t, "Dispatch to read the configured design gate of "+free, func() bool {
		view, err := client.WorkflowSnapshot(t.Context(), free)
		if err != nil {
			t.Fatalf("read the design approval of %s: %v", free, err)
		}
		return view.Approval.Required && !view.Approval.Approved
	})
	setDispatchStatus(t, baseURL, free, "todo")
	settled(t, d, "admit "+free, func(s api.State) bool { return slices.Contains(s.Admission.Active, free) })
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatalf("the project token of %s: %v", cfg.Project, err)
	}
	architect, err := claim.NewToken(project, free, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect claim token of %s: %v", free, err)
	}
	testwait.Eventually(t, "the daemon to launch the architect of "+free, func() bool {
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect {
				return true
			}
		}
		return false
	})
	registerLaunch(t, d, lastLaunch(t, rt, architect))

	awaitDispatchStatus(t, baseURL, free, "in_progress")
	testwait.Eventually(t, "the daemon to launch the planner of "+free+" at its admission", func() bool {
		return slices.Contains(workerLaunches(free), claim.RolePlanner)
	})
	if err := registerGateFact(t.Context(), r.daemonFacts, baseURL, token, free, record.DesignStepSpec, dispatchPrimaryArtifact(t, baseURL, free), 1); err != nil {
		t.Fatal(err)
	}
	fixture.approve(dispatchPrimaryArtifact(t, baseURL, free))
	settled(t, d, "record the design gate of "+free+" open", func(s api.State) bool {
		gate := s.Issues[free].DesignGate
		return gate != nil && gate.ApprovedVersion != nil
	})
	child := createBlockersIssue(t, baseURL, cfg.Project, "The started child", free, nil)
	dispatchCallAs(t, baseURL, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}, nil, asSession)
	var state api.State
	_, body := settled(t, d, "start "+child+" in the tree of "+free, func(s api.State) bool {
		return s.Issues[child].Tree == free && plannerStarted(child, s)
	})
	r.step("the child %s of %s started its planner:\n%s", child, free, body)

	elsewhere := createUnhandedIssue(t, baseURL, cfg.Project, "Vendor firmware upgrade")
	setDispatchStatus(t, baseURL, elsewhere, "in_progress")
	unlinked := createBlockersIssue(t, baseURL, cfg.Project, "Unlinked sibling task", free, []string{elsewhere})
	setDispatchStatus(t, baseURL, unlinked, "todo")
	settled(t, d, "record "+unlinked+" held on "+elsewhere, func(s api.State) bool {
		waits, held := blockedOn(s, unlinked)
		issue := s.Issues[unlinked]
		return held && slices.Equal(waits, []string{elsewhere}) && issue.Phase == phase.Admitted && issue.Slot == nil && issue.Tree == free
	})
	var unlinking struct {
		BlockedBy []string `json:"blocked_by"`
	}
	noPlannerYet("before its links were taken off", unlinked)
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+unlinked, map[string]any{"blocked_by": []string{}}, &unlinking)
	if len(unlinking.BlockedBy) != 0 {
		t.Fatalf("Dispatch answered the removal of %s's links with blocked_by %v", unlinked, unlinking.BlockedBy)
	}
	state, body = settled(t, d, "start the held child "+unlinked+" once its links were taken off", func(s api.State) bool {
		return plannerStarted(unlinked, s)
	})
	r.step("the held child %s started once a person took its links off, %s still unfinished:\n%s", unlinked, elsewhere, body)
	if waits, ok := blockedOn(state, unlinked); ok {
		t.Fatalf("%s started and the state still lists it blocked by %v\nstate %s", unlinked, waits, body)
	}
	if notices := childStatusNotices(t, pool, unlinked); len(notices) != 0 {
		t.Fatalf("Legion started the held child %s once a person took its links off and queued its tree's architect the child-status "+
			"notices %q; want none: the start asks nothing of it\nstate %s", unlinked, notices, body)
	}
	checked := func(issue, when string, state api.State, body string) {
		t.Helper()
		if slices.Contains(state.Admission.Active, issue) || state.Issues[issue].Slot != nil {
			t.Fatalf("Legion granted %s a slot %s while it waits on %s; active = %v, slot = %+v\nstate %s",
				issue, when, elsewhere, state.Admission.Active, state.Issues[issue].Slot, body)
		}
		if waits := keptBlockers(t, pool, cfg.Project)[issue].Keys; !slices.Equal(waits, []string{elsewhere}) {
			t.Fatalf("the daemon keeps Dispatch's answer for %s as waiting on %v %s, want %s\nstate %s", issue, waits, when, elsewhere, body)
		}
		if !slices.Contains(state.Admission.Waiting, issue) {
			t.Fatalf("Legion left %s out of the waiting line %v %s; a blocked root keeps its place\nstate %s",
				issue, state.Admission.Waiting, when, body)
		}
		if waits, ok := blockedOn(state, issue); !ok || !slices.Equal(waits, []string{elsewhere}) {
			t.Fatalf("the state's admission.blocked is %v %s; want %s named as waiting on %s\nstate %s",
				state.Admission.Blocked, when, issue, elsewhere, body)
		}
		if len(state.Admission.Active) >= state.Admission.Cap {
			t.Fatalf("Legion took all %d slots with %v %s, so its blocker was not all that held %s\nstate %s",
				state.Admission.Cap, state.Admission.Active, when, issue, body)
		}
	}

	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleArchitect} {
		var found runtime.SpawnSpec
		testwait.Eventually(t, "the daemon to launch the "+string(role)+" of "+child, func() bool {
			for _, call := range rt.Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == child && call.Spec.Role == role {
					found = call.Spec
				}
			}
			return found.Claim != ""
		})
		registerLaunch(t, d, found)
	}

	state, _ = settled(t, d, "show the slot "+child+" holds for the work it started", func(s api.State) bool {
		return plannerStarted(child, s)
	})
	initialChild := state.Issues[child]
	childSlot := *initialChild.Slot
	childStarted := workerLaunches(child)
	childStartsNothingNew := func(when, body string) {
		t.Helper()
		if got := workerLaunches(child); !slices.Equal(got, childStarted) {
			t.Fatalf("Legion launched the workers %v on %s %s; want only %v, the ones it started before the link to %s\nstate %s",
				got, child, when, childStarted, elsewhere, body)
		}
	}
	setDispatchStatus(t, baseURL, child, "in_progress")
	var relinked struct {
		BlockedBy []string `json:"blocked_by"`
		LastSeq   int64    `json:"last_seq"`
	}
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"blocked_by": []string{elsewhere}}, &relinked)
	if !slices.Equal(relinked.BlockedBy, []string{elsewhere}) {
		t.Fatalf("Dispatch answered the link of %s to %s with blocked_by %v", child, elsewhere, relinked.BlockedBy)
	}
	settled(t, d, "read the link on "+child+" while it is still in progress", func(s api.State) bool {
		return s.Issues[child].Status == "in_progress" && keptBlockers(t, pool, cfg.Project)[child].Revision >= relinked.LastSeq
	})
	var reopened struct {
		LastSeq int64 `json:"last_seq"`
	}
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}, &reopened)
	settled(t, d, "keep Dispatch's blocker answer for "+child+"'s todo", func(api.State) bool {
		return keptBlockers(t, pool, cfg.Project)[child].Revision >= reopened.LastSeq
	})
	state, body = settled(t, d, "take "+child+" into a new run after its todo", func(s api.State) bool {
		return s.Issues[child].Generation > initialChild.Generation
	})
	r.step("the state once %s, which started its planner, was set back to todo while it waits on %s:\n%s", child, elsewhere, body)
	reopenedChild := state.Issues[child]
	if reopenedChild.Generation != initialChild.Generation+1 || reopenedChild.Phase != phase.Admitted || reopenedChild.Tree != free {
		t.Fatalf("Legion moved %s from generation %d into generation %d at %s under %s; want the next generation at %s under %s\nstate %s",
			child, initialChild.Generation, reopenedChild.Generation, reopenedChild.Phase, reopenedChild.Tree, phase.Admitted, free, body)
	}
	if slot := reopenedChild.Slot; slot == nil || slot.Index != childSlot.Index || !slot.AdmittedAt.Equal(childSlot.AdmittedAt) ||
		!slices.Contains(state.Admission.Active, child) {
		t.Fatalf("Legion shows %s with slot %+v and active = %v after its todo; want the original slot %d admitted at %s while waiting on %s\nstate %s",
			child, slot, state.Admission.Active, childSlot.Index, childSlot.AdmittedAt.Format(time.RFC3339Nano), elsewhere, body)
	}
	if waits := keptBlockers(t, pool, cfg.Project)[child].Keys; !slices.Equal(waits, []string{elsewhere}) {
		t.Fatalf("the daemon keeps Dispatch's answer for %s as waiting on %v after its todo, want %s\nstate %s", child, waits, elsewhere, body)
	}
	if waits, named := blockedOn(state, child); named {
		t.Fatalf("Legion lists the slot holder %s in admission.blocked with blockers %v\nstate %s", child, waits, body)
	}
	childStartsNothingNew("after its todo", body)
	for _, key := range []string{unlinked, free} {
		dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"blocked_by": []string{elsewhere}}, &relinked)
		if !slices.Equal(relinked.BlockedBy, []string{elsewhere}) {
			t.Fatalf("Dispatch answered the link of %s to %s with blocked_by %v", key, elsewhere, relinked.BlockedBy)
		}
	}
	setDispatchStatus(t, baseURL, unlinked, "done")
	state, _ = settled(t, d, "record "+unlinked+" done and release its slot", func(s api.State) bool {
		return s.Issues[unlinked].Phase == phase.Done && s.Issues[unlinked].Slot == nil && !slices.Contains(s.Admission.Active, unlinked)
	})
	closedUnlinked := state.Issues[unlinked].Generation

	setDispatchStatus(t, baseURL, free, "done")
	state, body = settled(t, d, "hand "+child+" over as a root of its own once "+free+" closed", func(s api.State) bool {
		_, named := blockedOn(s, child)
		return s.Issues[child].Tree == child && (slices.Contains(s.Admission.Active, child) || (slices.Contains(s.Admission.Waiting, child) && named))
	})
	r.step("the state once %s closed and its tree finished, handing over %s, held in it on %s:\n%s", free, child, elsewhere, body)
	checked(child, "once its finished tree handed it over", state, body)
	childStartsNothingNew("after its finished tree handed it over", body)

	setDispatchStatus(t, baseURL, unlinked, "backlog")
	setDispatchStatus(t, baseURL, unlinked, "todo")
	state, body = settled(t, d, "take "+unlinked+" into its waiting line or a slot", func(s api.State) bool {
		_, named := blockedOn(s, unlinked)
		issue := s.Issues[unlinked]
		return issue.Tree == unlinked && issue.Generation > closedUnlinked &&
			(slices.Contains(s.Admission.Active, unlinked) || (slices.Contains(s.Admission.Waiting, unlinked) && named))
	})
	r.step("the state once %s, closed in its finished tree, was set back to todo while it waits on %s:\n%s", unlinked, elsewhere, body)
	checked(unlinked, "once a person set it back to todo after its tree finished", state, body)
	childStartsNothingNew("after both children returned from the finished tree", body)

	var cleaned bool
	state, _ = settled(t, d, "finish the cleanup of "+free+"'s tree, or leave it open for its open retros", func(s api.State) bool {
		if err := pool.QueryRow(t.Context(), `select cleanup_confirmed_at is not null
			or (not cleanup_started and exists (select 1 from run_retros r where r.tree = $1 and r.opened_at is not null and r.ended_at is null))
			from tree_lifecycles where tree = $1`, free).
			Scan(&cleaned); err != nil {
			t.Fatalf("read the lifecycle of %s's tree: %v", free, err)
		}
		return cleaned && s.Issues[free].Slot == nil && !slices.Contains(s.Admission.Active, free)
	})
	closedFree := state.Issues[free].Generation
	stoppedBy := func(key string) string {
		t.Helper()
		var mark string
		if err := pool.QueryRow(t.Context(), `select stopped_by from issues where key = $1`, key).Scan(&mark); err != nil {
			t.Fatalf("read the stop of %s: %v", key, err)
		}
		return mark
	}
	setDispatchStatus(t, baseURL, free, "backlog")
	settled(t, d, "record the stop from "+free+" on its children", func(api.State) bool {
		return stoppedBy(child) == free && stoppedBy(unlinked) == free
	})
	setDispatchStatus(t, baseURL, free, "todo")
	state, body = settled(t, d, "take "+free+" back once a person set it to todo", func(s api.State) bool {
		_, named := blockedOn(s, free)
		return s.Issues[free].Generation > closedFree &&
			(slices.Contains(s.Admission.Active, free) || (slices.Contains(s.Admission.Waiting, free) && named))
	})
	r.step("the state once %s, a tree that ran, was taken back after its linger while it waits on %s:\n%s", free, elsewhere, body)
	if waits := keptBlockers(t, pool, cfg.Project)[free].Keys; !slices.Equal(waits, []string{elsewhere}) {
		t.Fatalf("the daemon keeps Dispatch's answer for %s as waiting on %v; want %s, the link Dispatch made before the todo\nstate %s", free, waits, elsewhere, body)
	}
	if slices.Contains(state.Admission.Active, free) || state.Issues[free].Slot != nil {
		t.Fatalf("Legion granted %s a new slot while it waited on %s after its prior close\nstate %s", free, elsewhere, body)
	}
	if waits, ok := blockedOn(state, free); !ok || !slices.Equal(waits, []string{elsewhere}) {
		t.Fatalf("Legion names %s as waiting on %v after reopening (listed %t), want %s\nstate %s", free, waits, ok, elsewhere, body)
	}
	for _, key := range []string{child, unlinked} {
		mark := stoppedBy(key)
		links := keptBlockers(t, pool, cfg.Project)[key].Keys
		if mark != free || !slices.Equal(links, []string{elsewhere}) || !slices.Contains(state.Admission.Waiting, key) || state.Issues[key].Slot != nil {
			t.Fatalf("%s has stop %q, blockers %v in Dispatch's kept answer, waiting line %v and slot %+v; want stop by %s, waiting on %s without a slot",
				key, mark, links, state.Admission.Waiting, state.Issues[key].Slot, free, elsewhere)
		}
		if waits, ok := blockedOn(state, key); !ok || !slices.Equal(waits, []string{elsewhere}) || slices.Contains(state.Admission.Active, key) {
			t.Fatalf("while %s waits for a new slot, %s is blocked by %v (named %t) and active = %v; want it still waiting on %s\nstate %s",
				free, key, waits, ok, state.Admission.Active, elsewhere, body)
		}
	}
	childStartsNothingNew("while the reopened parent and its stopped children wait", body)

	verifyClose(elsewhere)
	state, body = settled(t, d, "remove the finished blocker from the waiting children's blocked view", func(s api.State) bool {
		_, childBlocked := blockedOn(s, child)
		_, unlinkedBlocked := blockedOn(s, unlinked)
		return slices.Contains(s.Admission.Active, free) && s.Issues[free].Slot != nil && !childBlocked && !unlinkedBlocked
	})
	for _, key := range []string{child, unlinked} {
		var mark string
		if err := pool.QueryRow(t.Context(), `select stopped_by from issues where key = $1`, key).Scan(&mark); err != nil {
			t.Fatalf("read the stop of %s after the blocker finished: %v", key, err)
		}
		if mark != free || !slices.Contains(state.Admission.Waiting, key) || slices.Contains(state.Admission.Active, key) || state.Issues[key].Slot != nil {
			t.Fatalf("%s after its blocker finished is stopped by %q, waiting = %v and active = %v; want the same stop and queue place, but no slot\nstate %s",
				key, mark, state.Admission.Waiting, state.Admission.Active, body)
		}
	}
	childStartsNothingNew("after the blocker closed with the child still stopped", body)
}

// blockersRig is one daemon on a scratch Dispatch, whose project gates each root on a design step, and the calls
// that the blocked-issue tests share. The four tests were one test; each now starts a rig of its own, so that
// no test case passes the 60 s that bazel/slow_tests.py allows one.
type blockersRig struct {
	t              *testing.T
	began          time.Time
	cfg            config.Config
	baseURL        string
	token          string
	board          *scratchDispatch
	rt             *fake.Runtime
	d              *daemon
	client         *dispatch.HTTPClient
	fixture        *personHandoverRig
	pool           *store.Pool
	daemonFacts    func(context.Context, string, string, intake.Fact) (intake.Result, error)
	planning       dispatch.WorkflowTask
	implementation dispatch.WorkflowTask
}

func startBlockersRig(t *testing.T) *blockersRig {
	t.Helper()
	r := &blockersRig{t: t, began: time.Now()}
	natsURL := testnats.URL(t)
	github := blockersGitHubWithDelivery(t, true)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	baseURL, token := board.base, board.token

	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return baseURL })
	cfg.Project = "B" + randomSuffix(t)[:9]
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.PostgresDSN = blockersDatabase(t)
	cfg.AdmissionCap = 16
	cfg.ControllerWakeInterval = time.Hour
	cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	cfg.DispatchURL = baseURL
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch Dispatch bearer: %v", err)
	}
	dispatchCall(t, baseURL, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": cfg.Project, "name": "Blocked issues"}, nil)
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v2/projects/"+cfg.Project,
		map[string]any{"default_repository": "acme/widgets"}, nil)

	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = github
	o.controllerFirstWake = time.Hour
	o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.daemonFacts = apply
	}
	d := startDaemon(t, cfg, o)
	raw, err := pgxpool.New(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's database: %v", err)
	}
	pool := testpg.ForProject(raw).(*store.Pool)
	t.Cleanup(pool.Close)

	r.cfg, r.baseURL, r.token, r.board, r.rt, r.d, r.pool = cfg, baseURL, token, board, rt, d, pool
	r.client = dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, cfg.Project, nil))
	r.fixture = &personHandoverRig{t: t, baseURL: baseURL}
	r.planning = dispatch.WorkflowTask{ID: "planner", Role: "planner", Type: "planning", Agent: "planner", Needs: []string{}, Merges: new(false)}
	r.implementation = dispatch.WorkflowTask{ID: "implementer", Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(false)}
	return r
}

// step logs a step of the test, led by the time since its rig began.
func (r *blockersRig) step(format string, args ...any) {
	r.t.Helper()
	r.t.Logf("[+%.1fs] %s", time.Since(r.began).Seconds(), fmt.Sprintf(format, args...))
}

func (r *blockersRig) selectPlan(issue string, tasks ...dispatch.WorkflowTask) {
	t := r.t
	t.Helper()
	if _, err := r.client.PutTaskPlan(t.Context(), issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil {
		t.Fatalf("select task plan for %s: %v", issue, err)
	}
}

func (r *blockersRig) verifyClose(issue string) {
	t, fixture, baseURL, client := r.t, r.fixture, r.baseURL, r.client
	t.Helper()
	artifact := fixture.uploadDocument(issue, "verification.md", ":::check{#delivery when=\"default_branch\"}\nThe default branch contains the agreed document.\n:::\n")
	fixture.approve(artifact)
	dispatchCallAs(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]any{
		"check": "delivery", "verdict": "pass", "commit": blockersDefaultHead,
		"observed":         "The default branch at the reported revision contains the agreed document.",
		"negative_control": "Remove handover.md from the default branch tree. The document check must fail.",
	}, nil, asPerson)
	var closed dispatch.CloseRecord
	testwait.Eventually(t, "Dispatch to verify the close of "+issue, func() bool {
		current, err := client.ReadCloseState(t.Context(), issue)
		if err != nil {
			t.Fatalf("read the close of %s: %v", issue, err)
		}
		if current.State == "closed" {
			t.Fatalf("%s closed before its verified-close request: %+v", issue, current)
		}
		closed, err = client.RequestClose(t.Context(), issue, dispatch.CloseRequest{
			RequestID: uuid.NewString(), ExpectedRevision: current.Revision,
		})
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Code == dispatch.CloseRevisionStale {
			return false
		}
		if err != nil {
			t.Fatalf("request verified close of %s: %v", issue, err)
		}
		return true
	})
	current, err := client.ReadCloseState(t.Context(), issue)
	if err != nil || closed.Outcome != "closed" || current.State != "closed" || current.Disposition != "verified" ||
		current.Request == nil || current.Request.RequestID != closed.RequestID {
		t.Fatalf("Dispatch close of %s = %+v (%v), want verified by request %+v", issue, current, err, closed)
	}
}

func (r *blockersRig) verifiedCloseEvent(issue string) string {
	t, board := r.t, r.board
	t.Helper()
	conn, err := pgx.Connect(t.Context(), board.database)
	if err != nil {
		t.Fatalf("open the scratch Dispatch's database: %v", err)
	}
	defer conn.Close(context.Background())
	var event string
	if err := conn.QueryRow(t.Context(), `select id::text from events where issue_key = $1 and type = 'issue.closed'
		and payload #>> '{close,disposition}' = 'verified' order by seq desc limit 1`, issue).Scan(&event); err != nil {
		t.Fatalf("read the verified close event of %s: %v", issue, err)
	}
	return event
}

// launches answers, in launch order, the role of each agent the daemon launched (spawned or resumed) on issue.
// The native task path launches its workers under task claims, so a test reads the issue and the role, not a
// claim token it builds itself.
func (r *blockersRig) launches(issue string) []claim.Role {
	var roles []claim.Role
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue {
			roles = append(roles, call.Spec.Role)
		}
	}
	return roles
}

func (r *blockersRig) workerLaunches(issue string) []claim.Role {
	return slices.DeleteFunc(r.launches(issue), func(role claim.Role) bool { return role == claim.RoleArchitect })
}

func (r *blockersRig) plannerStarted(issue string, s api.State) bool {
	recorded := s.Issues[issue]
	return recorded.Phase == phase.Admitted && recorded.Slot != nil && slices.Contains(s.Admission.Active, issue) &&
		slices.Contains(r.workerLaunches(issue), claim.RolePlanner)
}

func (r *blockersRig) noPlannerYet(when string, issues ...string) {
	r.t.Helper()
	for _, issue := range issues {
		if got := r.workerLaunches(issue); slices.Contains(got, claim.RolePlanner) {
			r.t.Fatalf("Legion launched the workers %v on %s %s; want no planner before what it waits on clears", got, issue, when)
		}
	}
}

func settled(t *testing.T, d *daemon, what string, want func(api.State) bool) (api.State, string) {
	t.Helper()
	var state api.State
	var body []byte
	if !testwait.Holds(testwait.Remaining(t), 20*time.Millisecond, func() bool {
		status, read := d.request(http.MethodGet, "/legion/v1/state", nil, true)
		body = read
		answered, err := stateAnswered(status, read)
		if err != nil {
			t.Fatal(err)
		}
		if !answered {
			return false
		}
		state = api.State{}
		if err := json.Unmarshal(body, &state); err != nil {
			t.Fatalf("decode the state %s: %v", body, err)
		}
		return want(state)
	}) {
		t.Fatalf("Legion did not %s; its state is %s", what, body)
	}
	return state, string(body)
}

func keptBlockers(t *testing.T, pool *store.Pool, project string) map[string]record.VisibleBlockers {
	t.Helper()
	kept, err := store.ReadOnly(t.Context(), pool, "read the blockers Dispatch showed", func(ctx context.Context, tx pgx.Tx) (map[string]record.VisibleBlockers, error) {
		return record.NewStore().VisibleBlockers(ctx, tx, project)
	})
	if err != nil {
		t.Fatal(err)
	}
	return kept
}

func blockedOn(state api.State, issue string) ([]string, bool) {
	for _, row := range state.Admission.Blocked {
		if row.Issue == issue {
			return row.BlockedBy, true
		}
	}
	return nil, false
}

func childStatusNotices(t *testing.T, pool *store.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload->>'reason' from outbox
		where kind = 'notice' and issue = $1 and payload->>'kind' = 'child-status' order by id`, issue)
	if err != nil {
		t.Fatalf("read the child-status notices queued on %s: %v", issue, err)
	}
	reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the child-status notices queued on %s: %v", issue, err)
	}
	return reasons
}

func sessionGrants(t *testing.T, d *daemon, session, secret, tree string) func() string {
	t.Helper()
	return func() string {
		t.Helper()
		status, body := d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
			SessionID: session, Secret: secret, Tree: tree, Issue: tree,
		}, false)
		if status != http.StatusOK {
			t.Fatalf("the architect's grant on %s = %d; body %s", tree, status, body)
		}
		var minted api.GrantResponse
		if err := json.Unmarshal(body, &minted); err != nil {
			t.Fatalf("decode the architect's grant %s: %v", body, err)
		}
		return minted.GrantID
	}
}

func registerLaunch(t *testing.T, d *daemon, launch runtime.SpawnSpec) (string, string) {
	t.Helper()
	session := "ses_" + string(launch.Claim)
	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: "agent", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the session of %s = %d; body %s", launch.Claim, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s from %s: %v", launch.Claim, body, err)
	}
	return session, registered.Secret
}

func blockersDatabase(t *testing.T) string {
	t.Helper()
	return testpg.Clone(t, "legion_blockers_test")
}

const blockersDefaultHead = "c0ffee0123456789abcdef0123456789abcdef01"

func blockersGitHub(t *testing.T) string {
	t.Helper()
	return blockersGitHubWithDelivery(t, false)
}

func blockersGitHubWithDelivery(t *testing.T, delivery bool) string {
	t.Helper()
	const head = blockersDefaultHead
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if delivery && r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens" {
			w.WriteHeader(http.StatusCreated)
			mintedToken(w, "scratch-blockers-github-token", map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"})
			return
		}
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.SplitN(rest, "/", 3)
		if !isRepository || len(parts) < 2 {
			t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		owner, name := parts[0], parts[1]
		tail := ""
		if len(parts) == 3 {
			tail = parts[2]
		}
		switch {
		case delivery && r.Method == http.MethodGet && tail == "":
			_, _ = io.WriteString(w, `{"id":81,"full_name":"`+owner+"/"+name+`","default_branch":"main"}`)
		case r.Method == http.MethodGet && tail == "":
			_, _ = io.WriteString(w, `{"full_name":"`+owner+"/"+name+`","default_branch":"main"}`)
		case delivery && r.Method == http.MethodGet && tail == "installation":
			_, _ = io.WriteString(w, `{"id":1,"permissions":{"contents":"read","metadata":"read","pull_requests":"read"}}`)
		case delivery && r.Method == http.MethodGet && tail == "branches/main":
			_, _ = io.WriteString(w, `{"name":"main","commit":{"sha":"`+head+`"}}`)
		case delivery && r.Method == http.MethodGet && (tail == "commits/"+head || tail == "commits/main"):
			if strings.Contains(r.Header.Get("Accept"), "vnd.github.sha") {
				_, _ = io.WriteString(w, head)
			} else {
				_, _ = io.WriteString(w, `{"sha":"`+head+`","commit":{"tree":{"sha":"`+head+`"}}}`)
			}
		case delivery && r.Method == http.MethodGet && (tail == "compare/main..."+head || tail == "compare/"+head+"..."+head):
			_, _ = io.WriteString(w, `{"status":"identical","merge_base_commit":{"sha":"`+head+`"}}`)
		case r.Method == http.MethodGet && tail == "git/ref/heads/main":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+head+`","type":"commit"}}`)
		case delivery && r.Method == http.MethodGet && tail == "git/trees/"+head:
			_, _ = io.WriteString(w, `{"sha":"`+head+`","tree":[{"path":"handover.md","type":"blob","sha":"`+head+`"}],"truncated":false}`)
		case r.Method == http.MethodGet && tail == "git/trees/"+head:
			_, _ = io.WriteString(w, `{"sha":"`+head+`","tree":[],"truncated":false}`)
		case r.Method == http.MethodPost && tail == "git/refs":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"ref":"refs/heads/legion","object":{"sha":"`+head+`"}}`)
		default:
			t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}})
}

var scratchDispatchClient = http.DefaultClient

func dispatchCall(t *testing.T, baseURL, method, path string, body, into any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, path, err)
		}
		reader = bytes.NewReader(encoded)
	}
	ctx, cancel := replyContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, baseURL+path, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "smoke")
	response, err := scratchDispatchClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusCreated {
		t.Fatalf("%s %s = %s: %s", method, path, response.Status, answer)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			t.Fatalf("decode the answer to %s %s from %s: %v", method, path, answer, err)
		}
	}
}

func createBlockersIssue(t *testing.T, baseURL, project, title, parent string, waits []string) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "labels": []string{"legion"}}
	identity := asSession
	if parent != "" {
		body["parent"] = parent
		identity = asPerson
	}
	if len(waits) > 0 {
		body["blocked_by"] = waits
	}
	return createDispatchIssue(t, baseURL, title, body, identity)
}

func createUnhandedIssue(t *testing.T, baseURL, project, title string) string {
	t.Helper()
	return createDispatchIssue(t, baseURL, title, map[string]any{"project": project, "title": title}, asPerson)
}

func createDispatchIssue(t *testing.T, baseURL, title string, body map[string]any, identity scratchIdentity) string {
	t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	dispatchCallAs(t, baseURL, http.MethodPost, "/api/v1/issues", body, &created, identity)
	if created.Key == "" {
		t.Fatalf("Dispatch created %q without a key", title)
	}
	return created.Key
}

func setDispatchStatus(t *testing.T, baseURL, key, status string) {
	t.Helper()
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}, nil)
}

func awaitDispatchStatus(t *testing.T, baseURL, key, status string) {
	t.Helper()
	var last string
	testwait.Eventually(t, "Dispatch to show "+key+" "+status, func() bool {
		var read struct {
			Status string `json:"status"`
		}
		dispatchCall(t, baseURL, http.MethodGet, "/api/v1/issues/"+key, nil, &read)
		last = read.Status
		return read.Status == status
	})
	if last != status {
		t.Fatalf("Dispatch shows %s %s, want %s", key, last, status)
	}
}

func dispatchPrimaryArtifact(t *testing.T, baseURL, key string) string {
	t.Helper()
	var read struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	dispatchCall(t, baseURL, http.MethodGet, "/api/v1/issues/"+key, nil, &read)
	if read.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch shows no primary document for %s", key)
	}
	return read.PrimaryArtifactID
}
