package daemon

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheMergerOfADeliveredTaskReportsADefectAfterItsMerge runs the daemon with the fake runtime, a
// GitHub stand-in and a scratch Dispatch. The generated merger of task a merges a's pull request
// through a GitHub webhook and then, in the same launch, reports an incidental defect of a's merged
// work with a failed verdict through its bound report route (R23: a merger reports incidental defects
// for new tasks). Dispatch must take the report, record the defect against a's delivered attempt at
// the first read after it, keep a delivered with no new attempt, and queue exactly one message that
// names the report's receipt to the issue's architect.
func TestTheMergerOfADeliveredTaskReportsADefectAfterItsMerge(t *testing.T) {
	t.Parallel()
	var listener *idleRigListener
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "merger-defect", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
		r.cfg.EnvoyURL = listener.url
	})
	architect := r.worker(claim.RoleArchitect)
	issue := r.key
	base := r.repo.Head(t, "main")
	branch := claim.IssueBranch(issue) + ".a"
	head := r.repo.Commit(t, branch, map[string]string{"a.txt": "a\n"}, "Implement a")
	provider, number := attestationPull(r, branch, head, base)
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base); err != nil {
		t.Fatal(err)
	}
	pullURL := fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number)
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="true" workspace="worktree"}
Implement a.
:::

:::plan_task{#a-review role="reviewer" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Review a.
:::
`, "dispatch://"+issue+"/artifact/plan-md#b-a", pullURL))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("the architect's registration of the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	work := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	work.submit(t, client, report.Facts{Summary: "Implemented a.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number}})
	work.worker.endTurn()
	review := takeAttestationTask(r, client, "a-review", claim.RoleReviewer, head, number)
	review.submit(t, client, report.Facts{Summary: "Reviewed a.", Commit: head, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()
	merger := takeAttestationTask(r, client, "generated/merger/1/"+work.saved.Task, claim.RoleMerger, head, number)

	mergeCommit := mergeByWebhook(r, listener, branch, head, number)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to deliver a at its protected merge", func() bool {
		return attestationAttempt(t, readTypedPlan(t, client, issue), work.start.Run).Delivered
	})
	t.Logf("a's attempt %s is delivered at merge %s of pull #%d; merger attempt %s launch %d is still running",
		work.start.Run, mergeCommit, number, merger.start.Run, merger.start.Launch)

	defect := report.Facts{
		Summary: "Incidental defect in a's merged work, head " + head + ": an empty input loses its error.",
		Verdict: "fail", Commit: head, FailedTasks: []string{"a"},
	}
	receipt, err := merger.send(t, client, defect)
	if err != nil {
		t.Fatalf("Dispatch refused the defect report that a's merger sent after the merge of a: %v", err)
	}
	if !receipt.ForLaunch(issue, merger.start.Run, merger.start.Launch, merger.saved.Session) {
		t.Fatalf("the defect report's receipt %+v does not name merger attempt %s launch %d of session %s",
			receipt, merger.start.Run, merger.start.Launch, merger.saved.Session)
	}
	view := readTypedPlan(t, client, issue)
	want := dispatch.WorkflowDefect{Attempt: work.start.Run, Receipt: receipt.ID}
	if !slices.Contains(view.Defects, want) {
		t.Fatalf("the merger's defect is not on the issue at the first read after it came: defects %+v, want %+v", view.Defects, want)
	}
	delivered := attestationAttempt(t, view, work.start.Run)
	attempts := 0
	for _, attempt := range view.Attempts {
		if attempt.Definition.ID == "a" {
			attempts++
		}
	}
	if !delivered.Delivered || typedPlanSlot(t, view, "a").Attempt != work.start.Run || attempts != 1 {
		t.Fatalf("the merger's defect reopened a's merged work: attempt %+v, slot %+v, %d attempts of a",
			delivered, typedPlanSlot(t, view, "a"), attempts)
	}
	var notices []string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to queue the defect's message to the architect", func() bool {
		notices = architectNoticesNaming(r, issue, architect.session, receipt.ID)
		return len(notices) > 0
	})
	if len(notices) != 1 {
		t.Fatalf("Dispatch queued %d messages to the architect %s for defect %s, want one: %q", len(notices), architect.session, receipt.ID, notices)
	}
}

func mergeByWebhook(r *tasksRig, listener *idleRigListener, branch, head string, number int) string {
	t := r.t
	t.Helper()
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number)
	var pull map[string]any
	r.hub("merge", http.MethodGet, pullPath, nil, http.StatusOK, &pull)
	merged := mergeAttestationInput(r, "main", branch)
	r.hub("merge", http.MethodPatch, pullPath, map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merged
	r.githubMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pull["state"], pull["merged"], pull["merge_commit_sha"] = "closed", true, merged
	pull["merged_at"], pull["closed_at"], pull["updated_at"] = now, now, now
	pull["user"] = map[string]any{"login": "fixture-worker", "type": "User"}
	payload, err := json.Marshal(map[string]any{
		"action": "closed", "number": number, "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker", "type": "User"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(findingWebhookSecret))
	mac.Write(payload)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, listener.url+"/webhook/github", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", fmt.Sprintf("merge-%s-%d", r.key, number))
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("Envoy webhook of merged %s#%d = %d %s", liveRepo, number, response.StatusCode, body)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to record the protected merge of #%d from the webhook", number), func() bool {
		for _, event := range scratchEventsOf(t, r.dispatch.base, r.key) {
			if event.Type != "pull_request.finalized" {
				continue
			}
			var final struct {
				Number    int    `json:"number"`
				Head      string `json:"head"`
				Merge     string `json:"merge"`
				Protected bool   `json:"protected"`
			}
			if err := json.Unmarshal(event.Payload, &final); err != nil {
				t.Fatal(err)
			}
			if final.Number == number && final.Head == head && final.Merge == merged && final.Protected {
				return true
			}
		}
		return false
	})
	return merged
}

func architectNoticesNaming(r *tasksRig, issue, session, receipt string) []string {
	t := r.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	rows, err := db.Query(t.Context(), `
		select c.body from comments c join delivery_intents i on i.post_kind = 'comment' and i.post_id = c.id
		where c.issue_key = $1 and i.target = $2 order by c.created_at, c.id`,
		issue, "session:"+session)
	if err != nil {
		t.Fatalf("read the messages to the architect %s: %v", session, err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the messages to the architect %s: %v", session, err)
	}
	return slices.DeleteFunc(bodies, func(body string) bool { return !strings.Contains(body, "`"+receipt+"`") })
}
