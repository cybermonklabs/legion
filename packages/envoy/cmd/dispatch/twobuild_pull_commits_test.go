//go:build twobuild && testhooks

package main

import (
	"fmt"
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

const replacedCommitsOfThePulls = `
	select coalesce(string_agg(format('#%s left %s at minute %s', number, left(head_sha, 4), minute), E'\n' order by number, minute), '')
	from (select distinct number, head_sha, extract(minute from left_event_at)::int as minute from pull_request_item_heads where repo = $1 and left_at is not null) replaced`

type pullCommitsRoll struct {
	*twoBuilds
	github    *rulesetWakeGitHub
	publisher *envoybustest.Client
	env       map[string]string
	served    []*dispatchProcess
	heads     map[int]string
	minute    int
}

func TestTwoBuildsKeepTheEarlierCommitsOfAPullRequest(t *testing.T) { //nolint:paralleltest // it starts this tree's process while the earlier build's runs, with no slots reserved (dispatchSlots.reserve), which processSlots.poolSlot allows only a test that runs alone.
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		github := &rulesetWakeGitHub{pulls: &windowOffGitHub{t: t}, required: []string{"build"}}
		b := unmigratedPair(t, earlier)
		_, pemText := githubtest.Key(t)
		r := &pullCommitsRoll{twoBuilds: b, github: github, publisher: connectEventPublisher(t, b.nats), heads: map[int]string{}, env: map[string]string{
			"DISPATCH_GITHUB_API_BASE": githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, request *http.Request) {
				if pull := github.pulls.pull(request.URL.Path); pull != "" {
					_, _ = fmt.Fprint(w, pull)
					return
				}
				github.serve(w, request)
			}}),
			"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1h",
			"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       "1h",
			"DISPATCH_PPROF_PORT":                       "0",
			"DISPATCH_APP_CLIENT_ID":                    "Iv1.pull-commits",
			"DISPATCH_APP_PEM_B64":                      pemText,
		}}
		commit := func(digit string) string { return strings.Repeat(digit, 40) }
		old := r.serve(r.startPrevious(t, r.env))
		deadlocks := rollDeadlocks(t, r.database)

		r.send(t, 7, "opened", commit("1"))
		r.send(t, 7, "synchronize", commit("2"))
		page := lanePage(t)
		step := startLaneMigrate(t, r.executable, r.databaseURL(t), page, nil)
		r.send(t, 7, "synchronize", commit("3"))
		requireLaneMigrate(t, r.database, page, step)
		r.send(t, 7, "synchronize", commit("4"))
		r.require(t, "the older build took each push", "#7 left 1111 at minute 2", "#7 left 2222 at minute 3", "#7 left 3333 at minute 4")

		current := r.serve(r.startCurrent(t, r.env))
		r.send(t, 7, "synchronize", commit("5"))
		r.send(t, 8, "opened", commit("a"))
		r.send(t, 8, "synchronize", commit("b"))
		both := []string{"#7 left 1111 at minute 2", "#7 left 2222 at minute 3", "#7 left 3333 at minute 4", "#7 left 4444 at minute 5"}
		r.require(t, "both builds ran", append(both, "#8 left aaaa at minute 7")...)
		r.send(t, 8, "closed", commit("b"))
		r.send(t, 8, "reopened", commit("b"))
		r.require(t, "#8 was closed and opened again", both...)

		stop(t, old)
		r.send(t, 7, "synchronize", commit("1"))
		r.send(t, 7, "synchronize", commit("6"))
		r.require(t, "the newer build alone took a push back to the first commit and one away from it",
			"#7 left 2222 at minute 3", "#7 left 3333 at minute 4", "#7 left 4444 at minute 5", "#7 left 5555 at minute 10", "#7 left 1111 at minute 11")

		old = r.serve(r.startPrevious(t, r.env))
		stop(t, current)
		r.send(t, 7, "synchronize", commit("7"))
		r.require(t, "the older build alone took a push",
			"#7 left 2222 at minute 3", "#7 left 3333 at minute 4", "#7 left 4444 at minute 5", "#7 left 5555 at minute 10", "#7 left 1111 at minute 11", "#7 left 6666 at minute 12")

		stop(t, old)
		for _, process := range r.served {
			if lines := process.linesMatching(lineWant{what: "an SQL error", holds: func(line dispatchlog.Line) bool {
				return line.Level == "ERROR" && strings.Contains(line.Raw, "SQLSTATE") && line.Message != indexBuildFailedLine
			}}); len(lines) != 0 {
				t.Errorf("a build logged %d SQL errors:\n%s", len(lines), rawLines(lines))
			}
		}
		if ended := rollDeadlocks(t, r.database); ended != deadlocks {
			t.Errorf("PostgreSQL ended %d statements on a deadlock, want none", ended-deadlocks)
		}
	})
}

func (r *pullCommitsRoll) serve(process *dispatchProcess) *dispatchProcess {
	r.served = append(r.served, process)
	return process
}

func (r *pullCommitsRoll) send(t *testing.T, number int, action, head string) {
	t.Helper()
	r.minute++
	repo := map[string]any{"id": float64(1), "full_name": windowOffRepo, "name": windowOffName, "owner": map[string]any{"login": windowOffOwner}}
	state := "open"
	if action == "closed" {
		state = "closed"
	}
	pull := map[string]any{
		"id": float64(1_000_000_000 + number), "number": float64(number), "state": state, "title": "The work", "body": "",
		"user": map[string]any{"login": "octocat"}, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", windowOffRepo, number),
		"head": map[string]any{"sha": head, "ref": fmt.Sprintf("branch-%d", number), "repo": map[string]any{"full_name": windowOffRepo}},
		"base": map[string]any{"ref": "main", "sha": windowOffBase, "repo": repo}, "draft": false, "merged": false,
		"updated_at": time.Date(2026, 1, 1, 0, r.minute, 0, 0, time.UTC).Format(time.RFC3339),
	}
	r.github.pulls.answerPull(number, pull)
	body := map[string]any{"action": action, "number": float64(number), "repository": repo, "pull_request": pull}
	if action == "synchronize" {
		body["before"], body["after"] = r.heads[number], head
	}
	r.heads[number] = head
	id := fmt.Sprintf("pull-commits-%d", r.minute)
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: id, EventID: id, TraceID: id, Body: body}, "@legion")
	if len(envelopes) != 1 {
		t.Fatalf("the %s of #%d makes %d envelopes, want one", action, number, len(envelopes))
	}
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
}

func (r *pullCommitsRoll) require(t *testing.T, when string, want ...string) {
	t.Helper()
	var replaced string
	if err := r.database.Pool.QueryRow(t.Context(), replacedCommitsOfThePulls, windowOffRepo).Scan(&replaced); err != nil {
		t.Fatalf("once %s: read the replaced commits: %v", when, err)
	}
	if wanted := strings.Join(want, "\n"); replaced != wanted {
		t.Errorf("once %s, the items say\n%s\nwant\n%s", when, replaced, wanted)
	}
	var apart int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_former_heads_apart()`).Scan(&apart); err != nil || apart != 0 {
		t.Errorf("once %s, the two places disagree about %d commits (%v), want none", when, apart, err)
	}
}
