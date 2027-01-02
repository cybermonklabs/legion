package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type podWithADisk struct {
	*fake.Runtime
	pods          *sandbox.Runtime
	cluster       *issueSandboxAPI
	name, uid     string
	evictions     chan reportRoundEviction
	startNext     func() runtime.Locator
	startLauncher func()
	stopLauncher  func()
	logs          *syncBuffer
}

type reportRoundEviction struct {
	metav1.ObjectMeta `json:"metadata"`
	DeleteOptions     *metav1.DeleteOptions `json:"deleteOptions"`
}

func (p podWithADisk) UnsentReports(issue, uid string) runtime.UnsentReports {
	if uid != podUpdatePod {
		return runtime.UnsentReports{Unknown: []string{"the update names another pod"}}
	}
	return p.pods.UnsentReports(issue, p.uid)
}

func (p podWithADisk) ReplacePod(ctx context.Context, known runtime.Known, due func(context.Context) error) error {
	if p.evictions == nil {
		return p.Runtime.ReplacePod(ctx, known, due)
	}
	if podOf(known.Locator) != podUpdatePod {
		return fmt.Errorf("the update names pod %q, want %s", podOf(known.Locator), podUpdatePod)
	}
	issue, _ := known.Claim.IssueKey()
	return p.Runtime.ReplacePod(ctx, known, func(ctx context.Context) error {
		return p.pods.ReplaceIssuePod(ctx, issue, p.uid, due)
	})
}

func holdDispatchReport(t *testing.T) (url string, received <-chan string, answer func()) {
	t.Helper()
	got, release := make(chan string, 10), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/legion/v1/claims/activity" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPut || r.URL.Path != podUpdateReportPath || r.Header.Get("Authorization") != "Bearer report-test" {
			t.Errorf("unexpected report request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		key := r.Header.Get("Idempotency-Key")
		select {
		case got <- key:
		case <-release:
		case <-r.Context().Done():
			return
		}
		select {
		case <-release:
			w.Header().Set("Idempotency-Key", key)
			_, _ = fmt.Fprint(w, `{"id":"receipt","status":"accepted"}`)
		case <-r.Context().Done():
		}
	}))
	answer = sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		answer()
		server.Close()
	})
	return server.URL, got, answer
}

const podUpdateReportPath = "/api/v2/issues/" + podUpdateIssue + "/runs/" + custodyTestAttempt + "/reports"
const reportStateBound = 20 * time.Second

func TestAPodUpdateWaitsUntilTheReportOfADeadAgentReachedDispatch(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"pending", "absent", "unreadable", "from an earlier run"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := podlessBreakingRound(t)
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), taskway.NewRegistry(), func(claim.Token, supervise.Event) bool { return true },
				&endRecorder{}, rig.clock.Now, quietLogger())

			states := t.TempDir()
			state := filepath.Join(states, string(claim.RoleImplementer), "agent")
			leaveAnAgentsFiles(t, state)
			request := filepath.Join(state, "saved", savedReportKey+launcherwire.SavedRequestSuffix)
			var url string
			var received <-chan string
			var answer func()
			switch name {
			case "pending":
				url, received, answer = holdDispatchReport(t)
				writeRoleFile(t, request, string(savedReportFile(t, 1, func(saved *launcherwire.SavedReport) {
					saved.Issue, saved.Path = podUpdateIssue, podUpdateReportPath
				})))
			case "unreadable":
				writeRoleFile(t, request, "{")
			case "from an earlier run":
				writeRoleFile(t, request, string(savedReportFile(t, 1, func(saved *launcherwire.SavedReport) {
					saved.Issue, saved.Path = podUpdateIssue, podUpdateReportPath
					saved.SavedAt = time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC)
				})))
			}
			pod := podOfRealLaunchers(t, rig, runs, states, url, nil, false)
			rig.s.runtime = pod
			told := func() runtime.UnsentReports { return pod.UnsentReports(podUpdateIssue, podUpdatePod) }
			testwait.WithinPolling(t, reportStateBound, testwait.Poll, "each launcher of the pod tells its reports", func() bool {
				return len(told().Unknown) == 0
			})

			if name != "pending" {
				rig.sweepsSettled(1)
				if calls := rig.issueReplacements(); len(calls) != 1 {
					t.Fatalf("no report waits on the disk, and the pod was replaced %d times, want once", len(calls))
				}
				return
			}
			if key := testwait.ReceiveWithin(t, reportStateBound, "the dead worker's report", "Dispatch has not received it", received); key != savedReportKey {
				t.Fatalf("Dispatch received report %q, want %s", key, savedReportKey)
			}
			rig.clockAt(podUpdateBound.Add(time.Minute))
			rig.sweepsSettled(2)
			if calls := rig.issueReplacements(); len(calls) != 0 {
				t.Fatalf("the pod was replaced %d times past the bound, and Dispatch did not have the report on its disk", len(calls))
			}

			answer()
			testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the launcher tells that no report waits", func() bool {
				return told().Count == 0
			})
			rig.sweepsSettled(1)
			if calls := rig.issueReplacements(); len(calls) != 1 {
				t.Fatalf("Dispatch has the report, and the pod was replaced %d times, want once", len(calls))
			}
		})
	}
}

