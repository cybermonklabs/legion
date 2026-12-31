package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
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
	// DIAGNOSTIC
	started := time.Now()
	mark := func(phase string) {
		t.Helper()
		at := time.Now()
		t.Logf("blocker-timing mark %q +%s at %s", phase, at.Sub(started), at.UTC().Format(time.RFC3339Nano))
	}
	mark("body-start")
	t.Cleanup(func() { mark("cleanup-end") })
	// END DIAGNOSTIC
	natsURL := testnats.URL(t)
	mark("nats-ready") // timing-only
	github := blockersGitHubWithDelivery(t, true)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	mark("scratch-dispatch-ready") // timing-only
	baseURL, token := board.base, board.token

	cfg := workflowConfigWith(t, testConfigOn(t, blockersDatabase(t)), natsURL, func(*testing.T, string) string { return baseURL })
	mark("daemon-database-ready") // timing-only
	cfg.Project = "B" + randomSuffix(t)[:9]
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.AdmissionCap = 16
	cfg.ControllerWakeInterval = time.Hour
	cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	cfg.DispatchURL = baseURL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch Dispatch bearer: %v", err)
	}
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": cfg.Project, "name": "Blocked issues"}, nil)
	dispatchCall(t, baseURL, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository",
		map[string]any{"repo": "acme/widgets"}, nil)

	mark("project-configured") // timing-only
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = github
	o.controllerFirstWake = time.Hour
	stateSQL := &blockerStateSQLProfile{queries: make(map[string]blockerQueryTiming)}
	o.storeTracer = stateSQL
	t.Cleanup(func() { stateSQL.report(t) })
	d := startDaemon(t, cfg, o)
	mark("daemon-ready") // timing-only
	client := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, cfg.Project, nil))
	fixture := &personHandoverRig{t: t, baseURL: baseURL}
	selectPlan := func(issue string, tasks ...dispatch.WorkflowTask) {
		t.Helper()
		if _, err := client.PutTaskPlan(t.Context(), issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
		}); err != nil {
			t.Fatalf("select task plan for %s: %v", issue, err)
		}
	}
	planning := dispatch.WorkflowTask{ID: "planner", Role: "planner", Type: "planning", Agent: "planner", Needs: []string{}, Merges: new(false)}
	implementation := dispatch.WorkflowTask{ID: "implementer", Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(false)}
	verifyClose := func(issue string) {
		t.Helper()
		mark("upload-start " + issue) // timing-only
		artifact := fixture.uploadDocument(issue, "verification.md", ":::check{#delivery when=\"default_branch\"}\nThe default branch contains the agreed document.\n:::\n")
		mark("approve-start " + issue) // timing-only
		fixture.approve(artifact)
		mark("result-start " + issue) // timing-only
		dispatchCallAs(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]any{
			"check": "delivery", "verdict": "pass", "commit": blockersDefaultHead,
			"observed":         "The default branch at the reported revision contains the agreed document.",
			"negative_control": "Remove handover.md from the default branch tree. The document check must fail.",
		}, nil, asPerson)
		mark("request-start " + issue) // timing-only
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
		mark("readback-start " + issue) // timing-only
		current, err := client.ReadCloseState(t.Context(), issue)
		if err != nil || closed.Outcome != "closed" || current.State != "closed" || current.Disposition != "verified" ||
			current.Request == nil || current.Request.RequestID != closed.RequestID {
			t.Fatalf("Dispatch close of %s = %+v (%v), want verified by request %+v", issue, current, err, closed)
		}
		mark("close-end " + issue) // timing-only
	}
	// launches answers, in launch order, the role of each agent the daemon launched (spawned or resumed) on issue.
	// The native task path launches its workers under task claims, so a test reads the issue and the role, not a
	// claim token it builds itself.
	launches := func(issue string) []claim.Role {
		var roles []claim.Role
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue {
				roles = append(roles, call.Spec.Role)
			}
		}
		return roles
	}
	workerLaunches := func(issue string) []claim.Role {
		return slices.DeleteFunc(launches(issue), func(role claim.Role) bool { return role == claim.RoleArchitect })
	}

	mark("first-issue-setup") // timing-only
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

	mark("initial-state-wait") // timing-only
	state, body := settled(t, d, "admit the roots nothing blocks and take in the blocked root's todo", func(s api.State) bool {
		_, named := blockedOn(s, blocked)
		return slices.Contains(s.Admission.Active, blocker) && slices.Contains(s.Admission.Active, free) &&
			(slices.Contains(s.Admission.Waiting, blocked) && named || slices.Contains(s.Admission.Active, blocked))
	})
	t.Logf("a blocked root passed over while a slot stood free:\n%s", body)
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
	t.Logf("the blocker moved to backlog is not finished, so the root is still passed over:\n%s", body)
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

	var ordinary struct {
		LastSeq int64 `json:"last_seq"`
	}
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+blocker, map[string]any{"status": "done"}, &ordinary)
	view, err := client.WorkflowSnapshot(t.Context(), blocked)
	if err != nil || view.Admission.Eligible || !slices.Equal(view.Admission.BlockedBy, []string{blocker}) {
		t.Fatalf("Dispatch after ordinary close of %s at %d says %s's admission is %+v (%v), want ineligible and waiting on it",
			blocker, ordinary.LastSeq, blocked, view.Admission, err)
	}
	state, body = settled(t, d, "name the blocker that closed without delivery evidence", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, blocked) || slices.ContainsFunc(s.Admission.Blocked, func(row api.BlockedIssue) bool {
			return row.Issue == blocked && slices.Contains(row.ClosedWithoutDelivery, blocker)
		})
	})
	if slices.Contains(state.Admission.Active, blocked) || state.Issues[blocked].Slot != nil ||
		!slices.Contains(state.Admission.Waiting, blocked) || len(launches(blocked)) != 0 {
		t.Fatalf("ordinary close of %s moved %s out of its blocked wait or started it: %v\nstate %s",
			blocker, blocked, launches(blocked), body)
	}
	setDispatchStatus(t, baseURL, blocker, "in_progress")
	verifyClose(blocker)
	state, body = settled(t, d, "admit the blocked root once its blocker closed", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, blocked)
	})
	t.Logf("the blocker closed through Dispatch, so the root is admitted:\n%s", body)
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
	grant := architectGrants(t, d, lastLaunch(t, rt, architect), free)

	late := createBlockersIssue(t, baseURL, cfg.Project, "Prerequisite work in flight", "", nil)
	selectPlan(late, planning)
	setDispatchStatus(t, baseURL, late, "todo")
	settled(t, d, "admit "+late+" into the slot left free", func(s api.State) bool {
		return slices.Contains(s.Admission.Active, late)
	})
	awaitDispatchStatus(t, baseURL, late, "in_progress")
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
	raw, err := pgxpool.New(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's database: %v", err)
	}
	pool := testpg.ForProject(raw).(*store.Pool)
	t.Cleanup(pool.Close)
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
	keepsCommittedSlot := func(when string, s api.State, body string) {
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
	t.Logf("the daemon consumed the link of %s, in its slot, to %s, keeping Dispatch's answer at revision %d as waiting on %v:\n%s",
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

	if status, answer := d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: grant(), Issue: free, ArtifactID: dispatchPrimaryArtifact(t, baseURL, free), Version: 1,
	}, false); status != http.StatusOK {
		t.Fatalf("the architect's design-gate registration on %s = %d; body %s", free, status, answer)
	}
	fixture.approve(dispatchPrimaryArtifact(t, baseURL, free))
	state, body = settled(t, d, "record the design gate of "+free+" open", func(s api.State) bool {
		gate := s.Issues[free].DesignGate
		return gate != nil && gate.ApprovedVersion != nil
	})
	t.Logf("the state once the design gate of %s, in its slot and linked to %s after its admission, opened:\n%s", free, pending, body)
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

	checkImplementerHeld := func() {
		t.Helper()
		view, err := client.WorkflowSnapshot(t.Context(), free)
		if err != nil {
			t.Fatalf("read %s's blocked workflow: %v", free, err)
		}
		if !view.Approval.Required || !view.Approval.Approved || !slices.Equal(view.Admission.BlockedBy, []string{pending}) {
			t.Fatalf("%s has approval %+v and admission %+v, want approval and a hold on %s", free, view.Approval, view.Admission, pending)
		}
		action := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "implementer" })
		if action < 0 || view.Tasks[action].Ready || view.Tasks[action].LaunchReady || view.Tasks[action].Attempt != "" {
			t.Fatalf("%s's implementer is missing or can start while it waits on %s: %+v", free, pending, view.Tasks)
		}
	}
	checkImplementerHeld()
	setDispatchStatus(t, baseURL, pending, "done")
	state, body = settled(t, d, "read the ordinary close of "+pending+" while "+free+" keeps its slot", func(api.State) bool {
		return slices.Contains(keptBlockers(t, pool, cfg.Project)[free].ClosedWithoutDelivery, pending)
	})
	checkImplementerHeld()
	keepsCommittedSlot("after ordinary close of "+pending, state, body)
	startsNothingNew("after ordinary close of "+pending, body)
	setDispatchStatus(t, baseURL, pending, "in_progress")
	verifyClose(pending)
	state, body = settled(t, d, "take in Dispatch's answer that "+free+" waits on nothing once "+pending+" closed", func(s api.State) bool {
		kept := keptBlockers(t, pool, cfg.Project)[free]
		return kept.Revision > shown.Revision && len(kept.Keys) == 0
	})
	t.Logf("the issue %s waited on closed through Dispatch, so %s runs on in the slot it kept:\n%s", pending, free, body)
	keepsCommittedSlot("once "+pending+" closed", state, body)
	testwait.Eventually(t, "the daemon to start the held implementer in "+free+"'s existing slot", func() bool {
		return slices.Contains(workerLaunches(free), claim.RoleImplementer)
	})
	state, body = settled(t, d, "observe the slot after the implementer starts", func(api.State) bool { return true })
	keepsCommittedSlot("after the implementer started", state, body)
	if want := append(slices.Clone(startedBeforeLink), claim.RoleImplementer); !slices.Equal(workerLaunches(free), want) {
		t.Fatalf("worker starts after release = %v, want exactly %v", workerLaunches(free), want)
	}
	if waits, ok := blockedOn(state, free); ok {
		t.Fatalf("%s holds its slot and the state still lists it blocked by %v\nstate %s", free, waits, body)
	}

	plannerStarted := func(issue string, s api.State) bool {
		recorded := s.Issues[issue]
		return recorded.Phase == phase.Admitted && recorded.Slot != nil && slices.Contains(s.Admission.Active, issue) &&
			slices.Contains(workerLaunches(issue), claim.RolePlanner)
	}

	child := createBlockersIssue(t, baseURL, cfg.Project, "The held child", free, []string{blocked})
	setDispatchStatus(t, baseURL, child, "todo")
	_, body = settled(t, d, "record the child's wait on "+blocked, func(s api.State) bool {
		waits, held := blockedOn(s, child)
		issue := s.Issues[child]
		return held && slices.Equal(waits, []string{blocked}) && issue.Phase == phase.Admitted && issue.Slot == nil && issue.Tree == free
	})
	t.Logf("the child is recorded and held at %s:\n%s", phase.Admitted, body)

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
	t.Logf("the daemon mirrors %s and %s in backlog and keeps no record of either before the release:\n%s", stalled, ready, body)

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

	awaitDispatchStatus(t, baseURL, blocked, "in_progress")
	verifyClose(blocked)
	state, body = settled(t, d, "start the held child once its blocker closed", func(s api.State) bool {
		return plannerStarted(child, s) && len(childStatusNotices(t, pool, child)) != 0
	})
	t.Logf("the released child started once its blocker closed:\n%s", body)
	if waits, ok := blockedOn(state, child); ok {
		t.Fatalf("%s started its planner and the state still lists it blocked by %v\nstate %s", child, waits, body)
	}
	notices := childStatusNotices(t, pool, child)
	t.Logf("the child-status notices the daemon queued on %s for its tree's architect: %q", child, notices)
	wantNotice := fmt.Sprintf("%s was admitted under %s: it reached the front of the waiting line and took an admission slot", child, free) + childAdmittedOwnership
	if !slices.Equal(notices, []string{wantNotice}) {
		t.Fatalf("Legion started the held child %s once %s closed and queued its tree's architect the child-status notices %q; "+
			"want the one reading %q\nstate %s", child, blocked, notices, wantNotice, body)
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
	t.Logf("the state once %s, waiting on %s, was handed to Legion:\n%s", returned, late, body)
	held("when it was handed to Legion", state, body)

	setDispatchStatus(t, baseURL, returned, "backlog")
	state, body = settled(t, d, "take "+returned+" out of the waiting line once it went to backlog", func(s api.State) bool {
		return !slices.Contains(s.Admission.Waiting, returned)
	})
	t.Logf("the waiting root moved to backlog has left the line:\n%s", body)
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
	t.Logf("the state once %s, taken off the board, was set back to todo while %s is unfinished:\n%s", returned, late, body)
	held("once a person set it back to todo", state, body)

	verifyClose(late)
	state, body = settled(t, d, "admit "+returned+" once "+late+" closed", func(s api.State) bool {
		return plannerStarted(returned, s)
	})
	t.Logf("the late blocker closed through Dispatch, so the root taken off the board and back is admitted:\n%s", body)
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
	t.Logf("the state once %s, waiting on %s, which nobody handed to Legion, was handed to Legion:\n%s", awaiting, outside, body)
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
	ticked := ticks()
	closed := time.Now()
	verifyClose(outside)
	state, body = settled(t, d, "admit "+awaiting+" once "+outside+", which Legion keeps no record of, closed", func(s api.State) bool {
		return plannerStarted(awaiting, s)
	})
	took := time.Since(closed)
	var mirroredStatus string
	if err := pool.QueryRow(t.Context(), `select status from dispatch_issues where key = $1`, outside).Scan(&mirroredStatus); err != nil {
		t.Fatalf("read the daemon's mirror of %s: %v", outside, err)
	}
	t.Logf("%s closed through Dispatch, mirrored %s, and %s was admitted %s after the close:\n%s",
		outside, mirroredStatus, awaiting, took, body)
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
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v1/issues/"+unlinked, map[string]any{"blocked_by": []string{}}, &unlinking)
	if len(unlinking.BlockedBy) != 0 {
		t.Fatalf("Dispatch answered the removal of %s's links with blocked_by %v", unlinked, unlinking.BlockedBy)
	}
	state, body = settled(t, d, "start the held child "+unlinked+" once its links were taken off", func(s api.State) bool {
		return plannerStarted(unlinked, s) && len(childStatusNotices(t, pool, unlinked)) != 0
	})
	t.Logf("the held child %s started once a person took its links off, %s still unfinished:\n%s", unlinked, elsewhere, body)
	if waits, ok := blockedOn(state, unlinked); ok {
		t.Fatalf("%s started and the state still lists it blocked by %v\nstate %s", unlinked, waits, body)
	}
	notices = childStatusNotices(t, pool, unlinked)
	t.Logf("the child-status notices the daemon queued on %s for its tree's architect: %q", unlinked, notices)
	wantNotice = fmt.Sprintf("%s was admitted under %s: it reached the front of the waiting line and took an admission slot", unlinked, free) + childAdmittedOwnership
	if !slices.Equal(notices, []string{wantNotice}) {
		t.Fatalf("Legion started the held child %s once a person took its links off and queued its tree's architect the child-status "+
			"notices %q; want the one reading %q: a start nobody hears of is the silence the hold's report exists to remove\nstate %s",
			unlinked, notices, wantNotice, body)
	}

	for _, key := range []string{returned, awaiting} {
		awaitDispatchStatus(t, baseURL, key, "in_progress")
		setDispatchStatus(t, baseURL, key, "done")
	}
	state, body = settled(t, d, "release the slots of "+returned+" and "+awaiting+" once they closed", func(s api.State) bool {
		return !slices.Contains(s.Admission.Active, returned) && !slices.Contains(s.Admission.Active, awaiting)
	})
	t.Logf("the roots of steps 5 and 6 closed through Dispatch, leaving their slots free:\n%s", body)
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
	t.Logf("the state once %s, which started its planner, was set back to todo while it waits on %s:\n%s", child, elsewhere, body)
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
	t.Logf("the state once %s closed and its tree finished, handing over %s, held in it on %s:\n%s", free, child, elsewhere, body)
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
	t.Logf("the state once %s, closed in its finished tree, was set back to todo while it waits on %s:\n%s", unlinked, elsewhere, body)
	checked(unlinked, "once a person set it back to todo after its tree finished", state, body)
	childStartsNothingNew("after both children returned from the finished tree", body)

	mark("cleanup-wait-start") // timing-only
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
	mark("cleanup-wait-end") // timing-only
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
	t.Logf("the state once %s, a tree that ran, was taken back after its linger while it waits on %s:\n%s", free, elsewhere, body)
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

	mark("final-blocker-close-start") // timing-only
	verifyClose(elsewhere)
	mark("final-blocker-close-end") // timing-only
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
	mark("body-end") // timing-only
}

