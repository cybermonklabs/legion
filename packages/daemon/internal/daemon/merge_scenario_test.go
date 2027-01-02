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
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const mergeScenarioWebhookSecret = "merge-scenario-webhook"

var mergeScenarioRevision = regexp.MustCompile("Use " + regexp.QuoteMeta(liveRepo) + " at revision ([0-9a-f]{40})\\.")

// TestTheMergeTaskScenarioWhereCNamesTheMerge runs the merge scenario's plan through the daemon, the
// scratch Dispatch and a GitHub stand-in whose merge route is the only protected write: c names the
// merge task of b, and f names b itself.
func TestTheMergeTaskScenarioWhereCNamesTheMerge(t *testing.T) {
	t.Parallel()
	runMergeTaskHold(t, "f", "c")
}

// TestTheMergeTaskScenarioWhereFNamesTheMerge runs the same plan with the two needs exchanged.
func TestTheMergeTaskScenarioWhereFNamesTheMerge(t *testing.T) {
	t.Parallel()
	runMergeTaskHold(t, "c", "f")
}

// TestTheMergeTaskScenarioStartsTheCheckerAndJoinBeforeDelivery holds b's delivery while its checker
// and a join start on b's report, then merges b into another branch before its protected merge.
func TestTheMergeTaskScenarioStartsTheCheckerAndJoinBeforeDelivery(t *testing.T) {
	t.Parallel()
	runCheckerAndJoinBeforeDelivery(t)
}

type mergeScenario struct {
	t        *testing.T
	r        *tasksRig
	client   *dispatch.HTTPClient
	listener *idleRigListener
	provider *pgx.Conn
	base     string
	block    string
	github   *protectedGitHub
	heads    map[string]string
}

func newMergeScenario(t *testing.T) *mergeScenario {
	t.Helper()
	var listener *idleRigListener
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "merge-scenario", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+mergeScenarioWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
		r.cfg.EnvoyURL = listener.url
		r.githubCore.scopedMints.Store(true)
	})
	s := &mergeScenario{t: t, r: r, client: client, listener: listener, base: r.repo.Head(t, "main"),
		block: "dispatch://" + r.key + "/artifact/plan-md#b-", heads: map[string]string{}}
	s.provider = attestationProvider(r)
	if _, err := s.provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, s.base); err != nil {
		t.Fatalf("record the protected default branch: %v", err)
	}
	s.github = newProtectedGitHub(s)
	return s
}

type scenarioTask struct {
	id, role, body string
	needs          []string
	merges         bool
	reviewed       bool
}

func (s *mergeScenario) refs(ids ...string) string {
	named := make([]string, len(ids))
	for i, id := range ids {
		named[i] = s.block + id
	}
	return strings.Join(named, " ")
}

func (s *mergeScenario) plan(tasks ...scenarioTask) string {
	var plan strings.Builder
	for _, task := range tasks {
		attributes := fmt.Sprintf("role=%q merges=\"%t\"", task.role, task.merges)
		if task.role == "implementer" || task.role == "joiner" {
			attributes += ` workspace="worktree"`
		}
		if len(task.needs) > 0 {
			attributes += fmt.Sprintf(" needs=%q", s.refs(task.needs...))
		}
		body := task.body
		if body == "" {
			body = "Make the change of task " + task.id + "."
		}
		fmt.Fprintf(&plan, ":::plan_task{#%s %s}\n%s\n:::\n\n", task.id, attributes, body)
		if task.reviewed {
			fmt.Fprintf(&plan, ":::plan_task{#review-%s role=\"reviewer\" attests=%q}\nReview task %s on its own.\n:::\n\n",
				task.id, s.refs(task.id), task.id)
		}
	}
	return plan.String()
}

