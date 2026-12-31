//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestNativeReviewPublishesTheAssignedPullAttestationLive(t *testing.T) {
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", dir)
	seed := githubtest.GitRepository(t, "example-org", "source", "main")
	authored := seed.Commit(t, "authored", map[string]string{"widget.txt": "the reviewed widget\n"}, "Implement widget")
	git := fixturegit.Runner{TB: t, Env: fixtureenv.Isolated(t.TempDir())}
	git.Run(seed.Dir(), "git", "update-ref", "refs/heads/reviewed", authored)
	checked := seed.Commit(t, "reviewed", map[string]string{"integration.txt": "carry the widget\n"}, "Carry widget")
	var issuePulls []byte
	for _, number := range []int{1, 2} {
		t.Run(fmt.Sprintf("pull-%d", number), func(t *testing.T) {
			pulls := nativePullAttestationTrial(t, seed, authored, checked, number)
			if issuePulls == nil {
				issuePulls = pulls
			} else if !bytes.Equal(issuePulls, pulls) {
				t.Fatalf("the issue pull lookup changed between assignments: first %s, second %s", issuePulls, pulls)
			}
		})
	}
}

func nativePullAttestationTrial(t *testing.T, seed *githubtest.GitRepo, authored, checked string, number int) []byte {
	t.Helper()
	f := newComposedOutsideWithGitHub(t, fmt.Sprintf("native-review-pull-%d", number), nativeAttestationGitHub)
	relay := &nativeAttestationRelay{committed: make(chan nativeAttestationExchange, 2), replayed: make(chan nativeAttestationExchange, 2)}
	f.proxy.mu.Lock()
	f.proxy.intercept = relay.intercept
	f.proxy.mu.Unlock()

	issue := f.issue(f.home, "Review the widget", "backlog", "")
	base := seed.Head(t, "main")
	git := fixturegit.Runner{TB: t, Env: fixtureenv.Isolated(t.TempDir())}
	dir := f.gitHome.Dir()
	git.Run(dir, "git", "fetch", "--no-tags", seed.Dir(), "refs/heads/main", "refs/heads/reviewed")
	git.Run(dir, "git", "update-ref", "refs/heads/main", base, f.gitHome.Head(t, "main"))
	f.serveNativeAttestationCommits(git, base, authored, checked)
	branches := []string{claim.IssueBranch(issue.Key), claim.IssueBranch(issue.Key) + "-alternate"}
	for _, branch := range branches {
		git.Run(dir, "git", "update-ref", "refs/heads/"+branch, authored)
	}
	listener := f.deliveryListener()
	activateCILaneLongAgo(t, f.board.database)
	f.pullObservations.Store("/repos/"+composedSourceRepo+"/collaborators/fixture-writer/permission",
		map[string]any{"permission": "write", "user": map[string]string{"login": "fixture-writer"}})
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()
	pulls := make([]composedPull, 0, len(branches))
	for _, branch := range branches {
		pulls = append(pulls, f.openDeliveryPullAtBranch(listener, issue.Key, branch, "main"))
	}
	alternate := pulls[2-number]
	for i, pull := range pulls {
		if pull.number != i+1 || pull.head != authored {
			t.Fatalf("the two eligible pulls must open in order at %s: %+v", authored, pulls)
		}
	}
	conn, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())

	build := composedOutsideTask("a")
	build["repository"], build["pull_request"] = composedSourceRepo, alternate.number
	carrier := composedTaskAs("carrier", "joiner", "a")
	carrier["merges"] = true
	review := composedTaskAs("review", "reviewer", "carrier")
	review["repository"], review["pull_request"] = composedSourceRepo, number
	review["attests"] = []string{"a"}
	reviewCarrier := composedTaskAs("review-carrier", "reviewer", "review")
	reviewCarrier["attests"] = []string{"carrier"}
	owner := composedTaskAs(composedReviewOwner, "acceptance", "review-carrier")
	owner["agent"], owner["attests"] = "owner", []string{"review"}
	document := f.document(issue.Key, "a", "carrier", "review", "review-carrier", composedReviewOwner)
	f.ownerPlan("named-review-plan", issue.Key, document, 1, build, carrier, review, reviewCarrier, owner)
	f.admitWithApprovedSpec(f.home, issue)
	ownerPrompts := f.watchOwnerPrompts(issue.Key)
	work := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(work, issue.Key, f.workflow("producer-assignment", issue.Key).slot(t, "a"))
	producer := f.report(work, report.Facts{Summary: "Implement the widget", Commit: authored, Body: `{}`, PullRequest: alternate.result()})
	for i, pull := range pulls {
		git.Run(dir, "git", "update-ref", "refs/heads/"+pull.branch, checked, authored)
		pull.head = checked
		pull.object = maps.Clone(pull.object)
		head := maps.Clone(pull.object["head"].(map[string]any))
		head["sha"] = checked
		pull.object["head"], pull.object["updated_at"] = head, time.Now().UTC().Format(time.RFC3339Nano)
		f.deliveryObservation(listener, "synchronize", pull, pull.object)
		pulls[i] = pull
	}
	assigned, alternate := pulls[number-1], pulls[2-number]
	f.reviewPassRequireMergeWindow(assigned)
	testwait.Eventually(t, "Dispatch to have both open pull heads in order", func() bool {
		var numbers []int
		err := conn.QueryRow(t.Context(), `select coalesce(array_agg(number order by number), '{}')
			from pull_request_heads
			where lower(repo) = $1 and head_sha = $2 and state = 'open' and issue_key = $3 and attribution_complete`,
			composedSourceRepo, checked, issue.Key).Scan(&numbers)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Equal(numbers, []int{1, 2})
	})
	joining := f.worker(f.home, issue.Key, claim.RoleImplementer, work.start.Claim)
	f.assertStart(joining, issue.Key, f.workflow("carrier-assignment", issue.Key).slot(t, "carrier"))
	carried := f.report(joining, report.Facts{Summary: "Carry the widget work", Commit: checked, Body: `{}`, PullRequest: assigned.result()})
	reviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	view := f.workflow("review-assignment-before-report", issue.Key)
	f.assertStart(reviewer, issue.Key, view.slot(t, "review"))
	input := composedReviewAttemptAt(t, view, work.start.Attempt)
	attempt := composedReviewAttemptAt(t, view, reviewer.start.Attempt)
	joined := composedReviewAttemptAt(t, view, joining.start.Attempt)
	if joined.Report == nil || !joined.PassStands || joined.Report.ID != carried.ID || carried.ID == producer.ID ||
		!joined.Report.ForLaunch(issue.Key, joining.start.Attempt, joining.start.Launch, joining.start.Session) ||
		!slices.Contains(joined.Inputs, composedReviewInput{Attempt: producer.Run}) ||
		!slices.Contains(attempt.Inputs, composedReviewInput{Attempt: carried.Run}) {
		t.Fatalf("the reviewer did not receive the distinct carrier and its original input: review %+v, carrier %+v", attempt, joined)
	}
	if input.Report == nil || !input.PassStands || !input.Report.ForLaunch(issue.Key, work.start.Attempt, work.start.Launch, work.start.Session) ||
		input.Report.ID != producer.ID || input.Report.Commit != authored || !input.launchedAt(work.start, authored) ||
		!slices.Contains(attempt.Inputs, composedReviewInput{Attempt: producer.Run, Attests: true}) ||
		!attempt.launchedAt(reviewer.start, checked) {
		t.Fatalf("the review did not receive the original authored input and confirmed launch: review %+v, input %+v", attempt, input)
	}
	var confirmed report.TaskAttempt
	for _, raw := range view.Attempts {
		var candidate report.TaskAttempt
		if err := json.Unmarshal(raw, &candidate); err != nil {
			t.Fatal(err)
		}
		if candidate.ID == reviewer.start.Attempt {
			confirmed = candidate
			break
		}
	}
	if !slices.ContainsFunc(confirmed.Launches, func(launch report.AttemptLaunch) bool {
		place := launch.Placement
		return uint64(launch.Number) == reviewer.start.Launch && launch.Session == reviewer.start.Session &&
			place != nil && place.Repository == composedSourceRepo && place.PullRequest == number && place.Revision == checked
	}) {
		t.Fatalf("Dispatch did not confirm the exact assignment of the reviewer: %+v", confirmed)
	}
	composedCapture(t, f.name+"-confirmed-assignment.json", confirmed)
	issuePulls := f.call("issue-pulls-before-report", http.MethodGet, "/api/v2/issues/"+issue.Key+"/pull-requests", nil, http.StatusOK)
	type issuePull struct {
		Repo   string `json:"repo"`
		Number int    `json:"number"`
		State  string `json:"state"`
	}
	var listed struct {
		Items    []issuePull `json:"items"`
		Total    int         `json:"total"`
		Revision string      `json:"revision"`
	}
	wantPulls := []issuePull{{composedSourceRepo, 1, "open"}, {composedSourceRepo, 2, "open"}}
	if err := json.Unmarshal(issuePulls, &listed); err != nil || listed.Total != len(wantPulls) ||
		listed.Revision == "" || !slices.Equal(listed.Items, wantPulls) {
		t.Fatalf("the issue did not expose both eligible pulls in fixed order: %s (%v)", issuePulls, err)
	}

	f.reviewPassChecks(listener, assigned, []composedReviewCheck{{name: "ci-ok", state: "completed", conclusion: "success", id: 831}})
	accepted := f.report(reviewer, report.Facts{Summary: "The widget passes review", Commit: checked, Verdict: "pass", Body: `{}`})
	testwait.Eventually(t, "Dispatch to settle the assigned review", func() bool {
		settled := composedReviewAttemptAt(t, f.workflow("review-settled", issue.Key), reviewer.start.Attempt)
		return settled.PassStands && settled.Report != nil && settled.Report.ID == accepted.ID
	})
	carrierReviewer := f.worker(f.home, issue.Key, claim.RoleReviewer, reviewer.start.Claim)
	f.assertStart(carrierReviewer, issue.Key, f.workflow("carrier-review-assignment", issue.Key).slot(t, "review-carrier"))
	acceptedCarrier := f.report(carrierReviewer, report.Facts{Summary: "The joined work passes review", Commit: checked, Verdict: "pass", Body: `{}`})
	testwait.Eventually(t, "Dispatch to settle the independent check of the carrier", func() bool {
		settled := composedReviewAttemptAt(t, f.workflow("carrier-review-settled", issue.Key), carrierReviewer.start.Attempt)
		return settled.PassStands && settled.Report != nil && settled.Report.ID == acceptedCarrier.ID &&
			slices.Contains(settled.Inputs, composedReviewInput{Attempt: carried.Run, Attests: true})
	})
	frame := f.observeOwnerAcceptance("owner-assignment", assigned, accepted, ownerPrompts)
	object := maps.Clone(alternate.object)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	object["state"], object["closed_at"], object["updated_at"] = "closed", now, now
	f.deliveryObservation(listener, "closed", alternate, object)

	tree := git.Run(dir, "git", "rev-parse", checked+"^{tree}")
	f.reportOwnerAcceptance(assigned, frame)
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to approve the joined tree with the authored receipt", func() bool {
		var approved bool
		err := conn.QueryRow(t.Context(), `select exists (
			select from workflow_task_carried_heads where issue_key = $1 and repository = $2 and pull_request = $3
			and base_sha = $4 and head_sha = $5 and receipt_id = $6::uuid and not joined_withdrawn
			and joined_approvals -> -1 ->> 'tree' = $7
			and joined_approvals -> -1 -> 'receipts' ? $8
			and joined_approvals -> -1 ->> 'confirmed_at' is not null
			and joined_approvals -> -1 ->> 'ended_at' is null)`,
			issue.Key, composedSourceRepo, assigned.number, base, checked, carried.ID, tree, producer.ID).Scan(&approved)
		if err != nil {
			t.Fatal(err)
		}
		return approved
	})
	squash := git.Run(dir, "git", "commit-tree", tree, "-p", base, "-m", "Protected widget delivery")
	git.Run(dir, "git", "update-ref", "refs/heads/main", squash, base)
	if squash == checked || git.Run(dir, "git", "show", "-s", "--format=%P", squash) != base ||
		git.Run(dir, "git", "rev-parse", squash+"^{tree}") != tree || f.gitHome.Head(t, "main") != squash {
		t.Fatalf("protected main did not reach a single-parent squash of the checked tree: %s", squash)
	}
	f.serveNativeAttestationCommits(git, squash)
	composedCapture(t, f.name+"-git-squash.json", map[string]string{"base": base, "authored": authored, "checked": checked, "tree": tree, "squash": squash})
	f.observeFinalizedDeliveryPull(listener, "protected-squash", assigned, squash, true)
	proveLandedCarry := func(label string) {
		t.Helper()
		var landed []string
		testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to credit the protected squash with the original authored receipt", func() bool {
			err := conn.QueryRow(t.Context(), `select coalesce(array_agg(landed_sha order by landed_sha), '{}')
				from workflow_task_carried_heads where issue_key = $1 and repository = $2 and pull_request = $3
				and base_sha = $4 and head_sha = $5 and receipt_id = $6::uuid and landed_sha is not null`,
				issue.Key, composedSourceRepo, assigned.number, base, checked, producer.ID).Scan(&landed)
			if err != nil {
				t.Fatal(err)
			}
			return slices.Equal(landed, []string{squash})
		})
		composedCapture(t, f.name+"-carrier-delivery-"+label+".json", map[string]any{
			"producer": producer, "carrier": carried, "landed": landed, "protected_squash": squash,
		})
	}
	proveLandedCarry("before-restart")
	f.workflow("workflow-after-protected-squash", issue.Key)
	f.observeAutomaticVerifiedClose(issue.Key)
	relay.restart(f, issue.Key)
	proveLandedCarry("after-restart")
	f.finish([]composedWorkerStart{work.start, joining.start, reviewer.start, carrierReviewer.start},
		[]report.Receipt{producer, carried, accepted, acceptedCarrier})
	return issuePulls
}

