//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const repairArchiveCase = "repair-archive-lifecycle"

//nolint:paralleltest // The installed rig sets its broker and database environment.
func TestComposedRepairArchiveLifecycleLive(t *testing.T) {
	if !slices.Contains(strings.Split(os.Getenv("LEGION_E2E_COMPOSED_CASES"), ","), repairArchiveCase) {
		t.Skip("select the repair-archive-lifecycle composed workflow case")
	}
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		evidence := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if evidence == "" {
			evidence = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", evidence)
	}
	composedRepairArchiveLifecycle(t)
}

func composedRepairArchiveLifecycle(t *testing.T) {
	const (
		repair = "repair"
		kept   = "delivery"
		branch = "repair-work"
		tag    = "legion-cancelled/repair"
		check  = "archive-delivery"
		reason = "Retire the running repair and retain its original pushed revision."
	)
	var remote atomic.Pointer[string]
	var tagReads atomic.Int32
	f := newComposedOutsideOn(t, repairArchiveCase, func(w http.ResponseWriter, req *http.Request) bool {
		prefix := "/repos/" + composedSourceRepo + "/git/ref/tags/"
		if req.Method != http.MethodGet || req.URL.Path != prefix+tag {
			return false
		}
		repo := remote.Load()
		if repo == nil {
			http.NotFound(w, req)
			return true
		}
		ref := "refs/tags/" + tag
		out, err := exec.CommandContext(req.Context(), "git", "--git-dir", *repo, "rev-parse", "--verify", ref).Output()
		if err != nil {
			http.NotFound(w, req)
			return true
		}
		tagReads.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"ref": ref,
			"object": map[string]string{"type": "commit", "sha": strings.TrimSpace(string(out))}})
		return true
	}, true, "DISPATCH_CREATE_HELD_PLAN_FIELDS=on")
	repository := f.gitHome.Dir()
	remote.Store(&repository)
	issue := f.issue(f.home, "Cancel and archive a running defect repair", "backlog", "")
	repairCheckPrerequisite := f.issue(f.home, "Prerequisite for the repair's independent tester", "backlog", "")
	listener := f.deliveryListener()
	firstPull := f.openDeliveryPull(listener, issue.Key, "first-delivery", "main")
	register := archivePlanCLI(t, f, issue.Key)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	team := f.planTeam(f.home, issue.Key)
	f.waitForPullOfIssue(firstPull, issue.Key)
	verification := f.home.uploadDocument(issue.Key, "verification.md",
		":::check{#"+check+" when=\"default_branch\" surface=\"cli\" run=\"git show\" negative_control=\"The previous tree lacks the delivered file.\"}\nVerify the delivered file on main.\n:::\n")
	f.home.approve(verification)

	pullBlock := func(task string, pull composedPull) string {
		return fmt.Sprintf(":::plan_task{#%s role=\"implementer\" merges=\"true\" pull_request=\"https://github.com/%s/pull/%d\"}\nDeliver %s.\n:::\n\n", task, composedSourceRepo, pull.number, task)
	}
	firstPlan := pullBlock("initial", firstPull) + fmt.Sprintf(`:::plan_task{#review role="reviewer" attests="dispatch://%s/artifact/plan-md#b-initial"}
Review the first delivery.
:::

`, issue.Key)
	doc := f.publishPlan("first-plan-document", team, issue.Key, firstPlan)
	architect, session := f.architectClient(team)
	revise := func(label, content string, version int) {
		t.Helper()
		answer := f.callWith(architect, label, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": "plan.md", "content": content, "actor": map[string]string{"kind": "session", "id": session},
			"precondition": map[string]string{"document": f.home.documentToken(issue.Key, "plan.md")},
		}, http.StatusCreated, http.StatusOK)
		var saved struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
			Version struct {
				Number int `json:"number"`
			} `json:"version"`
		}
		if err := json.Unmarshal(answer, &saved); err != nil || saved.Artifact.ID != doc || saved.Version.Number != version {
			t.Fatalf("%s: the architect must save version %d of the same plan document: %s (%v)", label, version, answer, err)
		}
	}
	register("initial", doc, 1)
	client := dispatch.New(f.origin, api.DaemonAPIVersion(), f.clients[f.home].Transport)
	snapshot := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, issue.Key) }
	worker := func(task string, role claim.Role) composedWorker {
		t.Helper()
		slot := typedPlanSlot(t, snapshot(), task)
		w := f.workerForTask(f.home, issue.Key, role, slot.Key, false)
		f.assertStart(w, issue.Key, f.workflow(task+"-start", issue.Key).slot(t, task))
		return w
	}
	initial := worker("initial", claim.RoleImplementer)
	first := f.report(initial, report.Facts{Summary: "Deliver the first change", Commit: firstPull.head, Body: `{}`, PullRequest: firstPull.result()})
	firstMerge := f.landDeliveryPull(listener, "initial-protected-merge", firstPull, true)
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the first report to stand as delivered before the review", func() bool {
		attempt, found := taskAttemptOf(snapshot(), initial.start.Attempt)
		return found && attempt.Delivered
	})
	reviewer := worker("review", claim.RoleReviewer)
	defect := f.report(reviewer, report.Facts{Summary: "The delivered change needs a repair", Verdict: "fail", Commit: firstPull.head,
		Body: `{}`, FailedTasks: []string{"initial"}})
	wantDefect := dispatch.WorkflowDefect{Attempt: initial.start.Attempt, Receipt: defect.ID}
	if view := snapshot(); !slices.Contains(view.Defects, wantDefect) {
		t.Fatalf("the original review did not record its defect: %+v", view.Defects)
	}

	repairBlock := fmt.Sprintf(`:::plan_task{#repair role="implementer" merges="false" fixes_defect=%q}
Repair the defect in the first delivery.
:::

`, defect.ID) + composedCheckMarkdown(issue.Key, "repair-check", repair, "dispatch://"+repairCheckPrerequisite.Key)
	revise("repair-plan-document", firstPlan+repairBlock, 2)
	register("start-repair", doc, 2)
	original := worker(repair, claim.RoleImplementer)
	git := fixturegit.Isolated(t, t.TempDir())
	worktree := t.TempDir()
	git.Run(worktree, "git", "clone", "--branch", "main", repository, ".")
	if err := os.WriteFile(filepath.Join(worktree, "repair.txt"), []byte("Unmerged original repair.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(worktree, "git", "add", "repair.txt")
	git.Run(worktree, "git", "commit", "--no-gpg-sign", "-m", "Prepare the original repair")
	head := git.Run(worktree, "git", "rev-parse", "HEAD")
	git.Run(worktree, "git", "push", "origin", "HEAD:refs/heads/"+branch, "HEAD:refs/tags/"+tag)
	if f.gitHome.Head(t, branch) != head || f.gitHome.Head(t, "main") != firstMerge.Merge {
		t.Fatalf("the repair must be pushed and unmerged at %s", head)
	}
	archivedWork := f.submitWorkerReport(original, composedWorkerReportInput{WaitForStop: true,
		Facts: report.Facts{Summary: "Record the pushed repair before cancellation", Commit: head, Body: `{}`}})

	deliveryPull := f.openDeliveryPull(listener, issue.Key, "final-delivery", "main")
	f.waitForPullOfIssue(deliveryPull, issue.Key)
	deliveryBlock := pullBlock(kept, deliveryPull) + composedCheckMarkdown(issue.Key, "delivery-check", kept)
	revise("delivery-plan-document", firstPlan+repairBlock+deliveryBlock, 3)
	register("add-delivery", doc, 3)
	delivery := worker(kept, claim.RoleImplementer)
	if waiting := typedPlanSlot(t, snapshot(), "repair-check"); waiting.Attempt != "" || waiting.Ready {
		t.Fatalf("the repair checker must still be waiting on its separate prerequisite: %+v", waiting)
	}
	before := snapshot()
	prior, found := taskAttemptOf(before, original.start.Attempt)
	if !found || prior.Definition.FixesDefect != defect.ID || prior.Report == nil || prior.Report.ID != archivedWork.ID ||
		len(prior.Launches) != 1 || prior.Launches[0].Retired || prior.Launches[0].EndedAt != nil || prior.Launches[0].ScopeEndedAt != nil {
		t.Fatalf("the reported repair must still be running with its original defect marker: %+v", prior)
	}
	defectOwed := func(label string) bool {
		return slices.ContainsFunc(f.readClose(label, issue.Key).Blockers, func(blocker composedCloseBlocker) bool {
			return blocker.Rule == "CLOSE_DEFECT_OPEN" && slices.Contains(blocker.Keys, defect.ID)
		})
	}
	if !defectOwed("before-cancellation-defect-open") {
		t.Fatal("the running repair must leave its original defect open")
	}
	revise("cancellation-plan-document", firstPlan+deliveryBlock, 4)
	wantArchive := report.TaskArchive{Task: original.start.Task, Repository: composedSourceRepo, Tag: tag, Commit: head}
	cancellation, err := json.Marshal([]report.PlanTaskCancellation{{Task: repair, Reason: reason}})
	if err != nil {
		t.Fatal(err)
	}
	archives, err := json.Marshal([]report.TaskArchive{wantArchive})
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--cancellations", string(cancellation), "--archives", string(archives)}
	answer := register("cancel-repair", doc, 4, args...)
	var selected api.PlanRegisterResponse
	wantAttempt := api.RegisteredAttempt{Task: kept, TaskKey: delivery.start.Task, Attempt: delivery.start.Attempt, State: "running"}
	if err := json.Unmarshal(answer, &selected); err != nil || selected.Plan.Version != 4 ||
		!slices.Contains(selected.Plan.Attempts, wantAttempt) || slices.ContainsFunc(selected.Plan.Attempts, func(attempt api.RegisteredAttempt) bool {
		return attempt.TaskKey == original.start.Task
	}) {
		t.Fatalf("the cancellation response must retain the separate running attempt: got %s, want %+v (%v)", answer, wantAttempt, err)
	}
	var archive report.TaskArchive
	requireArchive := func(stage string) report.TaskArchive {
		t.Helper()
		read := assertRepairArchive(t, f, issue.Key, stage, original.start, archivedWork, wantDefect, reason)
		if archive.Tag != "" && read != archive {
			t.Fatalf("%s: the original archive changed: %+v, want %+v", stage, read, archive)
		}
		return read
	}
	message := "Task `" + repair + "` was cancelled. Reason: " + reason
	notice := func() string {
		t.Helper()
		return requireRepairCancellationNotice(t, f, original.start.Session, message)
	}
	archive = requireArchive("after cancellation")
	if defectOwed("after-cancellation-defect-settled") {
		t.Fatal("the cancelled repair must satisfy the original defect disposition")
	}
	noticeID := notice()
	noticeTransport, err := composedRoleTransport(f.broker.URL, original.start.Session, getenvOf(map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: original.role.subject,
		cipherclient.KeyDirVar:           original.role.keyDir,
	}))
	if err != nil {
		t.Fatal(err)
	}
	noticeJSON := f.callWith(&http.Client{Transport: noticeTransport}, "reason-read-by-original-worker", http.MethodGet,
		"/api/v2/messages/"+noticeID+"?session="+url.QueryEscape(original.start.Session), nil, http.StatusOK)
	var delivered struct {
		ID     string `json:"id"`
		Target string `json:"target"`
		Body   string `json:"body"`
	}
	if err := json.Unmarshal(noticeJSON, &delivered); err != nil || delivered.ID != noticeID ||
		delivered.Target != "session:"+original.start.Session || delivered.Body != message {
		t.Fatalf("the original worker must read its exact cancellation reason: %s (%v)", noticeJSON, err)
	}
	if replay := register("exact-replay", doc, 4, args...); !bytes.Equal(replay, answer) || notice() != noticeID || tagReads.Load() != 1 {
		t.Fatalf("exact cancellation replay must return the original response and notice without rereading the tag: %s (%d tag reads)", replay, tagReads.Load())
	}
	requireArchive("after replay")
	retained := f.report(delivery, report.Facts{Summary: "Deliver the separate change", Commit: deliveryPull.head, Body: `{}`, PullRequest: deliveryPull.result()})
	checker := worker("delivery-check", claim.RoleTester)
	deliveryCheck := f.report(checker, report.Facts{Summary: "The separate delivery passes review", Verdict: "pass", Commit: deliveryPull.head, Body: `{}`})
	f.home.d.stop()
	rebindHeldPorts(t, &f.home.cfg)
	f.home.boot()
	requireArchive("after daemon restart")
	if notice() != noticeID {
		t.Fatal("the restart changed the original cancellation notice")
	}

	git.Run(worktree, "git", "push", "origin", ":refs/heads/"+branch)
	if deleted, err := f.gitHome.TryHead(branch); err != nil || deleted != "" {
		t.Fatalf("the repair branch must be deleted on the remote: %q (%v)", deleted, err)
	}
	if deleted := requireArchive("after remote branch deletion"); deleted != wantArchive {
		t.Fatalf("the recorded archive must name the original tag: %+v, want %+v", deleted, wantArchive)
	}
	git.Run(worktree, "git", "switch", "--detach", firstMerge.Merge)
	git.Run(worktree, "git", "commit", "--no-gpg-sign", "--allow-empty", "-m", "Reuse the former repair branch")
	rewritten := git.Run(worktree, "git", "rev-parse", "HEAD")
	git.Run(worktree, "git", "push", "--force", "origin", "HEAD:refs/heads/"+branch)
	if f.gitHome.Head(t, branch) != rewritten || rewritten == head || git.Run(repository, "git", "merge-base", rewritten, head) == head {
		t.Fatalf("the rewritten remote branch %s still reaches the old repair %s", rewritten, head)
	}
	requireArchive("after remote branch rewrite")
	landed := f.landDeliveryPull(listener, "retained-protected-merge", deliveryPull, true)
	requireArchive("after protected merge")

	requireRepairClosePending(t, f, team, delivery.start.Task, check)
	if state := f.readClose("still-open-without-agreed-pass", issue.Key); state.State != "open" || state.Disposition != nil {
		t.Fatalf("the issue closed before its agreed result: %+v", state)
	}
	git.Run(repository, "git", "show", landed.Merge+":final-delivery.txt")
	if previous := git.Run(repository, "git", "ls-tree", firstMerge.Merge, "--", "final-delivery.txt"); previous != "" {
		t.Fatalf("the first merge %s unexpectedly contained the final delivery file", firstMerge.Merge)
	}
	written := f.call("agreed-check-result", http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", map[string]string{
		"check": check, "verdict": "pass", "commit": landed.Merge, "surface": "cli", "run": "git show",
		"observed": "The delivered file is present in the protected merge.", "negative_control": "The previous tree lacks the delivered file.",
	}, http.StatusCreated)
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(written, &recorded); err != nil || recorded.Result.ID == "" {
		t.Fatalf("the agreed check did not record a result: %s (%v)", written, err)
	}
	requireArchive("after the agreed check result")
	closeEvent := f.verifyClose(team)
	closes := slices.DeleteFunc(scratchEventsOf(t, f.board.base, issue.Key), func(event scratchEvent) bool {
		return event.Type != "issue.closed"
	})
	if len(closes) != 1 || strconv.FormatInt(closes[0].ID, 10) != closeEvent {
		t.Fatalf("the repair lifecycle must close exactly once with its verified event %s: %+v", closeEvent, closes)
	}
	if closed := requireArchive("after verified close"); closed != wantArchive {
		t.Fatalf("verified close changed the original archive: %+v, want %+v", closed, wantArchive)
	}
	f.finish([]composedWorkerStart{initial.start, reviewer.start, original.start, delivery.start, checker.start},
		[]report.Receipt{first, defect, archivedWork, retained, deliveryCheck})
}