func (s *mergeScenario) selectPlan(tasks ...scenarioTask) string {
	t := s.t
	t.Helper()
	artifact := s.r.document("plan.md", s.plan(tasks...))
	if status, body := s.r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("select the scenario plan = %d %s, want 200", status, body)
	}
	selected := s.view().Plan
	if selected == nil || selected.ArtifactID == nil || *selected.ArtifactID != artifact {
		t.Fatalf("the scenario plan did not take effect: %+v", selected)
	}
	for _, task := range tasks {
		if !task.reviewed {
			continue
		}
		i := slices.IndexFunc(selected.Tasks, func(w dispatch.WorkflowTask) bool { return w.ID == "review-"+task.id })
		if i < 0 || !slices.Equal(selected.Tasks[i].Attests, []string{task.id}) {
			t.Fatalf("review-%s does not attest only %s: %+v", task.id, task.id, selected.Tasks)
		}
	}
	approveTypedPlan(s.r)
	return artifact
}

func (s *mergeScenario) view() dispatch.WorkflowSnapshot {
	return readTypedPlan(s.t, s.client, s.r.key)
}

func (s *mergeScenario) take(id string, role claim.Role, revision string, pulls ...int) attestationTask {
	s.t.Helper()
	if len(pulls) == 0 {
		pulls = []int{0}
	}
	return takeAttestationTask(s.r, s.client, id, role, revision, pulls...)
}

func (s *mergeScenario) branchOf(task attestationTask) string {
	s.t.Helper()
	named := briefBranch.FindStringSubmatch(task.message)
	if len(named) != 2 {
		s.t.Fatalf("the prompt of attempt %s names no task branch: %q", task.start.Run, task.message)
	}
	return named[1]
}

func (s *mergeScenario) checkout(id string, task attestationTask) string {
	t := s.t
	t.Helper()
	named := mergeScenarioRevision.FindStringSubmatch(task.message)
	if len(named) != 2 || named[1] != task.placement.Revision {
		t.Fatalf("%s's prompt names revision %v, its confirmed launch is bound to %s: %q", id, named, task.placement.Revision, task.message)
	}
	branch := s.branchOf(task)
	s.r.git.Run(s.r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, task.placement.Revision)
	if err := s.r.pod.runWorkingCopy(task.worker.token, branch, false); err != nil {
		t.Fatalf("open %s's working copy: %v", id, err)
	}
	head := s.r.inPod(s.r.taskDir(branch), "rev-parse", "HEAD")
	t.Logf("%s attempt %s checked out %s on branch %s", id, task.start.Run, head, branch)
	return head
}

func (s *mergeScenario) holds(revision, path string) bool {
	_, err := s.r.git.Try(s.r.repo.Dir(), "git", "cat-file", "-e", revision+":"+path)
	return err == nil
}

func (s *mergeScenario) produce(id string, task attestationTask, path string) string {
	s.t.Helper()
	head := s.r.repo.Commit(s.t, s.branchOf(task), map[string]string{path: "the work of " + id + "\n"}, "Make the change of "+id)
	s.heads[id] = head
	return head
}

func (s *mergeScenario) finish(task attestationTask, head string, pull int) report.Receipt {
	s.t.Helper()
	facts := report.Facts{Summary: "Made the change.", Commit: head, Body: "{}"}
	if pull != 0 {
		facts.PullRequest = &report.ResultPullRequest{Repository: liveRepo, Number: pull}
	}
	receipt := task.submit(s.t, s.client, facts)
	task.worker.endTurn()
	return receipt
}

func (s *mergeScenario) review(id string, result report.Receipt, pull int) report.Receipt {
	t := s.t
	t.Helper()
	check := s.take("review-"+id, claim.RoleReviewer, result.Commit, pull)
	if check.placement.Revision != result.Commit {
		t.Fatalf("review-%s first received %s, want the reported %s", id, check.placement.Revision, result.Commit)
	}
	passed := check.submit(t, s.client, report.Facts{Summary: "The change passes review.", Verdict: "pass", Commit: result.Commit, Body: "{}"})
	check.worker.endTurn()
	view := s.view()
	requireAttestationResult(t, view, "review-"+id, passed)
	requireAttestationInputs(t, view, passed.Run, []dispatch.WorkflowInput{{Attempt: result.Run, Attests: true}})
	want := []string{attestationAttempt(t, view, result.Run).TaskKey}
	if got := attestationAttempt(t, view, passed.Run).Independent; !slices.Equal(got, want) {
		t.Fatalf("review-%s counts as an independent pass for %v, want %v", id, got, want)
	}
	return passed
}

