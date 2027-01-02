//go:build twobuild && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// TestZZTesterGitHubEventsAfterTheDrop: an earlier build takes a pull request and a CI job of GitHub before the tables go,
// after, beside the head and alone again, and each build reads what the other took.
func TestZZTesterGitHubEventsAfterTheDrop(t *testing.T) {
	ztEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		b := ztPair(t, earlier)
		makeCIStateBucket(t, b.nats)
		github := &rulesetWakeGitHub{pulls: &windowOffGitHub{t: t}, required: []string{"build"}}
		api := githubtest.Server(t, githubtest.Spec{Handle: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if pull := github.pulls.pull(r.URL.Path); r.Method == http.MethodGet && pull != "" {
				_, _ = fmt.Fprint(w, pull)
				return
			}
			github.serve(w, r)
		})})
		_, pemText := githubtest.Key(t)
		env := map[string]string{
			"DISPATCH_GITHUB_API_BASE":                  api,
			"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": windowOffDeliveryReconcileInterval.String(),
			"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       "2s",
			"DISPATCH_TEST_RECONCILE_AT_START":          "1",
			"DISPATCH_PPROF_PORT":                       "0",
			"DISPATCH_APP_CLIENT_ID":                    "Iv1.ruleset-wake",
			"DISPATCH_APP_PEM_B64":                      pemText,
			"DISPATCH_MERGE_WINDOW_REPOS":               windowOffRepo,
			"DISPATCH_MERGE_WINDOW_WORKER_URL":          listenWindowOffWorker(t, cleanConflictWorker()),
		}
		old := b.startPrevious(t, env)
		kept := ztWrite(t, b, old, "Kept")
		ztSeed(t, b, kept.project, kept.spec)
		old.createProject(t, "ACME", "Acme")
		old.call(t, http.MethodPatch, "/api/v2/projects/ACME", jsonBody(t, map[string]string{"default_repository": windowOffRepo}), http.StatusOK)
		issue := createLegionIssue(t, old, "ACME", "Window test")

		publisher := connectEventPublisher(t, b.nats)
		bound := func(when string) {
			t.Helper()
			testwait.Eventually(t, when+": the two intakes to bind", func() bool {
				pulls, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
				if err != nil || !pulls.PushBound {
					return false
				}
				_, err = publisher.JS().ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
				return err == nil
			})
		}
		var taken []int
		take := func(when string, number int, readers ...*dispatchProcess) {
			t.Helper()
			bound(when)
			sha := strings.Repeat(fmt.Sprintf("%x", number), 40)
			ztPublishPull(t, publisher, github.pulls, number, issue, sha)
			ztPublishJob(t, publisher, number, sha)
			testwait.Eventually(t, when+": the pull request", func() bool {
				return ztOne[bool](t, b, `select exists (select from pull_request_heads where repo = $1 and number = $2 and head_sha = $3 and state = 'open' and issue_key = $4)`, windowOffRepo, number, sha, issue)
			})
			testwait.Eventually(t, when+": the CI job", func() bool {
				return ztOne[bool](t, b, `select exists (select from ci_workflow_jobs where job_id = $1 and repo = $2 and head_sha = $3 and conclusion = 'success')`, 700+number, windowOffRepo, sha)
			})
			taken = append(taken, number)
			for _, p := range readers {
				name := when + ": the " + b.buildName(p)
				listed := string(p.call(t, http.MethodGet, "/api/v2/issues/"+issue+"/pull-requests", "", http.StatusOK))
				for _, one := range taken {
					if !strings.Contains(listed, fmt.Sprintf(`"number":%d,`, one)) && !strings.Contains(listed, fmt.Sprintf(`"number":%d}`, one)) {
						t.Errorf("%s lists no pull request %d: %.600s", name, one, listed)
					}
				}
				for _, one := range taken {
					path := fmt.Sprintf("/api/v2/ci-verification?issue=%s&owner=%s&repo=%s&number=%d&sha=%s", issue, windowOffOwner, windowOffName, one, strings.Repeat(fmt.Sprintf("%x", one), 40))
					if answer := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
						t.Errorf("%s: the CI of pull request %d: %s", name, one, answer)
					} else if one == taken[0] || one == number {
						t.Logf("READ %s: the CI of pull request %d: %.260s", name, one, answer.body)
					}
				}
				t.Logf("READ %s lists pull requests %v of %s", name, taken, issue)
			}
		}

		take("before the tables go", 7, old)
		if stand := ztStanding(t, b); stand != 7 {
			t.Fatalf("%d of the tables stand before the change, want 7", stand)
		}
		b.migrateLane(t, b.executable)
		if stand := ztStanding(t, b); stand != 0 {
			t.Fatalf("%d of the tables stand", stand)
		}
		take("after the tables went", 8, old)
		current := b.startCurrent(t, env)
		take("beside the head", 9, old, current)
		stop(t, old)
		ztDatabaseErrors(t, "earlier build", old)
		take("the head alone", 10, current)
		stop(t, current)
		ztDatabaseErrors(t, "current build", current)
		finishLaneMigrate(t, startLaneMigrate(t, b.build.executable(), b.databaseURL(t), b.build.path("web"), nil), 0)
		again := b.startPrevious(t, env)
		take("the earlier build alone again", 11, again)
		ztRead(t, b, again, kept)
		time.Sleep(3 * windowOffDeliveryReconcileInterval)
		stop(t, again)
		ztDatabaseErrors(t, "earlier build alone again", again)
		t.Logf("GitHub requests the fixture did not answer: %v", len(github.unanswered()))
	})
	t.Run("fails on purpose so that Bazel prints the log", func(t *testing.T) { t.Error("on purpose") })
}

