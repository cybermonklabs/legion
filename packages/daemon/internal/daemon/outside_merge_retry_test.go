package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestOutsideMergeFailureReturnsOnlyCToItsOriginalImplementer(t *testing.T) {
	t.Parallel()
	socket, port := heldSocket(t)
	issuer, identity := outsideMergeDispatchIdentity(t)
	bearer := uuid.NewString()
	bearerFile := filepath.Join(t.TempDir(), "envoy-token")
	if err := os.WriteFile(bearerFile, []byte(bearer), 0o600); err != nil {
		t.Fatal(err)
	}
	var listener *idleRigListener
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		listener = startIdleRigListenerOn(t, r.cfg.NatsURLs[0], "outside-merge-retry", socket, port, "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1", "ENVOY_API_TOKEN="+bearer,
			"ENVOY_OIDC_ISSUER="+issuer, "ENVOY_OIDC_AUDIENCE="+outsideMergeAudience,
			"ENVOY_OIDC_ACCOUNTS="+outsideMergeDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL="+outsideMergeDispatchPrincipal)
		listener.bearer = bearer
		r.cfg.EnvoyURL, r.cfg.EnvoyTokenFile = listener.url, bearerFile
	}, fmt.Sprintf("ENVOY_URL=http://127.0.0.1:%d", port), "ENVOY_ACCOUNT_TOKEN_FILE="+identity)
	bus, err := nats.Connect(r.cfg.NatsURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	inbox := architectDeliveryInbox(t, listener, bus, r.worker(claim.RoleArchitect))

	type input struct {
		id, branch, head, merge string
		pull                    int
		task                    attestationTask
		result                  report.Receipt
	}
	base := r.repo.Head(t, "main")
	branch := claim.IssueBranch(r.key)
	a := input{id: "a", branch: branch + ".a"}
	b := input{id: "b", branch: branch + ".b"}
	c := input{id: "c", branch: branch + ".c"}
	inputs := []*input{&a, &b, &c}
	for _, in := range inputs {
		if in == &c {
			r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+c.branch, a.head)
			mergeAttestationInput(r, c.branch, b.branch)
		}
		in.head = r.repo.Commit(t, in.branch, map[string]string{in.id + ".txt": in.id + "\n"}, "Implement "+in.id)
		_, in.pull = attestationPull(r, in.branch, in.head, base)
	}
	provider := attestationProvider(r)
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base); err != nil {
		t.Fatal(err)
	}
	approveAttestationCheck(r)
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	needs := block + "a " + block + "b " + block + "c"
	form := fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement A.
:::

:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Implement B.
:::