func nativeAttestationGitHub(w http.ResponseWriter, req *http.Request) bool {
	if req.Method != http.MethodPost || req.URL.Path != "/app/installations/1/access_tokens" {
		return stepReaderGitHub(w, req)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return true
	}
	_ = req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(body))
	var grant struct {
		RepositoryIDs []int             `json:"repository_ids"`
		Permissions   map[string]string `json:"permissions"`
	}
	if json.Unmarshal(body, &grant) != nil || !slices.Equal(grant.RepositoryIDs, []int{81}) ||
		!maps.Equal(grant.Permissions, map[string]string{"contents": "read"}) {
		return false
	}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"token": "native-attestation-contents-read", "expires_at": time.Now().Add(time.Hour).UTC(),
		"permissions": grant.Permissions, "repository_selection": "selected",
		"repositories": []map[string]any{{"id": 81, "full_name": composedSourceRepo}},
	})
	return true
}

func (f *composedOutside) serveNativeAttestationCommits(git fixturegit.Runner, commits ...string) {
	f.t.Helper()
	dir := f.gitHome.Dir()
	for _, sha := range commits {
		tree := git.Run(dir, "git", "rev-parse", sha+"^{tree}")
		var parents []map[string]string
		for _, parent := range strings.Fields(git.Run(dir, "git", "show", "-s", "--format=%P", sha)) {
			parents = append(parents, map[string]string{"sha": parent})
		}
		f.pullObservations.Store("/repos/"+composedSourceRepo+"/git/commits/"+sha, map[string]any{
			"sha": sha, "tree": map[string]string{"sha": tree}, "parents": parents,
		})
	}
}

