//go:build twobuild && testhooks

package main

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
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

const pullClaimsUnlikeTheWords = `
	select coalesce(string_agg(format('#%s is stored with %s, and its words give %s', i.number, i.item_claim_issue_keys, c.issue_keys), E'\n' order by i.number), '')
	from pull_request_items i cross join lateral settled_pull_request_item_claims(i.repo, i.number) c
	where (i.item_claim_issue_keys, i.item_claims_unread, i.item_own_claimed, i.item_words_unread, i.unfound_issue_keys, i.cited_addresses)
		is distinct from (c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys, c.cited_addresses)`

const pullsNotClaimedByTheirIssue = `
	select coalesce(string_agg(format('#%s by %s', named.number, named.issue), ', ' order by named.number), '')
	from unnest($2::int[], $3::text[]) named(number, issue)
	where not exists (select from pull_request_items i where i.repo = $1 and i.number = named.number and named.issue = any(i.item_claim_issue_keys))`

type pullClaimsRoll struct {
	*twoBuilds
	github    *rulesetWakeGitHub
	commits   sync.Map
	publisher *envoybustest.Client
	env       map[string]string
	served    []*dispatchProcess
	heads     map[int]string
	sent      int
	named     []string
	longest   time.Duration
	slowPush  time.Duration
}

func TestTwoBuildsKeepTheClaimsOfAPullRequest(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		r := newPullClaimsRoll(t, earlier)
		old := r.serve(r.startPrevious(t, r.env))
		old.createProject(t, "ACME", "Acme")
		deadlocks := rollDeadlocks(t, r.database)

		r.round(t, old)
		page := lanePage(t)
		step := startLaneMigrate(t, r.executable, r.databaseURL(t), page, nil)
		for migrating := true; migrating; {
			select {
			case <-step.Exited:
				migrating = false
			default:
			}
			r.round(t, old)
		}
		requireLaneMigrate(t, r.database, page, step)
		t.Logf("the older build took %d rounds of writes before and beside the migrations", len(r.named))
		for at, issue := range r.named {
			r.push(t, at+1, "synchronize", issue)
		}
		r.require(t, "the older build had written each pull request again after the migrations")

		current := r.serve(r.startCurrent(t, r.env))
		for _, process := range []*dispatchProcess{old, current, old, current} {
			r.round(t, process)
		}
		r.require(t, "both builds ran")

		stop(t, old)
		r.round(t, current)
		old = r.serve(r.startPrevious(t, r.env))
		stop(t, current)
		r.round(t, old)
		current = r.serve(r.startCurrent(t, r.env))
		stop(t, old)
		r.round(t, current)
		r.require(t, "the newer build came back after the older one had run alone")
		t.Logf("the longest write of an issue took %s, and the longest wait until a build had taken a push %s", r.longest, r.slowPush)
		if r.longest > rollWriteWithin {
			t.Errorf("a write of an issue took %s, want %s at most", r.longest, rollWriteWithin)
		}

		stop(t, current)
		for _, process := range r.served {
			if lines := process.linesMatching(lineWant{what: "an SQL error", holds: func(line dispatchlog.Line) bool {
				return line.Level == "ERROR" && strings.Contains(line.Raw, "SQLSTATE") && line.Message != indexBuildFailedLine
			}}); len(lines) != 0 {
				t.Errorf("a build logged %d SQL errors:\n%s", len(lines), rawLines(lines))
			}
			if lines := missingObjectLines(process.Output.String()); len(lines) != 0 {
				t.Errorf("a build used an object that the schema lacks:\n%s", strings.Join(lines, "\n"))
			}
		}
		if ended := rollDeadlocks(t, r.database); ended != deadlocks {
			t.Errorf("PostgreSQL ended %d statements on a deadlock, want none", ended-deadlocks)
		}
	})
}

var missingObjectLine = regexp.MustCompile(`(?m)^.*SQLSTATE (?:42703|42704|42883|42P01).*$`)

func missingObjectLines(output string) []string {
	return slices.DeleteFunc(missingObjectLine.FindAllString(output, -1), func(line string) bool {
		return strings.Contains(line, indexBuildFailedLine)
	})
}

func newPullClaimsRoll(t *testing.T, earlier previousBuild) *pullClaimsRoll {
	t.Helper()
	b := unmigratedPair(t, earlier)
	_, pemText := githubtest.Key(t)
	r := &pullClaimsRoll{
		twoBuilds: b, github: &rulesetWakeGitHub{pulls: &windowOffGitHub{t: t}, required: []string{"build"}},
		publisher: connectEventPublisher(t, b.nats), heads: map[int]string{},
	}
	r.env = map[string]string{
		"DISPATCH_GITHUB_API_BASE":                  githubtest.Server(t, githubtest.Spec{Handle: r.answer}),
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1h",
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       "1h",
		"DISPATCH_PPROF_PORT":                       "0",
		"DISPATCH_APP_CLIENT_ID":                    "Iv1.pull-claims",
		"DISPATCH_APP_PEM_B64":                      pemText,
	}
	return r
}