:::plan_task{#c role="implementer" merges="false" workspace="worktree"}
Implement C.
:::

:::plan_task{#test role="tester" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Test A, B and C at C's head. Name every input that fails.
:::
`, needs, fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, c.pull))
	artifact := publishRefusalPlan(r, refusalPlanWriter(r), "", 1, form)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the A/B/C plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	for _, in := range inputs {
		in.task = takeAttestationTask(r, client, in.id, claim.RoleImplementer, base, 0)
	}
	for _, in := range inputs {
		in.result = in.task.submit(t, client, report.Facts{Summary: "Implemented " + in.id + ".", Commit: in.head, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: in.pull}})
		in.task.worker.endTurn()
		requireAttestationResult(t, readTypedPlan(t, client, r.key), in.id, in.result)
	}
	c.task.worker.waitState(supervise.StateIdle)
	a.merge, _ = mergeThroughRepositoryWebhook(r, listener, a.branch, a.head, a.pull)
	b.merge, _ = mergeThroughRepositoryWebhook(r, listener, b.branch, b.head, b.pull)
	if a.merge == "" || b.merge == "" || a.merge == b.merge {
		t.Fatalf("want two distinct protected merge commits, got A %s and B %s", a.merge, b.merge)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to deliver A and B", func() bool {
		view := readTypedPlan(t, client, r.key)
		return attestationAttempt(t, view, a.result.Run).Delivered && attestationAttempt(t, view, b.result.Run).Delivered
	})

	tester := takeAttestationTask(r, client, "test", claim.RoleTester, c.head, c.pull)
	before := readTypedPlan(t, client, r.key)
	requireAttestationInputs(t, before, tester.start.Run, []dispatch.WorkflowInput{
		{Attempt: a.result.Run, Attests: true}, {Attempt: b.result.Run, Attests: true}, {Attempt: c.result.Run, Attests: true},
	})
	if definition := attestationAttempt(t, before, tester.start.Run).Definition; len(definition.Needs) != 3 || len(definition.Attests) != 3 {
		t.Fatalf("the tester must explicitly need and attest all three inputs: needs %v, attests %v", definition.Needs, definition.Attests)
	}
	if cAttempt := attestationAttempt(t, before, c.result.Run); cAttempt.Delivered ||
		!slices.ContainsFunc(before.PullRequests, func(pull dispatch.WorkflowPull) bool {
			return pull.Repository == liveRepo && pull.Number == c.pull && pull.Head == c.head && pull.State == "open" && pull.Merge == ""
		}) {
		t.Fatalf("C must remain unmerged at %s: attempt %+v, pulls %+v", c.head, cAttempt, before.PullRequests)
	}
	original := attestationAttempt(t, before, c.result.Run)
	if len(original.Launches) != 1 || original.Launches[0].Agent == "" || original.Launches[0].Session != c.task.saved.Session {
		t.Fatalf("C's original implementation has no confirmed agent and session: %+v", original.Launches)
	}
	implementerStarts := taskRoleRuntimeStarts(r, claim.RoleImplementer)
	testerStarts := taskRoleRuntimeStarts(r, claim.RoleTester)

	_, err = tester.send(t, client, report.Facts{Summary: "Unknown input fails.", Verdict: "fail", FailedTasks: []string{"missing"}, Body: "{}"})
	requireAttestationRefusal(t, err, http.StatusBadRequest, "RUN_REPORT_INPUT", "must name the attested tasks it failed")
	recordAttestationCheck(r, c.head, "fail")
	awaitAttestationCheck(r, client, c.head, "no", "fail")
	failed := report.Facts{Summary: "A, B and C all fail.", Verdict: "fail", FailedTasks: []string{"a", "b", "c"}, Body: "{}"}
	failure := tester.submit(t, client, failed)
	tester.worker.endTurn()
	settled := readTypedPlan(t, client, r.key)
	checked := attestationAttempt(t, settled, tester.start.Run)
	if checked.Report == nil || checked.Report.ID != failure.ID || !checked.Report.Facts.SameAs(failed) ||
		checked.Decision != string(report.TaskFail) || checked.TestedCommit != c.head {
		t.Fatalf("Dispatch did not retain the commit-free failed report %s naming A/B/C and decide it at C's head %s: %+v", failure.ID, c.head, checked)
	}
	wantDefects := []dispatch.WorkflowDefect{{Attempt: a.result.Run, Receipt: failure.ID}, {Attempt: b.result.Run, Receipt: failure.ID}}
	if len(settled.Defects) != 2 || !slices.Contains(settled.Defects, wantDefects[0]) || !slices.Contains(settled.Defects, wantDefects[1]) {
		t.Fatalf("Dispatch recorded defects %+v, want exactly %+v", settled.Defects, wantDefects)
	}

	noticed := map[string]bool{}
	for range wantDefects {
		message := receiveDefectNotice(t, inbox, failure.ID)
		var delivery struct {
			Event struct {
				Payload struct {
					Body string `json:"body"`
				} `json:"payload"`
			} `json:"event"`
		}
		if err := json.Unmarshal([]byte(message.text()), &delivery); err != nil {
			t.Fatal(err)
		}
		body := delivery.Event.Payload.Body
		var matched *input
		for _, in := range inputs[:2] {
			if strings.Contains(body, in.result.Run) && strings.Contains(body, in.merge) {
				matched = in
				break
			}
		}
		if matched == nil || noticed[matched.id] {
			t.Fatalf("defect notice does not pair a distinct A/B attempt with its own protected merge: %q", body)
		}
		noticed[matched.id] = true
		t.Logf("defect %s links task %s attempt %s to its protected merge %s", failure.ID, matched.id, matched.result.Run, matched.merge)
	}

	retry := takeAttestationTask(r, client, "c", claim.RoleImplementer, "", 0)
	after := readTypedPlan(t, client, r.key)
	returned := attestationAttempt(t, after, retry.start.Run)
	if returned.Previous != c.result.Run || !slices.Equal(returned.Findings, []string{failure.ID}) || len(taskAttempts(after, "c")) != 2 {
		t.Fatalf("C did not start exactly one retry of %s with finding %s: %+v", c.result.Run, failure.ID, returned)
	}
	if len(returned.Launches) != 1 || returned.Launches[0].Agent != original.Launches[0].Agent ||
		returned.Launches[0].Session != c.task.saved.Session || retry.saved.Claim != c.task.saved.Claim || retry.saved.Session != c.task.saved.Session ||
		retry.worker.token != c.task.worker.token || retry.worker.session != c.task.worker.session {
		t.Fatalf("C's retry did not reuse the original implementer: original claim %s, agent %q, session %s; retry claim %s, session %s, Dispatch launches %+v",
			c.task.saved.Claim, original.Launches[0].Agent, c.task.saved.Session, retry.saved.Claim, retry.saved.Session, returned.Launches)
	}
	for _, in := range inputs[:2] {
		kept := attestationAttempt(t, after, in.result.Run)
		slot := typedPlanSlot(t, after, in.id)
		if slot.Attempt != in.result.Run || slot.Ready || slot.LaunchReady || len(taskAttempts(after, in.id)) != 1 ||
			!kept.Delivered || len(kept.Launches) != 1 || !slices.ContainsFunc(after.PullRequests, func(pull dispatch.WorkflowPull) bool {
			return pull.Repository == liveRepo && pull.Number == in.pull && pull.Head == in.head &&
				pull.Base == "main" && pull.State == "merged" && pull.Protected && pull.Merge == in.merge
		}) {
			t.Fatalf("%s returned, started again or lost its delivery at %s: slot %+v, attempt %+v, pulls %+v", in.id, in.merge, slot, kept, after.PullRequests)
		}
	}
	if len(taskAttempts(after, "test")) != 1 || len(attestationAttempt(t, after, tester.start.Run).Launches) != 1 ||
		taskRoleRuntimeStarts(r, claim.RoleImplementer) != implementerStarts || taskRoleRuntimeStarts(r, claim.RoleTester) != testerStarts {
		t.Fatalf("the failed report started an extra process or returned the tester: tester attempts %+v, implementer starts %d to %d, tester starts %d to %d",
			taskAttempts(after, "test"), implementerStarts, taskRoleRuntimeStarts(r, claim.RoleImplementer), testerStarts, taskRoleRuntimeStarts(r, claim.RoleTester))
	}
	t.Logf("C alone returned from %s to %s with saved launch %s in original implementer %s, session %s",
		c.result.Run, retry.start.Run, retry.saved.BindingID, retry.saved.Claim, retry.saved.Session)
}
