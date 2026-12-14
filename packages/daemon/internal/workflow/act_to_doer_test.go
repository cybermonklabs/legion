package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestEachActGoesToItsDoer(t *testing.T) {
	t.Parallel()
	t.Run("missing pull request", func(t *testing.T) {
		pool := migratedPool(t)
		seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "handoff"})
		fact := intake.PullRequestMissing{Issue: "LEGION-208", Repo: "acme/widgets", Branch: "legion/LEGION-208", HandoffCommit: "handoff"}
		if _, err := intake.ApplyFact(context.Background(), pool, "github", "missing", fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatal(err)
		}
		var role, body, wakePhase string
		var generation int
		if err := pool.QueryRow(t.Context(), `select payload->>'role', payload->>'body', payload->'wake'->>'phase', (payload->'wake'->>'generation')::int from outbox where kind = 'role_message' and issue = 'LEGION-208'`).Scan(&role, &body, &wakePhase, &generation); err != nil {
			t.Fatal(err)
		}
		if role != "legion-legion-legion-208-implementer" || wakePhase != "implementing" || generation != 1 {
			t.Fatalf("role %q wake %s/%d", role, wakePhase, generation)
		}
		for _, want := range []string{"acme/widgets", "legion/LEGION-208", "handoff"} {
			if !strings.Contains(body, want) { t.Errorf("message %q lacks %q", body, want) }
		}
		oldReason := "LEGION-208's implementer completed at handoff, and GitHub shows no open pull request on acme/widgets legion/LEGION-208, so LEGION-208 stays in implementing. Tell its implementer (envoy_publish to `notifications.role.legion-legion-legion-208-implementer`) to open the pull request from legion/LEGION-208; the daemon records it and moves LEGION-208 to the next step of its task once it is open at handoff. When the work should not go on, decide LEGION-208's phase as for a pull request closed without merging."
		if len(body) >= len(oldReason) { t.Fatalf("message is %d bytes; old notice reason was %d", len(body), len(oldReason)) }
		for _, kind := range noticeKinds(t, pool, "LEGION-208") {
			if kind == "pull-request-missing" { t.Fatal("architect received pull-request-missing") }
		}
	})
	t.Run("open pull request at another head", func(t *testing.T) {
		pool := migratedPool(t)
		seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "handoff"})
		applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil), intake.PullRequestOpened{Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: "different"})
		var body, role string
		if err := pool.QueryRow(t.Context(), `select payload->>'body', payload->>'role' from outbox where kind = 'role_message' and payload ? 'wake'`).Scan(&body, &role); err != nil { t.Fatal(err) }
		if role != "legion-legion-legion-208-implementer" { t.Fatalf("role = %q", role) }
		for _, word := range []string{"acme/widgets", "legion/LEGION-208", "handoff", "different", "empty commit"} {
			if !strings.Contains(body, word) { t.Errorf("message %q lacks %q", body, word) }
		}
		oldReason := "LEGION-208's implementer completed at handoff, and its pull request #42 on acme/widgets legion/LEGION-208 is open at different as the daemon records it, so LEGION-208 stays in implementing: the daemon moves it on only on a pull request at the commit the completion reports. Tell its implementer (envoy_publish to `notifications.role.legion-legion-legion-208-implementer`): if different holds handoff, to stand on it (`jj -R \"$LEGION_WORKSPACE\" git fetch`, then `jj -R \"$LEGION_WORKSPACE\" new legion/LEGION-208@origin`), write its handoff record with `head` set to different and complete again; if handoff is newer, GitHub did not move the pull request onto the push, so to carry it with an empty commit of its own (`jj -R \"$LEGION_WORKSPACE\" new --no-edit --insert-after @- -m 'LEGION-208: carry the pull request to the pushed commit'`), push it, and complete at that new `@-` with a handoff record that names it. The daemon moves LEGION-208 to the next step of its task once the pull request's head is the commit its completion reports. When the work should not go on, decide LEGION-208's phase as for a pull request closed without merging."
		if len(body) >= len(oldReason) { t.Fatalf("message is %d bytes; old notice reason was %d", len(body), len(oldReason)) }
		if got := noticeKinds(t, pool, "LEGION-208"); len(got) != 0 { t.Fatalf("architect notices = %v", got) }
	})
	for _, tc := range []struct { at phase.Phase; status string; roles []claim.Role }{
		{phase.Testing, "testing", []claim.Role{claim.RoleTester, claim.RoleImplementer}},
		{phase.Reviewing, "needs_review", []claim.Role{claim.RoleReviewer, claim.RoleImplementer}},
		{phase.Accepting, "needs_review", []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
	} {
		t.Run("settlement in "+string(tc.at), func(t *testing.T) {
			pool := migratedPool(t)
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion", DefaultBranch: "main", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: tc.at, Generation: 1, Status: tc.status, Rank: "U"})
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
			if role := phase.RoleFor(tc.at); role != "" && role != claim.RoleImplementer {
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: claim.Token(string(role) + "-claim")})
			}
			applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))
			got := roleMessagesOf(t, pool, "LEGION-208")
			if len(got) != len(tc.roles) { t.Fatalf("settlement messages = %+v", got) }
			for i, role := range tc.roles {
				if got[i].Role != roleToken(t, role) { t.Errorf("message %d addressed to %q, want %q", i, got[i].Role, roleToken(t, role)) }
			}
		})
	}
	t.Run("undecided review is asked once before escalation", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		fact := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}
		if result := apply("first", fact); result.Refusal != nil { t.Fatalf("first completion: %+v", result.Refusal) }
		var asked int
		if err := pool.QueryRow(t.Context(), `select (decision->'stuckAsked'->>'told')::int from phases where issue = 'LEGION-208' and role = 'reviewer'`).Scan(&asked); err != nil { t.Fatal(err) }
		if asked != 1 { t.Fatalf("asked = %d, want 1", asked) }
		if notices := reviewStuckNotices(t, pool); len(notices) != 0 { t.Fatalf("architect notices after first completion: %+v", notices) }
		messages := reviewAskMessages(t, pool)
		if len(messages) != 1 { t.Fatalf("waking messages = %+v, want one", messages) }
		pr := recordedPR(t, pool, "LEGION-208")
		oldReason := undecidedReason(phaseRowOf(t, pool, claim.RoleReviewer), pr)
		if len(messages[0].Body) >= len(oldReason) { t.Fatalf("message is %d bytes; old notice reason was %d", len(messages[0].Body), len(oldReason)) }
		comment := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "commented", CommitID: headOne,
			Author: testReviewApp, Body: commentBody("no decision"), SubmittedAt: time.Date(2026, 9, 23, 0, 0, 30, 0, time.UTC)}
		if result := apply("comment", comment); result.Refusal != nil { t.Fatalf("comment: %+v", result.Refusal) }
		if notices := reviewStuckNotices(t, pool); len(notices) != 0 { t.Fatalf("comment escalated: %+v", notices) }
		fact.HandoffRecord = "review-2"
		if result := apply("second", fact); result.Refusal != nil { t.Fatalf("second completion: %+v", result.Refusal) }
		if notices := reviewStuckNotices(t, pool); len(notices) != 1 || notices[0].Topic != "" { t.Fatalf("second completion notices = %+v", notices) }
		if err := pool.QueryRow(t.Context(), `select (decision->'stuckAsked'->>'told')::int from phases where issue = 'LEGION-208' and role = 'reviewer'`).Scan(&asked); err != nil || asked != 2 {
			t.Fatalf("second completion mark = %d, %v; want told 2", asked, err)
		}
		fact.HandoffRecord = "review-3"
		if result := apply("third", fact); result.Refusal != nil { t.Fatalf("third completion: %+v", result.Refusal) }
		if notices := reviewStuckNotices(t, pool); len(notices) != 1 { t.Fatalf("third completion notices = %+v, want one", notices) }
	})
	t.Run("review escalation is once per head", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		first := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
			Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}
		if result := apply("complete", first); result.Refusal != nil { t.Fatalf("completion: %+v", result.Refusal) }
		if result := apply("new-head", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
			Branch: "legion/LEGION-208", HeadSHA: headTwo}); result.Refusal != nil { t.Fatalf("new head: %+v", result.Refusal) }
		messages := reviewAskMessages(t, pool)
		if len(messages) != 2 || !strings.Contains(messages[0].Body, headOne) || !strings.Contains(messages[1].Body, headTwo) {
			t.Fatalf("reviewer messages = %+v, want one for each head", messages)
		}
		var head string
		var asked int
		if err := pool.QueryRow(t.Context(), `select decision->'stuckAsked'->>'head', (decision->'stuckAsked'->>'told')::int from phases where issue = 'LEGION-208' and role = 'reviewer'`).Scan(&head, &asked); err != nil || head != headTwo || asked != 1 {
			t.Fatalf("new-head mark = %s/%d, %v; want %s/1", head, asked, err, headTwo)
		}
	})
	t.Run("retry marks without sending", func(t *testing.T) {
		pool := migratedPool(t)
		seedReviewOf(t, pool, headOne, "green")
		row := phaseRowOf(t, pool, claim.RoleReviewer)
		row.HandoffRecord, row.HandoffVersion, row.Summary = "review-1", 1, "reviewed"
		seedPhase(t, pool, row)
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		for _, step := range []struct { id string; fact intake.Fact }{
			{"failed", intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleReviewer}},
			{"retry", intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision}},
		} {
			if result := apply(step.id, step.fact); result.Refusal != nil { t.Fatalf("%s: %+v", step.id, result.Refusal) }
		}
		var asked int
		if err := pool.QueryRow(t.Context(), `select (decision->'stuckAsked'->>'told')::int from phases where issue = 'LEGION-208' and role = 'reviewer'`).Scan(&asked); err != nil || asked != 1 {
			t.Fatalf("retry mark = %d, %v; want 1", asked, err)
		}
		if got := reviewAskMessages(t, pool); len(got) != 0 { t.Fatalf("retry sent reviewer messages: %+v", got) }
	})
	t.Run("child architect failure reaches its phase worker", func(t *testing.T) {
		const root, child, project = "LEGION-208", "LEGION-209", "LONGPROJECTTOKEN"
		pool := migratedPool(t)
		seedIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Tree: root, Project: project, Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
		seedIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Tree: root, Parent: new(root), Project: project, Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"})
		worker, err := claim.NewToken("longprojecttoken", child, claim.RoleTester)
		if err != nil { t.Fatal(err) }
		owner, err := claim.NewToken("longprojecttoken", root, claim.RoleArchitect)
		if err != nil { t.Fatal(err) }
		seedPhase(t, pool, record.PhaseRow{Issue: child, Role: claim.RoleTester, Claim: worker})
		if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values ($1, 'longprojecttoken', $2, $3, 'tester', 1, 'ses', '', 'working', 0, 0, 0, 0)`, string(worker), root, child); err != nil { t.Fatal(err) }
		applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil), intake.ClaimFailed{Issue: child, Role: claim.RoleArchitect})
		var role, body string
		if err := pool.QueryRow(t.Context(), `select payload->>'role', payload->>'body' from outbox where issue = $1 and kind = 'role_message' and payload ? 'wake'`, child).Scan(&role, &body); err != nil { t.Fatal(err) }
		if role != string(worker) || !strings.Contains(body, string(owner)) { t.Fatalf("message to %q says %q; want worker %s and owner %s", role, body, worker, owner) }
		var reason string
		if err := pool.QueryRow(t.Context(), `select payload->>'reason' from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'`, child).Scan(&reason); err != nil { t.Fatal(err) }
		if len(body) >= len(reason) { t.Fatalf("message %d bytes is not shorter than notice reason %d bytes", len(body), len(reason)) }
	})
}
// reviewAskMessages reads the waking requests for a reviewer to decide a round.
func reviewAskMessages(t *testing.T, pool *pgxpool.Pool) []record.RoleMessage {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload->>'role', payload->>'body' from outbox
		where issue = 'LEGION-208' and kind = 'role_message' and payload->'wake'->>'phase' = 'reviewing' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var messages []record.RoleMessage
	for rows.Next() {
		var message record.RoleMessage
		if err := rows.Scan(&message.Role, &message.Body); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return messages
}
