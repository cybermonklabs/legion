//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	var firstSquash string
	for _, number := range []int{1, 2} {
		t.Run(fmt.Sprintf("pull-%d", number), func(t *testing.T) {
			pulls, squash := nativePullAttestationTrial(t, seed, authored, checked, number)
			if number == 1 {
				firstSquash = squash
				issuePulls = pulls
			} else if !bytes.Equal(issuePulls, pulls) {
				t.Fatalf("the issue pull lookup changed between assignments: first %s, second %s", issuePulls, pulls)
			}
			if number == 2 && squash == firstSquash {
				t.Fatalf("the two protected deliveries used the same squash %s", squash)
			}
		})
	}
}

func TestTheDaemonPublishesAPositionalAttestationLive(t *testing.T) {
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", dir)
	f := newComposedOutside(t, "positional-attestation")
	issue := f.issue(f.home, "Test work with no pull request", "backlog", "")
	records := record.NewStore()
	putOutboxIssue(t, f.home.pool, records, record.Issue{
		Key: issue.Key, Tree: issue.Key, Project: f.home.cfg.Project, Repo: composedSourceRepo, GitHubRepo: composedSourceRepo,
		DefaultBranch: "main", Title: "Test work with no pull request", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true,
	})
	head := f.gitHome.Head(t, "main")
	var step string
	var decision record.Attestation
	if err := store.Transact(t.Context(), f.home.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := recordtest.SeedEntry(ctx, tx, records, issue.Key, claim.RoleTester, record.RunEntry{Entry: 3, Task: "Test it."}, time.Time{})
		if err != nil {
			return err
		}
		step = run.Kept.ID
		decision = testerAttestation(run, 3)
		decision.Issue, decision.SourceHead, decision.ReadHead = issue.Key, head, head
		return records.PutAttestation(ctx, tx, decision)
	}); err != nil {
		t.Fatal(err)
	}
	if step == "" {
		t.Fatal("the saved positional decision has no step")
	}
	path := "/api/v2/issues/" + issue.Key + "/attestations"
	mark := f.proxy.count()
	before := f.call("before-publish", http.MethodGet, path, nil, http.StatusOK)
	var listed struct {
		Attestations []map[string]json.RawMessage `json:"attestations"`
	}
	if err := json.Unmarshal(before, &listed); err != nil || listed.Attestations == nil || len(listed.Attestations) != 0 {
		t.Fatalf("the saved daemon decision should not have reached Dispatch before boot: %s (%v)", before, err)
	}
	f.home.boot()
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the daemon to publish its saved positional decision", func() bool {
		answer := f.call("after-publish", http.MethodGet, path, nil, http.StatusOK)
		if err := json.Unmarshal(answer, &listed); err != nil || listed.Attestations == nil {
			t.Fatalf("could not read the positional verdict from Dispatch: %s (%v)", answer, err)
		}
		return len(listed.Attestations) != 0
	})
	if len(listed.Attestations) != 1 {
		t.Fatalf("Dispatch lists %d positional records, want one", len(listed.Attestations))
	}
	row := listed.Attestations[0]
	var published livePullAttestation
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &published); err != nil {
		t.Fatal(err)
	}
	if string(row["repo"]) != "null" || string(row["pull_request"]) != "null" || published.Issue != issue.Key ||
		published.Step != step || published.Generation != int64(decision.Generation) || published.Task != decision.Task ||
		published.Attester != decision.Attester || published.Place != decision.Position || published.SourceHead != head ||
		published.ReadHead != head || published.Verdict != decision.Verdict {
		t.Fatalf("the daemon published the wrong positional decision: %s", encoded)
	}
	var writes []string
	for _, request := range f.proxy.since(t, mark) {
		if request.Method != http.MethodPut || !strings.HasPrefix(request.Route, "/api/v2/issues/"+issue.Key+"/") {
			continue
		}
		if strings.Contains(request.Route, "/pull-request-attestations/") {
			t.Fatalf("the daemon sent a named write with no pull assignment: %s", request.Route)
		}
		if strings.HasPrefix(request.Route, path+"/") && request.Status == http.StatusOK {
			writes = append(writes, request.Route)
		}
	}
	wantPath := fmt.Sprintf("%s/%d/%s/%s/%d", path, decision.Generation, decision.Task, decision.Attester, decision.Position)
	if !slices.Equal(writes, []string{wantPath}) {
		t.Fatalf("the daemon sent positional writes %v, want only %s", writes, wantPath)
	}
	composedCapture(t, "positional-attestation-write.json", map[string]any{"path": writes[0], "row": row})
}