func (s *mergeScenario) idle(when string, ids ...string) {
	s.t.Helper()
	view := s.view()
	for _, id := range ids {
		if slot := typedPlanSlot(s.t, view, id); slot.Ready || slot.LaunchReady || slot.Attempt != "" || len(taskAttempts(view, id)) != 0 {
			s.t.Fatalf("%s: %s is not waiting: %+v", when, id, slot)
		}
	}
}

func (s *mergeScenario) ready(when, id string) {
	t := s.t
	t.Helper()
	slotOf := func(view dispatch.WorkflowSnapshot) (dispatch.WorkflowTaskSlot, bool) {
		for _, slot := range view.Tasks {
			if slot.ID == id {
				return slot, true
			}
		}
		return dispatch.WorkflowTaskSlot{}, false
	}
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		slot, ok := slotOf(s.view())
		return ok && (slot.Ready || slot.LaunchReady || slot.Attempt != "")
	}) {
		view := s.view()
		slot, _ := slotOf(view)
		var attempts []string
		for _, attempt := range view.Attempts {
			attempts = append(attempts, fmt.Sprintf("%s decision %q stands %t delivered %t independent %v",
				attempt.Definition.ID, attempt.Decision, attempt.PassStands, attempt.Delivered, attempt.Independent))
		}
		for line := range strings.Lines(s.r.dispatch.output.String()) {
			if strings.Contains(line, "WARN") || strings.Contains(line, "ERROR") {
				t.Logf("dispatch: %s", strings.TrimSpace(line))
			}
		}
		t.Fatalf("%s: %s did not become ready: %+v | pull requests %+v | attempts %s", when, id, slot,
			view.PullRequests, strings.Join(attempts, "; "))
	}
}

func (s *mergeScenario) startsOn(input string) []string {
	var started []string
	for _, attempt := range s.view().Attempts {
		if attempt.Definition.Role != "implementer" || len(attempt.Launches) == 0 {
			continue
		}
		if slices.ContainsFunc(attempt.Inputs, func(edge dispatch.WorkflowInput) bool { return edge.Attempt == input }) {
			started = append(started, attempt.Definition.ID)
		}
	}
	slices.Sort(started)
	return started
}

func (s *mergeScenario) openPull(branch, head string) int {
	s.t.Helper()
	_, pull := attestationPull(s.r, branch, head, s.r.repo.Head(s.t, "main"))
	return pull
}

func (s *mergeScenario) finalized(number int, head, merge string, protected bool) scratchEvent {
	t := s.t
	t.Helper()
	var found scratchEvent
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to record the merge of #%d into %s", number, merge), func() bool {
		for _, event := range scratchEventsOf(t, s.r.dispatch.base, s.r.key) {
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
			if final.Number == number && final.Head == head && final.Merge == merge && final.Protected == protected {
				found = event
				return true
			}
		}
		return false
	})
	t.Logf("Dispatch recorded the merge of #%d at %s into %s as event %d, sequence %d", number, head, merge, found.ID, found.Seq)
	return found
}

func (s *mergeScenario) grantSeq(attempt string) int64 {
	s.t.Helper()
	var seq int64
	if err := s.provider.QueryRow(s.t.Context(), `select (task->>'team_seq')::bigint from workflow_task_attempts
		where issue_key = $1 and id = $2::uuid`, s.r.key, attempt).Scan(&seq); err != nil {
		s.t.Fatalf("read the grant sequence of attempt %s: %v", attempt, err)
	}
	return seq
}

func (s *mergeScenario) replay(event scratchEvent, number int) {
	t := s.t
	t.Helper()
	s.github.redeliver(number)
	raw, found, err := s.client.IssueEvent(t.Context(), s.r.key, event.ID)
	if err != nil || !found {
		t.Fatalf("read the recorded merge %d: found %t, error %v", event.ID, found, err)
	}
	subject := "notifications.dispatch.issue." + s.r.cfg.Project + "." + s.r.key + "." + event.Type
	envelope, err := json.Marshal(dispatchEnvelope(subject, event.ID, raw))
	if err != nil {
		t.Fatal(err)
	}
	dispatchAcknowledged(t, s.r.js, s.r.cfg.Project, func() uint64 {
		published, err := s.r.js.Publish(t.Context(), subject, envelope)
		if err != nil {
			t.Fatal(err)
		}
		return published.Sequence
	})
}