func requireRepairClosePending(t *testing.T, f *composedOutside, team composedTeam, deliveryTask, check string) {
	t.Helper()
	const assertion = "cancellation must leave Close blocked until the agreed check passes"
	for try := range 8 {
		suffix := strconv.Itoa(try + 1)
		pending := f.readClose("after-merge-check-pending-"+suffix, team.issue)
		if pending.State != "open" || pending.Disposition != nil {
			t.Fatalf("%s: %+v", assertion, pending)
		}
		refusal := f.closeRequest("close-before-agreed-pass-"+suffix, team, pending, uuid.NewString(), http.StatusConflict, http.StatusOK)
		if refusal.Outcome != "refused" || refusal.Code == nil {
			t.Fatalf("%s: %+v", assertion, refusal)
		}
		switch *refusal.Code {
		case "CLOSE_CHECK_PENDING":
			if !slices.ContainsFunc(pending.Blockers, func(blocker composedCloseBlocker) bool {
				return blocker.Rule == *refusal.Code && slices.Contains(blocker.Keys, check)
			}) {
				t.Fatalf("%s: the Close read omitted %s: %+v", assertion, check, pending)
			}
			return
		case "CLOSE_REVISION_STALE":
			changes := slices.DeleteFunc(scratchEventsOf(t, f.board.base, team.issue), func(event scratchEvent) bool {
				return event.Seq <= *pending.Revision || event.Seq > *refusal.Revision
			})
			composedCapture(t, f.name+"-close-revision-events-"+suffix+".json", changes)
			if len(changes) == 0 || int64(len(changes)) != *refusal.Revision-*pending.Revision ||
				slices.ContainsFunc(changes, func(event scratchEvent) bool {
					var changed report.TaskChanged
					if event.Type != "workflow.task.changed" || json.Unmarshal(event.Payload, &changed) != nil {
						return true
					}
					settled := event.Actor == (scratchActor{Kind: "system", ID: "dispatch-check-states"}) &&
						(changed.Task == "delivery" || changed.Task == "delivery-check")
					retro := event.Actor == refusal.Actor && strings.HasPrefix(changed.Task, "generated/retro/") &&
						strings.HasSuffix(changed.Task, "/"+deliveryTask)
					return !settled && !retro
				}) {
				t.Fatalf("unexpected issue events advanced the Close revision from %d to %d: %+v", *pending.Revision, *refusal.Revision, changes)
			}
		default:
			t.Fatalf("%s: Close refused with %s", assertion, *refusal.Code)
		}
	}
	t.Fatal("the issue revision kept changing before Close could answer about the agreed check")
}

