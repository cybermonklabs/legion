//go:build twobuild && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const pullFactsOnTheHeadRows = `
	select coalesce(string_agg(format('#%s at %s: branch of %s, text names %s, seen closed at %s', number, left(head_sha, 4),
		case when verified_repository_head_sha = head_sha then quote_literal(verified_head_repository) else 'nobody knows' end,
		case when named_issue_head_sha = head_sha then quote_literal(named_issue_key) else 'nobody knows' end,
		coalesce(left(closed_seen_head_sha, 4), 'no commit')), E'\n' order by number), '')
	from pull_request_heads where repo = $1`

const pullFactsApart = `
	select coalesce(string_agg('#' || h.number, ', ' order by h.number), '')
	from pull_request_heads h
	left join merge_bot_pull_request_claims c on c.repo = h.repo and c.number = h.number
	left join pull_request_window_facts f on f.repo = h.repo and f.number = h.number
	where h.repo = $1 and ((h.named_issue_key, h.named_issue_head_sha, h.named_issue_event_at) is distinct from (c.body_issue_key, c.head_sha, c.updated_at)
		or c.head_in_repo is distinct from (h.verified_head_repository = h.repo)
		or f.cross_repository is distinct from (h.verified_head_repository <> h.repo)
		or f.closed_head is distinct from h.closed_seen_head_sha)`

type pullFactsRoll struct {
	*twoBuilds
	github    *pullFactsGitHub
	publisher *envoybustest.Client
	env       map[string]string
	served    []*dispatchProcess
	sent      int
}

type sentPull struct {
	number      int
	branchOf    string
	head, issue string
}

func (p sentPull) moved(head, issue string) sentPull {
	p.head, p.issue = head, issue
	return p
}

func (p sentPull) onTheHeadRow(closedAt string) string {
	branch, issue := p.branchOf, p.issue
	if branch == "" {
		issue = ""
	}
	return fmt.Sprintf("#%d at %s: branch of '%s', text names '%s', seen closed at %s", p.number, p.head[:4], branch, issue, closedAt)
}

func TestTwoBuildsKeepTheFactsOfAPullRequest(t *testing.T) {
	t.Parallel()
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		r := newPullFactsRoll(t, earlier)
		dispatchSlots.reserve(t, 2)
		old := r.serve(r.startPrevious(t, r.env))
		r.seedIssues(t)
		deadlocks := rollDeadlocks(t, r.database)
		commit := func(digit string) string { return strings.Repeat(digit, 40) }
		own := sentPull{7, windowOffRepo, commit("1"), "ACME-1"}
		fork := sentPull{8, "octo/window", commit("2"), "ACME-1"}
		deleted := sentPull{9, "", commit("3"), "ACME-1"}

		r.send(t, "opened", own)
		page := lanePage(t)
		step := startLaneMigrate(t, r.executable, r.databaseURL(t), page, nil)
		r.send(t, "opened", fork)
		requireLaneMigrate(t, r.database, page, step)
		r.send(t, "opened", deleted)
		r.require(t, "the older build took each opening", own.onTheHeadRow("no commit"), fork.onTheHeadRow("no commit"), deleted.onTheHeadRow("no commit"))

		current := r.serve(r.startCurrent(t, r.env))
		own, fork, deleted = own.moved(commit("4"), "ACME-2"), fork.moved(commit("5"), "ACME-2"), deleted.moved(commit("6"), "ACME-2")
		for _, pull := range []sentPull{own, fork, deleted} {
			r.send(t, "synchronize", pull)
		}
		r.require(t, "both builds ran and each branch was pushed", own.onTheHeadRow("no commit"), fork.onTheHeadRow("no commit"), deleted.onTheHeadRow("no commit"))

		stop(t, old)
		stop(t, current)
		r.onGitHub("closed", own)
		if _, err := r.database.Pool.Exec(t.Context(), `update merge_window_repositories set complete_read_at = null where repo = $1`, windowOffRepo); err != nil {
			t.Fatalf("make a whole read of the window due: %v", err)
		}
		readsNow := maps.Clone(r.env)
		readsNow["DISPATCH_TEST_LEASE_INTERVAL"] = "2s"
		current = r.serve(r.startCurrent(t, readsNow))
		testwait.Until(t, "the newer build to read from GitHub that #7 is closed", func() (string, bool) {
			var seen *string
			err := r.database.Pool.QueryRow(t.Context(), `select closed_seen_head_sha from pull_request_heads where repo = $1 and number = $2`,
				windowOffRepo, own.number).Scan(&seen)
			return fmt.Sprintf("%v", err), seen != nil
		})
		r.require(t, "the newer build alone saw #7 closed", own.onTheHeadRow(own.head[:4]), fork.onTheHeadRow("no commit"), deleted.onTheHeadRow("no commit"))
		r.send(t, "reopened", own)
		r.require(t, "the newer build alone took the reopening of #7", own.onTheHeadRow("no commit"), fork.onTheHeadRow("no commit"), deleted.onTheHeadRow("no commit"))

		old = r.serve(r.startPrevious(t, r.env))
		stop(t, current)
		own = own.moved(commit("7"), "ACME-1")
		r.send(t, "synchronize", own)
		r.require(t, "the older build alone took a push", own.onTheHeadRow("no commit"), fork.onTheHeadRow("no commit"), deleted.onTheHeadRow("no commit"))

		stop(t, old)
		for _, process := range r.served {
			if lines := process.linesMatching(lineWant{what: "an SQL error", holds: isSQLError}); len(lines) != 0 {
				t.Errorf("a build logged %d SQL errors:\n%s", len(lines), rawLines(lines))
			}
		}
		if ended := rollDeadlocks(t, r.database); ended != deadlocks {
			t.Errorf("PostgreSQL ended %d statements on a deadlock, want none", ended-deadlocks)
		}
	})
}

func newPullFactsRoll(t *testing.T, earlier previousBuild) *pullFactsRoll {
	t.Helper()
	b := unmigratedPair(t, earlier)
	github := &pullFactsGitHub{others: &rulesetWakeGitHub{pulls: &windowOffGitHub{t: t}, required: []string{"build"}}}
	_, pemText := githubtest.Key(t)
	return &pullFactsRoll{twoBuilds: b, github: github, publisher: connectEventPublisher(t, b.nats), env: map[string]string{
		"DISPATCH_GITHUB_API_BASE":                  githubtest.Server(t, githubtest.Spec{Handle: github.serve}),
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1h",
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       "1h",
		"DISPATCH_PPROF_PORT":                       "0",
		"DISPATCH_APP_CLIENT_ID":                    "Iv1.pull-facts",
		"DISPATCH_APP_PEM_B64":                      pemText,
		"DISPATCH_MERGE_WINDOW_REPOS":               windowOffRepo,
		"DISPATCH_MERGE_BOT_MODES":                  windowOffRepo + "=print",
		"DISPATCH_MERGE_BOT_GROUP_SIZES":            windowOffRepo + "=4",
		"DISPATCH_MERGE_WINDOW_WORKER_URL":          listenWindowOffWorker(t, cleanConflictWorker()),
	}}
}

func (r *pullFactsRoll) serve(process *dispatchProcess) *dispatchProcess {
	r.served = append(r.served, process)
	return process
}

func (r *pullFactsRoll) seedIssues(t *testing.T) {
	t.Helper()
	if _, err := r.database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', 'acme/window');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('ACME-1', 'ACME', 1, 'The first issue', '{"kind":"user","id":"alice"}', 'U'), ('ACME-2', 'ACME', 2, 'The second issue', '{"kind":"user","id":"alice"}', 'V');
	`); err != nil {
		t.Fatalf("seed the issues that the pull requests name: %v", err)
	}
}