type protectedWrite struct {
	agent  string
	number int
	head   string
	base   string
	merge  string
	status int
	reason string
}

type protectedGitHub struct {
	s      *mergeScenario
	url    string
	mu     sync.Mutex
	writes []protectedWrite
	sent   map[int][][]byte
	refuse func(number int, head string) (int, string)
}

func newProtectedGitHub(s *mergeScenario) *protectedGitHub {
	g := &protectedGitHub{s: s, sent: map[int][][]byte{}}
	target, err := url.Parse(s.r.githubURL)
	if err != nil {
		s.t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	route := regexp.MustCompile("^/repos/" + regexp.QuoteMeta(liveRepo) + "/pulls/([0-9]+)/merge$")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		matched := route.FindStringSubmatch(req.URL.Path)
		if req.Method != http.MethodPut || matched == nil {
			forward.ServeHTTP(w, req)
			return
		}
		number, _ := strconv.Atoi(matched[1])
		var body struct {
			SHA string `json:"sha"`
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.SHA == "" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "sha is required"})
			return
		}
		agent := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer agent-of-")
		status, answer, err := g.merge(agent, number, body.SHA)
		if err != nil {
			s.t.Errorf("protected stand-in: merge #%d for %s: %v", number, agent, err)
			status, answer = http.StatusInternalServerError, map[string]any{"message": err.Error()}
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(answer)
	}))
	s.t.Cleanup(server.Close)
	g.url = server.URL
	return g
}

func (g *protectedGitHub) call(method, path string, body any, want int, into any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	request, err := http.NewRequest(method, g.s.r.githubURL+path, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer agent-of-"+"protected-stand-in")
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != want {
		return fmt.Errorf("%s %s = %d %s, want %d", method, path, response.StatusCode, answer, want)
	}
	if into != nil {
		return json.Unmarshal(answer, into)
	}
	return nil
}

func (g *protectedGitHub) pull(number int) (map[string]any, error) {
	var pull map[string]any
	err := g.call(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), nil, http.StatusOK, &pull)
	return pull, err
}

func (g *protectedGitHub) merge(agent string, number int, head string) (int, map[string]any, error) {
	pull, err := g.pull(number)
	if err != nil {
		return 0, nil, err
	}
	headRef, _ := pull["head"].(map[string]any)
	baseRef, _ := pull["base"].(map[string]any)
	write := protectedWrite{agent: agent, number: number, head: head, base: fmt.Sprint(baseRef["ref"])}
	record := func(status int, reason string) (int, map[string]any, error) {
		write.status, write.reason = status, reason
		g.mu.Lock()
		g.writes = append(g.writes, write)
		g.mu.Unlock()
		g.s.t.Logf("protected stand-in: %s asked to merge #%d at %s: %d %s", agent, number, head, status, reason)
		if status != http.StatusOK {
			return status, map[string]any{"message": reason}, nil
		}
		return status, map[string]any{"sha": write.merge, "merged": true, "message": "Pull Request successfully merged"}, nil
	}
	switch {
	case pull["state"] != "open":
		return record(http.StatusMethodNotAllowed, "Pull Request is not mergeable")
	case headRef["sha"] != head:
		return record(http.StatusConflict, "Head branch was modified. Review and try the merge again.")
	}
	if g.refuse != nil {
		if status, reason := g.refuse(number, head); status != 0 {
			return record(status, reason)
		}
	}
	if write.merge, err = g.mergeInto(number, pull, write.base); err != nil {
		return 0, nil, err
	}
	if write.base == "main" {
		if _, err := g.s.provider.Exec(g.s.t.Context(), `update merge_window_repositories set base_sha = $2, read_at = now() where repo = $1`,
			liveRepo, write.merge); err != nil {
			return 0, nil, err
		}
	}
	if err := g.call(http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), map[string]string{"state": "closed"}, http.StatusOK, nil); err != nil {
		return 0, nil, err
	}
	g.s.r.githubMu.Lock()
	g.s.r.merged[number] = write.merge
	g.s.r.githubMu.Unlock()
	if err := g.deliver(number, pull, write.base, write.merge); err != nil {
		return 0, nil, err
	}
	return record(http.StatusOK, "merged")
}

