package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestNativeRepositoryCheckerFollowsOnlyItsOwnPlan(t *testing.T) {
	t.Parallel()
	const role = "widget-checker"
	const rolePrompt = "Compare the widget output with the captured request."
	const fileModel = "stand-in/repository-checker"
	const selectedModel = "stand-in/selected-checker"
	const taskPrompt = "Check the change in the selected widget checkout."
	var roleReads atomic.Int64
	r, client := newKeyedSessionPlanRig(t, 2, []string{fileModel, selectedModel}, func(r *tasksRig) {
		main := r.repo.Head(t, "main")
		behind, err := url.Parse(r.githubURL)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(behind)
		directory := "/repos/" + liveRepo + "/contents/" + repositoryRolesDir
		file := directory + "/" + role + ".md"
		text := "---\ntype: testing\nmodel: " + fileModel + "\n---\n" + rolePrompt + "\n"
		r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet || req.URL.Path != directory && req.URL.Path != file {
				proxy.ServeHTTP(w, req)
				return
			}
			if got := req.URL.Query().Get("ref"); got != main {
				t.Errorf("role request %s used ref %q, want default-branch commit %s", req.URL.Path, got, main)
				http.Error(w, "wrong role revision", http.StatusNotFound)
				return
			}
			if req.URL.Path == directory {
				_, _ = fmt.Fprintf(w, `[{"name":%q,"type":"file","size":%d}]`, role+".md", len(text))
				return
			}
			roleReads.Add(1)
			_, _ = io.WriteString(w, text)
		}})
	})
	custom, byDefault := r.issues[0].key, r.issues[1].key
	plan := fmt.Sprintf(`:::plan_task{#build role="implementer" merges="false"}
Implement the widget change.
:::

:::plan_task{#check role=%q model=%q needs=%q}
%s
:::
`, role, selectedModel, "dispatch://"+custom+"/artifact/plan-md#b-build", taskPrompt)
	selectKeyedSessionPlan(t, r, client, plan)
	approveTypedPlan(r)
	implementation := takeKeyedSessionTask(r, client, "build", claim.RoleImplementer)
	before := readTypedPlan(t, client, custom)
	if checker := typedPlanSlot(t, before, "check"); checker.Ready || checker.LaunchReady || checker.Attempt != "" {
		t.Fatalf("repository checker became eligible before its input reported: %+v", checker)
	}

	r.on(byDefault)
	approveTypedPlan(r)
	defaultPlan := awaitKeyedSessionDefaultPlan(t, client, byDefault)
	planner := takeKeyedSessionTask(r, client, "planner", claim.RolePlanner)
	if planner.worker.issue != byDefault || defaultPlan.ArtifactID != nil || strings.Contains(planner.message, taskPrompt) {
		t.Fatalf("the default issue did not start its own planner: plan %+v, prompt %q", defaultPlan, planner.message)
	}

	r.on(custom)
	head := r.repo.Commit(t, claim.IssueBranch(custom), map[string]string{"widget.txt": "widget change\n"}, "implement widget")
	const summary = "The widget now records its request."
	implementation.submit(t, client, report.Facts{Summary: summary, Commit: head, Body: "{}"})
	implementation.worker.endTurn()
	checker := takeKeyedSessionTask(r, client, "check", role)
	spawn := lastLaunch(t, r.rt, checker.worker.token)
	prompt, err := runtime.ComposePrompt(spawn.Prompt)
	if err != nil {
		t.Fatal(err)
	}
	if spawn.Repository.String() != liveRepo || spawn.RoleType != "testing" || spawn.Model != selectedModel ||
		strings.Count(prompt, rolePrompt) != 1 || roleReads.Load() == 0 {
		t.Fatalf("repository checker used %s, type %q, model %q, role reads %d and prompt %q", spawn.Repository, spawn.RoleType, spawn.Model, roleReads.Load(), prompt)
	}
	input := "Input " + implementation.saved.Task + " at " + head + ": " + summary
	if !strings.Contains(checker.message, taskPrompt) || !strings.Contains(checker.message, input) {
		t.Fatalf("checker lacks the exact input revision %s, report, or task text: %q", head, checker.message)
	}
	view := readTypedPlan(t, client, custom)
	step := keyedSessionStep(t, r, checker.start.Run)
	if view.Plan == nil || view.Plan.Source != "owner" || len(view.Plan.Tasks) != 2 || step == nil || step.Type != "testing" {
		t.Fatalf("custom issue lost its selected tasks or the recorded checker type: %+v", view)
	}
	for _, call := range r.rt.CallsOf("Spawn") {
		if call.Spec.Issue == custom && (call.Spec.Role == claim.RolePlanner || call.Spec.Role == claim.RoleTester) {
			t.Fatalf("the custom issue spawned a default worker: %s", call.Spec.Role)
		}
	}
}

