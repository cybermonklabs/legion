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
	checked := seed.Commit(t, "reviewed", map[string]string{"widget.txt": "the reviewed widget\n"}, "Implement widget")
	var issuePulls []byte
	for _, number := range []int{1, 2} {
		t.Run(fmt.Sprintf("pull-%d", number), func(t *testing.T) {
			pulls := nativePullAttestationTrial(t, seed, checked, number)
			if issuePulls == nil {
				issuePulls = pulls
			} else if !bytes.Equal(issuePulls, pulls) {
				t.Fatalf("the issue pull lookup changed between assignments: first %s, second %s", issuePulls, pulls)
			}
		})
	}
}

func nativePullAttestationTrial(t *testing.T, seed *githubtest.GitRepo, checked string, number int) []byte {
	t.Helper()
	f := newComposedOutsideWithGitHub(t, fmt.Sprintf("native-review-pull-%d", number), stepReaderGitHub)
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
	branches := []string{claim.IssueBranch(issue.Key), claim.IssueBranch(issue.Key) + "-alternate"}
	for _, branch := range branches {
		git.Run(dir, "git", "update-ref", "refs/heads/"+branch, checked)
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
	assigned, alternate := pulls[number-1], pulls[2-number]
	f.reviewPassRequireMergeWindow(assigned)
	for i, pull := range pulls {
		if pull.number != i+1 || pull.head != checked {
			t.Fatalf("the two eligible pulls must open in order at %s: %+v", checked, pulls)
		}
	}
	conn, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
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

	build := composedOutsideTask("a")
	build["merges"] = true
	review := composedTaskAs("review", "reviewer")
	review["repository"], review["pull_request"] = composedSourceRepo, number
	review["attests"] = []string{"a"}
	owner := composedTaskAs(composedReviewOwner, "acceptance")
	owner["agent"], owner["attests"] = "owner", []string{"review"}
	document := f.document(issue.Key, "a", "review", composedReviewOwner)
	f.ownerPlan("named-review-plan", issue.Key, document, 1, build, review, owner)
	f.admitWithApprovedSpec(f.home, issue)
	ownerPrompts := f.watchOwnerPrompts(issue.Key)
	work := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(work, issue.Key, f.workflow("producer-assignment", issue.Key).slot(t, "a"))
	producer := f.report(work, report.Facts{Summary: "Implement the widget", Commit: checked, Body: `{}`, PullRequest: assigned.result()})
	reviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	view := f.workflow("review-assignment-before-report", issue.Key)
	f.assertStart(reviewer, issue.Key, view.slot(t, "review"))
	input := composedReviewAttemptAt(t, view, work.start.Attempt)
	attempt := composedReviewAttemptAt(t, view, reviewer.start.Attempt)
	if input.Report == nil || !input.Report.ForLaunch(issue.Key, work.start.Attempt, work.start.Launch, work.start.Session) ||
		input.Report.ID != producer.ID || input.Report.Commit != checked ||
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
	frame := f.observeOwnerAcceptance("owner-assignment", assigned, accepted, ownerPrompts)
	object := maps.Clone(alternate.object)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	object["state"], object["closed_at"], object["updated_at"] = "closed", now, now
	f.deliveryObservation(listener, "closed", alternate, object)

	tree := git.Run(dir, "git", "rev-parse", checked+"^{tree}")
	squash := git.Run(dir, "git", "commit-tree", tree, "-p", base, "-m", "Protected widget delivery")
	git.Run(dir, "git", "update-ref", "refs/heads/main", squash, base)
	if squash == checked || git.Run(dir, "git", "show", "-s", "--format=%P", squash) != base ||
		git.Run(dir, "git", "rev-parse", squash+"^{tree}") != tree || f.gitHome.Head(t, "main") != squash {
		t.Fatalf("protected main did not reach a single-parent squash of the checked tree: %s", squash)
	}
	composedCapture(t, f.name+"-git-squash.json", map[string]string{"base": base, "checked": checked, "tree": tree, "squash": squash})
	f.observeFinalizedDeliveryPull(listener, "protected-squash", assigned, squash, true)
	f.workflow("workflow-after-protected-squash", issue.Key)
	f.reportOwnerAcceptanceAndObserveClose(assigned, frame)
	relay.restart(f, issue.Key)
	f.finish([]composedWorkerStart{work.start, reviewer.start}, []report.Receipt{producer, accepted})
	return issuePulls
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
	before, want, wantPath := f.readNativePullAttestation(issue)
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
	after, _, _ := f.readNativePullAttestation(issue)
	if !bytes.Equal(before, after) {
		t.Fatalf("attestation changed on replay: before %s, after %s", before, after)
	}
	composedCapture(t, f.name+"-attestation-after-restart.json", json.RawMessage(after))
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

func (f *composedOutside) readNativePullAttestation(issue string) ([]byte, livePullAttestation, string) {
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
	if review.ID == "" || review.Step == nil || len(review.Inputs) != 1 || !review.Inputs[0].Attests {
		t.Fatalf("fixture does not expose the settled review, step, and single attested input: %+v", review)
	}
	input := attempts[review.Inputs[0].Attempt]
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
	var matches []livePullAttestation
	var answer []byte
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the daemon's named pull attestation in Dispatch", func() bool {
		var listed struct {
			Issue        string                `json:"issue"`
			Attestations []livePullAttestation `json:"attestations"`
		}
		answer = f.call("review-attestations", http.MethodGet, "/api/v2/issues/"+issue+"/attestations", nil, http.StatusOK)
		if err := json.Unmarshal(answer, &listed); err != nil || listed.Issue != issue || listed.Attestations == nil {
			t.Fatalf("malformed Dispatch attestation list for %s: %s (%v)", issue, answer, err)
		}
		matches = matches[:0]
		for _, row := range listed.Attestations {
			if row.Issue == issue && row.Step == review.Step.ID && row.Task == input.Task && row.Attester == review.Task {
				matches = append(matches, row)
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
	if !matches[0].matches(want) {
		t.Fatalf("attestation %+v does not match report %s and its confirmed placement %+v", matches[0], review.Report.ID, placement)
	}
	wantPath := fmt.Sprintf("/api/v2/issues/%s/pull-request-attestations/%d/%s/%s/%d/%s/%d",
		issue, want.Generation, want.Task, want.Attester, want.Place, *want.Repo, *want.Number)
	composedCapture(t, f.name+"-expected-attestation-path.json", wantPath)
	return answer, want, wantPath
}