func TestAPodUpdateWaitsForBothThePluginWriterAndTheLaunchersReport(t *testing.T) {
	t.Parallel()
	const converted, plugin = claim.RoleImplementer, claim.RoleTester
	for _, first := range []string{"report", "writer"} {
		t.Run(first+" clears first", func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(converted), readyWorker(plugin))
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), taskway.NewRegistry(), rig.sup.post, rig.st, rig.clock.Now, quietLogger())
			rig.s.plan.agentRuns = runs
			states := t.TempDir()
			state := filepath.Join(states, string(converted), "agent")
			leaveAnAgentsFiles(t, state)
			saved := filepath.Join(state, "saved", savedReportKey)
			writeRoleFile(t, saved+launcherwire.SavedRequestSuffix, string(savedReportFile(t, 1, func(report *launcherwire.SavedReport) {
				report.Issue, report.Path = podUpdateIssue, podUpdateReportPath
			})))
			evictions := make(chan reportRoundEviction, 10)
			url, received, answer := holdDispatchReport(t)
			pod := podOfRealLaunchers(t, rig, runs, states, url, evictions, false)
			rig.s.runtime = pod
			reportCount := func(want int) {
				t.Helper()
				testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the launcher tells the report count", func() bool {
					got := pod.UnsentReports(podUpdateIssue, podUpdatePod)
					return got.Count == want && len(got.Unknown) == 0
				})
			}
			if key := testwait.ReceiveWithin(t, reportStateBound, "the converted worker's report", "Dispatch has not received it", received); key != savedReportKey {
				t.Fatalf("Dispatch received report %q, want %s", key, savedReportKey)
			}
			reportCount(1)
			rig.reportsBackgroundWork(plugin, "subagent")
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitRound(plugin, podUpdateRound)
			rig.clockAt(podUpdateStart.Add(72 * time.Hour))
			wantKept := func(when string) {
				t.Helper()
				rig.sweepsSettled(1)
				got, live := pod.cluster.controllerSandboxPodOf(pod.name)
				if !live || got.uid != pod.uid || len(evictions) != 0 {
					t.Fatalf("%s: pod UID %q, live %t, %d eviction requests, want the original %s and no eviction", when, got.uid, live, len(evictions), pod.uid)
				}
			}
			wantKept("both holds are open")
			release := map[string]func(){
				"report": func() {
					answer()
					reportCount(0)
				},
				"writer": func() { rig.reportsNothingRunning(plugin) },
			}
			release[first]()
			wantKept("only the " + first + " cleared")
			for hold, clear := range release {
				if hold != first {
					clear()
				}
			}
			rig.sweepsSettled(1)
			if pod.cluster.pod(pod.name) || len(evictions) != 1 {
				t.Fatalf("after both holds cleared: original pod live %t and %d eviction requests, want the pod gone and one eviction", pod.cluster.pod(pod.name), len(evictions))
			}
			eviction := <-evictions
			options := eviction.DeleteOptions
			if eviction.Name != pod.name || options == nil || options.Preconditions == nil ||
				options.Preconditions.UID == nil || string(*options.Preconditions.UID) != pod.uid {
				t.Fatalf("the eviction was %+v, want pod %s with UID precondition %s", eviction, pod.name, pod.uid)
			}
		})
	}
}

