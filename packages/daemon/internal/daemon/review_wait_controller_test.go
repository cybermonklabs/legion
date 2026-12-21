package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAReviewWaitingOnGitHubStartsNobodyAndTellsNobody(t *testing.T) {
	t.Parallel()
	clock := &heldClock{at: time.Now().UTC().Truncate(time.Millisecond)}
	var clean atomic.Bool
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, func(r *ownerStepsRig) {
		github := reviewWaitGitHub(t, r.github, r.number, &clean)
		r.clock = clock
		const controllerSession = "ses_review_wait_controller"
		registerProjectControllerAs(t, r.cfg.PostgresDSN, r.project, controllerSession)
		r.notices.holds(string(claim.ControllerToken(r.project)), controllerSession)
		r.tune = func(o *overrides) {
			o.githubAPI = github
			o.outboxSweep = 100 * time.Millisecond
		}
	})
	architect := r.worker(claim.RoleArchitect)
	r.notices.holds(string(architect.token), architect.session)
	r.givePlan("implementer", "reviewer")
	r.openGate(phase.Implementing)
	implementer := r.worker(claim.RoleImplementer)
	r.notices.holds(string(implementer.token), implementer.session)
	r.notices.refuseUnheldRoles()
	r.runStep("implementer", answerPass, phase.Reviewing)
	reviewer := r.worker(claim.RoleReviewer)
	r.notices.holds(string(reviewer.token), reviewer.session)
	reviewer.take()

	pool := r.st.Pool()
	pull := func() *record.PullRequest {
		t.Helper()
		pr := linkedRow(t, pool, liveRepo, r.number)
		if pr == nil || pr.Issue != r.key {
			t.Fatalf("read %s's pull request #%d: %+v", r.key, r.number, pr)
		}
		return pr
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "GitHub's blocked answer and running check to reach the record", func() bool {
		pr := pull()
		return pr.MergeState == record.MergeStateBlocked && pr.HeadChecks == record.HeadChecksRunning
	})
	// At 2h the planted round can reach its alert point. That row uses the deployment
	// alert route, not Envoy, despite its controller_notice kind.
	const deliveries = `(kind in ('notice', 'role_message', 'agent_message', 'phase_ended', 'hook_prompt', 'cap_prompt')
		or (kind = 'controller_notice' and payload->>'kind' <> 'core-obligation-alert')
		or (kind = 'supervise' and payload->>'op' = 'start'))`
	makeImmediateRowsDue := func() {
		t.Helper()
		// Workflow stamps immediate effects on the moved clock, but only core points are
		// claimed on that clock. Keep points, later deadlines, retries and leases as written.
		if _, err := pool.Exec(t.Context(), `update outbox set next_at = now()
			where issue = $1 and next_at = $2 and next_at > now() and attempts = 0 and lease_token = ''
				and (`+deliveries+` or kind = 'dispatch_status')`, r.key, clock.Now()); err != nil {
			t.Fatalf("make %s's immediate outbox effects due on the delivery clock: %v", r.key, err)
		}
	}
	settle := func() {
		t.Helper()
		// A point's notice is committed before the point row is finished. Read both in one
		// snapshot so a due point that just turned into a notice cannot look like silence.
		var pending []string
		if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
			makeImmediateRowsDue()
			rows, err := pool.Query(t.Context(), `select format('%s %s %s due %s (attempts=%s, last error=%s)',
				id, kind, coalesce(payload->>'kind', payload->>'op', ''), next_at, attempts, last_error)
				from outbox where issue = $1 and (
					(kind = 'core_point' and next_at <= $2)
					or (`+deliveries+` and (next_at <= now() or next_at = $2 or attempts > 0 or lease_token <> ''))
				) order by id`, r.key, clock.Now())
			if err != nil {
				t.Fatalf("read %s's pending points and deliveries: %v", r.key, err)
			}
			pending, err = pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("collect %s's pending points and deliveries: %v", r.key, err)
			}
			return len(pending) == 0
		}) {
			t.Fatalf("%s's points and deliveries did not drain at %s: %v", r.key, clock.Now(), pending)
		}
	}
	settle()
	architectTopic := notify.RoleTopicPrefix + string(architect.token)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Envoy to accept the implementer's phase-finished notice for the live architect", func() bool {
		for _, message := range r.notices.acceptedOn(architectTopic) {
			if message.Message != "phase-finished on "+r.key {
				continue
			}
			var notice record.Notice
			if err := json.Unmarshal([]byte(message.Payload), &notice); err != nil {
				t.Fatalf("decode the architect's phase-finished notice: %v", err)
			}
			if notice.Role == claim.RoleImplementer && notice.Phase == phase.Implementing {
				return true
			}
		}
		return false
	})
	r.notices.mu.Lock()
	messageMark := len(r.notices.accepted)
	r.notices.mu.Unlock()
	messages := func() []listenerPublish {
		r.notices.mu.Lock()
		defer r.notices.mu.Unlock()
		var addressed []listenerPublish
		for _, message := range r.notices.accepted[messageMark:] {
			role, addressedToRole := strings.CutPrefix(message.Topic, notify.RoleTopicPrefix)
			if !addressedToRole {
				continue
			}
			claimIssue, _ := claim.Token(role).IssueKey()
			_, noticeIssue, _ := parseNoticeSummary(message.Message)
			if claimIssue == r.key || noticeIssue == r.key {
				addressed = append(addressed, message)
			}
		}
		messageMark = len(r.notices.accepted)
		return addressed
	}
	runningSessions := func() map[string]bool {
		sessions := map[string]bool{}
		for _, c := range r.d.claims() {
			if c.Issue == r.key && c.Locator != nil && !c.ProcessGone && c.Session != "" {
				sessions[fmt.Sprintf("%s/%d/%s", c.Token, c.Generation, c.Session)] = true
			}
		}
		return sessions
	}
	sessionsBefore := runningSessions()
	launchMark := len(r.rt.Calls())
	passed := clock.Now()
	r.approve(reviewer, r.number)
	r.finish(reviewer, "review", api.HandoffCompleteRequest{Summary: "The reviewed head passes.", Commit: stepRecordsHead}, phase.Reviewing)
	row := r.phaseOf(claim.RoleReviewer)
	if row.StepTask != "a" || row.HandoffCommit != stepRecordsHead || row.Decision == nil || row.Decision.State != "approved" ||
		row.Decision.Head != stepRecordsHead || row.Decision.Person || row.Decision.DeferredStuck != nil {
		t.Fatalf("task a's reviewer did not pass %s in the ordinary GitHub wait: task=%q commit=%q decision=%+v", stepRecordsHead, row.StepTask, row.HandoffCommit, row.Decision)
	}

	for _, elapsed := range []time.Duration{29 * time.Minute, 30 * time.Minute, 31 * time.Minute, 2 * time.Hour} {
		clock.advance(passed.Add(elapsed).Sub(clock.Now()))
		settle()
		if elapsed == 30*time.Minute {
			// Let the restored R7 work point run at its deadline, before the 31-minute read.
			continue
		}
		for _, message := range messages() {
			t.Errorf("%s after the pass: Envoy accepted an addressed message while task a waited for GitHub: topic=%q message=%q payload=%s", elapsed, message.Topic, message.Message, message.Payload)
		}
		for _, call := range r.rt.Calls()[launchMark:] {
			if call.Method == "Spawn" || call.Method == "Resume" {
				t.Errorf("%s after the pass: daemon called %s for %s while task a waited for GitHub", elapsed, call.Method, call.Spec.Claim)
			}
		}
		for session := range runningSessions() {
			if !sessionsBefore[session] {
				t.Errorf("%s after the pass: new running session %s while task a waited for GitHub", elapsed, session)
			}
		}
		rows, err := pool.Query(t.Context(), `select kind || ' ' || subject from core_live_obligations where project = $1 and issue = $2 order by kind, subject`, r.cfg.Project, r.key)
		if err != nil {
			t.Fatalf("read %s's live obligations: %v", r.key, err)
		}
		obligations, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("collect %s's live obligations: %v", r.key, err)
		}
		if len(obligations) != 0 {
			t.Errorf("%s after the pass: live obligations while task a waited for GitHub: %v", elapsed, obligations)
		}
		pr := pull()
		if issue := r.d.state().Issues[r.key]; issue.Phase != phase.Reviewing || pr.State != record.PullRequestOpen ||
			pr.HeadSHA != stepRecordsHead || pr.MergeState != record.MergeStateBlocked || pr.HeadChecks != record.HeadChecksRunning {
			t.Fatalf("%s after the pass: phase=%s, pull request head=%s state=%s checks=%s; want reviewing at the same blocked head with a running check",
				elapsed, issue.Phase, pr.HeadSHA, pr.MergeState, pr.HeadChecks)
		}
	}

	clean.Store(true)
	emptyChecks := map[string]any{"count": 0, "checks": []string{}}
	payload, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": liveRepo, "number": strconv.Itoa(r.number), "sha": stepRecordsHead,
		"generation": 0, "snapshot": "ci-ok-finished", "settled_at": clock.Now().UnixMilli(),
		"check_runs": []map[string]any{{"name": "ci-ok", "id": 1}},
		"passed":     map[string]any{"count": 1, "checks": []string{"ci-ok"}},
		"failed":     emptyChecks, "cancelled": emptyChecks, "skipped": emptyChecks, "running": emptyChecks, "queued": emptyChecks,
	})
	if err != nil {
		t.Fatal(err)
	}
	subject := fmt.Sprintf("%s.pr.%d.checks", r.githubSubjectPrefix(), r.number)
	r.waitProcessed(r.publish(subject, "github", "ci-ok-finished", string(payload)))
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the clean head to finish its ancestry read and reach merging", func() bool {
		// The clean answer can finish the review before the merge's ancestry read. That read
		// is an immediate effect too, but lives on the wall-clock task-branch lane.
		if _, err := pool.Exec(t.Context(), `update outbox set next_at = now()
			where issue = $1 and next_at = $2 and next_at > now() and attempts = 0 and lease_token = ''
				and kind = 'task_branch' and payload->>'task' = 'a' and payload->>'readAttestations' = 'true'`,
			r.key, clock.Now()); err != nil {
			t.Fatalf("make %s's immediate ancestry read due on the delivery clock: %v", r.key, err)
		}
		return r.d.state().Issues[r.key].Phase == phase.Merging
	})
	if pr := pull(); pr.MergeState != record.MergeStateClean || pr.HeadSHA != stepRecordsHead {
		t.Fatalf("the round ended with %s at %s, want GitHub's clean answer for the head already passed", pr.MergeState, pr.HeadSHA)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the merger to launch for the clean head", func() bool {
		makeImmediateRowsDue()
		return len(r.launchesOfRole(claim.RoleMerger)) != 0
	})
	merger := r.worker(claim.RoleMerger)
	r.notices.holds(string(merger.token), merger.session)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the merger to receive its task for the clean head", func() bool {
		makeImmediateRowsDue()
		return len(merger.prompts) != 0
	})
	merger.take()
	r.merge()
	if pr := pull(); pr.Number != r.number || pr.State != record.PullRequestMerged || pr.HeadSHA != stepRecordsHead || pr.MergeSHA != "merge-"+stepRecordsHead || pr.Base != "main" {
		t.Fatalf("after the merger's task, pull request = %+v; want #%d at %s merged into main", pr, r.number, stepRecordsHead)
	}
}

