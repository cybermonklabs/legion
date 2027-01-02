package daemon

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/taskbranch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestBranchEntryOfATaskThatDoesNotMergeReachesItsArchitectOnceAndHoldsOnlyTheClose runs one issue on a
// scratch Dispatch and the daemon's controlled runtime. Task a does not merge; task b needs and attests a and
// is the only task that merges. While a runs, a person approves Verification version 1, whose check c names
// a's branch, and then version 2, which changes only check d. Dispatch reports c on a's branch, the daemon's
// notice reaches the architect's session through the listener once, neither approval moves the plan, its
// slots or its attempts, b merges at the protected branch with no pass of c, and Dispatch refuses the close
// with c its only pending check.
func TestBranchEntryOfATaskThatDoesNotMergeReachesItsArchitectOnceAndHoldsOnlyTheClose(t *testing.T) {
	t.Parallel()
	var listener *idleRigListener
	front, serve := branchEntryScopedMintGitHub(t)
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		serve(r.githubURL)
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "branch-entry-proof", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
		r.cfg.EnvoyURL = listener.url
	}, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s", "DISPATCH_GITHUB_API_BASE="+front)
	bus, err := nats.Connect(r.cfg.NatsURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	key := r.key
	architect := r.worker(claim.RoleArchitect)
	topic := notify.RoleTopicPrefix + string(architect.token)
	inbox, _ := findingInbox(t, listener, bus, architect)
	drains := 0
	receipts := func(after string) []record.Notice {
		t.Helper()
		drains++
		barrier := fmt.Sprintf("Barrier %d of %s after %s", drains, key, after)
		sent, err := notify.New(listener.url, listener.bearer).Publish(t.Context(), topic, barrier, nil, fmt.Sprintf("branch-entry-barrier-%s-%d", key, drains))
		if err != nil || sent.Holder != architect.session {
			t.Fatalf("publish %q to %s = %+v, %v, want the architect session %s to hold it", barrier, topic, sent, err, architect.session)
		}
		var told []record.Notice
		timer := time.NewTimer(stepRecordsWait)
		defer timer.Stop()
		for {
			select {
			case envelope := <-inbox:
				if envelope.PayloadSummary == barrier {
					return told
				}
				var notice record.Notice
				if json.Unmarshal([]byte(envelope.Payload), &notice) == nil && notice.Kind == record.VerificationBranchEntryNotice {
					told = append(told, notice)
				}
			case <-timer.C:
				t.Fatalf("the architect session %s of %s received no relay of %q within %s", architect.session, key, barrier, stepRecordsWait)
			}
		}
	}

	base := r.repo.Head(t, "main")
	branchA, branchB := taskbranch.Of(key, "a", 1), taskbranch.Of(key, "b", 1)
	headA := r.repo.Commit(t, branchA, map[string]string{"a.txt": "input a\n"}, "Implement A")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branchB, headA)
	headB := r.repo.Commit(t, branchB, map[string]string{"b.txt": "b carries a\n"}, "Carry A in B")
	if !r.ancestor(headA, headB) {
		t.Fatalf("B's head %s does not carry A's head %s", headB, headA)
	}
	provider, number := attestationPull(r, branchB, headB, base)
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base); err != nil {
		t.Fatal(err)
	}
	block := "dispatch://" + key + "/artifact/plan-md#b-"
	plan := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement A.
:::

