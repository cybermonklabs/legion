//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestStepRecordsWriterLive(t *testing.T) {
	t.Parallel()
	l := &stepRecordsLive{stepRecordsRig: newHistoricalStepReader(t)}
	l.writerRefused()
}

func TestStepRecordsReadLive(t *testing.T) {
	// Not parallel: the composed review case sets its evidence directory for subprocesses.
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", dir)
	composedReviewPassSecond(t, "step-records-read-by-issue", true, true, (*composedOutside).readStepsByIssue)
}

func stepReaderGitHub(w http.ResponseWriter, req *http.Request) bool {
	if req.Method != http.MethodGet {
		return false
	}
	switch req.URL.Path {
	case "/installation/repositories":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 1, "repositories": []map[string]string{{"full_name": composedSourceRepo}},
		})
		return true
	case "/repos/" + composedSourceRepo + "/actions/workflows/.github/workflows/ci-results.yaml",
		"/repos/" + composedSourceRepo + "/actions/workflows/.github/workflows/ci-results-push.yaml",
		"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results.yaml",
		"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results-push.yaml":
		http.NotFound(w, req)
		return true
	}
	return false
}

const stepRecordsReaderSession = "ses_step_records_reader"

type stepRecordsLive struct {
	*stepRecordsRig
	root    string
	cliHome string
	reader  string
}

func (f *composedOutside) readStepsByIssue(issue string) {
	t := f.t
	t.Helper()
	if got := f.home.issue(issue).Status; got != "done" {
		t.Fatalf("the reviewed issue's status is %q, want done", got)
	}
	token := f.home.mintPersonalToken("step-records-reader", "person")
	shell := cliShell{t: t, dir: t.TempDir(), session: stepRecordsReaderSession, base: f.board.base, token: token}
	out, code := runStepRecordsCLI(shell, liveCLICheckout(t), "steps", "--issue", issue)
	if code != 0 {
		t.Fatalf("dispatch steps --issue %s as the person exited %d:\n%s", issue, code, out)
	}
	printed, err := parseSteps(issue, out)
	if err != nil {
		t.Fatalf("read step records for %s:\n%s\n%v", issue, out, err)
	}
	var reviews []stepLine
	for _, row := range printed.lines {
		if row.task == "review" && row.role == "reviewer" && row.kind == "step" {
			reviews = append(reviews, row)
		}
	}
	for i, result := range []string{"failed", "passed"} {
		attempt := i + 1
		if len(reviews) <= i || reviews[i].attempt != attempt || reviews[i].result != result ||
			!printedMoment(reviews[i].started) || !printedMoment(reviews[i].ended) {
			t.Fatalf("dispatch steps --issue %s: missing ended review attempt %d (%s):\n%s", issue, attempt, result, out)
		}
	}
	if len(reviews) != 2 {
		t.Fatalf("dispatch steps --issue %s printed %d reviews, want exactly 2:\n%s", issue, len(reviews), out)
	}
	t.Logf("dispatch steps --issue %s as the person:\n%s", issue, out)
}

func (l *stepRecordsLive) writerRefused() {
	t := l.t
	id := uuid.NewString()
	startedAt := time.Now().UTC().Format(time.RFC3339)
	write := func(actor string) map[string]any {
		return map[string]any{
			"actor": map[string]string{"kind": "session", "id": actor}, "task": "default", "step": 1, "kind": "step",
			"role": "planner", "type": "planning", "agent": string(l.token(claim.RolePlanner)), "generation": 1,
			"started_at": startedAt,
		}
	}
	const agent = "ses_step_agent"
	daemon := dispatch.DaemonSession(l.cfg.Project)
	path := "/api/v1/issues/" + l.key + "/steps/" + id
	status, answer := dispatchAnswerWith(t, l.dispatch.base, http.MethodPut, path, write(agent), bearing(l.dispatch.token))
	if status != http.StatusForbidden || refusalCode(answer) != steprecord.CodeWriter {
		t.Fatalf("PUT %s as %s = %d %s, want 403 %s", path, agent, status, answer, steprecord.CodeWriter)
	}
	message := string(answer)
	explainsProof := strings.Contains(message, "proves that session") ||
		strings.Contains(message, "the credential must prove the daemon session")
	if !strings.Contains(message, daemon) || !explainsProof {
		t.Fatalf("the step writer refusal %s must name %s and explain the daemon proof", answer, daemon)
	}
	if read, err := l.readSteps(); err != nil || l.holdsID(read, id) {
		t.Fatalf("after the refused write as %s the steps of %s read %v (%v), want no record %s", agent, l.key, read, err, id)
	}
	t.Logf("shared bearer as %s: %d %s and no stored record", agent, status, strings.TrimSpace(string(answer)))

	proved := &http.Client{Transport: signedScratchDaemonTransport(t, l.cfg.Project, nil)}
	status, answer = dispatchAnswerWithClient(t, proved, l.dispatch.base, http.MethodPut, path, write(daemon), func(*http.Request) {})
	if status != http.StatusOK {
		t.Fatalf("PUT %s with proof of %s = %d %s, want 200", path, daemon, status, answer)
	}
	if read, err := l.readSteps(); err != nil || !l.holdsID(read, id) {
		t.Fatalf("after the proven daemon's write the steps of %s read %v (%v), want record %s", l.key, read, err, id)
	}
	t.Logf("proved daemon %s: %d and stored record %s", daemon, status, id)
}