type nativeAttestationExchange struct {
	Path     string          `json:"path"`
	Key      string          `json:"key"`
	Body     json.RawMessage `json:"body"`
	Reply    json.RawMessage `json:"reply"`
	Status   int             `json:"status"`
	Echo     string          `json:"echo"`
	Replayed string          `json:"replayed"`
}

type nativeAttestationRelay struct {
	beforeRestart atomic.Int32
	restarted     atomic.Bool
	committed     chan nativeAttestationExchange
	replayed      chan nativeAttestationExchange
}

func (p *nativeAttestationRelay) intercept(w http.ResponseWriter, r *http.Request, upstream http.Handler) bool {
	if r.Method != http.MethodPut || !strings.Contains(r.URL.Path, "/pull-request-attestations/") {
		return false
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read the attestation request", http.StatusBadGateway)
		return true
	}
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	var write dispatch.AttestationWrite
	if json.Unmarshal(body, &write) != nil || write.Verdict != "pass" || !strings.Contains(r.URL.Path, "/a/review/") {
		return false
	}
	restarted := p.restarted.Load()
	if !restarted && p.beforeRestart.Add(1) != 1 {
		<-r.Context().Done()
		return true
	}
	answer := httptest.NewRecorder()
	upstream.ServeHTTP(answer, r)
	exchange := nativeAttestationExchange{
		Path: r.URL.EscapedPath(), Key: r.Header.Get(dispatch.IdempotencyKeyHeader), Body: body, Reply: answer.Body.Bytes(),
		Status: answer.Code, Echo: answer.Header().Get(dispatch.IdempotencyKeyHeader),
		Replayed: answer.Header().Get(dispatch.IdempotencyReplayedHeader),
	}
	if !restarted {
		p.committed <- exchange
		<-r.Context().Done()
		return true
	}
	maps.Copy(w.Header(), answer.Header())
	w.WriteHeader(answer.Code)
	_, _ = w.Write(answer.Body.Bytes())
	p.replayed <- exchange
	return true
}

