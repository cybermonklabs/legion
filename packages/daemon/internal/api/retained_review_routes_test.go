package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func reviewFooter(session, head string, entry int64) string {
	return fmt.Sprintf(`<!-- legion: {"session":%q,"phase":"review","head":%q,"entry":"%d"} -->`, session, head, entry)
}

func TestAnOpenReviewerCompletesItsAssignedPullAcrossUpgrade(t *testing.T) {
	const issue, repo = "LEGION-208", "acme/widgets"
	const ownHead, assignedHead = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	wantBody := "Reviewed the assigned pull.\n\n" + reviewFooter("ses_reviewer_"+issue, assignedHead, 1)
	var posted atomic.Int64
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/acme/widgets/pulls/77":
			fmt.Fprintf(w, `{"number":77,"state":"open","head":{"sha":%q,"repo":{"full_name":%q}},"base":{"repo":{"full_name":%q}}}`, assignedHead, repo, repo)
		case "GET /repos/acme/widgets/pulls/77/reviews":
			io.WriteString(w, `[]`)
		case "POST /repos/acme/widgets/pulls/77/reviews":
			var body struct {
				Head  string `json:"commit_id"`
				Event string `json:"event"`
				Body  string `json:"body"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Head != assignedHead || body.Event != "COMMENT" || body.Body != wantBody {
				t.Errorf("GitHub review request = %+v, %v, want a comment at the assigned head %s with body %q", body, err, assignedHead, wantBody)
			}
			posted.Add(1)
			fmt.Fprintf(w, `{"id":4201,"user":{"login":"legion-reviewer[bot]"},"body":%q,"state":"COMMENTED","commit_id":%q,"submitted_at":"2026-12-25T00:00:00Z"}`, body.Body, body.Head)
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}})
	var serverOpts Options
	h, _, _ := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
		opts.Tokens, opts.GitHubAPI = tokenSource{}, github
		serverOpts = *opts
	})
	seedTree(t, h, issue)
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	reviewer := untaskedClaim(t, h, issue, claim.RoleReviewer)
	reviewer.worksTask(t, supervise.RequestDeliver{ID: "outbox:review-1", Task: "Review the assigned pull.", Generation: 1,
		Phase: phase.Reviewing, Entry: 1, Role: claim.RoleReviewer, PlanTask: "default"})
	ctx, pool := t.Context(), h.store.Pool()
	const cut = 20261228153512
	wayBack, err := migrations.WaysBackAbove(cut - 1)
	if err != nil {
		t.Fatal(err)
	}
	compatBack, err := migrations.WayBack(20270102054225)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, compatBack); err != nil {
		t.Fatalf("restore the earlier schema version: %v", err)
	}
	var rollback string
	for _, entry := range wayBack {
		if entry.Version == cut {
			rollback = entry.Block
		}
	}
	if rollback == "" {
		t.Fatal("missing rollback for the GitHub read migration")
	}
	if _, err := pool.Exec(ctx, rollback); err != nil {
		t.Fatalf("prepare predecessor schema: %v", err)
	}
	if err := store.TransactScoped(ctx, pool, "seed an open reviewer", treelock.ForIssues(issue), func(ctx context.Context, tx pgx.Tx) error {
		if err := record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: issue, Repo: repo, Number: 42, Branch: claim.IssueBranch(issue), Base: "main", State: record.PullRequestOpen, HeadSHA: ownHead}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into step_starts (issue,generation,task,kind,attempt,claim,started_at,run,entry,branch,role,pr_repo,pr_number,start_commit)
			values ($1,1,'default','step',row(4,1)::retained_attempt,$2,now(),'open',1,$3,'reviewer',$4,42,$5)`, issue, reviewer.token, claim.IssueBranch(issue), repo, ownHead); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into review_assignments (issue,generation,tree_generation,own_pull_request,repo,number,head,assigned_by,assigned_at)
			select key,generation,tree_generation,42,$2,77,$3,$4,now() from issues where key=$1`, issue, repo, assignedHead, architect.token)
		return err
	}); err != nil {
		t.Fatalf("seed a pending side review: %v", err)
	}
	assertOriginal := func() {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `select concat_ws(' ',generation,task,place,starts,entry,run,pr_number,start_commit)
			from retained_runs where issue=$1 and claim=$2`, issue, reviewer.token).Scan(&got); err != nil || got != "1 default 4 1 1 open 42 "+ownHead {
			t.Fatalf("original reviewer = %q, %v", got, err)
		}
	}
	assertCount := func(query string, want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, query, issue).Scan(&got); err != nil || got != want {
			t.Fatalf("%s read %d, %v; want %d", query, got, err, want)
		}
	}
	const pending = `select count(*) from review_assignments where issue=$1 and own_pull_request=42 and number=77`
	const submissions = `select count(*) from submitted_reviews where issue=$1`
	assertOriginal()
	assertCount(pending, 1)
	assertCount(submissions, 0)
	var originalAt time.Time
	if err := pool.QueryRow(ctx, `select assigned_at from review_assignments where issue=$1`, issue).Scan(&originalAt); err != nil {
		t.Fatal(err)
	}
	if applied, err := h.store.Migrate(ctx); err != nil || applied != 2 {
		t.Fatalf("apply upgrade: %d, %v", applied, err)
	}
	assertOriginal()
	assertCount(pending, 1)
	assertCount(submissions, 0)

	call := func(path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return h.requestUnsettled(http.MethodPost, "/legion/v1/reviews/"+path, body, http.Header{
			"Content-Type": {"application/json"}, pluginContractHeader: {"426"},
		})
	}
	for _, number := range []int{78, 77, 77} {
		submitted := call("submit", map[string]any{"grantId": reviewer.grant(t), "event": "comment",
			"body": "Reviewed the assigned pull.", "pullRequest": map[string]any{"repo": repo, "number": number}})
		if number == 78 {
			refused(t, submitted, http.StatusConflict, "REVIEW_PULL_REQUEST_NOT_ASSIGNED")
			assertCount(submissions, 0)
			if posted.Load() != 0 {
				t.Fatal("the unassigned pull caused a GitHub write")
			}
			continue
		}
		if submitted.Code != http.StatusOK {
			t.Fatalf("submit_review = %d %s", submitted.Code, submitted.Body)
		}
		var answer ReviewSubmitResponse
		decodeInto(t, submitted, &answer)
		if answer.ReviewID != 4201 || answer.Head != assignedHead {
			t.Fatalf("submit_review = %+v", answer)
		}
	}
	assertCount(pending, 0)
	assertCount(submissions, 1)
	var session, token string
	var entry int
	if err := pool.QueryRow(ctx, `select session,claim,entry from submitted_reviews where issue=$1 and number=77 and review_id=4201`, issue).Scan(&session, &token, &entry); err != nil || session != reviewer.session || token != string(reviewer.token) || entry != 1 {
		t.Fatalf("recorded submission identity = %q %q %d, %v; want original reviewer at entry 1", session, token, entry, err)
	}
	assertReceiptAssignment := func() {
		t.Helper()
		var receiptAt time.Time
		var generation int
		if err := pool.QueryRow(ctx, `select (original_assignment->>'Generation')::integer, (original_assignment->>'AssignedAt')::timestamptz
			from submitted_reviews where issue=$1 and review_id=4201`, issue).Scan(&generation, &receiptAt); err != nil ||
			generation != 1 || !receiptAt.Equal(originalAt) {
			t.Fatalf("receipt assignment = generation %d at %s, %v; want generation 1 at %s", generation, receiptAt, err, originalAt)
		}
	}
	assertReceiptAssignment()
	assertOriginal()
	if posted.Load() != 1 {
		t.Fatalf("GitHub review writes = %d, want one", posted.Load())
	}
	machine, ok := h.supervisor.Machine(reviewer.token)
	if !ok {
		t.Fatal("the original reviewer has no machine")
	}
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: reviewer.token}); err != nil {
		t.Fatal(err)
	}
	h.runtime.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	boot := h.relaunch(reviewer.token)
	reviewer.session += "_replacement"
	reviewer.secret = h.registered(boot, reviewer.session).Secret
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: reviewer.token, Generation: machine.Claim().Generation, Session: reviewer.session}); err != nil {
		t.Fatal(err)
	}
	replacement := h.stored(reviewer.token)
	if _, entry := replacement.ServingAt(1, phase.Reviewing, claim.RoleReviewer); entry != 1 {
		t.Fatalf("the replacement session serves entry %d, want the original entry 1", entry)
	}
	assign := call("assign", map[string]any{"grantId": architect.grant(t), "issue": issue, "repo": repo, "pullRequest": 77, "head": assignedHead})
	if assign.Code != http.StatusOK || strings.TrimSpace(assign.Body.String()) != "{}" {
		t.Fatalf("assign_review = %d %s", assign.Code, assign.Body)
	}
	assertCount(pending, 1)
	assignment := func() string {
		t.Helper()
		var row string
		if err := pool.QueryRow(ctx, `select to_jsonb(a)::text from review_assignments a where issue=$1`, issue).Scan(&row); err != nil {
			t.Fatalf("read the later assignment: %v", err)
		}
		return row
	}
	before := assignment()
	replayOriginal := func() {
		t.Helper()
		h.handler = NewServer("127.0.0.1", 8437, serverOpts).Handler
		replayed := call("submit", map[string]any{"grantId": reviewer.grant(t), "event": "comment",
			"body": "Reviewed the assigned pull.", "pullRequest": map[string]any{"repo": repo, "number": 77}})
		if replayed.Code != http.StatusOK {
			t.Fatalf("replacement session reply = %d %s", replayed.Code, replayed.Body)
		}
		var replay ReviewSubmitResponse
		decodeInto(t, replayed, &replay)
		if replay.ReviewID != 4201 || replay.Head != assignedHead || posted.Load() != 1 {
			t.Fatalf("replacement session replay = %+v, GitHub writes = %d; want review 4201 and one write", replay, posted.Load())
		}
		assertOriginal()
		assertCount(submissions, 1)
		assertCount(pending, 1)
		assertReceiptAssignment()
		if after := assignment(); after != before {
			t.Fatalf("the replay changed the later assignment from %s to %s", before, after)
		}
	}
	replayOriginal()
	if _, err := pool.Exec(ctx, compatBack); err != nil {
		t.Fatalf("restore with a completed receipt and later assignment: %v", err)
	}
	var reviewID int64
	if err := pool.QueryRow(ctx, `select review_id from submitted_reviews where issue=$1 and repo=$2 and number=77 and head=$3`, issue, repo, assignedHead).Scan(&reviewID); err != nil || reviewID != 4201 {
		t.Fatalf("legacy receipt read after restore = %d, %v; want 4201", reviewID, err)
	}
	replayOriginal()
	if applied, err := h.store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("reapply the assignment authority migration: %d, %v", applied, err)
	}
	replayOriginal()
	t.Log("contract 426: upgrade, restart, rollback and roll-forward preserved the first receipt and the later open assignment with one GitHub write")
}

// TestAReviewOfAMergedPullRequestIsRefusedWhereTheMergeLeftTheAssignedHead checks the
// original head validation, retained feedback and direct approval refusal on merged work.
func TestAReviewOfAMergedPullRequestIsRefusedWhereTheMergeLeftTheAssignedHead(t *testing.T) {
	const issue, repo = "LEGION-208", "acme/widgets"
	const assignedHead, mergedHead = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	wantBody := "Ship it.\n\n" + reviewFooter("ses_reviewer_"+issue, mergedHead, 1)
	for _, tc := range []struct {
		name         string
		state        record.PullRequestState
		assigned     string
		namesPull    bool
		head         string
		code         string
		pendingAfter int
		event        record.ReviewEvent
	}{
		{name: "naming no pull request and no head", state: record.PullRequestMerged, assigned: assignedHead,
			code: "REVIEW_HEAD_MOVED", pendingAfter: 1},
		{name: "naming the pull request and no head", state: record.PullRequestMerged, assigned: assignedHead, namesPull: true,
			code: "REVIEW_HEAD_MOVED", pendingAfter: 1},
		{name: "naming the merged head", state: record.PullRequestMerged, assigned: assignedHead, namesPull: true, head: mergedHead,
			pendingAfter: 1},
		{name: "an assignment of the merged head (control)", state: record.PullRequestMerged, assigned: mergedHead, namesPull: true,
			code: "REVIEW_APPROVAL_DIRECT_REQUIRED", pendingAfter: 1, event: record.ReviewApprove},
		{name: "comment on an assignment of the merged head", state: record.PullRequestMerged, assigned: mergedHead, namesPull: true},
		{name: "request changes at the merged head", state: record.PullRequestMerged, assigned: mergedHead, namesPull: true,
			event: record.ReviewRequestChanges},
		{name: "closed without merging (control)", state: record.PullRequestClosed, assigned: assignedHead, namesPull: true,
			code: "REVIEW_NO_PULL_REQUEST", pendingAfter: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests, posted atomic.Int64
			event, providerEvent, providerState := tc.event, "COMMENT", "COMMENTED"
			switch event {
			case record.ReviewApprove:
				providerEvent, providerState = "APPROVE", "APPROVED"
			case record.ReviewRequestChanges:
				providerEvent, providerState = "REQUEST_CHANGES", "CHANGES_REQUESTED"
			case "":
				event = record.ReviewComment
			}
			github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				switch r.Method + " " + r.URL.Path {
				case "GET /repos/acme/widgets/pulls/42/reviews":
					io.WriteString(w, `[]`)
				case "POST /repos/acme/widgets/pulls/42/reviews":
					var body struct {
						Head  string `json:"commit_id"`
						Event string `json:"event"`
						Body  string `json:"body"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Head != mergedHead || body.Event != providerEvent || body.Body != wantBody {
						t.Errorf("GitHub review request = %+v, %v, want %s at the merged head %s with body %q", body, err, providerEvent, mergedHead, wantBody)
					}
					posted.Add(1)
					fmt.Fprintf(w, `{"id":4202,"user":{"login":"legion-reviewer[bot]"},"body":%q,"state":%q,"commit_id":%q,"submitted_at":"2026-12-26T00:00:00Z"}`, body.Body, providerState, body.Head)
				default:
					t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}})
			h, _, _ := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
				opts.Tokens, opts.GitHubAPI = tokenSource{}, github
			})
			seedTree(t, h, issue)
			architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
			reviewer := untaskedClaim(t, h, issue, claim.RoleReviewer)
			reviewer.worksTask(t, supervise.RequestDeliver{ID: "outbox:review-1", Task: "Review the pull request.", Generation: 1,
				Phase: phase.Reviewing, Entry: 1, Role: claim.RoleReviewer, PlanTask: "default"})
			ctx, pool := t.Context(), h.store.Pool()
			if err := store.TransactScoped(ctx, pool, "seed a merged pull request and its earlier assignment", treelock.ForIssues(issue), func(ctx context.Context, tx pgx.Tx) error {
				pull := record.PullRequest{Issue: issue, Repo: repo, Number: 42, Branch: claim.IssueBranch(issue), Base: "main", State: tc.state, HeadSHA: mergedHead}
				if tc.state == record.PullRequestMerged {
					pull.MergeSHA = strings.Repeat("c", 40)
				}
				if err := record.NewStore().PutPullRequest(ctx, tx, pull); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into step_starts (issue,generation,task,kind,attempt,claim,started_at,run,entry,branch,role,pr_repo,pr_number,start_commit)
					values ($1,1,'default','step',row(4,1)::retained_attempt,$2,now(),'open',1,$3,'reviewer',$4,42,$5)`, issue, reviewer.token, claim.IssueBranch(issue), repo, assignedHead); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into review_assignments (issue,generation,tree_generation,own_pull_request,repo,number,head,assigned_by,assigned_at)
					select key,generation,tree_generation,42,$2,42,$3,$4,now() from issues where key=$1`, issue, repo, tc.assigned, architect.token)
				return err
			}); err != nil {
				t.Fatalf("seed the merged pull request: %v", err)
			}
			count := func(query string) int {
				t.Helper()
				var got int
				if err := pool.QueryRow(ctx, query, issue).Scan(&got); err != nil {
					t.Fatalf("%s: %v", query, err)
				}
				return got
			}
			const pending = `select count(*) from review_assignments where issue=$1 and own_pull_request=42 and number=42`
			const submissions = `select count(*) from submitted_reviews where issue=$1`
			request := map[string]any{"grantId": reviewer.grant(t), "event": event, "body": "Ship it."}
			if tc.namesPull {
				request["pullRequest"] = map[string]any{"repo": repo, "number": 42}
			}
			if tc.head != "" {
				request["head"] = tc.head
			}
			submitted := h.requestUnsettled(http.MethodPost, "/legion/v1/reviews/submit", request, http.Header{
				"Content-Type": {"application/json"}, pluginContractHeader: {"426"},
			})
			if tc.code != "" {
				message := refused(t, submitted, http.StatusConflict, tc.code)
				if tc.code == "REVIEW_HEAD_MOVED" && (!strings.Contains(message, assignedHead) || !strings.Contains(message, mergedHead)) {
					t.Fatalf("the refusal = %q, want both the assigned head %s and the merged head %s", message, assignedHead, mergedHead)
				}
				if n := requests.Load(); n != 0 {
					t.Fatalf("the refused review made %d GitHub requests, want none", n)
				}
				if got := count(submissions); got != 0 {
					t.Fatalf("the refused review recorded %d submissions, want none", got)
				}
			} else {
				if submitted.Code != http.StatusOK {
					t.Fatalf("submit_review = %d %s, want 200", submitted.Code, submitted.Body)
				}
				var answer ReviewSubmitResponse
				decodeInto(t, submitted, &answer)
				if answer.ReviewID != 4202 || answer.Head != mergedHead || posted.Load() != 1 {
					t.Fatalf("submit_review = %+v with %d GitHub writes; want review 4202 at the merged head %s, posted once", answer, posted.Load(), mergedHead)
				}
				if got := count(submissions); got != 1 {
					t.Fatalf("the review recorded %d submissions, want one", got)
				}
			}
			if got := count(pending); got != tc.pendingAfter {
				t.Fatalf("pending assignments after the review = %d, want %d", got, tc.pendingAfter)
			}
		})
	}
}