func (l *stepRecordsLive) steps() (string, int) {
	l.t.Helper()
	return l.cli("steps", "--issue", l.key)
}

func (l *stepRecordsLive) cli(args ...string) (string, int) {
	l.t.Helper()
	return runStepRecordsCLI(l.personsShell(), l.root, args...)
}

func runStepRecordsCLI(shell cliShell, root string, args ...string) (string, int) {
	shell.t.Helper()
	program := dispatchCLI(root)
	if os.Getenv("LEGION_TEST_STEP_RECORDS_CLI") != "" {
		program = dispatchBrokerBundle(shell.t, "LEGION_TEST_STEP_RECORDS_CLI")
	}
	out, code := shell.bun(nil, program, args...)
	return string(out.stdout) + string(out.stderr), code
}

func (l *stepRecordsLive) personsShell() cliShell {
	return cliShell{t: l.t, dir: l.cliHome, session: stepRecordsReaderSession, base: l.dispatch.base, token: l.reader}
}

func (l *stepRecordsLive) holdsID(read stepRecordsRead, id string) bool {
	for _, record := range read.records() {
		if record.ID == id {
			return true
		}
	}
	return false
}

func TestUnplannedIssueRunsNamedDefaultTasksThroughVerifiedClose(t *testing.T) {
	t.Parallel()
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		db, err := pgx.Connect(t.Context(), r.dispatch.database)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close(testwait.Context(t))
		fence := uuid.NewString()
		var older []string
		if err := db.QueryRow(t.Context(), `select public.begin_named_merge_activation($1)::text[]`, fence).Scan(&older); err != nil ||
			older == nil || len(older) != 0 {
			t.Fatalf("a fresh Dispatch should have no incompatible readers: %v (%v)", older, err)
		}
		var activated bool
		if err := db.QueryRow(t.Context(), `select public.finish_named_merge_activation($1, array[]::uuid[])`, fence).Scan(&activated); err != nil || !activated {
			t.Fatalf("activate named delivery on the isolated Dispatch: %t (%v)", activated, err)
		}
		if view := readTypedPlan(t, typedPlanDispatchClient(t, r.cfg), r.key); view.Plan != nil {
			t.Fatalf("the issue already has a selected plan: %+v", view.Plan)
		}
		r.holdArchitectPrompt = func(p shimwire.Prompt) bool {
			line, _, _ := strings.Cut(p.Message, "\n")
			return strings.HasPrefix(line, "Work on task ") && strings.HasSuffix(line, " of "+r.key+" as acceptance.")
		}
	})
	base := r.repo.Head(t, "main")
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(testwait.Context(t))
	if _, err := db.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base); err != nil {
		t.Fatalf("record the isolated repository's protected default branch: %v", err)
	}
	listener := startStatesListener(t, r.dispatch.natsURL, os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"))
	approveTypedPlan(r)
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	requireHeld := func(snapshot dispatch.WorkflowSnapshot, roles ...claim.Role) {
		t.Helper()
		for _, slot := range snapshot.Tasks {
			if slices.Contains(roles, claim.Role(slot.Role)) && (slot.Ready || slot.LaunchReady || slot.Attempt != "") {
				t.Fatalf("%s started before its prerequisite passed: %+v", slot.Role, slot)
			}
		}
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && slices.Contains(roles, call.Spec.Role) {
				t.Fatalf("%s started its process before its prerequisite passed: %+v", call.Spec.Role, call.Spec)
			}
		}
	}
	planned := takeAttestationTask(r, client, "planner", claim.RolePlanner, "", 0)
	selected := view()
	if selected.Plan == nil || selected.Plan.Source != "default" || selected.Plan.MergeMode != dispatch.ExplicitMerges {
		t.Fatalf("the planner did not start on the selected explicit default plan: %+v", selected.Plan)
	}
	for _, role := range []string{"planner", "implementer", "tester", "reviewer", "acceptance"} {
		var ids []string
		for _, task := range selected.Plan.Tasks {
			if task.Role == role {
				ids = append(ids, task.ID)
			}
		}
		if !slices.Equal(ids, []string{role}) {
			t.Fatalf("the selected default gives %s tasks %v, want one task with ID %s", role, ids, role)
		}
	}
	var mergers []dispatch.WorkflowTask
	for _, task := range selected.Plan.Tasks {
		if task.Role == string(claim.RoleMerger) {
			mergers = append(mergers, task)
		}
	}
	if len(mergers) != 1 || mergers[0].ID == "" || mergers[0].MergeOf != "implementer" ||
		!slices.Equal(mergers[0].Needs, []string{"acceptance"}) {
		t.Fatalf("the selected default plan must name exactly one delivery of implementer that waits for acceptance: %+v", mergers)
	}
	mergeID := mergers[0].ID
	if source := typedPlanSlot(t, selected, "implementer"); source.DeliveryReady == nil || *source.DeliveryReady {
		t.Fatalf("before a pull exists, Dispatch must show that implementer owes its named delivery: %+v", source)
	}
	t.Logf("Dispatch selected plan %s: %s delivers implementer after acceptance", selected.Plan.ID, mergeID)
	requireHeld(selected, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, "acceptance", claim.RoleMerger, claim.RoleRetro)
	planned.submit(t, client, report.Facts{Summary: "Planned the change.", Body: "{}"})
	planned.worker.endTurn()

	work := takeAttestationTask(r, client, "implementer", claim.RoleImplementer, "", 0)
	requireHeld(view(), claim.RoleTester, claim.RoleReviewer, "acceptance", claim.RoleMerger, claim.RoleRetro)
	head := r.repo.Commit(t, "default-work", map[string]string{"work.txt": "change for acceptance\n"}, "Implement the change")
	var pullObject map[string]any
	repoPath := "/repos/" + liveRepo
	r.hub("join", http.MethodPost, repoPath+"/pulls", map[string]string{
		"head": "default-work", "base": "main", "title": r.key + " default work", "body": r.key,
	}, http.StatusCreated, &pullObject)
	number, _ := pullObject["number"].(float64)
	pull := int(number)
	if pull < 1 {
		t.Fatalf("the scratch repository opened no numbered pull: %+v", pullObject)
	}
	postPull := func(action string) {
		t.Helper()
		pullObject["user"] = map[string]string{"login": "worker", "type": "User"}
		pullObject["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		listener.post("pull_request", map[string]any{
			"action": action, "number": pull, "pull_request": pullObject,
			"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo, "name": "widgets",
				"default_branch": "main", "owner": map[string]string{"login": "acme"}},
			"installation": map[string]int{"id": 1}, "sender": map[string]string{"login": "worker", "type": "User"},
		})
	}
	postPull("opened")
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to record the signed opening of the exact pull", func() bool {
		var known bool
		if err := db.QueryRow(t.Context(), `select exists (select from pull_request_heads
			where repo = $1 and number = $2 and head_sha = $3 and issue_key = $4)`, liveRepo, pull, head, r.key).Scan(&known); err != nil {
			t.Fatalf("read Dispatch's observation of the opened pull: %v", err)
		}
		return known
	})
	const productionCheck = "protected-proof"
	verification := r.document("verification.md", fmt.Sprintf(`:::check{#%s when="before_merge" surface="cli" run="check the reported implementation" negative_control="Break the implementation and require a failure."}
The implementation passes on its reported revision.
:::

:::check{#%s when="after_merge" surface="cli" run="check the protected revision" negative_control="Use the original pull head instead of the protected merge."}
The protected revision contains the change and passes verification.
:::
`, attestationCheck, productionCheck))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	recordAttestationCheck(r, head, "pass")
	awaitAttestationCheck(r, client, head, "yes", "")
	implemented := work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	work.worker.endTurn()

	tested := takeAttestationTask(r, client, "tester", claim.RoleTester, head, 0)
	reviewed := takeAttestationTask(r, client, "reviewer", claim.RoleReviewer, head, pull)
	together := view()
	for _, run := range []string{tested.start.Run, reviewed.start.Run} {
		requireAttestationInputs(t, together, run, []dispatch.WorkflowInput{{Attempt: implemented.Run, Attests: true}})
		if attempt := attestationAttempt(t, together, run); attempt.Report != nil {
			t.Fatalf("checking tasks must both get their assignments before either reports: %+v", attempt)
		}
	}
	t.Logf("implementation receipt %s: tester and reviewer received its exact unmerged revision %s (pull %d)", implemented.ID, head, pull)
	requireHeld(together, "acceptance", claim.RoleMerger, claim.RoleRetro)
	pass := func(task attestationTask, summary, body string) report.Receipt {
		t.Helper()
		passed := task.submit(t, client, report.Facts{Summary: summary, Commit: head, Verdict: "pass", Body: body})
		task.worker.endTurn()
		return passed
	}
	testPass := pass(tested, "The change passed testing.", "{}")
	requireAttestationResult(t, view(), "tester", testPass)
	requireHeld(view(), "acceptance", claim.RoleMerger, claim.RoleRetro)
	reviewPass := pass(reviewed, "The change passed review.", "{}")
	requireAttestationResult(t, view(), "reviewer", reviewPass)

	accept := takeAttestationTask(r, client, "acceptance", "acceptance", head, 0)
	if accept.worker.token != r.token(claim.RoleArchitect) {
		t.Fatalf("acceptance went to %s, want the architect", accept.worker.token)
	}
	for _, prerequisite := range []report.Receipt{testPass, reviewPass} {
		if !strings.Contains(accept.message, prerequisite.Facts.Summary) {
			t.Fatalf("the architect's assignment omits input %s: %q", prerequisite.Run, accept.message)
		}
	}
	requireAttestationInputs(t, view(), accept.start.Run, []dispatch.WorkflowInput{{Attempt: testPass.Run}, {Attempt: reviewPass.Run}})
	requireHeld(view(), claim.RoleMerger, claim.RoleRetro)
	receipt := pass(accept, "The architect accepted the change.", "")
	requireAttestationResult(t, view(), "acceptance", receipt)

	duty := takeAttestationTask(r, client, mergeID, claim.RoleMerger, head, pull)
	after := view()
	started := taskAttempts(after, mergeID)
	accepted := attestationAttempt(t, after, receipt.Run).Report
	if len(started) != 1 || len(started[0].Launches) != 1 || duty.start.Launch != 1 ||
		accepted == nil || accepted.ReceivedAt == nil || started[0].StartedAt == nil || started[0].StartedAt.Before(*accepted.ReceivedAt) {
		t.Fatalf("the named merger must start once after acceptance: attempts %+v, acceptance %+v", started, accepted)
	}
	mergeSlot := typedPlanSlot(t, after, mergeID)
	sourceSlot := typedPlanSlot(t, after, "implementer")
	var retros []dispatch.WorkflowTaskSlot
	for _, slot := range after.Tasks {
		if slot.Role == string(claim.RoleRetro) {
			retros = append(retros, slot)
		}
	}
	if len(retros) != 1 || retros[0].Serves == nil || *retros[0].Serves != sourceSlot.Key ||
		retros[0].MergeOccurrence == nil || *retros[0].MergeOccurrence == "" ||
		mergeSlot.MergeOccurrence == nil || *retros[0].MergeOccurrence != *mergeSlot.MergeOccurrence {
		t.Fatalf("named merger %s must have one retrospective for the same delivery of %s: %+v", mergeID, sourceSlot.Key, retros)
	}
	retro := takeAttestationTask(r, client, retros[0].ID, claim.RoleRetro, head, pull)
	requireAttestationInputs(t, view(), retro.start.Run, []dispatch.WorkflowInput{
		{Attempt: implemented.Run}, {Attempt: testPass.Run}, {Attempt: reviewPass.Run}, {Attempt: receipt.Run},
	})
	t.Logf("named merger %s and retrospective %s started after acceptance receipt %s on pull %d at %s",
		mergeID, retro.start.Run, receipt.ID, pull, head)

	var landed struct {
		SHA     string `json:"sha"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	r.hub("join", http.MethodPost, repoPath+"/merges", map[string]string{"head": "default-work", "base": "main"}, http.StatusCreated, &landed)
	if len(landed.Parents) != 2 || landed.Parents[0].SHA != base || landed.Parents[1].SHA != head ||
		landed.SHA == "" || r.repo.Head(t, "main") != landed.SHA {
		t.Fatalf("the scratch repository did not protect the merge of %s and %s: %+v", base, head, landed)
	}
	r.hub("join", http.MethodPatch, fmt.Sprintf("%s/pulls/%d", repoPath, pull), map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[pull] = landed.SHA
	r.githubMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pullObject["state"], pullObject["merged"], pullObject["merge_commit_sha"] = "closed", true, landed.SHA
	pullObject["merged_at"], pullObject["closed_at"] = now, now
	postPull("closed")
	var final scratchEvent
	var delivered composedFinalization
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to attribute the signed protected finalization", func() bool {
		for _, event := range scratchEventsOf(t, r.dispatch.base, r.key) {
			if event.Type != "pull_request.finalized" {
				continue
			}
			var result composedFinalization
			if err := json.Unmarshal(event.Payload, &result); err != nil {
				t.Fatal(err)
			}
			if result.Repository == liveRepo && result.Number == pull {
				if !result.Protected || result.State != "merged" || result.Base != "main" ||
					result.Head != head || result.Merge != landed.SHA || event.ID <= 0 {
					t.Fatalf("the pull's finalization is not the actual protected merge: %+v", result)
				}
				final, delivered = event, result
				return true
			}
		}
		return false
	})
	t.Logf("signed protected finalization event %d records %s#%d at %s with merge %s",
		final.ID, delivered.Repository, delivered.Number, delivered.Head, delivered.Merge)
	merged := duty.submit(t, client, protectedMergeReport("Merged the accepted change.", delivered.Head,
		report.ResultPullRequest{Repository: delivered.Repository, Number: delivered.Number, MergeCommit: delivered.Merge}))
	duty.worker.endTurn()
	t.Logf("named merger receipt %s: protected finalization event %d confirms %s#%d at %s", merged.ID, final.ID, liveRepo, pull, landed.SHA)

	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "verified Close to refuse the exact missing protected proof", func() bool {
		state, err := client.ReadVerificationCloseState(t.Context(), r.key, "")
		if err != nil {
			t.Fatal(err)
		}
		if state.State != "open" {
			t.Fatalf("the issue closed before the protected proof was recorded: %+v", state)
		}
		if state.Verification == nil || !slices.ContainsFunc(state.Verification.Deliveries, func(delivery dispatch.CloseVerificationDelivery) bool {
			return delivery.Repository == liveRepo && delivery.PullRequest == pull && delivery.MergeCommit == landed.SHA &&
				slices.ContainsFunc(delivery.Checks, func(check dispatch.CloseOutstandingCheck) bool { return check.Check == productionCheck })
		}) {
			return false
		}
		request := uuid.NewString()
		_, err = client.RequestClose(t.Context(), r.key, dispatch.CloseRequest{RequestID: request, ExpectedRevision: state.Revision})
		var refused *dispatch.Error
		if errors.As(err, &refused) && refused.Code == dispatch.CloseRevisionStale {
			return false
		}
		if !errors.As(err, &refused) || refused.Status != http.StatusConflict ||
			refused.Code != "CLOSE_CHECK_PENDING" || !strings.Contains(refused.Message, productionCheck) {
			t.Fatalf("Close must refuse the missing protected proof for %s#%d at %s: %v", liveRepo, pull, landed.SHA, err)
		}
		t.Logf("Close request %s refused without check %s for %s", request, productionCheck, landed.SHA)
		return true
	})
	recordResult := func(revision, verdict, observed string) string {
		t.Helper()
		var answer struct {
			Result struct {
				ID string `json:"id"`
			} `json:"result"`
		}
		r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]string{
			"check": productionCheck, "commit": revision, "verdict": verdict,
			"observed":         observed,
			"negative_control": "Without a result on the protected merge, verified Close returned CLOSE_CHECK_PENDING.",
		}, http.StatusCreated, &answer)
		if answer.Result.ID == "" {
			t.Fatalf("Dispatch did not name the %s result on %s", verdict, revision)
		}
		return answer.Result.ID
	}
	proof := recordResult(delivered.Merge, "pass",
		fmt.Sprintf("The protected Git commit %s has base %s and the reported revision %s as parents.", delivered.Merge, base, head))
	var closed dispatch.CloseRecord
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to verify Close after the exact check", func() bool {
		state, err := client.ReadCloseState(t.Context(), r.key)
		if err != nil {
			t.Fatal(err)
		}
		if state.State != "closed" {
			return false
		}
		if state.Disposition != "verified" || state.Request == nil || state.Request.Outcome != "closed" ||
			state.Request.Issue != r.key || state.Request.RequestID == "" {
			t.Fatalf("the issue did not record the verified Close request: %+v", state)
		}
		closed = *state.Request
		return true
	})
	var testerStarts, retroStarts int
	for _, call := range r.rt.Calls() {
		if call.Spec.Issue != r.key || (call.Method != "Spawn" && call.Method != "Resume") {
			continue
		}
		switch call.Spec.Role {
		case claim.RoleTester:
			testerStarts++
		case claim.RoleRetro:
			retroStarts++
		}
	}
	retroRuns := taskAttempts(view(), retros[0].ID)
	if testerStarts != 1 || retroStarts != 1 || len(retroRuns) != 1 || len(retroRuns[0].Launches) != 1 ||
		retroRuns[0].ID != retro.start.Run || retroRuns[0].Report != nil {
		t.Fatalf("delivery and Close must need no second tester or retrospective report: tester starts %d, retrospective starts %d, attempts %+v",
			testerStarts, retroStarts, retroRuns)
	}
	lateHead := r.repo.Commit(t, "main", map[string]string{"finding.txt": "late defect\n"}, "Expose a late defect")
	late := recordResult(lateHead, "fail", fmt.Sprintf("Main contains the late defect at %s.", lateHead))
	afterLate, err := client.ReadCloseState(t.Context(), r.key)
	if err != nil || afterLate.State != "closed" || afterLate.Revision <= closed.Revision {
		t.Fatalf("the late result %s did not advance the closed issue: %+v (%v)", late, afterLate, err)
	}
	replayed, err := client.RequestClose(t.Context(), r.key, dispatch.CloseRequest{
		RequestID: closed.RequestID, ExpectedRevision: closed.ExpectedRevision,
	})
	if err != nil || replayed != closed {
		t.Fatalf("replaying verified Close %s changed its answer: %+v (%v), want %+v", closed.RequestID, replayed, err, closed)
	}
	var closes, reopens int
	var closeSeq int64
	for _, event := range scratchEventsOf(t, r.dispatch.base, r.key) {
		switch event.Type {
		case "issue.closed":
			closes++
			closeSeq = event.Seq
			var payload struct {
				Close struct {
					Disposition string       `json:"disposition"`
					RequestID   string       `json:"request_id"`
					Actor       scratchActor `json:"actor"`
				} `json:"close"`
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if event.ID <= 0 || event.Seq != closed.Revision || payload.Close.Disposition != "verified" ||
				payload.Close.RequestID != closed.RequestID || payload.Close.Actor != (scratchActor{Kind: "session", ID: dispatch.DaemonSession(r.cfg.Project)}) {
				t.Fatalf("Close request %s did not produce its verified daemon event: %+v", closed.RequestID, payload.Close)
			}
		case "issue.updated":
			if status := event.status(); event.Seq > closed.Revision && status != "" && status != "done" {
				reopens++
			}
		case "issue.reopened":
			reopens++
		}
	}
	var kept bool
	err = db.QueryRow(t.Context(), `select exists (
		select from check_results r join events e on e.issue_key = r.check_issue_key and e.seq = r.event_seq
		where r.check_issue_key = $1 and r.id::text = $2 and r.verdict = 'fail' and e.type = 'result.recorded'
		and e.payload->>'result_id' = $2 and e.seq > $3 and r.commit_sha = $4
		and not exists (select from check_result_retractions where result_id = r.id))`, r.key, late, closeSeq, lateHead).Scan(&kept)
	if err != nil || !kept || closes != 1 || reopens != 0 || scratchIssueOf(t, r.dispatch.base, r.key).Status != "done" {
		t.Fatalf("after the late failure %s: retained=%t, closes=%d, reopens=%d, read error=%v", late, kept, closes, reopens, err)
	}
	t.Logf("exact check result %s allowed one verified Close %s at sequence %d; the request replayed unchanged and Dispatch retained late finding %s without reopening",
		proof, closed.RequestID, closeSeq, late)
}
