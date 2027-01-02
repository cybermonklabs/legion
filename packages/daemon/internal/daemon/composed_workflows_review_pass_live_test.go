//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const composedReviewOwner = "accept"

type composedReviewInput struct {
	Attempt string `json:"attempt"`
	Attests bool   `json:"attests"`
}

type composedReviewLaunch struct {
	Number    uint64            `json:"number"`
	Session   string            `json:"session"`
	Placement *report.Placement `json:"placement"`
}

type composedReviewCheckRead struct {
	Repository string   `json:"repository"`
	Number     int      `json:"number"`
	Head       string   `json:"head"`
	Reason     string   `json:"reason"`
	Checks     []string `json:"checks"`
}

type composedReviewAttempt struct {
	ID         string                    `json:"id"`
	Current    bool                      `json:"current"`
	PassStands bool                      `json:"pass_stands"`
	Decision   string                    `json:"decision"`
	Report     *report.Receipt           `json:"report"`
	Findings   []string                  `json:"findings"`
	Inputs     []composedReviewInput     `json:"inputs"`
	Launches   []composedReviewLaunch    `json:"launches"`
	CheckRead  []composedReviewCheckRead `json:"review_checks"`
}

func composedReviewAttemptAt(t *testing.T, view composedOutsideWorkflow, id string) composedReviewAttempt {
	t.Helper()
	for _, raw := range view.Attempts {
		var attempt composedReviewAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatal(err)
		}
		if attempt.ID == id {
			return attempt
		}
	}
	t.Fatalf("Dispatch did not enumerate the observed attempt %s on %s", id, view.Issue)
	return composedReviewAttempt{}
}

func (a composedReviewAttempt) launchedAt(start composedWorkerStart, head string) bool {
	return slices.ContainsFunc(a.Launches, func(launch composedReviewLaunch) bool {
		return launch.Number == start.Launch && launch.Session == start.Session &&
			launch.Placement != nil && launch.Placement.Repository == composedSourceRepo && launch.Placement.Revision == head
	})
}

func (f *composedOutside) waitForMergedReviewChecks(pull composedPull) {
	t := f.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to settle the pull merge before ci-ok concludes", func() bool {
		var settled bool
		err := db.QueryRow(t.Context(), `
			select exists(select from pull_request_heads
				where lower(repo) = $1 and number = $2 and head_sha = $3 and state = 'merged')
				and not exists(select from workflow_review_checks_owed where issue_key = $4)
				and not exists(select from check_states_owed where issue_key = $4 and due_at <= now())
		`, composedSourceRepo, pull.number, pull.head, pull.issue).Scan(&settled)
		if err != nil {
			t.Fatal(err)
		}
		return settled
	})
}

type composedOwnerAcceptance struct {
	shimwire.Prompt
	stream *shim
}