func archivePlanCLI(t *testing.T, f *composedOutside, issue string) func(string, string, int, ...string) []byte {
	t.Helper()
	const planPath = "/legion/v1/plans/register"
	var mu sync.Mutex
	type observation struct {
		Path   string `json:"path"`
		Signed bool   `json:"signed"`
		Grant  bool   `json:"grant"`
		Status int    `json:"status"`
		Nonce  bool   `json:"nonce_challenge"`
		Body   []byte `json:"-"`
	}
	var requests []observation
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(f.home.cfg.Port))}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		obs := observation{Path: r.URL.Path, Signed: r.Header.Get("DPoP") != ""}
		if r.Method == http.MethodPost && r.URL.Path == planPath {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(raw, &payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_, obs.Grant = payload["grantId"]
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		captured := httptest.NewRecorder()
		proxy.ServeHTTP(captured, r)
		obs.Status, obs.Nonce, obs.Body = captured.Code, captured.Header().Get("DPoP-Nonce") != "", captured.Body.Bytes()
		mu.Lock()
		requests = append(requests, obs)
		mu.Unlock()
		for name, values := range captured.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(captured.Code)
		_, _ = w.Write(obs.Body)
	}))
	t.Cleanup(front.Close)
	f.home.cfg.DaemonURL = front.URL
	var keyFile string
	return func(label, doc string, version int, dispositions ...string) []byte {
		t.Helper()
		if keyFile == "" {
			owner := f.home.architects[issue]
			key, thumb, err := cipher.NewPaneKey()
			if err != nil {
				t.Fatal(err)
			}
			keyFile = filepath.Join(t.TempDir(), "key.pem")
			if err := os.WriteFile(keyFile, key, 0o600); err != nil {
				t.Fatal(err)
			}
			conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", strings.TrimPrefix(f.streams[f.home].address, "unix://"))
			if err != nil {
				t.Fatalf("connect the registered architect to its daemon: %v", err)
			}
			shim := newTestShim(t, conn)
			shim.send(shimwire.Hello2{BootToken: owner.launch.BootToken, AgentSecrets: &shimwire.AgentSecretsHello{
				Thumbprint: thumb, PodToken: f.broker.MintSubjectToken(t, ciphertest.DelegationAccount, uuid.NewString()),
			}})
			if frame := shim.next(); frame.FrameType() != shimwire.TypeHelloAck {
				t.Fatalf("the architect's process-key Hello2 was refused: %T", frame)
			}
			shim.serve(func() { _, _ = io.Copy(io.Discard, shim.lines) })
		}
		bun, err := hosttool.Path("bun")
		if err != nil {
			t.Fatal(err)
		}
		bundle := os.Getenv("LEGION_TEST_ARCHIVE_DISPATCH_CLI")
		if bundle != "" && !filepath.IsAbs(bundle) && os.Getenv("TEST_SRCDIR") != "" {
			bundle = dispatchBrokerBundle(t, "LEGION_TEST_ARCHIVE_DISPATCH_CLI")
		} else if bundle == "" && proofPluginsDir() != "" {
			bundle = filepath.Join(proofPluginsDir(), "claude-envoy", "dist", "dispatch.js")
		}
		if info, err := os.Stat(bundle); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("the composed case requires the packaged dispatch CLI: %q (%v)", bundle, err)
		}
		args := append([]string{bundle, "plan", "register", "--issue", issue, "--document", doc, "--version", strconv.Itoa(version)}, dispositions...)
		ctx, cancel := replyContext(t)
		defer cancel()
		cmd := exec.CommandContext(ctx, bun, args...)
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "LEGION_DAEMON_URL="+front.URL, shimwire.ProcessKeyFileVariable+"="+keyFile)
		mu.Lock()
		mark := len(requests)
		mu.Unlock()
		output, runErr := cmd.CombinedOutput()
		mu.Lock()
		seen := slices.Clone(requests[mark:])
		mu.Unlock()
		composedCapture(t, f.name+"-"+label+"-cli-requests.json", seen)
		if len(seen) != 2 || slices.ContainsFunc(seen, func(post observation) bool {
			return post.Path != planPath || !post.Signed || post.Grant
		}) || seen[0].Status != http.StatusUnauthorized || !seen[0].Nonce {
			t.Fatalf("%s: dispatch plan register must send DPoP and answer the byProof nonce without using a grant: %+v, output %s", label, seen, output)
		}
		if runErr != nil || seen[1].Status != http.StatusOK {
			t.Fatalf("%s: packaged dispatch plan register failed: HTTP %d, output %s (%v)", label, seen[1].Status, output, runErr)
		}
		composedCapture(t, f.name+"-"+label+"-cli-answer.json", json.RawMessage(seen[1].Body))
		return seen[1].Body
	}
}