:::plan_task{#b role="joiner" needs=%[1]q attests=%[1]q merges="true" workspace="worktree" pull_request=%[3]q}
Carry A and deliver both.
:::

:::plan_task{#review role="reviewer" needs=%[2]q attests=%[2]q}
Review B.
:::
`, block+"a", block+"b", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number)))
	if status, body := r.registerPlan(plan, 1); status != http.StatusOK {
		t.Fatalf("register the plan of %s = %d %s, want 200", key, status, body)
	}
	approveTypedPlan(r)

	a := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	if named := briefBranch.FindStringSubmatch(a.message); len(named) != 2 || named[1] != branchA {
		t.Fatalf("A's brief names branch %q, want %s: %q", named, branchA, a.message)
	}
	before := readTypedPlan(t, client, key)
	var planned []string
	for _, attempt := range before.Attempts {
		if before.Plan != nil && attempt.PlanID == before.Plan.ID && attempt.Definition.BlockID != "" {
			planned = append(planned, attempt.Task)
		}
	}
	if before.Plan == nil || before.Plan.Generation != 1 || !slices.Equal(planned, []string{"a"}) ||
		!attestationAttempt(t, before, a.start.Run).Current || attestationAttempt(t, before, a.start.Run).Report != nil ||
		typedPlanSlot(t, before, "a").Attempt != a.start.Run || typedPlanSlot(t, before, "b").Attempt != "" {
		t.Fatalf("premise: want plan generation 1 with a running and b not started: plan %+v, slots %+v, attempts %+v",
			before.Plan, before.Tasks, before.Attempts)
	}
	planTask := func(id string) dispatch.WorkflowTask {
		t.Helper()
		for _, task := range before.Plan.Tasks {
			if task.ID == id {
				return task
			}
		}
		t.Fatalf("Dispatch's plan of %s has no task %s: %+v", key, id, before.Plan.Tasks)
		return dispatch.WorkflowTask{}
	}
	if taskA, taskB := planTask("a"), planTask("b"); taskA.Merges == nil || *taskA.Merges || taskA.PullRequest != 0 ||
		taskB.Merges == nil || !*taskB.Merges || !slices.Equal(taskB.Needs, []string{"a"}) || !slices.Equal(taskB.Attests, []string{"a"}) {
		t.Fatalf("Dispatch's plan of %s does not hold a that does not merge and b that needs, attests and merges it: a %+v, b %+v", key, taskA, taskB)
	}
	heldA := r.d.claim(a.worker.token)
	issueLaunches := func() []string {
		var launches []string
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == key {
				launches = append(launches, call.Method+" "+string(call.Spec.Claim))
			}
		}
		return launches
	}
	launched := issueLaunches()
	unmoved := func(after string) {
		t.Helper()
		now := readTypedPlan(t, client, key)
		if !reflect.DeepEqual(now.Plan, before.Plan) || !reflect.DeepEqual(now.Tasks, before.Tasks) || !reflect.DeepEqual(now.Attempts, before.Attempts) {
			t.Fatalf("%s changed the workflow of %s: plan %+v, slots %+v, attempts %+v; before: plan %+v, slots %+v, attempts %+v",
				after, key, now.Plan, now.Tasks, now.Attempts, before.Plan, before.Tasks, before.Attempts)
		}
		if held := r.d.claim(a.worker.token); held.Generation != heldA.Generation || !reflect.DeepEqual(held.Locator, heldA.Locator) || held.Locator == nil {
			t.Fatalf("%s moved A's process: %+v, before %+v", after, held, heldA)
		}
		if now := issueLaunches(); !slices.Equal(now, launched) {
			t.Fatalf("%s launched task processes of %s: %q, before %q", after, key, now, launched)
		}
	}

	verification := func(d string) string {
		return fmt.Sprintf(":::check{#c surface=\"cli\" run=\"go test ./...\" branches=%q}\nA passes at its own branch.\n:::\n\n", branchA) +
			":::check{#d surface=\"cli\" run=\"go test ./...\"}\n" + d + "\n:::\n"
	}
	document := r.document("verification.md", verification("The first words of d."))
	approve := func(version int) {
		t.Helper()
		r.person(http.MethodPost, "/api/v1/artifacts/"+document+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
		var approval scratchEvent
		for _, event := range scratchEventsOf(t, r.dispatch.base, key) {
			var approved struct {
				ArtifactID string `json:"artifact_id"`
				Version    int    `json:"version"`
			}
			if event.Type == "artifact.approved" && json.Unmarshal(event.Payload, &approved) == nil &&
				approved.ArtifactID == document && approved.Version == version {
				approval = event
			}
		}
		if approval.ID == 0 {
			t.Fatalf("Dispatch holds no approval of Verification version %d of %s", version, key)
		}
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("the daemon to take the approval of Verification version %d (%s)", version, approval.factID()), func() bool {
			var taken bool
			if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from processed_events where source = 'dispatch' and event_id = $1)`,
				approval.factID()).Scan(&taken); err != nil {
				t.Fatal(err)
			}
			return taken
		})
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon's outbox to send each branch entry notice of "+key, func() bool {
			var queued int
			if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
				key, record.OutboxKindNotice, record.VerificationBranchEntryNotice).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			return queued == 0
		})
	}
	checkC := func() dispatch.CheckBlock {
		t.Helper()
		var results dispatch.IssueResults
		r.person(http.MethodGet, "/api/v1/issues/"+key+"/results", nil, http.StatusOK, &results)
		for _, check := range results.Checks {
			if check.BlockID == "c" {
				return check
			}
		}
		t.Fatalf("Dispatch's results of %s hold no check c: %+v", key, results)
		return dispatch.CheckBlock{}
	}

	scoped := func(after string) {
		t.Helper()
		c := checkC()
		if c.ArtifactID != document || !slices.Equal(c.Branches, []string{branchA}) || c.ComparedNothing != "no_pull_request_on_branches" ||
			c.PassStands.Answer != "no" || c.PassStands.Reason != "no_pull_request_on_branches" {
			t.Fatalf("after %s Dispatch does not report check c of %s on A's branch %s alone, with no pull request there: %+v", after, key, branchA, c)
		}
	}
	approve(1)
	scoped("approval 1")
	first := receipts("approval 1")
	told := fmt.Sprintf("A person approved Verification version 1 for %s. Check %q names branch %q. Task %q uses that branch and does not merge separately.",
		key, "c", branchA, "a")
	if len(first) != 1 || first[0].Kind != record.VerificationBranchEntryNotice || first[0].Role != claim.RoleArchitect ||
		first[0].Version != 1 || first[0].Reason != told {
		t.Fatalf("the architect session of %s received %d verification-branch-entry notices after approval 1 of Verification, want exactly one to the architect naming check c, branch %s and task a, %q: %+v",
			key, len(first), branchA, told, first)
	}
	unmoved("the approval of Verification version 1")

	if uploaded := r.upload("verification.md", verification("Changed words of d."), r.live(document).Token); uploaded.id != document || uploaded.version != 2 {
		t.Fatalf("the second Verification upload of %s is %+v, want %s version 2", key, uploaded, document)
	}
	approve(2)
	scoped("approval 2")
	if again := receipts("approval 2"); len(again) != 0 {
		t.Fatalf("the architect session of %s received %d more verification-branch-entry notices after approval 2 of Verification, which changed only check d, want none: %+v",
			key, len(again), again)
	}
	unmoved("the approval of Verification version 2")

	a.submit(t, client, report.Facts{Summary: "Implemented A.", Commit: headA, Body: "{}"})
	a.worker.endTurn()
	b := takeAttestationTask(r, client, "b", "joiner", headB, number)
	b.submit(t, client, report.Facts{Summary: "Carried A.", Commit: headB, Verdict: "pass", Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number}})
	b.worker.endTurn()
	var passedD struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+key+"/results", map[string]string{
		"check": "d", "verdict": "pass", "commit": headB, "surface": "cli", "run": "go test ./...", "observed": "The tests pass at B's head.",
		"negative_control": "Remove b.txt from B's head; the tests of d then fail.",
	}, http.StatusCreated, &passedD)
	if passedD.Result.ID == "" {
		t.Fatalf("Dispatch named no result of check d at %s", headB)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to publish check d passing at B's head %s", headB), func() bool {
		for _, set := range readTypedPlan(t, client, key).Checks {
			if set.Repository == liveRepo && set.Head == headB && set.Current && set.Serial != 0 &&
				slices.ContainsFunc(set.Checks, func(check dispatch.WorkflowCheck) bool {
					return check.ID == "d" && check.State == "yes" && check.Cursor > 0
				}) {
				return true
			}
		}
		return false
	})
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, headB, number)
	review.submit(t, client, report.Facts{Summary: "Reviewed B.", Commit: headB, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()

	mergerID := "generated/merger/1/" + b.saved.Task
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, fmt.Sprintf("Dispatch's merge gate to carry a at B's head %s and make %s ready", headB, mergerID), func() bool {
		for _, slot := range readTypedPlan(t, client, key).Tasks {
			if slot.ID == mergerID && (slot.LaunchReady || slot.Attempt != "") {
				return true
			}
		}
		return false
	})
	merger := takeAttestationTask(r, client, mergerID, claim.RoleMerger, headB, number)
	admitted := readTypedPlan(t, client, key)
	var mergers []string
	for _, slot := range admitted.Tasks {
		if slot.Role == string(claim.RoleMerger) {
			mergers = append(mergers, slot.ID)
		}
	}
	if !slices.Equal(mergers, []string{mergerID}) {
		t.Fatalf("the merge tasks of %s are %q, want only %s for b", key, mergers, mergerID)
	}
	if c := checkC(); c.PassStands.Answer == "yes" || len(c.PassStands.Results) != 0 {
		t.Fatalf("check c of %s has a pass when b's merge task starts: %+v", key, c)
	}
	merged := branchEntryLand(r, provider, listener, branchB, headB, number)
	merger.submit(t, client, report.Facts{Summary: "Merged B.", Commit: headB,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: number, MergeCommit: merged}})
	merger.worker.endTurn()
	var landed dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to deliver b at its protected merge", func() bool {
		landed = readTypedPlan(t, client, key)
		return attestationAttempt(t, landed, b.start.Run).Delivered
	})
	if !slices.ContainsFunc(landed.PullRequests, func(p dispatch.WorkflowPull) bool {
		return p.Number == number && p.Protected && p.State == "merged" && p.Head == headB && p.Merge == merged
	}) {
		t.Fatalf("Dispatch does not hold b's pull #%d of %s merged at the protected branch: %+v", number, key, landed.PullRequests)
	}
	if c := checkC(); c.PassStands.Answer == "yes" || len(c.PassStands.Results) != 0 {
		t.Fatalf("check c of %s has a pass after b merged: %+v", key, c)
	}

	var state struct {
		State    string `json:"state"`
		Blockers []struct {
			Rule string   `json:"rule"`
			Keys []string `json:"keys"`
		} `json:"blockers"`
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to name what holds "+key+" open", func() bool {
		r.person(http.MethodGet, "/api/v2/issues/"+key+"/close", nil, http.StatusOK, &state)
		return len(state.Blockers) != 0
	})
	if state.State != "open" || len(state.Blockers) != 1 || state.Blockers[0].Rule != "CLOSE_CHECK_PENDING" || !slices.Equal(state.Blockers[0].Keys, []string{"c"}) {
		t.Fatalf("Dispatch's close state of %s = %+v, want it open with check c its only pending check", key, state)
	}
	var refusal *dispatch.Error
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to answer the close of "+key, func() bool {
		closed, err := client.RequestClose(t.Context(), key, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: readTypedPlan(t, client, key).Revision})
		if !errors.As(err, &refusal) {
			t.Fatalf("the verified close of %s = %+v, %v, want Dispatch's refusal", key, closed, err)
		}
		return refusal.Code != dispatch.CloseRevisionStale
	})
	if refusal.Code != "CLOSE_CHECK_PENDING" {
		t.Fatalf("Dispatch refused the close of %s with %+v, want CLOSE_CHECK_PENDING for check c", key, refusal)
	}
	if late := receipts("the refused close"); len(late) != 0 {
		t.Fatalf("the architect session of %s received %d more verification-branch-entry notices after approval 2 of Verification by the refused close, want none: %+v",
			key, len(late), late)
	}
}