func (g *protectedGitHub) mergeInto(number int, pull map[string]any, base string) (string, error) {
	headRef, _ := pull["head"].(map[string]any)
	var merged struct {
		SHA string `json:"sha"`
	}
	err := g.call(http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{
		"base": base, "head": fmt.Sprint(headRef["ref"]), "commit_message": fmt.Sprintf("Merge pull request #%d", number),
	}, http.StatusCreated, &merged)
	return merged.SHA, err
}

func (g *protectedGitHub) mergeElsewhere(number int, base string) string {
	t := g.s.t
	t.Helper()
	pull, err := g.pull(number)
	if err != nil {
		t.Fatal(err)
	}
	merge, err := g.mergeInto(number, pull, base)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.deliver(number, pull, base, merge); err != nil {
		t.Fatal(err)
	}
	return merge
}

func (g *protectedGitHub) deliver(number int, pull map[string]any, base, merge string) error {
	baseRef, _ := pull["base"].(map[string]any)
	baseRef["ref"], baseRef["label"] = base, "acme:"+base
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pull["state"], pull["merged"], pull["merge_commit_sha"] = "closed", true, merge
	pull["merged_at"], pull["closed_at"], pull["updated_at"] = now, now, now
	pull["user"] = map[string]any{"login": "fixture-merger", "type": "User"}
	payload, err := json.Marshal(map[string]any{
		"action": "closed", "number": number, "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-merger", "type": "User"},
	})
	if err != nil {
		return err
	}
	g.mu.Lock()
	g.sent[number] = append(g.sent[number], payload)
	sent := len(g.sent[number])
	g.mu.Unlock()
	return g.post(fmt.Sprintf("merge-%s-%d-%d", g.s.r.key, number, sent), payload)
}

func (g *protectedGitHub) redeliver(number int) {
	t := g.s.t
	t.Helper()
	g.mu.Lock()
	sent := len(g.sent[number])
	var payload []byte
	if sent > 0 {
		payload = g.sent[number][sent-1]
	}
	g.mu.Unlock()
	if payload == nil {
		t.Fatalf("no webhook of #%d to send again", number)
	}
	if err := g.post(fmt.Sprintf("merge-%s-%d-%d", g.s.r.key, number, sent), payload); err != nil {
		t.Fatal(err)
	}
}

func (g *protectedGitHub) post(delivery string, payload []byte) error {
	mac := hmac.New(sha256.New, []byte(mergeScenarioWebhookSecret))
	mac.Write(payload)
	request, err := http.NewRequest(http.MethodPost, g.s.listener.url+"/webhook/github", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		return fmt.Errorf("the listener answered webhook %s with %d %s", delivery, response.StatusCode, body)
	}
	return nil
}

func (g *protectedGitHub) written() []protectedWrite {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.writes)
}