func (p *nativeAttestationRelay) restart(f *composedOutside, issue string) {
	t := f.t
	t.Helper()
	first := testwait.ReceiveWithin(t, 12*time.Second, "the original named attestation reply", "Dispatch must commit before its reply is lost", p.committed)
	composedCapture(t, f.name+"-first-attestation-exchange.json", first)
	if first.Status/100 != 2 || first.Key == "" || first.Echo != first.Key || first.Replayed != "" {
		t.Fatalf("the first write did not receive a committed keyed reply: %+v", first)
	}
	before, firstRow, want, wantPath := f.readNativePullAttestation(issue)
	var write dispatch.AttestationWrite
	var committed livePullAttestation
	if err := json.Unmarshal(first.Body, &write); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(first.Reply, &committed); err != nil {
		t.Fatal(err)
	}
	if first.Path != wantPath || write.Step != want.Step || write.Verdict != want.Verdict || write.Report != want.Report ||
		write.SourceHead != want.SourceHead || write.ReadHead != want.ReadHead || write.Attempt != want.Attempt ||
		write.Entry != want.Entry || write.TaskBlockID != want.TaskBlockID || write.AttesterBlockID != want.AttesterBlockID ||
		!committed.matches(want) {
		t.Fatalf("the committed request and reply did not describe the expected attestation %s: %+v, %+v", wantPath, write, committed)
	}
	composedCapture(t, f.name+"-attestation-before-restart.json", json.RawMessage(before))
	var pending []byte
	err := f.home.pool.QueryRow(t.Context(), `select payload from outbox
		where issue = $1 and kind = $2 and payload->>'request_key' = $3`,
		issue, string(record.OutboxKindAttestationRecord), first.Key).Scan(&pending)
	if err != nil {
		t.Fatalf("the accepted write did not remain pending without its reply: %v", err)
	}
	composedCapture(t, f.name+"-pending-attestation.json", json.RawMessage(pending))
	var queued record.AttestationRecord
	if err := json.Unmarshal(pending, &queued); err != nil {
		t.Fatal(err)
	}
	if queued.PullRequest == nil || queued.PullRequest.Repo != *want.Repo || queued.PullRequest.Number != *want.Number ||
		queued.Generation != uint64(want.Generation) || queued.Task != want.Task || queued.Attester != want.Attester ||
		queued.Place != want.Place || queued.Step != want.Step || queued.Report != want.Report || queued.RequestKey != first.Key ||
		queued.Verdict != want.Verdict || queued.SourceHead != want.SourceHead || queued.ReadHead != want.ReadHead ||
		queued.Attempt != want.Attempt || queued.Entry != want.Entry ||
		queued.TaskBlockID != want.TaskBlockID || queued.AttesterBlockID != want.AttesterBlockID {
		t.Fatalf("the pending write did not describe the committed decision: %s", pending)
	}

	f.home.d.stop()
	if p.beforeRestart.Load() != 1 {
		t.Fatalf("the daemon sent %d requests before restart, want one", p.beforeRestart.Load())
	}
	rebindHeldPorts(t, &f.home.cfg)
	p.restarted.Store(true)
	f.home.boot()
	retry := testwait.ReceiveWithin(t, 20*time.Second, "the restarted daemon's named attestation reply", "one committed record alone does not prove a retry", p.replayed)
	composedCapture(t, f.name+"-retried-attestation-exchange.json", retry)
	if retry.Status/100 != 2 || retry.Echo != first.Key || retry.Replayed != "?1" ||
		retry.Path != first.Path || retry.Key != first.Key || !bytes.Equal(retry.Body, first.Body) || !bytes.Equal(retry.Reply, first.Reply) {
		t.Fatalf("the restarted daemon did not replay the exact named write: first %+v retry %+v", first, retry)
	}
	testwait.Eventually(t, "the recovered named write to leave the outbox after its reply", func() bool {
		var exists bool
		err := f.home.pool.QueryRow(t.Context(), `select exists (select from outbox
			where issue = $1 and kind = $2 and payload->>'request_key' = $3)`,
			issue, string(record.OutboxKindAttestationRecord), first.Key).Scan(&exists)
		if err != nil {
			t.Fatal(err)
		}
		return !exists
	})
	after, retriedRow, _, _ := f.readNativePullAttestation(issue)
	composedCapture(t, f.name+"-attestation-after-restart.json", json.RawMessage(after))
	if !bytes.Equal(firstRow, retriedRow) {
		t.Fatalf("the original attestation changed on replay: before %s, after %s", firstRow, retriedRow)
	}
}