func branchEntryScopedMintGitHub(t *testing.T) (string, func(string)) {
	t.Helper()
	up := make(chan *httputil.ReverseProxy, 1)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/app/installations/") && strings.HasSuffix(req.URL.Path, "/access_tokens") {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var asked struct {
				Permissions   map[string]string `json:"permissions"`
				RepositoryIDs []int64           `json:"repository_ids"`
			}
			if json.Unmarshal(body, &asked) == nil && len(asked.Permissions) != 0 && slices.Equal(asked.RepositoryIDs, []int64{attestationRepositoryID}) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"token": doneByChecksAppToken, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "permissions": asked.Permissions,
					"repository_selection": "selected", "repositories": []map[string]any{{"id": attestationRepositoryID, "full_name": liveRepo}},
				})
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
		}
		select {
		case proxy := <-up:
			up <- proxy
			proxy.ServeHTTP(w, req)
		case <-time.After(5 * time.Second):
			http.Error(w, "the tasks rig's GitHub is not serving yet", http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(front.Close)
	return front.URL, func(github string) {
		target, err := url.Parse(github)
		if err != nil {
			t.Fatal(err)
		}
		up <- &httputil.ReverseProxy{Rewrite: func(out *httputil.ProxyRequest) {
			out.SetURL(target)
			out.Out.URL.Path, out.Out.URL.RawPath = out.In.URL.Path, out.In.URL.RawPath
		}}
	}
}

func branchEntryLand(r *tasksRig, provider *pgx.Conn, listener *idleRigListener, branch, head string, number int) string {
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
	request.Header.Set("X-GitHub-Delivery", "land-"+r.key)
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
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to prove b's joined content landed in the protected merge %s of %s#%d", merged, liveRepo, number), func() bool {
		var landed bool
		if err := provider.QueryRow(t.Context(), `select exists(select from workflow_task_carried_heads
			where issue_key = $1 and repository = lower($2) and pull_request = $3 and head_sha = $4 and landed_sha = $5)`,
			r.key, liveRepo, number, head, merged).Scan(&landed); err != nil {
			t.Fatal(err)
		}
		return landed
	})
	return merged
}