func TestAPodUpdateKeepsAnAuthorityRefusalUntilItsLaunchEndsOrReports(t *testing.T) {
	t.Parallel()
	const (
		ownRetirement         = "the task pass retires the launch"
		keptRetirement        = "the task pass retires the launch on a kept disk"
		anotherClaim          = "the retired binding belongs to another claim"
		noTaskPass            = "the report is accepted after the notice without a task pass"
		retiredAfterRestart   = "the launcher restarts before retirement"
		recoveredAfterRestart = "the launcher restarts before the same launch can report"
		acceptedReceipt       = `{"id":"receipt","status":"accepted"}`
	)
	for _, finish := range []string{"another daemon retires the launch", "retirement survives a daemon restart", retiredAfterRestart, "successor binds", noTaskPass, recoveredAfterRestart, ownRetirement, keptRetirement, anotherClaim} {
		t.Run(finish, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			worker := rig.claimOf(claim.RoleImplementer)
			token := worker.Token
			launch := recordsLaunchersTask(t, rig.st, worker, podUpdateIssue)
			binding := launch.BindingID
			worker.ProcessEnded = supervise.EndedProcess{At: rig.clock.Now(), Generation: worker.Generation, Incarnation: worker.Locator.Incarnation}
			if _, err := rig.st.PutClaim(t.Context(), worker); err != nil {
				t.Fatal(err)
			}
			if err := rig.st.RecordTaskProcessExit(t.Context(), launch); err != nil {
				t.Fatal(err)
			}
			_, err := rig.st.Pool().Exec(t.Context(), `update task_agent_launches set execution_ended_at = $2 where binding_id = $1::uuid`,
				binding, worker.ProcessEnded.At)
			if err != nil {
				t.Fatal(err)
			}
			if finish == anotherClaim {
				other := mustClaimToken(t, podUpdateIssue, claim.RoleTester)
				if _, err := rig.st.Pool().Exec(t.Context(), `update task_agent_launches set claim_token = $2 where binding_id = $1::uuid`, binding, other); err != nil {
					t.Fatal(err)
				}
			}

			states := t.TempDir()
			state := filepath.Join(states, string(claim.RoleImplementer), "agent")
			leaveAnAgentsFiles(t, state)
			request := filepath.Join(state, "saved", savedReportKey+launcherwire.SavedRequestSuffix)
			answerPath := filepath.Join(state, "saved", savedReportKey+launcherwire.SavedAnswerSuffix)
			body := fmt.Sprintf(`{"summary":"Done.","body":"{}","launch":1,"binding_id":%q}`, binding)
			saveAt := func(at time.Time) {
				t.Helper()
				writeRoleFile(t, request+".next", string(savedReportFile(t, 1, func(report *launcherwire.SavedReport) {
					report.Issue, report.Path, report.BindingID, report.SavedAt = podUpdateIssue, podUpdateReportPath, binding, at
					report.Body = body
				})))
				if err := os.Rename(request+".next", request); err != nil {
					t.Fatal(err)
				}
			}
			saveAt(time.Now().Add(-25 * time.Minute))
			allowed := make(chan struct{})
			retired := make(chan struct{})
			if finish == anotherClaim {
				close(retired)
			}
			retirer := "other-daemon"
			if finish == ownRetirement || finish == keptRetirement {
				retirer = "own-daemon"
			}
			retirementPath := strings.TrimSuffix(podUpdateReportPath, "/reports") + "/launches/1"
			workflowPath := "/api/v2/issues/" + podUpdateIssue + "/workflow"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet && r.URL.Path == workflowPath && r.Header.Get("Authorization") == "Bearer daemon-reader" {
					if finish == "successor binds" {
						http.Error(w, "workflow temporarily unreadable", http.StatusServiceUnavailable)
						return
					}
					view := dispatch.WorkflowLaunch{Number: launch.Launch, Agent: string(claim.RoleImplementer)}
					select {
					case <-retired:
						view.Retired = true
					default:
						if finish == "retirement survives a daemon restart" {
							view.Retired, view.Number = true, launch.Launch+1
						}
					}
					_ = json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{
						Issue: podUpdateIssue, Project: podUpdateProject,
						Attempts: []dispatch.WorkflowAttempt{{ID: launch.Attempt, Launches: []dispatch.WorkflowLaunch{view}}},
					})
					return
				}
				if r.Method == http.MethodDelete && r.URL.Path == retirementPath && r.Header.Get("Authorization") == "Bearer "+retirer {
					select {
					case <-retired:
						t.Error("Dispatch received a second retirement of the same launch")
					default:
						close(retired)
					}
					_, _ = fmt.Fprint(w, `{}`)
					return
				}
				if r.Method == http.MethodPost && r.URL.Path == "/legion/v1/claims/activity" {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if r.Method != http.MethodPut || r.URL.Path != podUpdateReportPath ||
					r.Header.Get("Authorization") != "Bearer report-test" || r.Header.Get("Idempotency-Key") != savedReportKey {
					t.Errorf("unexpected saved report request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				sent, err := io.ReadAll(r.Body)
				if err != nil || string(sent) != body {
					t.Errorf("the report body was %q (%v), want %q", sent, err, body)
					http.Error(w, "changed report body", http.StatusBadRequest)
					return
				}
				select {
				case <-allowed:
					w.Header().Set("Idempotency-Key", savedReportKey)
					_, _ = fmt.Fprint(w, acceptedReceipt)
				default:
					w.WriteHeader(http.StatusForbidden)
					_, _ = fmt.Fprint(w, `{"code":"RUN_REPORT_FORBIDDEN","error":"the login does not hold the launch"}`)
				}
			}))
			t.Cleanup(server.Close)
			rig.s.plan.reportWorkflows = dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("daemon-reader", nil))
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), taskway.NewRegistry(), rig.sup.post, rig.st, rig.clock.Now, quietLogger())
			notices := make(chan string, 2)
			keepNotice := lateNoticeKeeper(rig.st)
			runs.refusals.tellLate = func(ctx context.Context, issue, key, reason string, worker claim.Token) error {
				err := keepNotice(ctx, issue, key, reason, worker)
				if err == nil {
					notices <- key + " " + reason
				}
				return err
			}
			evictions := make(chan reportRoundEviction, 4)
			kept := finish == keptRetirement
			pod := podOfRealLaunchers(t, rig, runs, states, server.URL, evictions, kept)
			rig.s.runtime = pod
			var originalDisk string
			if kept {
				originalDisk = pod.keptDisk(t, token)
			}
			loc := *podUpdateLocator(token, podUpdateIssue, pod.uid)
			loc.Sandbox.Name = pod.name
			reportedRefusal := func() bool {
				n, known := pod.pods.UnansweredReports(loc)
				held := pod.UnsentReports(podUpdateIssue, podUpdatePod)
				if kept {
					return known && n == 0 && held.Keeps(podUpdatePod) == "" && strings.Contains(pod.logs.String(), "403 RUN_REPORT_FORBIDDEN")
				}
				return known && n == 0 && held.Count == 1 && len(held.AuthorityRefusals) == 1
			}
			testwait.WithinPolling(t, reportStateBound, testwait.Poll, "Dispatch answered without accepting the report", reportedRefusal)
			wantHeld := func(when string) {
				t.Helper()
				rig.sweepSettled()
				got, live := pod.cluster.controllerSandboxPodOf(pod.name)
				if !live || got.uid != pod.uid || len(evictions) != 0 {
					t.Fatalf("%s: pod UID %q, live %t, %d evictions, want original UID %s held", when, got.uid, live, len(evictions), pod.uid)
				}
			}
			if !kept {
				newPodUpdateRoute(t, rig.s, rig.sup, rig.log).answered(podUpdateIssue, requestedRound)
				if finish == anotherClaim {
					wantHeld("Dispatch retired the exact binding, but the launcher did not own it")
					return
				}
				wantHeld("the daemon recorded the process exit and Dispatch refused its authority, but Dispatch has not proved retirement")
			}
			if finish == retiredAfterRestart || finish == recoveredAfterRestart {
				pod.stopLauncher()
				testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the stopped launcher's report state is unknown", func() bool {
					_, known := pod.pods.UnansweredReports(loc)
					return !known
				})
				wantHeld("the launcher stopped before the report could be sent")
				pod.startLauncher()
				testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the restarted launcher receives the same authority refusal", reportedRefusal)
				wantHeld("the restarted launcher still reports a refusal for the open launch")
			}
			select {
			case notice := <-notices:
				t.Fatalf("the architect heard before 30 minutes: %q", notice)
			default:
			}

			switch finish {
			case "another daemon retires the launch", "retirement survives a daemon restart", retiredAfterRestart:
				other := dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("other-daemon", nil))
				if _, err = other.RetireReportLaunch(t.Context(), launch.Issue, launch.Attempt, launch.Launch); err != nil {
					t.Fatal(err)
				}
				if finish == "retirement survives a daemon restart" {
					rig = rig.restart()
					rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
					pod.Runtime = rig.rt
					rig.s.runtime = pod
					rig.s.plan.reportWorkflows = dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("daemon-reader", nil))
				}
			case "successor binds":
				_, err = rig.st.Pool().Exec(t.Context(), `insert into task_agent_launches
					(issue, task_key, attempt, launch, claim_token, team_run, session, process_generation)
					select issue, task_key, attempt, launch + 1, claim_token, team_run, 'next-session', 2
					from task_agent_launches where binding_id = $1::uuid`, binding)
			case ownRetirement, keptRetirement:
				saved, err := rig.st.ReadTaskLaunch(t.Context(), launch.TaskLaunch, launch.TeamRun)
				if err != nil || saved.EndedAt == nil || saved.ProcessLocator == nil {
					t.Fatalf("read the ended launch with its process: %+v (%v)", saved, err)
				}
				retirementRuntime := reportRetirementRuntime{pod, loc}
				sup := &supervisor{deps: supervise.Deps{Runtime: retirementRuntime}}
				start := taskStart{
					w: &workflowRuntime{
						outbox:         &outbox{supervisor: sup},
						dispatch:       dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("own-daemon", nil)),
						log:            rig.log,
						now:            rig.clock.Now,
						agentProgramOf: everyRoleOnClaudeCode,
					},
					launch: saved, role: claim.RoleImplementer,
					facts: taskgraph.StartFacts{
						Launch: taskgraph.StartLaunch{Number: saved.Launch, Ended: true},
						Left:   taskgraph.StartLeft{Found: true, FormerAgents: taskgraph.Yes, OthersEnded: taskgraph.Yes},
					},
				}
				step := taskgraph.NextStart(start.facts)
				if step.Do != taskgraph.TellLaunchEnd {
					t.Fatalf("the task pass chose %+v, want to tell Dispatch the launch has ended", step)
				}
				if over, err := start.take(t.Context(), step); err != nil || over || !start.facts.Left.EndTold {
					t.Fatalf("the retirement step ended the pass: %t, sent retirement: %t, error: %v", over, start.facts.Left.EndTold, err)
				}
				select {
				case <-retired:
				default:
					t.Fatal("Dispatch did not receive the daemon's retirement")
				}
			case noTaskPass, recoveredAfterRestart:
				saveAt(time.Now().Add(-31 * time.Minute))
				notice := testwait.ReceiveWithin(t, reportStateBound, "the 30-minute notice", "no report notice was stored", notices)
				if !strings.HasPrefix(notice, "unanswered/"+savedReportKey+" ") || !strings.Contains(notice, "403 RUN_REPORT_FORBIDDEN") {
					t.Fatalf("the architect heard %q, want the refusal of %s", notice, savedReportKey)
				}
				rig.clockAt(podUpdateStart.Add(72 * time.Hour))
				wantHeld("the report still has an open launch after the notice")
				close(allowed)
				testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the launcher receives the report receipt", func() bool {
					_, err := os.Stat(answerPath)
					held := pod.UnsentReports(podUpdateIssue, podUpdatePod)
					return err == nil && held.Count == 0 && len(held.Unknown) == 0
				})
				data, err := os.ReadFile(answerPath)
				var answer launcherwire.SavedAnswer
				if err := errors.Join(err, json.Unmarshal(data, &answer)); err != nil || answer.Status != http.StatusOK || answer.Body != acceptedReceipt {
					t.Fatalf("the launcher saved answer %+v (%v), want the accepted receipt for the original request", answer, err)
				}
				select {
				case notice = <-notices:
					t.Fatalf("the architect heard again: %q", notice)
				default:
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if finish == "another daemon retires the launch" || finish == retiredAfterRestart {
				if _, err := os.Stat(answerPath); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the retired sender's answer file exists or cannot be checked (%v), want no receipt", err)
				}
			}
			if kept {
				newPodUpdateRoute(t, rig.s, rig.sup, rig.log).answered(podUpdateIssue, requestedRound)
			}
			rig.sweepSettled()
			if pod.cluster.pod(pod.name) || len(evictions) != 1 {
				t.Fatalf("%s: original pod live %t and %d evictions, want one eviction", finish, pod.cluster.pod(pod.name), len(evictions))
			}
			eviction := <-evictions
			opts := eviction.DeleteOptions
			if eviction.Name != pod.name || opts == nil || opts.Preconditions == nil ||
				opts.Preconditions.UID == nil || string(*opts.Preconditions.UID) != pod.uid {
				t.Fatalf("the eviction was %+v, want pod %s and UID %s", eviction, pod.name, pod.uid)
			}
			t.Logf("evicted %s with original UID %s", pod.name, pod.uid)
			if kept {
				next := pod.startNext()
				if next.Sandbox == nil || next.Sandbox.Name != pod.name || next.Sandbox.PodUID == pod.uid || next.Sandbox.Generation != 2 {
					t.Fatalf("the successor got %+v, want a new pod for the same sandbox %s", next, pod.name)
				}
				if disk := pod.keptDisk(t, token); disk != originalDisk {
					t.Fatalf("the successor's disk is %q, want original disk %q", disk, originalDisk)
				}
				kept, err := os.ReadFile(request)
				if err != nil {
					t.Fatal(err)
				}
				saved, err := launcherwire.DecodeSavedRequest(kept)
				if report, ok := saved.(launcherwire.SavedReport); err != nil || !ok || report.BindingID != binding || report.Body != body {
					t.Fatalf("the retained disk holds %+v (%v), want the retired launch's report with its original binding and body", saved, err)
				}
			}
		})
	}
}