func settled(t *testing.T, d *daemon, what string, want func(api.State) bool) (api.State, string) {
	t.Helper()
	var state api.State
	var body []byte
	// DIAGNOSTIC
	started := time.Now()
	var stateReads, predicates time.Duration
	var attempts int
	if t.Name() == "TestBlockedIssuesAreNotStartedAgainstScratchDispatch" {
		defer func() {
			t.Logf("blocker-timing settled %q elapsed=%s state=%s predicate=%s attempts=%d", what, time.Since(started), stateReads, predicates, attempts)
		}()
	}
	// END DIAGNOSTIC
	if !testwait.Holds(testwait.Remaining(t), 20*time.Millisecond, func() bool {
		readStarted := time.Now() // timing-only
		attempts++                // timing-only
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
		// DIAGNOSTIC
		stateReads += time.Since(readStarted)
		predicateStarted := time.Now()
		defer func() { predicates += time.Since(predicateStarted) }()
		// END DIAGNOSTIC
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

const childAdmittedOwnership = ". Its own architect is queued and owns its decomposition, children and acceptance while holding " +
	"the role. You hear its child-status and child-closed notices, a worker-died or worker-stalled of its architect, and its other " +
	"notices while its architect does not hold the role"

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

func architectGrants(t *testing.T, d *daemon, launch runtime.SpawnSpec, tree string) func() string {
	t.Helper()
	session, secret := registerLaunch(t, d, launch)
	return sessionGrants(t, d, session, secret, tree)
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

type blockerQueryTiming struct {
	elapsed time.Duration
	count   int
}

type blockerStateSQLProfile struct {
	mu      sync.Mutex
	queries map[string]blockerQueryTiming
}

type blockerStateQueryStart struct {
	query string
	at    time.Time
}

type blockerStateQueryStartKey struct{}

func (*blockerStateSQLProfile) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(blockerStateQueryMeasureKey{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, blockerStateQueryStartKey{}, blockerStateQueryStart{query: data.SQL, at: time.Now()})
}

func (p *blockerStateSQLProfile) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	start, traced := ctx.Value(blockerStateQueryStartKey{}).(blockerStateQueryStart)
	if !traced {
		return
	}
	elapsed := time.Since(start.at)
	p.mu.Lock()
	row := p.queries[start.query]
	row.elapsed += elapsed
	row.count++
	p.queries[start.query] = row
	p.mu.Unlock()
}

func (p *blockerStateSQLProfile) report(t *testing.T) {
	p.mu.Lock()
	defer p.mu.Unlock()
	queries := make([]string, 0, len(p.queries))
	var sum blockerQueryTiming
	for query, row := range p.queries {
		queries = append(queries, query)
		sum.count += row.count
		sum.elapsed += row.elapsed
	}
	if sum.count == 0 {
		t.Errorf("UNKNOWN: the full state route yielded no query timings")
		return
	}
	sort.Slice(queries, func(i, j int) bool { return p.queries[queries[i]].elapsed > p.queries[queries[j]].elapsed })
	t.Logf("blocker-state-sql total statements=%d elapsed=%s unique=%d", sum.count, sum.elapsed, len(queries))
	for _, query := range queries {
		row := p.queries[query]
		clean := strings.Join(strings.Fields(query), " ")
		t.Logf("blocker-state-sql statements=%d elapsed=%s sql=%s", row.count, row.elapsed, clean)
	}
}