func (g *protectedGitHub) write(agent string, number int, head string) (int, string) {
	t := g.s.t
	t.Helper()
	encoded, err := json.Marshal(map[string]string{"sha": head, "merge_method": "merge"})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPut, fmt.Sprintf("%s/repos/%s/pulls/%d/merge", g.url, liveRepo, number), bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer agent-of-"+agent)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var answer struct {
		SHA     string `json:"sha"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatalf("decode the stand-in's merge answer: %v", err)
	}
	if response.StatusCode == http.StatusOK {
		return response.StatusCode, answer.SHA
	}
	return response.StatusCode, answer.Message
}

func (s *mergeScenario) mergerOf(task attestationTask, head string, pull int) attestationTask {
	id := fmt.Sprintf("generated/%s/1/%s", claim.RoleMerger, task.saved.Task)
	s.ready(fmt.Sprintf("after #%d at %s passed its checks", pull, head), id)
	return s.take(id, claim.RoleMerger, head, pull)
}

func (s *mergeScenario) protectedMerge(merger attestationTask, head string, pull int) (string, scratchEvent) {
	t := s.t
	t.Helper()
	status, merge := s.github.write(merger.saved.Session, pull, head)
	if status != http.StatusOK || merge == "" {
		t.Fatalf("the merger's protected write of #%d = %d %s, want 200", pull, status, merge)
	}
	if main := s.r.repo.Head(t, "main"); main != merge || merge == head || !s.r.ancestor(head, merge) {
		t.Fatalf("main at %s does not hold a distinct merge %s of %s", main, merge, head)
	}
	event := s.finalized(pull, head, merge, true)
	facts := report.Facts{Summary: "Merged the pull request.", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull, MergeCommit: merge}}
	var receipt report.Receipt
	var refused error
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		receipt, refused = merger.send(t, s.client, facts)
		return refused == nil || !strings.Contains(refused.Error(), "has not verified the reviewed component content")
	}) || refused != nil {
		for line := range strings.Lines(s.r.dispatch.output.String()) {
			if strings.Contains(line, "WARN") || strings.Contains(line, "ERROR") {
				t.Logf("dispatch: %s", strings.TrimSpace(line))
			}
		}
		t.Fatalf("the merger's report of the protected merge %s of #%d: %v", merge, pull, refused)
	}
	if kept, err := s.client.RunReportReceipt(t.Context(), merger.worker.issue, merger.start.Run, receipt.ID); err != nil || kept.ID != receipt.ID || !kept.Facts.SameAs(facts) {
		t.Fatalf("read back the merger's receipt %s = %+v (%v), want %+v", receipt.ID, kept, err, facts)
	}
	merger.worker.endTurn()
	t.Logf("merger attempt %s reported %s for the protected merge %s of #%d", merger.start.Run, receipt.ID, merge, pull)
	return merge, event
}

func runMergeTaskHold(t *testing.T, onReport, onMerge string) {
	s := newMergeScenario(t)
	needs := map[string][]string{onReport: {"b"}, onMerge: {"m"}}
	s.selectPlan(
		scenarioTask{id: "a", role: "implementer", reviewed: true},
		scenarioTask{id: "b", role: "implementer", reviewed: true},
		scenarioTask{id: "m", role: "joiner", needs: []string{"b"}, merges: true, reviewed: true, body: "Deliver the work of b."},
		scenarioTask{id: "c", role: "implementer", needs: needs["c"], reviewed: true},
		scenarioTask{id: "f", role: "implementer", needs: needs["f"], reviewed: true},
	)
	a := s.take("a", claim.RoleImplementer, s.base)
	b := s.take("b", claim.RoleImplementer, s.base)
	if a.worker.token == b.worker.token || a.placement.PlaceKey == b.placement.PlaceKey {
		t.Fatalf("a and b do not work side by side: a %+v, b %+v", a.placement, b.placement)
	}
	s.idle("before any report", "m", "c", "f")
	reportedA := s.finish(a, s.produce("a", a, "a.txt"), 0)
	s.review("a", reportedA, 0)
	bHead := s.produce("b", b, "b.txt")
	reportedB := s.finish(b, bHead, 0)
	s.idle("after b's report", onMerge)
	s.ready("after b's report", onReport)
	early := s.take(onReport, claim.RoleImplementer, bHead)
	requireAttestationInputs(t, s.view(), early.start.Run, []dispatch.WorkflowInput{{Attempt: reportedB.Run}})
	if early.start.Launch != 1 || !strings.Contains(early.message, " at "+bHead+": ") {
		t.Fatalf("%s, which names b, did not get a first assignment on b's reported %s: %q", onReport, bHead, early.message)
	}
	stacked := s.r.taskDir(s.branchOf(early))
	t.Logf("%s's first checkout is %s; its assignment names b's reported %s", onReport, s.checkout(onReport, early), bHead)
	s.r.inPod(stacked, "fetch", "--quiet", "origin")
	s.r.inPod(stacked, "merge", "--quiet", "--no-edit", bHead)
	if tree, want := s.r.inPod(stacked, "rev-parse", "HEAD^{tree}"), s.r.inPod(stacked, "rev-parse", bHead+"^{tree}"); tree != want {
		t.Fatalf("%s's checkout holds tree %s after building on b's reported %s, want its tree %s", onReport, tree, bHead, want)
	}
	s.review("b", reportedB, 0)

	m := s.take("m", claim.Role("joiner"), "")
	requireAttestationInputs(t, s.view(), m.start.Run, []dispatch.WorkflowInput{{Attempt: reportedB.Run}})
	mBranch := s.branchOf(m)
	s.r.git.Run(s.r.repo.Dir(), "git", "update-ref", "refs/heads/"+mBranch, bHead)
	pull := s.openPull(mBranch, bHead)
	reportedM := s.finish(m, bHead, pull)
	s.idle("after the merge task's report", onMerge)
	s.review("m", reportedM, pull)
	s.idle("while the merge task waits for its protected write", onMerge)
	if started := s.startsOn(reportedB.Run); !slices.Equal(started, []string{onReport}) {
		t.Fatalf("implementers that started on b's report at %s: %v, want only %s", bHead, started, onReport)
	}
	if delivered := attestationAttempt(t, s.view(), reportedM.Run).Delivered; delivered {
		t.Fatal("the merge task counts as delivered before any protected write")
	}

	merger := s.mergerOf(m, bHead, pull)
	merge, event := s.protectedMerge(merger, bHead, pull)
	s.ready("after the protected merge", onMerge)
	late := s.take(onMerge, claim.RoleImplementer, merge)
	view := s.view()
	if !attestationAttempt(t, view, reportedM.Run).Delivered {
		t.Fatalf("%s started before Dispatch took the protected merge %s as the merge task's delivery", onMerge, merge)
	}
	if granted := s.grantSeq(late.start.Run); granted < event.Seq {
		t.Fatalf("%s was granted at issue sequence %d, before the protected merge at %d", onMerge, granted, event.Seq)
	}
	requireAttestationInputs(t, view, late.start.Run, []dispatch.WorkflowInput{{Attempt: reportedM.Run}})
	if got := s.checkout(onMerge, late); got != merge || !s.holds(got, "b.txt") {
		t.Fatalf("%s's first checkout is %s, want the protected merge %s holding b's change", onMerge, got, merge)
	}

	for _, round := range []string{"first", "second"} {
		s.replay(event, pull)
		replayed := s.view()
		for id, task := range map[string]attestationTask{onReport: early, onMerge: late} {
			attempts := taskAttempts(replayed, id)
			if len(attempts) != 1 || attempts[0].ID != task.start.Run || len(attempts[0].Launches) != 1 {
				t.Fatalf("the %s replay of the merge left %s with attempts %+v, want its one launch of %s", round, id, attempts, task.start.Run)
			}
			if slot := typedPlanSlot(t, replayed, id); slot.Ready {
				t.Fatalf("the %s replay of the merge made %s ready again: %+v", round, id, slot)
			}
		}
	}
	for id, task := range map[string]attestationTask{onReport: early, onMerge: late} {
		if starts := launchesOfToken(s.r.rt, task.worker.token); starts != 1 {
			t.Fatalf("the runtime started %s %d times, want once", id, starts)
		}
	}
	if writes := s.github.written(); len(writes) != 1 || writes[0].number != pull || writes[0].agent != merger.saved.Session {
		t.Fatalf("protected writes %+v, want the merger's one write of #%d", writes, pull)
	}
}

func runCheckerAndJoinBeforeDelivery(t *testing.T) {
	s := newMergeScenario(t)
	s.selectPlan(
		scenarioTask{id: "a", role: "implementer", reviewed: true},
		scenarioTask{id: "b", role: "implementer", reviewed: true},
		scenarioTask{id: "m", role: "joiner", needs: []string{"b"}, merges: true, reviewed: true, body: "Deliver the work of b."},
		scenarioTask{id: "c", role: "implementer", needs: []string{"m"}, reviewed: true},
		scenarioTask{id: "f", role: "implementer", needs: []string{"b"}, reviewed: true},
		scenarioTask{id: "j", role: "joiner", needs: []string{"a", "b"}, body: "Join the work of a and b."},
		scenarioTask{id: "d", role: "joiner", needs: []string{"a", "c"}, body: "Join the work of a and c."},
	)
	a := s.take("a", claim.RoleImplementer, s.base)
	b := s.take("b", claim.RoleImplementer, s.base)
	reportedA := s.finish(a, s.produce("a", a, "a.txt"), 0)
	s.review("a", reportedA, 0)
	bHead := s.produce("b", b, "b.txt")
	reportedB := s.finish(b, bHead, 0)

	s.ready("before b's delivery", "review-b")
	checker := s.take("review-b", claim.RoleReviewer, bHead, 0)
	if checker.placement.Revision != bHead || attestationAttempt(t, s.view(), reportedB.Run).Delivered {
		t.Fatalf("b's checker first received %s, want b's reported %s before any delivery", checker.placement.Revision, bHead)
	}
	requireAttestationInputs(t, s.view(), checker.start.Run, []dispatch.WorkflowInput{{Attempt: reportedB.Run, Attests: true}})
	s.ready("before b's delivery", "j")
	join := s.take("j", claim.Role("joiner"), "")
	requireAttestationInputs(t, s.view(), join.start.Run, []dispatch.WorkflowInput{{Attempt: reportedA.Run}, {Attempt: reportedB.Run}})
	if !strings.Contains(join.message, bHead) || !strings.Contains(join.message, reportedA.Commit) {
		t.Fatalf("the join did not receive b's reported %s and a's %s before b's delivery: %q", bHead, reportedA.Commit, join.message)
	}
	passed := checker.submit(t, s.client, report.Facts{Summary: "The change passes review.", Verdict: "pass", Commit: bHead, Body: "{}"})
	checker.worker.endTurn()
	requireAttestationResult(t, s.view(), "review-b", passed)

	m := s.take("m", claim.Role("joiner"), "")
	mBranch := s.branchOf(m)
	s.r.git.Run(s.r.repo.Dir(), "git", "update-ref", "refs/heads/"+mBranch, bHead)
	pull := s.openPull(mBranch, bHead)
	reportedM := s.finish(m, bHead, pull)
	s.review("m", reportedM, pull)
	merger := s.mergerOf(m, bHead, pull)

	s.r.repo.Commit(t, "intermediate", map[string]string{"intermediate.txt": "an unprotected branch\n"}, "Start the other branch")
	elsewhere := s.github.mergeElsewhere(pull, "intermediate")
	s.finalized(pull, bHead, elsewhere, false)
	s.idle("after the merge into the unprotected branch", "c", "d")
	if attestationAttempt(t, s.view(), reportedM.Run).Delivered {
		t.Fatalf("the merge into the unprotected branch at %s counts as the merge task's delivery", elsewhere)
	}

	merge, event := s.protectedMerge(merger, bHead, pull)
	if merge == elsewhere {
		t.Fatalf("the protected merge %s is the unprotected merge", merge)
	}
	s.ready("after the protected merge", "c")
	c := s.take("c", claim.RoleImplementer, merge)
	view := s.view()
	if !attestationAttempt(t, view, reportedM.Run).Delivered || !slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
		return p.Number == pull && p.Protected && p.Merge == merge && p.State == "merged" && p.Base == "main"
	}) {
		t.Fatalf("c started before Dispatch confirmed #%d's protected merge %s: %+v", pull, merge, view.PullRequests)
	}
	if granted := s.grantSeq(c.start.Run); granted < event.Seq {
		t.Fatalf("c was granted at issue sequence %d, before the protected merge at %d", granted, event.Seq)
	}
	if got := s.checkout("c", c); got != merge || !s.holds(got, "b.txt") || s.holds(got, "intermediate.txt") {
		t.Fatalf("c's first checkout is %s, want the protected merge %s with b's change and without the other branch", got, merge)
	}
	if slot := typedPlanSlot(t, view, "d"); slot.Attempt != "" || slot.Ready || len(taskAttempts(view, "d")) != 0 {
		t.Fatalf("d, which joins a and c, is not still open when c starts: %+v", slot)
	}
}