func (p podWithADisk) keptDisk(t *testing.T, token claim.Token) string {
	t.Helper()
	pod, live := p.cluster.controllerSandboxPodOf(p.name)
	disk := p.cluster.diskID(p.name)
	for _, volume := range pod.pod.Spec.Volumes {
		if live && disk != "" && volume.PersistentVolumeClaim != nil && volume.PersistentVolumeClaim.ClaimName == sandbox.IssueClaimName(token) {
			return disk
		}
	}
	t.Fatalf("pod %s does not mount the kept issue claim %s", pod.uid, sandbox.IssueClaimName(token))
	return ""
}

type reportRetirementRuntime struct {
	podWithADisk
	connected runtime.Locator
}

func (p reportRetirementRuntime) UnansweredReports(saved runtime.Locator) (int, bool) {
	if saved.Claim != p.connected.Claim || podOf(&saved) != podUpdatePod || saved.Sandbox.Generation != p.connected.Sandbox.Generation {
		return 0, false
	}
	return p.pods.UnansweredReports(p.connected)
}

func leaveAnAgentsFiles(t *testing.T, state string) {
	t.Helper()
	for _, name := range []string{"journal", "saved"} {
		if err := os.MkdirAll(filepath.Join(state, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	kept, err := journal.Open(filepath.Join(state, "journal"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := kept.NewRun(shimwire.GenerationDir(1)); err != nil {
		t.Fatal(err)
	}
	if err := kept.SetConversation(journal.Conversation{ID: "ses-1", Directory: state}); err != nil {
		t.Fatal(err)
	}
	if err := kept.Close(); err != nil {
		t.Fatal(err)
	}
}

func podOfRealLaunchers(t *testing.T, rig *podUpdateRig, runs *taskwayRuns, states, dispatchURL string, evictions chan reportRoundEviction, keepVolume bool) podWithADisk {
	t.Helper()
	cluster := newIssueSandboxAPI()
	opts := issueSandboxOptions(t, rig.st, quietLogger())
	if keepVolume {
		opts.Sandbox = sandbox.SandboxConfig{Type: sandbox.SandboxMicroVM, MicroVM: &sandbox.MicroVM{
			ComputeClass: "example-microvm", StorageClass: "example-microvm-rwo",
			RuntimeClass: "microvm", DefaultMemory: 256, KeepVolume: true,
		}}
	}
	opts.AgentRuns, opts.Now = runs, rig.clock.Now
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, eviction := kubeEviction(r.URL.Path); eviction && evictions != nil {
			body, err := io.ReadAll(r.Body)
			var request reportRoundEviction
			if err != nil || json.Unmarshal(body, &request) != nil {
				http.Error(w, "invalid eviction", http.StatusBadRequest)
				return
			}
			evictions <- request
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		cluster.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	cluster.url = server.URL
	pods, err := sandbox.New(t.Context(), sandboxRESTConfig(server.URL), opts)
	if err != nil {
		t.Fatal(err)
	}
	type readyPod struct {
		name, uid string
		keys      map[string]string
		end       context.CancelFunc
	}
	ready := make(chan readyPod, 1)
	cluster.onPodReady = func(pod, uid string, keys map[string]string) {
		if key := keys[string(claim.RoleImplementer)]; key != "" {
			boot, end := context.WithCancel(t.Context())
			ready <- readyPod{pod, uid, keys, end}
			go func() { _ = readImplementerOrder(boot, pods, pod, uid, key, make(chan shimwire.LauncherStart, 1)) }()
		}
	}
	cluster.run(t)
	text := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(text, []byte("You implement."), 0o600); err != nil {
		t.Fatal(err)
	}
	token := rig.tokens[claim.RoleImplementer]
	start := func(generation uint64) (runtime.Locator, readyPod) {
		loc, err := pods.Spawn(t.Context(), runtime.SpawnSpec{Claim: token, Project: podUpdateProject, Tree: podUpdateIssue, Issue: podUpdateIssue,
			Role: claim.RoleImplementer, Generation: generation, BootToken: "boot", Prompt: runtime.PromptParts{RolePromptPaths: []string{text}},
			Repository: ghrepo.MustParse(podUpdateRepo), DefaultBranch: "main", PhaseCommits: builtinCommits(claim.RoleImplementer)})
		if err != nil {
			t.Fatal(err)
		}
		served := testwait.Receive(t, "the pod of the issue", ready)
		served.end()
		return loc, served
	}
	_, pod := start(1)

	listener, err := stream.Listen(t.Context(), "tcp://127.0.0.1:0", func(string) (claim.Token, uint64, bool, bool, error) { return "", 0, false, false, nil },
		stream.Options{RPCTimeout: 10 * time.Second, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetLauncherResolver(pods.LauncherResolver())
	logs := &syncBuffer{}
	cfg := launcher.Config{Connect: listener.Addr(), Sandbox: pod.name, PodUID: pod.uid, StateHome: states, Stdout: logs, Stderr: logs,
		StopGrace: time.Second, RolesDir: testtmp.Dir(t, filepath.Join("implementer", "private", "launcher.sock")),
		Roles: slices.Sorted(maps.Keys(pod.keys))}
	if dispatchURL != "" {
		cfg.PaneDispatch = func() (*dispatch.HTTPClient, error) {
			return dispatch.New(dispatchURL, cfg.DispatchContract, dispatch.BearerTransport("report-test", nil)), nil
		}
	}
	login, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(login)
	if err != nil {
		t.Fatal(err)
	}
	for role, key := range pod.keys {
		writeRoleFile(t, filepath.Join(cfg.RolesDir, role, launcher.RoleLauncherDir, launcher.LauncherTokenFile), key)
		writeRoleFile(t, filepath.Join(cfg.RolesDir, launcher.RoleBrokerKeysDir, role, cipherclient.RoleKeyFile),
			string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
		writeRoleFile(t, filepath.Join(cfg.RolesDir, launcher.RoleBrokerKeysDir, role, "dispatch-login.json"),
			`{"dispatch_url":"http://127.0.0.1:1","agent_secrets_url":"http://127.0.0.1:1","made":"2026-01-01T00:00:00Z"}`)
	}
	var stop context.CancelFunc
	var ended chan error
	startLauncher := func() {
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		stop, ended = cancel, result
		go func() { result <- launcher.Run(ctx, cfg) }()
	}
	stopLauncher := func() {
		if stop == nil {
			return
		}
		stop()
		stop = nil
		if err := testwait.Receive(t, "the end of the pod's launcher", ended); !errors.Is(err, context.Canceled) {
			t.Errorf("the launcher of the pod: %v", err)
		}
	}
	startLauncher()
	t.Cleanup(func() {
		stopLauncher()
		if t.Failed() {
			t.Logf("the launchers wrote:\n%s", logs.String())
		}
	})
	return podWithADisk{Runtime: rig.rt, pods: pods, cluster: cluster, name: pod.name, uid: pod.uid, evictions: evictions, logs: logs,
		startLauncher: startLauncher, stopLauncher: stopLauncher,
		startNext: func() runtime.Locator {
			stopLauncher()
			loc, _ := start(2)
			return loc
		}}
}

func writeRoleFile(t *testing.T, file, content string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(content), 0o600)); err != nil {
		t.Fatal(err)
	}
}