func composedReviewGitHub(t *testing.T, w http.ResponseWriter, req *http.Request, name string, repo *githubtest.GitRepo, observations *sync.Map) {
	g := rankWindowGitHub{t: t, repo: composedSourceRepo, base: repo.Head(t, "main"), pulls: make(map[int]rankWindowPull),
		requiredCheck: "Dispatch verification", reviewNodes: make(map[string]map[string]any),
		dismissalRead: func(id string) { observations.Store("/dismissal-reads/"+id, true) }}
	if strings.HasPrefix(name, "review-pass-ci-ok") {
		g.requiredCheck = "ci-ok"
	}
	prefix := "/repos/" + composedSourceRepo + "/pulls/"
	observations.Range(func(key, value any) bool {
		path := key.(string)
		number, err := strconv.Atoi(strings.TrimPrefix(path, prefix))
		if err != nil {
			return true
		}
		pull := value.(map[string]any)
		head, base := pull["head"].(map[string]any), pull["base"].(map[string]any)
		sha, state := head["sha"].(string), strings.ToUpper(pull["state"].(string))
		if pull["merged"] == true {
			state = "MERGED"
		}
		checkRuns, _ := observations.Load("/repos/" + composedSourceRepo + "/commits/" + sha + "/check-runs")
		runs, _ := checkRuns.(map[string]any)
		source, _ := runs["check_runs"].([]map[string]any)
		checks := make([]any, 0, len(source))
		for _, run := range source {
			checks = append(checks, map[string]any{"__typename": "CheckRun", "name": run["name"], "databaseId": run["id"],
				"status": strings.ToUpper(run["status"].(string)), "conclusion": strings.ToUpper(run["conclusion"].(string)),
				"startedAt": run["started_at"], "completedAt": run["completed_at"],
				"checkSuite": map[string]any{"app": map[string]any{"databaseId": run["app"].(map[string]any)["id"]}}})
		}
		reviews := []map[string]any{}
		var decision any
		observations.Range(func(key, value any) bool {
			if strings.HasPrefix(key.(string), path+"/opinion/") {
				review := value.(map[string]any)
				reviews = append(reviews, review)
				if review["state"] == "CHANGES_REQUESTED" ||
					decision == nil && review["state"] == "APPROVED" && review["commit"].(map[string]string)["oid"] == sha {
					decision = review["state"]
				}
			}
			return true
		})
		for _, review := range reviews {
			node := maps.Clone(review)
			node["pullRequest"] = map[string]any{"number": number, "headRefOid": sha, "reviewDecision": decision,
				"repository": map[string]string{"nameWithOwner": g.repo}}
			g.reviewNodes[review["id"].(string)] = node
		}
		fields := map[string]any{"state": state, "updatedAt": pull["updated_at"], "reviewDecision": decision, "reviews": nil,
			"fullDatabaseId": pull["id"], "repository": map[string]any{"fullDatabaseId": base["repo"].(map[string]any)["id"]},
			"baseRefOid": g.base, "baseRef": map[string]any{"target": map[string]string{"oid": g.base}},
			"reviewRequests":           map[string]int{"totalCount": 0},
			"latestOpinionatedReviews": map[string]any{"pageInfo": map[string]bool{"hasNextPage": false}, "nodes": reviews},
			"readinessHead": map[string]any{"commit": map[string]string{"oid": sha}, "contexts": map[string]any{
				"totalCount": len(checks), "pageInfo": map[string]bool{"hasNextPage": false}, "nodes": checks}}}
		if state == "OPEN" {
			merge, err := repo.PreviewMerge(g.base, sha, pull["updated_at"].(string))
			if err != nil {
				t.Errorf("make the potential merge of %s into %s: %v", sha, g.base, err)
				return false
			}
			fields["potentialMergeCommit"] = map[string]any{"oid": merge, "readinessMerge": nil,
				"parents": map[string]any{"nodes": []map[string]string{{"oid": g.base}, {"oid": sha}}}}
		}
		g.pulls[number] = rankWindowPull{Number: number, Head: sha, HeadRef: head["ref"].(string), BaseRef: base["ref"].(string), fields: fields}
		return true
	})
	g.serve(w, req)
}

type composedReviewCheck struct {
	name, state, conclusion string
	id                      int
}