func ztPublishPull(t *testing.T, publisher *envoybustest.Client, github *windowOffGitHub, number int, issue, sha string) {
	t.Helper()
	repo := map[string]any{"id": float64(1), "full_name": windowOffRepo, "name": windowOffName, "owner": map[string]any{"login": windowOffOwner}}
	now := time.Now().UTC().Format(time.RFC3339)
	pull := map[string]any{
		"number": float64(number), "state": "open", "title": issue + ": Window test", "user": map[string]any{"login": "octocat"}, "body": "Dispatch: " + issue,
		"created_at": now, "updated_at": now,
		"head": map[string]any{"sha": sha, "ref": fmt.Sprintf("feature-%d", number), "repo": repo}, "base": map[string]any{"ref": "main", "repo": repo},
	}
	github.answerPull(number, pull)
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: fmt.Sprintf("zt-pr-%d", number), EventID: fmt.Sprintf("zt-event-%d", number), TraceID: fmt.Sprintf("zt-trace-%d", number),
		Body: map[string]any{"action": "opened", "number": float64(number), "repository": repo, "pull_request": pull},
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("want one envelope for pull request %d, got %+v", number, items)
	}
	if _, err := publisher.PublishAckWithin(testwait.Context(t), items[0]); err != nil {
		t.Fatalf("publish %s: %v", items[0].Topic, err)
	}
}

func ztPublishJob(t *testing.T, publisher *envoybustest.Client, number int, sha string) {
	t.Helper()
	subject := contracts.GitHubCICopyReferenceStreamSubject(contracts.GithubCICopySubject(windowOffOwner, windowOffName, "workflow_job", "completed"))
	id := fmt.Sprintf("zt-ci-%d", number)
	payload, err := json.Marshal(map[string]any{"action": "completed", "repository": map[string]any{"full_name": windowOffRepo}, "workflow_job": map[string]any{
		"id": 700 + number, "run_id": 70 + number, "run_attempt": 1, "name": "build", "head_sha": sha, "status": "completed", "conclusion": "success",
	}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(contracts.Envelope{
		EventID: "event-" + id, Source: "github", SourceEventID: id, Topic: subject,
		DedupeKey: contracts.GithubCICopyDedupeKey(id), IssuedAt: time.Now().UnixMilli(), PayloadSummary: "workflow_job", Payload: string(payload),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publisher.JS().PublishMsg(&natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{id}}}); err != nil {
		t.Fatalf("publish a CI job: %v", err)
	}
}