func (r *pullFactsRoll) onGitHub(action string, p sentPull) (repo, pull map[string]any) {
	r.sent++
	repo = map[string]any{"id": float64(1), "full_name": windowOffRepo, "name": windowOffName, "owner": map[string]any{"login": windowOffOwner}}
	head := map[string]any{"sha": p.head, "ref": fmt.Sprintf("branch-%d", p.number), "repo": nil}
	if p.branchOf != "" {
		head["repo"] = map[string]any{"full_name": p.branchOf}
	}
	state := "open"
	if action == "closed" {
		state = "closed"
	}
	pull = map[string]any{
		"id": float64(1_000_000_000 + p.number), "number": float64(p.number), "state": state, "title": "The work", "body": "Dispatch: " + p.issue,
		"user": map[string]any{"login": "octocat"}, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", windowOffRepo, p.number),
		"head": head, "base": map[string]any{"ref": "main", "sha": windowOffBase, "repo": repo}, "draft": false, "merged": false,
		"updated_at": time.Date(2026, 1, 1, 0, r.sent, 0, 0, time.UTC).Format(time.RFC3339),
	}
	r.github.others.pulls.answerPull(p.number, pull)
	return repo, pull
}

func (r *pullFactsRoll) send(t *testing.T, action string, p sentPull) {
	t.Helper()
	repo, pull := r.onGitHub(action, p)
	id := fmt.Sprintf("pull-facts-%d", r.sent)
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: id, EventID: id, TraceID: id,
		Body: map[string]any{"action": action, "number": float64(p.number), "repository": repo, "pull_request": pull},
	}, "@legion")
	if len(envelopes) != 1 {
		t.Fatalf("the %s of #%d makes %d envelopes, want one", action, p.number, len(envelopes))
	}
	ack, err := r.publisher.PublishAckWithin(t.Context(), envelopes[0])
	if err != nil {
		t.Fatalf("publish the %s of #%d: %v", action, p.number, err)
	}
	testwait.Until(t, fmt.Sprintf("a build to take the %s of #%d", action, p.number), func() (uint64, bool) {
		info, err := r.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			return 0, false
		}
		return info.AckFloor.Stream, info.AckFloor.Stream >= ack.Sequence
	})
}