func (f *composedOutside) reviewPassChecks(listener *statesListener, pull composedPull, checks []composedReviewCheck) {
	f.t.Helper()
	now := time.Now().UTC()
	repo := map[string]any{"id": 81, "full_name": composedSourceRepo, "name": "source",
		"default_branch": "main", "owner": map[string]string{"login": "example-org"}}
	runs := make([]map[string]any, 0, len(checks))
	var deliveries []string
	for _, check := range checks {
		app := map[string]any{"id": 15368, "slug": "github-actions"}
		run := map[string]any{
			"id": check.id, "name": check.name, "head_sha": pull.head, "status": check.state,
			"conclusion": check.conclusion, "started_at": now.Format(time.RFC3339Nano),
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", composedSourceRepo, check.id+1000, check.id),
			"app":      app, "pull_requests": []map[string]any{{"number": pull.number}},
			"check_suite": map[string]any{"id": check.id + 100, "head_branch": pull.branch, "head_sha": pull.head, "created_at": now.Format(time.RFC3339Nano)},
			"output":      map[string]any{"title": nil, "summary": nil},
		}
		action := "created"
		if check.state == "completed" {
			action = "completed"
			run["completed_at"] = now.Format(time.RFC3339Nano)
		}
		runs = append(runs, run)
		f.pullObservations.Store("/repos/"+composedSourceRepo+"/commits/"+pull.head+"/check-runs",
			map[string]any{"total_count": len(runs), "check_runs": slices.Clone(runs)})
		delivery := fmt.Sprintf("%s-check-%d-%s", f.name, check.id, check.state)
		listener.postAs("check_run", delivery, map[string]any{
			"action": action, "repository": repo, "sender": map[string]string{"login": "github-actions[bot]", "type": "Bot"},
			"check_run": run, "installation": map[string]int{"id": 1},
		})
		deliveries = append(deliveries, delivery)
	}
	awaitCIApplied(f.t, f.board.database, deliveries)
	composedCapture(f.t, fmt.Sprintf("%s-checks-%s.json", f.name, checks[0].state), runs)
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.t.Context())
	persisted := make([]json.RawMessage, 0, len(checks))
	for _, check := range checks {
		var row json.RawMessage
		err := conn.QueryRow(f.t.Context(), `
			select jsonb_build_object('repository', repo, 'head', head_sha, 'run', check_run_id,
				'name', name, 'status', status, 'conclusion', conclusion, 'delivery', delivery)
			from ci_check_runs where repo = $1 and head_sha = $2 and check_run_id = $3
				and name = $4 and status = $5 and conclusion = $6
		`, composedSourceRepo, pull.head, check.id, check.name, check.state, check.conclusion).Scan(&row)
		if err != nil {
			f.t.Fatalf("Dispatch lacks check %s/%d at pull %d head %s in state %s/%s: %v",
				check.name, check.id, pull.number, pull.head, check.state, check.conclusion, err)
		}
		persisted = append(persisted, row)
	}
	composedCapture(f.t, fmt.Sprintf("%s-check-records-%s.json", f.name, checks[0].state), persisted)
}

func (f *composedOutside) reviewPassRequireMergeWindow(pull composedPull) {
	f.t.Helper()
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.t.Context())
	tag, err := conn.Exec(f.t.Context(), `update merge_window_repositories set required_checks = array['merge-window'] where repo = $1`, composedSourceRepo)
	if err != nil || tag.RowsAffected() != 1 {
		f.t.Fatalf("configure the isolated pull %d's required merge-window check: %s, %v", pull.number, tag, err)
	}
}

func (f *composedOutside) reviewPassAppApproval(reviewer composedWorker, pull composedPull) githubReviewAnswer {
	f.t.Helper()
	const body = "Reviewed this implementation at its original head."
	if err := reviewer.input.Encode(composedWorkerReportInput{Review: &composedWorkerReviewInput{
		GitHub: f.home.github, Path: pull.path() + "/reviews", Head: pull.head, Body: body,
	}}); err != nil {
		f.t.Fatal(err)
	}
	submitted := reviewer.read(f.t).Review
	if submitted == nil || submitted.ID == 0 || submitted.CommitID != pull.head {
		f.t.Fatalf("the registered reviewer did not post the App approval at %s: %+v", pull.head, submitted)
	}
	status, answer := dispatchAnswerWith(f.t, f.home.github, http.MethodGet, pull.path()+"/reviews", nil, func(*http.Request) {})
	var reviews []githubReviewAnswer
	if status != http.StatusOK || json.Unmarshal(answer, &reviews) != nil || len(reviews) != 1 {
		f.t.Fatalf("the GitHub stand-in did not return its one posted review: HTTP %d %s", status, answer)
	}
	review := reviews[0]
	if review.ID != submitted.ID || review.CommitID != pull.head || review.User.Login != reviewAppLogin ||
		review.State != "APPROVED" || review.Body != body || review.SubmittedAt.IsZero() {
		f.t.Fatalf("the posted App approval differs from the registered reviewer's submission: %+v", review)
	}
	composedCapture(f.t, f.name+"-app-approval.json", review)
	return review
}