func nativePullAttestationTrial(t *testing.T, seed *githubtest.GitRepo, authored, checked string, number int) ([]byte, string) {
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
	build["repository"] = composedSourceRepo
	carrier := composedTaskAs("carrier", "joiner", "a", "review")
	carrier["merges"] = true
	review := composedTaskAs("review", "reviewer", "a")
	review["repository"], review["pull_request"] = composedSourceRepo, number
	review["attests"] = []string{"a"}
	reviewCarrier := composedTaskAs("review-carrier", "reviewer", "carrier")
	reviewCarrier["attests"] = []string{"carrier"}
	owner := composedTaskAs(composedReviewOwner, "acceptance", "review-carrier")
	owner["agent"], owner["attests"] = "owner", []string{"review"}
	document := f.home.uploadDocument(issue.Key, "plan.md", `:::plan_task{#a workspace="worktree"}
Perform a.
:::

:::plan_task{#review}
Perform review.
:::

:::plan_task{#carrier}
Perform carrier.
:::

:::plan_task{#review-carrier}
Perform review-carrier.
:::

:::plan_task{#`+composedReviewOwner+`}
Perform `+composedReviewOwner+`.
:::
`)
	f.ownerPlan("named-review-plan", issue.Key, document, 1, build, review, carrier, reviewCarrier, owner)
	f.admitWithApprovedSpec(f.home, issue)
	ownerPrompts := f.watchOwnerPrompts(issue.Key)
	work := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(work, issue.Key, f.workflow("producer-assignment", issue.Key).slot(t, "a"))
	reviewSlot := f.workflow("review-before-producer-report", issue.Key).slot(t, "review")
	if reviewSlot.Ready || reviewSlot.Attempt != "" {
		t.Fatalf("the review is not waiting for its authored input: %+v", reviewSlot)
	}
	reviewRoute := "/api/v2/issues/" + issue.Key + "/tasks/" + url.PathEscape(reviewSlot.Key)
	takes, requestID, resumeTakes := f.holdNativeReviewTake(reviewRoute + "/take")
	defer resumeTakes()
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
	f.reviewPassRequireMergeWindow(pulls[0])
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
	f.reviewPassChecks(listener, pulls[0], []composedReviewCheck{{name: "ci-ok", state: "completed", conclusion: "success", id: 831}}, pulls[1].number)
	producer := f.report(work, report.Facts{Summary: "Implement the widget", Commit: authored, Body: `{}`})
	take := testwait.ReceiveWithin(t, 30*time.Second, "the daemon's pending review take", "the producer report must make the review ready", takes)
	take.RequestID = requestID
	abandoned := f.abandonNativeReviewGrant(issue.Key, reviewRoute, reviewSlot.Key, take)
	resumeTakes()
	reviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	view := f.workflow("review-assignment-before-report", issue.Key)
	f.assertStart(reviewer, issue.Key, view.slot(t, "review"))
	input := composedReviewAttemptAt(t, view, work.start.Attempt)
	attempt := composedReviewAttemptAt(t, view, reviewer.start.Attempt)
	if carrierSlot := view.slot(t, "carrier"); carrierSlot.Ready || carrierSlot.Attempt != "" {
		t.Fatalf("the selected review had carrier evidence before publishing its decision: %+v", carrierSlot)
	}
	if input.Report == nil || !input.PassStands || !input.Report.ForLaunch(issue.Key, work.start.Attempt, work.start.Launch, work.start.Session) ||
		input.Report.ID != producer.ID || input.Report.Commit != authored || input.Report.PullRequest != nil ||
		!slices.ContainsFunc(input.Launches, func(launch composedReviewLaunch) bool {
			return launch.Number == work.start.Launch && launch.Session == work.start.Session &&
				launch.Placement != nil && launch.Placement.Workspace == "worktree" &&
				launch.Placement.Repository == composedSourceRepo && launch.Placement.PullRequest == 0 && launch.Placement.Revision == base
		}) || !slices.Equal(attempt.Inputs, []composedReviewInput{{Attempt: producer.Run, Attests: true}}) ||
		!attempt.launchedAt(reviewer.start, checked) {
		t.Fatalf("the review did not receive the original authored input and confirmed launch: review %+v, input %+v", attempt, input)
	}
	var confirmed, retained report.TaskAttempt
	var reviewAttempts int
	for _, raw := range view.Attempts {
		var candidate report.TaskAttempt
		if err := json.Unmarshal(raw, &candidate); err != nil {
			t.Fatal(err)
		}
		if candidate.TaskKey != reviewSlot.Key {
			continue
		}
		reviewAttempts++
		switch candidate.ID {
		case reviewer.start.Attempt:
			confirmed = candidate
		case abandoned:
			retained = candidate
		}
	}
	if reviewAttempts != 2 || retained.ID != abandoned || retained.Current || len(retained.Launches) != 0 ||
		retained.Report != nil || retained.Step != nil || confirmed.ID == "" || confirmed.Previous != abandoned {
		t.Fatalf("the reviewer did not retake the same review after the unlaunched grant: retained %+v, retake %+v (%d attempts)", retained, confirmed, reviewAttempts)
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

	// The review must publish before the carrier supplies a pull number of its own.
	accepted := f.report(reviewer, report.Facts{Summary: "The widget passes review", Commit: checked, Verdict: "pass", Body: `{}`})
	testwait.Eventually(t, "Dispatch to settle the assigned review", func() bool {
		settled := composedReviewAttemptAt(t, f.workflow("review-settled", issue.Key), reviewer.start.Attempt)
		return settled.PassStands && settled.Report != nil && settled.Report.ID == accepted.ID
	})
	first := relay.first(f)
	joining := f.worker(f.home, issue.Key, claim.RoleImplementer, work.start.Claim)
	f.assertStart(joining, issue.Key, f.workflow("carrier-assignment", issue.Key).slot(t, "carrier"))
	carried := f.report(joining, report.Facts{Summary: "Carry the widget work", Commit: checked, Body: `{}`, PullRequest: assigned.result()})
	joined := composedReviewAttemptAt(t, f.workflow("carrier-after-report", issue.Key), joining.start.Attempt)
	if joined.Report == nil || !joined.PassStands || joined.Report.ID != carried.ID || carried.ID == producer.ID ||
		!joined.Report.ForLaunch(issue.Key, joining.start.Attempt, joining.start.Launch, joining.start.Session) ||
		!slices.Contains(joined.Inputs, composedReviewInput{Attempt: producer.Run}) {
		t.Fatalf("the carrier did not retain the original authored input: %+v", joined)
	}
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
	squash, approveSquash := f.prepareProtectedAttestationSquash(git, base, tree, assigned.number)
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
	approveSquash()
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
	f.requireNativeAttestationClosed(issue.Key)
	relay.restart(f, accepted, first)
	f.requireNativeAttestationClosed(issue.Key)
	proveLandedCarry("after-restart")
	f.finish([]composedWorkerStart{work.start, joining.start, reviewer.start, carrierReviewer.start},
		[]report.Receipt{producer, carried, accepted, acceptedCarrier})
	return issuePulls, squash
}

func (f *composedOutside) prepareProtectedAttestationSquash(git fixturegit.Runner, base, tree string, pull int) (string, func()) {
	t := f.t
	t.Helper()
	dir := f.gitHome.Dir()
	hooks := t.TempDir()
	permit := filepath.Join(hooks, "approved-squash")
	hook := `#!/bin/sh
while read -r old new ref; do
  if [ "$ref" = refs/heads/main ]; then
    approved=$(cat "$(dirname "$0")/approved-squash" 2>/dev/null)
    if [ "$old $new $ref" != "$approved" ]; then
      echo "protected test branch requires the approved squash" >&2
      exit 1
    fi
  fi
done
`
	if err := os.WriteFile(filepath.Join(hooks, "pre-receive"), []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	git.Run(dir, "git", "config", "--local", "core.hooksPath", hooks)
	squash := git.Run(dir, "git", "commit-tree", tree, "-p", base, "-m", fmt.Sprintf("Protected widget delivery for pull %d", pull))
	ref := squash + ":refs/heads/main"
	if output, err := git.Try(dir, "git", "push", dir, ref); err == nil ||
		!strings.Contains(output, "protected test branch requires the approved squash") || f.gitHome.Head(t, "main") != base {
		t.Fatalf("the exact preapproval squash did not hit the protected branch gate: %v\n%s", err, output)
	}
	return squash, func() {
		t.Helper()
		if err := os.WriteFile(permit, []byte(base+" "+squash+" refs/heads/main\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		git.Run(dir, "git", "push", dir, ref)
		composedCapture(t, f.name+"-protected-branch-operation.json", map[string]any{
			"ref": "refs/heads/main", "unapproved_refused": true, "before": base, "after": f.gitHome.Head(t, "main"),
		})
	}
}

func (f *composedOutside) holdNativeReviewTake(path string) (<-chan report.TaskTake, string, func()) {
	takes := make(chan report.TaskTake, 1)
	resume := make(chan struct{})
	requestID := uuid.NewString()
	f.proxy.mu.Lock()
	intercept := f.proxy.intercept
	f.proxy.intercept = func(w http.ResponseWriter, r *http.Request, upstream http.Handler) bool {
		if r.Method != http.MethodPost || r.URL.EscapedPath() != path {
			return intercept(w, r, upstream)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read the review take request", http.StatusBadGateway)
			return true
		}
		_ = r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(body))
		var take report.TaskTake
		if err := json.Unmarshal(body, &take); err != nil {
			http.Error(w, "decode the review take request", http.StatusBadGateway)
			return true
		}
		if take.RequestID == requestID {
			return false
		}
		select {
		case takes <- take:
		default:
		}
		select {
		case <-resume:
			return false
		case <-r.Context().Done():
			return true
		}
	}
	f.proxy.mu.Unlock()
	return takes, requestID, sync.OnceFunc(func() { close(resume) })
}

func (f *composedOutside) abandonNativeReviewGrant(issue, path, task string, take report.TaskTake) string {
	t := f.t
	t.Helper()
	var grant report.TaskGrant
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to grant the first review take", func() bool {
		answer := f.callWith(f.clients[f.home], "review-first-take", http.MethodPost, path+"/take", take, http.StatusOK, http.StatusConflict)
		var reply struct {
			report.TaskGrant
			Code string `json:"code"`
		}
		if err := json.Unmarshal(answer, &reply); err != nil {
			t.Fatalf("decode the first review take at readiness %d: %s (%v)", take.ReadinessRevision, answer, err)
		}
		if reply.Code == "RUN_REPORT_CONFLICT" {
			composedCapture(t, fmt.Sprintf("%s-review-first-stale-take-%d.json", f.name, take.ReadinessRevision), take)
			var snapshot dispatch.WorkflowSnapshot
			fresh := f.call("review-first-fresh-workflow", http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
			if err := json.Unmarshal(fresh, &snapshot); err != nil || snapshot.Issue != issue {
				t.Fatalf("read the workflow after the stale review take: %s (%v)", fresh, err)
			}
			index := slices.IndexFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == task })
			if index < 0 {
				t.Fatalf("workflow after the stale review take has no slot for %s", task)
			}
			slot := snapshot.Tasks[index]
			sameInputs := slices.EqualFunc(slot.DependencyInputs, take.DependencyInputs,
				func(got dispatch.WorkflowDependencyInput, want report.TaskDependencyResult) bool {
					return report.TaskDependencyResult(got) == want
				})
			if !slot.Ready || slot.Attempt != "" || slot.ReadinessRevision <= take.ReadinessRevision || !sameInputs {
				t.Fatalf("review take refused at readiness %d without a newer ready slot for the same inputs: %+v", take.ReadinessRevision, slot)
			}
			take.ReadinessRevision = slot.ReadinessRevision
			return false
		}
		grant = reply.TaskGrant
		if grant.Task != task || grant.TeamRun != take.TeamRun || grant.Attempt == "" {
			t.Fatalf("Dispatch did not grant the first review take: %s", answer)
		}
		return true
	})
	held := f.workflow("review-first-held", issue)
	first := composedReviewAttemptAt(t, held, grant.Attempt)
	if held.slot(t, "review").Attempt != grant.Attempt || !first.Current || len(first.Launches) != 0 || first.Report != nil {
		t.Fatalf("the first review grant did not persist without a confirmed launch: %+v", first)
	}
	var closed report.TaskRelease
	answer := f.call("review-first-close", http.MethodPost, path+"/release/close",
		report.TaskCloseInput{TeamRun: grant.TeamRun, Attempt: grant.Attempt}, http.StatusOK)
	if err := json.Unmarshal(answer, &closed); err != nil || closed.Task != task || closed.ReleaseID == "" ||
		closed.ClosedAt == nil || closed.Launches == nil || len(closed.Launches) != 0 {
		t.Fatalf("Dispatch did not close the first review grant with an empty launch census: %s (%v)", answer, err)
	}
	f.call("review-first-open", http.MethodPost, path+"/release/open",
		report.TaskOpenInput{TeamRun: grant.TeamRun, ReleaseID: closed.ReleaseID, Ended: []report.LaunchEnd{}}, http.StatusOK)
	opened := f.workflow("review-first-released", issue)
	slot := opened.slot(t, "review")
	first = composedReviewAttemptAt(t, opened, grant.Attempt)
	if slot.Attempt != "" || !slot.Ready || slot.ReadinessRevision <= take.ReadinessRevision ||
		first.Current || len(first.Launches) != 0 || first.Report != nil {
		t.Fatalf("Dispatch did not reopen the review while retaining the unlaunched grant: slot %+v, first %+v", slot, first)
	}
	return grant.Attempt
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
	mu            sync.Mutex
	resent        []nativeAttestationExchange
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
	var write report.AttestationWrite
	if json.Unmarshal(body, &write) != nil || write.Verdict == nil || *write.Verdict != "pass" || !strings.Contains(r.URL.Path, "/a/review/") {
		return false
	}
	restarted := p.restarted.Load()
	if !restarted && p.beforeRestart.Add(1) != 1 {
		p.mu.Lock()
		p.resent = append(p.resent, nativeAttestationExchange{Path: r.URL.EscapedPath(), Key: r.Header.Get(dispatch.IdempotencyKeyHeader), Body: body})
		p.mu.Unlock()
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

func (p *nativeAttestationRelay) first(f *composedOutside) nativeAttestationExchange {
	t := f.t
	t.Helper()
	first := testwait.ReceiveWithin(t, 12*time.Second, "the original named attestation reply", "Dispatch must commit before its reply is lost", p.committed)
	composedCapture(t, f.name+"-first-attestation-exchange.json", first)
	if first.Status/100 != 2 || first.Key == "" || first.Echo != first.Key || first.Replayed != "" {
		t.Fatalf("the first write did not receive a committed keyed reply: %+v", first)
	}
	return first
}

func (p *nativeAttestationRelay) restart(f *composedOutside, receipt report.Receipt, first nativeAttestationExchange) {
	t := f.t
	t.Helper()
	issue := receipt.Issue
	const retakenReviewOrdinal = 2
	before, firstRow, stored, wantPath := f.readNativePullAttestation(receipt)
	var write report.AttestationWrite
	var committed livePullAttestation
	if err := json.Unmarshal(first.Body, &write); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(first.Reply, &committed); err != nil {
		t.Fatal(err)
	}
	wantWrite := report.AttestationWrite{
		TaskBlockID: stored.TaskBlockID, AttesterBlockID: stored.AttesterBlockID,
		Step: &stored.Step, Entry: &stored.Entry, Attempt: new(int64(retakenReviewOrdinal)),
		SourceHead: &stored.SourceHead, ReadHead: &stored.ReadHead, Verdict: &stored.Verdict, Report: &stored.Report,
	}
	if first.Path != wantPath || !reflect.DeepEqual(write, wantWrite) || !committed.matches(stored) {
		t.Fatalf("the committed request and reply did not describe the stored attestation %s: %+v, %+v", wantPath, write, committed)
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
	if queued.PullRequest == nil || queued.PullRequest.Repo != *stored.Repo || queued.PullRequest.Number != *stored.Number ||
		queued.Generation != uint64(stored.Generation) || queued.Task != stored.Task || queued.Attester != stored.Attester ||
		queued.Place != stored.Place || queued.Step != stored.Step || queued.Report != stored.Report || queued.RequestKey != first.Key ||
		queued.Verdict != stored.Verdict || queued.SourceHead != stored.SourceHead || queued.ReadHead != stored.ReadHead ||
		queued.Attempt != retakenReviewOrdinal || queued.Entry != stored.Entry ||
		queued.TaskBlockID != stored.TaskBlockID || queued.AttesterBlockID != stored.AttesterBlockID {
		t.Fatalf("the pending write did not describe the committed decision: %s", pending)
	}

	f.home.d.stop()
	writesBeforeRestart := p.beforeRestart.Load()
	p.mu.Lock()
	resent := slices.Clone(p.resent)
	p.mu.Unlock()
	for _, again := range resent {
		if again.Path != first.Path || again.Key != first.Key || !bytes.Equal(again.Body, first.Body) {
			t.Fatalf("before restart the daemon sent another attestation request %+v, want only the first keyed write %s sent again", again, first.Key)
		}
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
	var pendingAfterReply int
	testwait.Eventually(t, "the recovered named write to leave the outbox after its reply", func() bool {
		err := f.home.pool.QueryRow(t.Context(), `select count(*) from outbox
			where issue = $1 and kind = $2 and payload->>'request_key' = $3`,
			issue, string(record.OutboxKindAttestationRecord), first.Key).Scan(&pendingAfterReply)
		if err != nil {
			t.Fatal(err)
		}
		return pendingAfterReply == 0
	})
	composedCapture(t, f.name+"-outbox-settlement.json", map[string]any{
		"issue": issue, "key": first.Key, "writes_before_restart": writesBeforeRestart, "pending_after_reply": pendingAfterReply,
	})
	after, retriedRow, _, _ := f.readNativePullAttestation(receipt)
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
	if row.Repo == nil || row.Number == nil || want.Repo == nil || want.Number == nil ||
		*row.Repo != *want.Repo || *row.Number != *want.Number {
		return false
	}
	row.Repo, row.Number = want.Repo, want.Number
	return row == want
}

func (f *composedOutside) requireNativeAttestationClosed(issue string) {
	f.t.Helper()
	if status := f.home.issue(issue).Status; status != "done" {
		f.t.Fatalf("the reviewed issue is %q, want done", status)
	}
}

func (f *composedOutside) readNativePullAttestation(receipt report.Receipt) ([]byte, json.RawMessage, livePullAttestation, string) {
	t := f.t
	t.Helper()
	issue := receipt.Issue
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
	if review.ID != receipt.Run || review.Report == nil || review.Report.ID != receipt.ID || review.Step == nil ||
		review.Step.ID != receipt.Run || review.Step.Session != receipt.Session || len(attested) != 1 {
		t.Fatalf("fixture does not expose the report-bound step and single attested input for receipt %s: %+v", receipt.ID, review)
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
			if row.Task == input.Task && row.Attester == review.Task {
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
		Entry:       review.CheckSerial,
		TaskBlockID: input.Definition.BlockID, AttesterBlockID: review.Definition.BlockID,
	}
	if !matched.matches(want) || review.Step.Attempt != 1 {
		t.Errorf("receipt %s (handoff %s), pull %s#%d: visible Step.Attempt=%d (want 1), stored attestation Attempt=%d. Stored row %s, expected %+v",
			review.Report.ID, review.Report.HandoffID, placement.Repository, placement.PullRequest, review.Step.Attempt, matched.Attempt, matches[0], want)
	}
	wantPath := fmt.Sprintf("/api/v2/issues/%s/pull-request-attestations/%d/%s/%s/%d/%s/%d",
		issue, want.Generation, want.Task, want.Attester, want.Place, *want.Repo, *want.Number)
	composedCapture(t, f.name+"-expected-attestation-path.json", wantPath)
	return answer, matches[0], matched, wantPath
}