// The walk's GitHub has no blocked answer. Extend its reads of this pull request only;
// reviews, branch lookups and the merge still use that fixture's pull request.
func reviewWaitGitHub(t *testing.T, github *stepRecordsGitHub, number int, clean *atomic.Bool) string {
	t.Helper()
	target, err := url.Parse(github.url)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	pullPath := "/repos/" + liveRepo + "/pulls/" + strconv.Itoa(number)
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		blocked := !clean.Load()
		switch {
		case req.Method == http.MethodGet && req.URL.Path == pullPath && blocked:
			if answer, ok := github.pullRequest(number); ok {
				var pull map[string]any
				if err := json.Unmarshal([]byte(answer), &pull); err != nil {
					t.Errorf("decode the fake pull request: %v", err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				pull["mergeable_state"] = "blocked"
				pull["requested_reviewers"], pull["requested_teams"] = []string{}, []string{}
				if err := json.NewEncoder(w).Encode(pull); err != nil {
					t.Errorf("send the fake pull request: %v", err)
				}
				return
			}
		case req.Method == http.MethodPost && req.URL.Path == "/graphql":
			var query batchRequest
			if err := json.NewDecoder(req.Body).Decode(&query); err != nil {
				t.Errorf("decode GitHub's GraphQL request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var asked []int
			for _, match := range askedAlias.FindAllStringSubmatch(query.Query, -1) {
				n, _ := strconv.Atoi(match[2])
				asked = append(asked, n)
			}
			if len(asked) == 0 {
				_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
				return
			}
			var nodes []map[string]any
			github.mu.Lock()
			if pr := github.find(number); pr != nil && !pr.merged && !pr.closed {
				state, rollup := "CLEAN", "SUCCESS"
				if blocked {
					state, rollup = "BLOCKED", "PENDING"
				}
				node := batchNode(number, stepRecordsHead, "MERGEABLE", state)
				node["headRefName"], node["baseRefOid"] = pr.branch, stepRecordsBase
				// This query asks for counts only. The sole run in the rollup is ci-ok.
				node["commits"] = rollupOf(stepRecordsHead, rollup)
				nodes = append(nodes, node)
			}
			github.mu.Unlock()
			_, _ = io.WriteString(w, batchAnswer(t, asked, nodes...))
			return
		}
		forward.ServeHTTP(w, req)
	}})
}