type livePullAttestation struct {
	Issue           string  `json:"issue"`
	Generation      int64   `json:"generation"`
	Task            string  `json:"task"`
	Attester        string  `json:"attester"`
	Place           int     `json:"place"`
	Repo            *string `json:"repo"`
	Number          *int    `json:"pull_request"`
	Step            string  `json:"step"`
	SourceHead      string  `json:"source_head"`
	ReadHead        string  `json:"read_head"`
	Verdict         string  `json:"verdict"`
	Report          string  `json:"report"`
	Attempt         int     `json:"attempt"`
	Entry           int64   `json:"entry"`
	TaskBlockID     string  `json:"task_block_id"`
	AttesterBlockID string  `json:"attester_block_id"`
}

func (row livePullAttestation) matches(want livePullAttestation) bool {
	if row.Repo == nil || row.Number == nil || *row.Repo != *want.Repo || *row.Number != *want.Number {
		return false
	}
	row.Repo, row.Number = want.Repo, want.Number
	return row == want
}

func (f *composedOutside) readNativePullAttestation(issue string) ([]byte, json.RawMessage, livePullAttestation, string) {
	t := f.t
	t.Helper()
	if status := f.home.issue(issue).Status; status != "done" {
		t.Fatalf("the reviewed issue is %q, want done", status)
	}
	view := f.workflow("attestation-independent-workflow", issue)
	attempts := make(map[string]report.TaskAttempt, len(view.Attempts))
	var review report.TaskAttempt
	for _, raw := range view.Attempts {
		var attempt report.TaskAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatal(err)
		}
		attempts[attempt.ID] = attempt
		if attempt.Task == "review" && attempt.Decision == report.TaskPass && attempt.Report != nil && attempt.Report.Verdict == "pass" {
			if review.ID != "" {
				t.Fatal("fixture has more than one settled passing review")
			}
			review = attempt
		}
	}
	var attested []report.AttemptInput
	for _, edge := range review.Inputs {
		if edge.Attests {
			attested = append(attested, edge)
		}
	}
	if review.ID == "" || review.Step == nil || len(attested) != 1 {
		t.Fatalf("fixture does not expose the settled review, step, and single attested input: %+v", review)
	}
	input := attempts[attested[0].Attempt]
	if input.Task != "a" || input.Report == nil || input.Report.Commit == "" {
		t.Fatalf("fixture does not expose the carried task's producer report: %+v", input)
	}
	var placement *report.Placement
	for _, launch := range review.Launches {
		if uint64(launch.Number) == review.Report.Launch && launch.Session == review.Report.Session {
			placement = launch.Placement
			break
		}
	}
	if placement == nil || placement.Repository != composedSourceRepo || placement.PullRequest <= 0 || placement.Revision != review.Report.Commit {
		t.Fatalf("fixture did not confirm the reporter's pull and checked commit: %+v", placement)
	}
	var matched livePullAttestation
	var matches []json.RawMessage
	var answer []byte
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the daemon's named pull attestation in Dispatch", func() bool {
		var listed struct {
			Issue        string            `json:"issue"`
			Attestations []json.RawMessage `json:"attestations"`
		}
		answer = f.call("review-attestations", http.MethodGet, "/api/v2/issues/"+issue+"/attestations", nil, http.StatusOK)
		if err := json.Unmarshal(answer, &listed); err != nil || listed.Issue != issue || listed.Attestations == nil {
			t.Fatalf("malformed Dispatch attestation list for %s: %s (%v)", issue, answer, err)
		}
		matches = matches[:0]
		for _, raw := range listed.Attestations {
			var row livePullAttestation
			if err := json.Unmarshal(raw, &row); err != nil {
				t.Fatalf("malformed Dispatch attestation: %s (%v)", raw, err)
			}
			if row.Issue == issue && row.Step == review.Step.ID && row.Task == input.Task && row.Attester == review.Task {
				matched = row
				matches = append(matches, raw)
			}
		}
		return len(matches) > 0
	})
	if len(matches) != 1 {
		t.Fatalf("got %d records for report %s, want one attestation", len(matches), review.Report.ID)
	}
	want := livePullAttestation{
		Issue: issue, Generation: review.Step.Generation, Task: input.Task, Attester: review.Task, Place: review.Step.Step,
		Repo: &placement.Repository, Number: &placement.PullRequest, Step: review.Step.ID, SourceHead: input.Report.Commit,
		ReadHead: placement.Revision, Verdict: review.Report.Verdict, Report: review.Report.HandoffID, Attempt: review.Step.Attempt,
		TaskBlockID: input.Definition.BlockID, AttesterBlockID: review.Definition.BlockID,
	}
	if !matched.matches(want) {
		t.Fatalf("attestation %+v does not match report %s and its confirmed placement %+v", matched, review.Report.ID, placement)
	}
	wantPath := fmt.Sprintf("/api/v2/issues/%s/pull-request-attestations/%d/%s/%s/%d/%s/%d",
		issue, want.Generation, want.Task, want.Attester, want.Place, *want.Repo, *want.Number)
	composedCapture(t, f.name+"-expected-attestation-path.json", wantPath)
	return answer, matches[0], want, wantPath
}