func (f *composedOutside) reviewPassGitHubReview(listener *statesListener, pull composedPull, action string, review githubReviewAnswer) {
	f.t.Helper()
	actor := map[string]any{"login": review.User.Login, "type": "User", "id": 43}
	if review.User.Login == reviewAppLogin {
		actor["type"], actor["id"] = "Bot", 1
	}
	delivery := fmt.Sprintf("%s-review-%s-%d", f.name, action, review.ID)
	nodeID := fmt.Sprintf("review-%d", review.ID)
	envelope := map[string]any{
		"action": action, "pull_request": maps.Clone(pull.object), "sender": actor,
		"repository":   map[string]any{"id": 81, "full_name": composedSourceRepo, "name": "source", "default_branch": "main", "owner": map[string]string{"login": "example-org"}},
		"installation": map[string]int{"id": 1},
		"review": map[string]any{"id": review.ID, "node_id": nodeID, "state": strings.ToLower(review.State),
			"commit_id": review.CommitID, "submitted_at": review.SubmittedAt.Format(time.RFC3339Nano),
			"user": actor, "author_association": "COLLABORATOR", "body": review.Body},
	}
	f.pullObservations.Store(pull.path()+"/opinion/"+review.User.Login, map[string]any{"id": nodeID, "databaseId": review.ID,
		"state": strings.ToUpper(review.State), "submittedAt": review.SubmittedAt,
		"author": map[string]string{"login": review.User.Login}, "commit": map[string]string{"oid": review.CommitID}})
	listener.postAs("pull_request_review", delivery, envelope, statesHookTarget{kind: "integration", id: 1})
	db, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close(f.t.Context())
	testwait.WithinPolling(f.t, 20*time.Second, testwait.Poll, "Dispatch to store the exact GitHub review "+delivery, func() bool {
		var observed bool
		err := db.QueryRow(f.t.Context(), `select exists (
			select from pull_request_reviews where repo = $1 and number = $2 and reviewer = $3
				and review_id = $4 and state = $5 and commit_sha = $6
		) and exists (
			select from applied_deliveries where delivery_id = $7 and effect = 'merge_window'
		)`, composedSourceRepo, pull.number, strings.TrimSuffix(review.User.Login, "[bot]"),
			review.ID, strings.ToUpper(review.State), review.CommitID, delivery).Scan(&observed)
		if err != nil {
			f.t.Fatal(err)
		}
		return observed
	})
	composedCapture(f.t, delivery+".json", envelope)
}

// awaitCIApplied waits until Dispatch's CI intake has applied each delivery, and fails the test
// where it parked one. Its first home, forward_count_live_test.go, went with the daemon's GitHub
// reads; this proof's CI evidence still goes through Dispatch's own intake.
func awaitCIApplied(t *testing.T, database string, deliveries []string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	defer conn.Close(context.Background())
	type applied struct{ applied, parked int }
	got := testwait.Until(t, "Dispatch's CI intake to apply "+strings.Join(deliveries, ", "), func() (applied, bool) {
		var read applied
		err := conn.QueryRow(t.Context(), `select
			(select count(distinct a.delivery_id) from applied_deliveries a
				where a.delivery_id = any($1) and a.effect like 'ci\_%'
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect)),
			(select count(*) from ci_event_parked p where p.delivery = any($1))`, deliveries).Scan(&read.applied, &read.parked)
		return read, err == nil && (read.applied == len(deliveries) || read.parked > 0)
	})
	if got.parked > 0 {
		t.Fatalf("Dispatch's CI intake parked %d of the deliveries %v; see ci_event_parked in its database", got.parked, deliveries)
	}
}