func assertRepairArchive(t *testing.T, f *composedOutside, issue, stage string, start composedWorkerStart, receipt report.Receipt, defect dispatch.WorkflowDefect, reason string) report.TaskArchive {
	t.Helper()
	type archivedSlot struct {
		dispatch.WorkflowTaskSlot
		Archive *report.TaskArchive `json:"archive"`
	}
	var view struct {
		dispatch.WorkflowSnapshot
		Tasks []archivedSlot `json:"tasks"`
	}
	body := f.call(stage, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	if err := json.Unmarshal(body, &view); err != nil || view.Issue != issue || view.Plan == nil {
		t.Fatalf("%s: read the selected workflow: %s (%v)", stage, body, err)
	}
	at := slices.IndexFunc(view.Tasks, func(slot archivedSlot) bool { return slot.Key == start.Task })
	if at < 0 {
		t.Fatalf("%s: the workflow lost the original repair slot %s", stage, start.Task)
	}
	slot := view.Tasks[at]
	attempt, found := taskAttemptOf(view.WorkflowSnapshot, start.Attempt)
	if !found || !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != reason || slot.Archive == nil ||
		slot.Attempt != start.Attempt || slot.Ready || slot.LaunchReady || attempt.Current || attempt.Delivered || attempt.PassStands ||
		attempt.Definition.FixesDefect != defect.Receipt || !slices.Contains(view.Defects, defect) ||
		attempt.Report == nil || attempt.Report.ID != receipt.ID || !attempt.Report.ForLaunch(issue, start.Attempt, start.Launch, start.Session) {
		t.Fatalf("%s: the cancelled repair must retain its original defect marker, report, and disposition: slot %+v, attempt %+v", stage, slot, attempt)
	}
	archive := *slot.Archive
	ref := archive.Tag
	if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/tags/" + ref
	}
	resolved, err := exec.CommandContext(t.Context(), "git", "--git-dir", f.gitHome.Dir(), "rev-parse", "--verify", ref+"^{commit}").Output()
	if err != nil || strings.TrimSpace(string(resolved)) != receipt.Commit || archive.Commit != receipt.Commit || archive.Repository != composedSourceRepo {
		t.Fatalf("%s: the recorded archive ref must still reach the original repair commit: %+v resolved to %q, want %s (%v)", stage, archive, resolved, receipt.Commit, err)
	}
	t.Logf("%s: %s retains %s", stage, ref, receipt.Commit)
	return archive
}

func requireRepairCancellationNotice(t *testing.T, f *composedOutside, session, message string) string {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	var id string
	var total, exact int
	if err := conn.QueryRow(t.Context(), `
		select coalesce(min(m.id::text), ''), count(*), count(*) filter (
			where m.target = 'session:' || $2 and i.target = m.target and i.addressee = $2
			  and i.delivery = 'aside' and d.delivery = 'aside' and e.type = 'message.created'
			  and e.payload->>'id' = m.id::text and e.payload->>'target' = m.target)
		from messages m
		left join delivery_intents i on i.post_kind = 'message' and i.post_id = m.id
		left join message_deliveries d on d.message_id = m.id and d.attempt = i.attempt
		left join events e on e.id = i.event_id
		where m.body = $1`, message, session).Scan(&id, &total, &exact); err != nil {
		t.Fatal(err)
	}
	if total != 1 || exact != 1 {
		t.Fatalf("the cancellation reason must reach the original worker exactly once: %d total, %d for %s", total, exact, session)
	}
	return id
}
