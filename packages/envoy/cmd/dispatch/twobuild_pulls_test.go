//go:build twobuild && testhooks

package main

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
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

var sqlStateOfAMissingObject = regexp.MustCompile(`SQLSTATE (?:42703|42704|42883|42P01)`)

type pullsRoll struct {
	*twoBuilds
	github    *rulesetWakeGitHub
	lists     sync.Map
	listed    atomic.Int64
	publisher *envoybustest.Client
	env       map[string]string
	served    []*dispatchProcess
	heads     map[int]string
	sent      int
	deadlocks int64
}

type pullEvent struct {
	number                       int
	action, head, title, message string
}

func newPullsRoll(t *testing.T, earlier previousBuild, reconcileEvery time.Duration) *pullsRoll {
	t.Helper()
	b := unmigratedPair(t, earlier)
	_, pemText := githubtest.Key(t)
	r := &pullsRoll{
		twoBuilds: b, github: &rulesetWakeGitHub{pulls: &windowOffGitHub{t: t}, required: []string{"build"}},
		publisher: connectEventPublisher(t, b.nats), heads: map[int]string{},
	}
	r.env = map[string]string{
		"DISPATCH_GITHUB_API_BASE":                  githubtest.Server(t, githubtest.Spec{Handle: r.answer}),
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": reconcileEvery.String(),
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       "1h",
		"DISPATCH_PPROF_PORT":                       "0",
		"DISPATCH_APP_CLIENT_ID":                    "Iv1.two-builds-pulls",
		"DISPATCH_APP_PEM_B64":                      pemText,
	}
	return r
}

func (r *pullsRoll) answer(w http.ResponseWriter, request *http.Request) {
	if list, ok := r.lists.Load(request.URL.Path); ok {
		r.listed.Add(1)
		_, _ = fmt.Fprint(w, list)
		return
	}
	if pull := r.github.pulls.pull(request.URL.Path); pull != "" {
		_, _ = fmt.Fprint(w, pull)
		return
	}
	r.github.serve(w, request)
}

func (r *pullsRoll) serve(process *dispatchProcess) *dispatchProcess {
	r.served = append(r.served, process)
	return process
}

func (r *pullsRoll) send(t *testing.T, event pullEvent) {
	t.Helper()
	r.sent++
	repo := map[string]any{"id": float64(1), "full_name": windowOffRepo, "name": windowOffName, "owner": map[string]any{"login": windowOffOwner}}
	state := "open"
	if event.action == "closed" {
		state = "closed"
	}
	pull := map[string]any{
		"id": float64(1_000_000_000 + event.number), "number": float64(event.number), "state": state, "title": event.title, "body": "",
		"user": map[string]any{"login": "octocat"}, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", windowOffRepo, event.number),
		"head": map[string]any{"sha": event.head, "ref": fmt.Sprintf("branch-%d", event.number), "repo": map[string]any{"full_name": windowOffRepo}},
		"base": map[string]any{"ref": "main", "sha": windowOffBase, "repo": repo}, "draft": false, "merged": false,
		"updated_at": time.Date(2026, 1, 1, 0, r.sent, 0, 0, time.UTC).Format(time.RFC3339),
	}
	if event.message != "" {
		r.lists.Store(fmt.Sprintf("%s/pulls/%d/commits", windowOffRepoPath, event.number), jsonBody(t, []map[string]any{{
			"sha": event.head, "commit": map[string]any{"message": event.message, "author": map[string]any{"date": "2026-01-01T00:00:00Z"}},
		}}))
	}
	r.github.pulls.answerPull(event.number, pull)
	body := map[string]any{"action": event.action, "number": float64(event.number), "repository": repo, "pull_request": pull}
	if event.action == "synchronize" {
		body["before"], body["after"] = r.heads[event.number], event.head
	}
	r.heads[event.number] = event.head
	id := fmt.Sprintf("two-builds-pulls-%d", r.sent)
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: id, EventID: id, TraceID: id, Body: body}, "@legion")
	if len(envelopes) != 1 {
		t.Fatalf("the %s of #%d makes %d envelopes, want one", event.action, event.number, len(envelopes))
	}
	ack, err := r.publisher.PublishAckWithin(t.Context(), envelopes[0])
	if err != nil {
		t.Fatalf("publish the %s of #%d: %v", event.action, event.number, err)
	}
	testwait.Until(t, fmt.Sprintf("a build to take the %s of #%d", event.action, event.number), func() (uint64, bool) {
		info, err := r.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			return 0, false
		}
		return info.AckFloor.Stream, info.AckFloor.Stream >= ack.Sequence
	})
}

func (r *pullsRoll) requireNoErrors(t *testing.T) {
	t.Helper()
	for _, process := range r.served {
		if lines := process.linesMatching(lineWant{what: "an SQL error", holds: func(line dispatchlog.Line) bool {
			return line.Level == "ERROR" && strings.Contains(line.Raw, "SQLSTATE") && line.Message != indexBuildFailedLine
		}}); len(lines) != 0 {
			t.Errorf("a build logged %d SQL errors:\n%s", len(lines), rawLines(lines))
		}
		if lines := process.linesMatching(lineWant{what: "an object that the schema lacks", holds: func(line dispatchlog.Line) bool {
			return sqlStateOfAMissingObject.MatchString(line.Raw) && line.Message != indexBuildFailedLine
		}}); len(lines) != 0 {
			t.Errorf("a build used an object that the schema lacks:\n%s", rawLines(lines))
		}
	}
	if ended := rollDeadlocks(t, r.database); ended != r.deadlocks {
		t.Errorf("PostgreSQL ended %d statements on a deadlock, want none", ended-r.deadlocks)
	}
}