func TestNativePlanRoleRefusesOnlyItsLaunchAndCorrectedWorkRuns(t *testing.T) {
	t.Parallel()
	const selected = "stand-in/listed-prober"
	const unavailable = "stand-in/unavailable-prober"
	const role = "widget-prober"
	const rolePrompt = "Probe the widget response headers."
	const taskPrompt = "Probe the corrected widget service."
	const peerPrompt = "Check the separate service without probing the widget."
	const peer = `:::plan_task{#peer role="planner" agent="peer-worker" merges="false"}
` + peerPrompt + `
:::

:::plan_task{#gate role="implementer" merges="false"}
Record the input to the widget probe.
:::
`
	block := func(model string) string {
		return fmt.Sprintf(":::plan_role{#%s type=\"testing\" model=%q}\n%s\n:::\n\n", role, model, rolePrompt)
	}
	for _, tc := range []struct {
		name, block, reason string
	}{
		{"missing role", "", `task role "widget-prober" is undefined`},
		{"unavailable model", block(unavailable), `task role "widget-prober" uses unavailable model "stand-in/unavailable-prober"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, client := newKeyedSessionPlanRig(t, 1, []string{selected}, nil)
			planRef := "dispatch://" + r.key + "/artifact/plan-md#b-"
			work := fmt.Sprintf(`:::plan_task{#probe role="widget-prober" agent="probe-worker" needs=%q merges="false"}
%s
:::
`, planRef+"gate", taskPrompt)
			artifact := selectKeyedSessionPlan(t, r, client, tc.block+peer+"\n"+work)
			before := readTypedPlan(t, client, r.key)
			if probe := typedPlanSlot(t, before, "probe"); probe.Attempt != "" || probe.LaunchReady {
				t.Fatalf("selection already started the blocked probe: %+v", probe)
			}
			approveTypedPlan(r)
			checker := takeKeyedSessionTask(r, client, "peer", claim.RolePlanner)
			if !strings.Contains(checker.message, peerPrompt) || strings.Contains(checker.message, rolePrompt) || strings.Contains(checker.message, taskPrompt) {
				t.Fatalf("the peer received another task's instructions: %q", checker.message)
			}
			gate := takeKeyedSessionTask(r, client, "gate", claim.RoleImplementer)
			head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"probe.txt": "widget input\n"}, "record widget input")
			gate.submit(t, client, report.Facts{Summary: "Recorded the input to the widget probe.", Commit: head, Body: "{}"})
			gate.worker.endTurn()
			var failed string
			testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the probe's launch refusal addressed to its architect", func() bool {
				view := readTypedPlan(t, client, r.key)
				failed = typedPlanSlot(t, view, "probe").Attempt
				if failed == "" {
					return false
				}
				return keyedSessionFailureNotice(t, r, failed, tc.reason)
			})
			if starts := keyedSessionStarts(r, claim.Role(role)); len(starts) != 0 {
				t.Fatalf("the refused role started a process: %+v", starts)
			}
			view := readTypedPlan(t, client, r.key)
			if view.Plan == nil || view.Plan.Version == nil || *view.Plan.Version != 1 || keyedSessionStep(t, r, failed) != nil {
				t.Fatalf("the failed launch became a running session or displaced the selected plan: %+v", view)
			}
			if held := r.d.claim(checker.worker.token); !held.InTurn || held.Session != checker.saved.Session {
				t.Fatalf("the failed probe displaced the unrelated peer: %+v", held)
			}
			const peerResult = "The peer check completed."
			checker.submit(t, client, report.Facts{Summary: peerResult, Verdict: "pass", Body: "{}"})
			checker.worker.endTurn()
			retry := fmt.Sprintf(`:::plan_task{#corrected role="widget-prober" agent="corrected-probe-worker" needs=%q merges="false"}
%s
:::
`, planRef+"peer", taskPrompt)
			updateTypedPlan(r, artifact, 2, block(selected)+peer+"\n"+work+"\n"+retry, http.StatusOK)
			probe := takeKeyedSessionTask(r, client, "corrected", role)
			spawn := lastLaunch(t, r.rt, probe.worker.token)
			prompt, err := runtime.ComposePrompt(spawn.Prompt)
			if err != nil {
				t.Fatal(err)
			}
			if spawn.Model != selected || strings.Count(prompt, rolePrompt) != 1 || !strings.Contains(probe.message, taskPrompt) ||
				!strings.Contains(probe.message, peerResult) || probe.worker.session == checker.worker.session {
				t.Fatalf("corrected launch selected model %q, role prompt %q, task %q, session %s", spawn.Model, prompt, probe.message, probe.worker.session)
			}
			if step := keyedSessionStep(t, r, probe.start.Run); step == nil || step.Type != "testing" || step.Role != role {
				t.Fatalf("corrected probe did not record the authored testing role: %+v", step)
			}
		})
	}
}

func TestNativeKeyedWorkersSerializeTurnsAndKeepPeerSessionsSeparate(t *testing.T) {
	t.Parallel()
	r, client := newKeyedSessionPlanRig(t, 1, nil, nil)
	const xText = "Check the gold request."
	const yText = "Check the next gold request."
	const zText = "Check the blue request."
	const x = `:::plan_task{#x role="planner" agent="gold-worker" merges="false"}
` + xText + `
:::
`
	const yz = `:::plan_task{#y role="planner" agent="gold-worker" merges="false"}
` + yText + `
:::

:::plan_task{#z role="planner" agent="blue-worker" merges="false"}
` + zText + `
:::
`
	artifact := selectKeyedSessionPlan(t, r, client, x)
	approveTypedPlan(r)
	first := takeKeyedSessionTask(r, client, "x", claim.RolePlanner)
	updateTypedPlan(r, artifact, 2, x+"\n"+yz, http.StatusOK)
	peer := takeKeyedSessionTask(r, client, "z", claim.RolePlanner)
	if first.saved.Claim == peer.saved.Claim || first.saved.Session == peer.saved.Session ||
		first.placement.Workspace != "issue" || peer.placement.Workspace != "issue" || first.placement.PlaceKey != peer.placement.PlaceKey ||
		!strings.Contains(first.message, xText) || !strings.Contains(peer.message, zText) || strings.Contains(peer.message, xText) {
		t.Fatalf("distinct keys lost their own work or shared issue placement: first %+v, peer %+v", first.saved, peer.saved)
	}
	first.submit(t, client, report.Facts{Summary: "Gold checked.", Verdict: "pass", Body: "{}"})
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the next gold task to be eligible with its predecessor still in a turn", func() bool {
		view := readTypedPlan(t, client, r.key)
		next := typedPlanSlot(t, view, "y")
		return next.Attempt != "" && next.LaunchReady
	})
	before := readTypedPlan(t, client, r.key)
	next := typedPlanSlot(t, before, "y")
	if y := attestationAttempt(t, before, next.Attempt); len(y.Launches) != 0 {
		t.Fatalf("the busy gold worker received its next task before ending the first turn: %+v", y.Launches)
	}
	if got := r.d.claim(first.worker.token); !got.InTurn {
		t.Fatalf("the first gold worker left its turn before the serialization observation: %+v", got)
	}
	first.worker.endTurn()
	second := takeKeyedSessionTask(r, client, "y", claim.RolePlanner)
	if second.start.Run == first.start.Run || second.saved.BindingID == first.saved.BindingID ||
		second.saved.Claim != first.saved.Claim || second.saved.Session != first.saved.Session ||
		second.saved.ProcessGeneration != first.saved.ProcessGeneration ||
		second.saved.ProcessLocator.Incarnation != first.saved.ProcessLocator.Incarnation ||
		!strings.Contains(second.message, yText) || strings.Contains(second.message, zText) || len(keyedSessionStarts(r, claim.RolePlanner)) != 2 {
		t.Fatalf("the next gold task did not keep the exact original process and its own brief: first %+v, next %+v, prompt %q", first.saved, second.saved, second.message)
	}
	if got := r.d.claim(peer.worker.token); !got.InTurn || got.Session != peer.saved.Session {
		t.Fatalf("the second gold launch displaced the peer's session: %+v", got)
	}
	for _, worker := range []*stepClaimant{peer.worker, second.worker} {
		select {
		case message := <-worker.prompts:
			t.Fatalf("worker %s received an extra task prompt: %q", worker.token, message.Message)
		default:
		}
	}
	second.submit(t, client, report.Facts{Summary: "Second gold check passed.", Verdict: "pass", Body: "{}"})
	second.worker.endTurn()
	peer.submit(t, client, report.Facts{Summary: "Blue check passed.", Verdict: "pass", Body: "{}"})
	peer.worker.endTurn()
}

func TestNativeKeyedWorkerWithMissingTranscriptStartsFresh(t *testing.T) {
	t.Parallel()
	r, client := newKeyedSessionPlanRig(t, 1, nil, nil)
	const first = `:::plan_task{#first role="planner" agent="transcript-worker" merges="false"}
Check the first request.
:::
`
	const next = `:::plan_task{#next role="planner" agent="transcript-worker" merges="false"}
Check the request after the transcript disappeared.
:::
`
	artifact := selectKeyedSessionPlan(t, r, client, first)
	approveTypedPlan(r)
	old := takeKeyedSessionTask(r, client, "first", claim.RolePlanner)
	old.submit(t, client, report.Facts{Summary: "The first request passed.", Verdict: "pass", Body: "{}"})
	old.worker.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the first task's turn and delivery to settle", func() bool {
		current, found, err := r.st.ReadClaim(t.Context(), old.saved.Claim)
		if err != nil {
			t.Fatal(err)
		}
		return found && current.Session == old.saved.Session && current.Pending == nil &&
			(current.State == supervise.StateIdle || current.State == supervise.StateReady)
	})
	r.loseSession(old.worker)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the runtime to record the exact old process exit", func() bool {
		current, found, err := r.st.ReadClaim(t.Context(), old.saved.Claim)
		if err != nil {
			t.Fatal(err)
		}
		return found && current.Generation == old.saved.ProcessGeneration && !current.ProcessEndedAt().IsZero()
	})
	updateTypedPlan(r, artifact, 2, first+"\n"+next, http.StatusOK)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the fresh worker to receive its recovery notice", func() bool {
		r.attach()
		worker := r.claims[old.saved.Claim]
		if worker == nil || worker.session == old.saved.Session {
			return false
		}
		select {
		case prompt := <-worker.prompts:
			if !strings.Contains(prompt.Message, old.saved.Session) || !strings.Contains(prompt.Message, "no session store") ||
				!strings.Contains(prompt.Message, sessionFile(old.saved.Session)) {
				t.Fatalf("fresh worker %s received %+v before the original session's recovery notice", worker.session, prompt)
			}
			if prompt.TaskLaunch != nil {
				r.queue = append([]takenPrompt{{agent: worker, prompt: prompt}}, r.queue...)
				return true
			}
			r.passOver(worker, prompt)
			return true
		default:
			return false
		}
	})
	fresh := takeKeyedSessionTask(r, client, "next", claim.RolePlanner)
	starts := keyedSessionStarts(r, claim.RolePlanner)
	if fresh.saved.Claim != old.saved.Claim || fresh.saved.Session == old.saved.Session ||
		fresh.saved.ProcessGeneration <= old.saved.ProcessGeneration ||
		fresh.saved.ProcessLocator.Incarnation == old.saved.ProcessLocator.Incarnation || len(starts) != 2 ||
		starts[1].ResumeSessionID != "" || starts[1].ResumeSessionFile != "" {
		t.Fatalf("the successor did not get a fresh process and session on its original key: old %+v, fresh %+v, starts %d", old.saved, fresh.saved, len(starts))
	}
	r.pod.mu.Lock()
	refused := slices.Clone(r.pod.refusedResumes)
	r.pod.mu.Unlock()
	want := string(old.saved.Claim) + " " + sessionFile(old.saved.Session)
	if !slices.Equal(refused, []string{want}) {
		t.Fatalf("the launcher refused resumes %v, want one refusal of the missing transcript %q", refused, want)
	}
	prompt, err := runtime.ComposePrompt(starts[1].Prompt)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "no session store") || !strings.Contains(fresh.message, "Check the request after the transcript disappeared.") {
		t.Fatalf("replacement prompt omitted the session loss or the successor's task: %q, %q", prompt, fresh.message)
	}
	if notices := r.lostSessionNotices(old.saved.Session); len(notices) != 1 {
		t.Fatalf("the architect received %d notices for lost session %s: %+v", len(notices), old.saved.Session, notices)
	}
}

func newKeyedSessionPlanRig(t *testing.T, issues int, models []string, configure func(*tasksRig)) (*tasksRig, *dispatch.HTTPClient) {
	t.Helper()
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	proof.cfg.Models = models
	proof.cfg.LaunchFailureLimit = 1
	r := newTasksPodRig(t, &proof, false)
	if configure != nil {
		configure(r)
	}
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: r.githubURL})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, issues, config.Project{}, nil)
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	client := typedPlanDispatchClient(t, r.cfg)
	r.boot()
	r.registerArchitects()
	return r, client
}

func selectKeyedSessionPlan(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, text string) string {
	t.Helper()
	artifact := r.document("plan.md", text)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register version 1 of the task plan: HTTP %d %s", status, body)
	}
	view := readTypedPlan(t, client, r.key)
	if plan := view.Plan; plan == nil || plan.ArtifactID == nil || *plan.ArtifactID != artifact || plan.Version == nil || *plan.Version != 1 {
		t.Fatalf("Dispatch selected %+v, want version 1 of %s", plan, artifact)
	}
	return artifact
}

func awaitKeyedSessionDefaultPlan(t *testing.T, client *dispatch.HTTPClient, issue string) *dispatch.WorkflowPlan {
	t.Helper()
	var plan *dispatch.WorkflowPlan
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the default issue to select its plan", func() bool {
		plan = readTypedPlan(t, client, issue).Plan
		return plan != nil && plan.Source == "default"
	})
	return plan
}

func takeKeyedSessionTask(r *tasksRig, client *dispatch.HTTPClient, id string, role claim.Role) attestationTask {
	t := r.t
	t.Helper()
	var got attestationTask
	var received shimwire.Prompt
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the native prompt for "+id, func() bool {
		r.attach()
		for _, worker := range r.claims {
			if worker.issue != r.key || worker.role != role {
				continue
			}
			select {
			case prompt := <-worker.prompts:
				text, body, ok := strings.Cut(prompt.Message, "\n\nTask report identity: ")
				if !ok || !strings.HasPrefix(text, "Work on task ") {
					continue
				}
				var identity reportTaskIdentity
				if err := json.Unmarshal([]byte(body), &identity); err != nil || identity.Run == "" || identity.Launch == 0 ||
					identity.BindingID == "" || identity.BindingID != prompt.DeliveryID {
					t.Fatalf("invalid task report identity for prompt %q: %+v (%v)", text, identity, err)
				}
				view := readTypedPlan(t, client, r.key)
				slot := typedPlanSlot(t, view, id)
				if slot.Attempt != identity.Run {
					t.Fatalf("the %s worker received another task's prompt: %q", id, text)
				}
				attempt := attestationAttempt(t, view, identity.Run)
				saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, identity.Run)
				process := lastLaunch(t, r.rt, worker.token)
				if err != nil || !found || prompt.TaskLaunch == nil || *prompt.TaskLaunch != saved.TaskLaunch ||
					saved.Launch != identity.Launch || saved.BindingID != identity.BindingID ||
					saved.Claim != worker.token || saved.Session != worker.session || saved.ProcessLocator == nil ||
					saved.ProcessLocator.Claim != worker.token || saved.ProcessGeneration == 0 ||
					saved.ProcessGeneration != process.Generation || process.BootToken != worker.bootToken {
					t.Fatalf("the %s prompt lacks its exact saved process: launch %+v, prompt launch %+v, process generation %d (%v)",
						id, saved, prompt.TaskLaunch, process.Generation, err)
				}
				_, agent, ok := worker.token.Cut()
				index := slices.IndexFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
					return launch.Number == identity.Launch && !launch.Retired && launch.Session == worker.session
				})
				if !ok || index < 0 {
					t.Fatalf("the %s prompt is not bound to its exact session in Dispatch: %+v", id, attempt.Launches)
				}
				public := attempt.Launches[index]
				if public.Agent != string(agent) || public.Placement == nil ||
					public.Placement.Workspace != "issue" || public.Placement.PlaceKey != r.key {
					t.Fatalf("the %s launch did not record agent %s in the workspace of %s: %+v", id, agent, r.key, public)
				}
				got = attestationTask{worker: worker, start: identity, saved: saved, placement: *public.Placement, message: prompt.Message}
				received = prompt
				return true
			default:
			}
		}
		return false
	})
	if before, begun := got.worker.begunAt(received); begun {
		got.worker.awaitTurn(received, before)
	} else {
		got.worker.startTurn(received)
	}
	return got
}

func keyedSessionStarts(r *tasksRig, role claim.Role) []runtime.SpawnSpec {
	var starts []runtime.SpawnSpec
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role == role {
			starts = append(starts, call.Spec)
		}
	}
	return starts
}

func keyedSessionFailureNotice(t *testing.T, r *tasksRig, attempt, reason string) bool {
	t.Helper()
	var seen int
	for _, publication := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))) {
		var notice record.Notice
		if json.Unmarshal([]byte(publication.Payload), &notice) == nil && notice.Kind == "worker-died" &&
			notice.Failure != nil && strings.Contains(notice.Reason, attempt) && strings.Contains(notice.Failure.Detail, reason) {
			seen++
		}
	}
	if seen > 1 {
		t.Fatalf("architect received %d launch refusals for attempt %s", seen, attempt)
	}
	return seen == 1
}

func keyedSessionStep(t *testing.T, r *tasksRig, id string) *report.StepRecord {
	t.Helper()
	var snapshot report.IssueWorkflowSnapshot
	if err := r.personRead("/api/v2/issues/"+r.key+"/workflow", &snapshot); err != nil {
		t.Fatalf("read the recorded task %s: %v", id, err)
	}
	for _, attempt := range snapshot.Attempts {
		if attempt.ID == id {
			return attempt.Step
		}
	}
	t.Fatalf("the workflow of %s did not retain attempt %s", r.key, id)
	return nil
}