func (r *pullClaimsRoll) answer(w http.ResponseWriter, request *http.Request) {
	if commits, ok := r.commits.Load(request.URL.Path); ok {
		_, _ = fmt.Fprint(w, commits)
		return
	}
	if pull := r.github.pulls.pull(request.URL.Path); pull != "" {
		_, _ = fmt.Fprint(w, pull)
		return
	}
	r.github.serve(w, request)
}

func (r *pullClaimsRoll) serve(process *dispatchProcess) *dispatchProcess {
	r.served = append(r.served, process)
	return process
}

func (r *pullClaimsRoll) round(t *testing.T, process *dispatchProcess) {
	t.Helper()
	number := len(r.named) + 1
	issue := fmt.Sprintf("ACME-%d", number)
	r.push(t, number, "opened", issue)
	if number > 1 {
		r.push(t, number-1, "synchronize", issue)
		r.named[number-2] = issue
	}
	r.named = append(r.named, issue)
	r.timed(func() {
		if made, _ := process.createIssueIn(t, "ACME", "The work", "The work."); made != issue {
			t.Fatalf("the new issue is %s, want %s", made, issue)
		}
	})
	changes := []map[string]string{{"repo": fmt.Sprintf("acme/elsewhere-%d", number)}}
	if number > 1 {
		changes = append(changes, map[string]string{"parent": "ACME-1"})
	}
	for _, change := range changes {
		r.timed(func() {
			process.call(t, http.MethodPatch, "/api/v1/issues/"+issue, jsonBody(t, change), http.StatusOK)
		})
	}
}

func (r *pullClaimsRoll) timed(write func()) {
	began := time.Now()
	write()
	r.longest = max(r.longest, time.Since(began))
}

func (r *pullClaimsRoll) push(t *testing.T, number int, action, issue string) {
	t.Helper()
	r.sent++
	head := fmt.Sprintf("%040x", r.sent)
	repo := map[string]any{"id": float64(1), "full_name": windowOffRepo, "name": windowOffName, "owner": map[string]any{"login": windowOffOwner}}
	pull := map[string]any{
		"id": float64(1_000_000_000 + number), "number": float64(number), "state": "open", "title": issue + ": the work", "body": "",
		"user": map[string]any{"login": "octocat"}, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", windowOffRepo, number),
		"head": map[string]any{"sha": head, "ref": fmt.Sprintf("branch-%d", number), "repo": map[string]any{"full_name": windowOffRepo}},
		"base": map[string]any{"ref": "main", "sha": windowOffBase, "repo": repo}, "draft": false, "merged": false,
		"updated_at": time.Date(2026, 1, 1, 0, r.sent, 0, 0, time.UTC).Format(time.RFC3339),
	}
	r.commits.Store(fmt.Sprintf("%s/pulls/%d/commits", windowOffRepoPath, number), jsonBody(t, []map[string]any{{
		"sha": head, "commit": map[string]any{"message": "the work\n\nIssue: " + issue, "author": map[string]any{"date": "2026-01-01T00:00:00Z"}},
	}}))
	r.github.pulls.answerPull(number, pull)
	body := map[string]any{"action": action, "number": float64(number), "repository": repo, "pull_request": pull}
	if action == "synchronize" {
		body["before"], body["after"] = r.heads[number], head
	}
	r.heads[number] = head
	id := fmt.Sprintf("pull-claims-%d", r.sent)
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: id, EventID: id, TraceID: id, Body: body}, "@legion")
	if len(envelopes) != 1 {
		t.Fatalf("the %s of #%d makes %d envelopes, want one", action, number, len(envelopes))
	}
	began := time.Now()
	ack, err := r.publisher.PublishAckWithin(t.Context(), envelopes[0])
	if err != nil {
		t.Fatalf("publish the %s of #%d: %v", action, number, err)
	}
	testwait.Until(t, fmt.Sprintf("a build to take the %s of #%d", action, number), func() (uint64, bool) {
		info, err := r.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			return 0, false
		}
		return info.AckFloor.Stream, info.AckFloor.Stream >= ack.Sequence
	})
	r.slowPush = max(r.slowPush, time.Since(began))
}

func (r *pullClaimsRoll) require(t *testing.T, when string) {
	t.Helper()
	if err := r.database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatalf("once %s: settle the marks: %v", when, err)
	}
	numbers := make([]int, len(r.named))
	for at := range numbers {
		numbers[at] = at + 1
	}
	var unlike, unclaimed string
	if err := r.database.Pool.QueryRow(t.Context(), pullClaimsUnlikeTheWords).Scan(&unlike); err != nil {
		t.Fatalf("once %s: compare the stored claims with the words: %v", when, err)
	}
	if err := r.database.Pool.QueryRow(t.Context(), pullsNotClaimedByTheirIssue, windowOffRepo, numbers, r.named).Scan(&unclaimed); err != nil {
		t.Fatalf("once %s: read the claims: %v", when, err)
	}
	if unlike != "" {
		t.Errorf("once %s, the stored claims are not those of the words:\n%s", when, unlike)
	}
	if unclaimed != "" {
		t.Errorf("once %s, the issue that its title names does not claim %s", when, unclaimed)
	}
}