func (r *pullFactsRoll) require(t *testing.T, when string, pulls ...string) {
	t.Helper()
	var rows, apart string
	if err := r.database.Pool.QueryRow(t.Context(), pullFactsOnTheHeadRows, windowOffRepo).Scan(&rows); err != nil {
		t.Fatalf("once %s: read the head rows: %v", when, err)
	}
	if want := strings.Join(pulls, "\n"); rows != want {
		t.Errorf("once %s, the head rows say\n%s\nwant\n%s", when, rows, want)
	}
	if err := r.database.Pool.QueryRow(t.Context(), pullFactsApart, windowOffRepo).Scan(&apart); err != nil {
		t.Fatalf("once %s: compare the old places with the head rows: %v", when, err)
	}
	if apart != "" {
		t.Errorf("once %s, the old places differ from the head rows of %s", when, apart)
	}
}

func isSQLError(line dispatchlog.Line) bool {
	return line.Level == "ERROR" && strings.Contains(line.Raw, "SQLSTATE") && line.Message != indexBuildFailedLine
}

type pullFactsGitHub struct{ others *rulesetWakeGitHub }

func (g *pullFactsGitHub) serve(w http.ResponseWriter, r *http.Request) {
	path, commits := strings.CutSuffix(r.URL.Path, "/commits")
	switch pull := g.others.pulls.pull(path); {
	case r.URL.Path == "/graphql":
		g.graphQL(w, r)
	case pull == "":
		g.others.serve(w, r)
	case !commits:
		_, _ = fmt.Fprint(w, pull)
	default:
		var at struct {
			Head struct {
				SHA string `json:"sha"`
			} `json:"head"`
		}
		_ = json.Unmarshal([]byte(pull), &at)
		_, _ = fmt.Fprintf(w, `[{"sha":%q,"commit":{"message":"the work","author":{"date":"2026-01-01T00:00:00Z"}}}]`, at.Head.SHA)
	}
}

func (g *pullFactsGitHub) graphQL(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	page := map[string]any{"hasNextPage": false}
	repository := map[string]any{"nameWithOwner": windowOffRepo}
	switch {
	case strings.Contains(asked.Query, "mergeQueue"):
		repository["defaultBranchRef"] = map[string]any{"name": "main", "target": map[string]any{"oid": windowOffBase}}
		repository["mergeQueue"] = map[string]any{"entries": map[string]any{"pageInfo": page, "nodes": []any{}}}
	case strings.Contains(asked.Query, "pullRequests(states:OPEN"):
		open := []any{}
		for number := range 10 {
			if pull := g.graphQLPull(number); pull != nil && pull["state"] == "OPEN" {
				open = append(open, pull)
			}
		}
		repository["pullRequests"] = map[string]any{"pageInfo": page, "totalCount": len(open), "nodes": open}
	default:
		for i := 0; ; i++ {
			number, ok := asked.Variables[fmt.Sprintf("n%d", i)].(float64)
			if !ok {
				break
			}
			repository[fmt.Sprintf("p%d", i)] = g.graphQLPull(int(number))
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": repository, "rateLimit": map[string]any{"cost": 1}}})
}

func (g *pullFactsGitHub) graphQLPull(number int) map[string]any {
	var pull struct {
		ID        int64  `json:"id"`
		State     string `json:"state"`
		UpdatedAt string `json:"updated_at"`
		Head      struct {
			SHA  string `json:"sha"`
			Ref  string `json:"ref"`
			Repo *struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
	}
	if err := json.Unmarshal([]byte(g.others.pulls.pull(fmt.Sprintf("%s/pulls/%d", windowOffRepoPath, number))), &pull); err != nil {
		return nil
	}
	return map[string]any{
		"number": number, "fullDatabaseId": fmt.Sprint(pull.ID), "repository": map[string]any{"fullDatabaseId": "1"}, "state": strings.ToUpper(pull.State),
		"updatedAt": pull.UpdatedAt, "headRefOid": pull.Head.SHA, "headRefName": pull.Head.Ref, "baseRefName": "main", "baseRefOid": windowOffBase,
		"isCrossRepository": pull.Head.Repo == nil || pull.Head.Repo.FullName != windowOffRepo, "isDraft": false, "mergeable": "MERGEABLE",
		"reviewDecision": nil, "stack": nil, "labels": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}},
	}
}
