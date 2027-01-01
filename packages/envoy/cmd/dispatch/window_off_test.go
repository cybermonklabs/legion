package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	windowOffOwner                     = "acme"
	windowOffName                      = "window"
	windowOffRepo                      = windowOffOwner + "/" + windowOffName
	windowOffRepoPath                  = "/repos/" + windowOffRepo
	windowOffHead                      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	windowOffBase                      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	windowOffDeliveryReconcileInterval = 5 * time.Second
	windowOffQueueRead                 = "POST /graphql (merge queue)"
	windowOffMetadataRead              = "GET " + windowOffRepoPath
	windowOffContentsProfile           = "EXAMPLE_GITHUB_CONTENTS_READ"
	windowOffContentsToken             = "test-window-contents-token"
	windowOffConflictFile              = "shared.txt"
	windowOffQueueState                = "AWAITING_CHECKS"
	windowOffConflictAnswered          = "worker answered the conflict"
	windowOffBaseAnswered              = "worker answered the heads against main"
	windowOffContentsFetch             = "origin accepted a contents-token upload-pack"
	windowOffReaderFetchDenied         = "origin denied a reader-token fetch"
	windowOffReadinessRead             = "POST /graphql (readiness)"
	windowOffRepositoryID              = 1
	windowOffPullID                    = 9007199254740993
)

// TestWindowWithNoRepositoryPostsNothing: with acme/window named, the window reads the merge
// queue and the branch rules, asks GitHub the App of build run 1, which Dispatch's CI record holds
// with no App id while GitHub's rollup shows App 15368's later run 7001, and posts its check. With
// no repository named, Dispatch records the default branch and makes no window request. Fails when
// the named window posts no check, or holds the head checks behind run 1 without asking its App,
// or when Dispatch makes a window request with no repository named.
func TestWindowWithNoRepositoryPostsNothing(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal("the merge window test needs its declared database")
	}
	t.Parallel()
	t.Run("repository_named", func(t *testing.T) {
		t.Parallel()
		process, github, _ := startWindowOffRun(t, true, false)
		rules := "GET " + windowOffRepoPath + "/rules/branches/main"
		app := "GET " + windowOffRepoPath + "/check-runs/1"
		post := "POST " + windowOffRepoPath + "/check-runs (" + checknames.MergeWindowCheck + ")"
		testwait.Until(t, "the named repository's queue read, rules read, read of build run 1's App and posted check", func() (withOutput[[]string], bool) {
			got := github.requests(true)
			return readWith(got, process.Output), slices.Contains(got, windowOffQueueRead) && slices.Contains(got, rules) && slices.Contains(got, app) &&
				slices.Contains(got, post)
		})
		if evaluator, reconcile := windowLoops(t, process); !evaluator || !reconcile {
			t.Fatalf("with %s named, merge-window evaluator running = %t, reconcile running = %t; want both", windowOffRepo, evaluator, reconcile)
		}
	})
	t.Run("no_repository_named", func(t *testing.T) {
		t.Parallel()
		process, github, database := startWindowOffRun(t, false, false)
		if evaluator, _ := windowLoops(t, process); evaluator {
			t.Fatal("the merge-window evaluator ran with no repository named")
		}
		testwait.Eventually(t, "the delivery reconcile to complete a pass", func() bool {
			return strings.Contains(process.Output.String(), "dispatch delivery: delivery is not configured")
		})
		for _, request := range github.requests(false) {
			if strings.Contains(request, "/actions/workflows/.github/workflows/ci-results") && strings.HasSuffix(request, "/runs") {
				t.Errorf("delivery reconcile listed a retired CI-results workflow: %s", request)
			}
		}
		testwait.Until(t, "the metadata read to record the default branch", func() (withOutput[string], bool) {
			var branch string
			err := database.Pool.QueryRow(t.Context(), `select coalesce((
				select default_branch from repository_default_branches where repo = $1), '')`, windowOffRepo).Scan(&branch)
			requests := github.requests(false)
			return readWith(fmt.Sprintf("branch=%q requests=%q err=%v", branch, requests, err), process.Output),
				err == nil && branch == "main" && slices.Contains(requests, windowOffMetadataRead)
		})
		process.Terminate(t)
		process.WaitExit(t, "the server to finish processing with no repository configured")
		if got := github.requests(true); len(got) != 0 {
			t.Fatalf("GitHub saw window requests with no repository named: %q", got)
		}
		t.Log("Dispatch recorded the repository metadata and made no merge-window requests")
	})
}

// TestWindowRunsOnScopedBrokerReadsWithoutAnAppKey: with no App key, the window reads acme/window
// through the broker's scoped reader grant. The open pull requests' events carry GitHub's ids, and
// ACME records acme/window's id, so #7 and #8 carry their issues' ranks: #8 (ACME-2, rank T) is
// queued and ready above #7 (ACME-1, rank U), and under R12 it holds #7 where the two conflict. So
// the window asks the conflict worker about the pair, and the worker fetches with the Contents
// grant and answers a conflict in shared.txt. Fails when the window sends the worker no question,
// sends it the reader token, or makes a request outside its grant.
func TestWindowRunsOnScopedBrokerReadsWithoutAnAppKey(t *testing.T) {
	t.Parallel()
	process, github, database := startWindowOffRun(t, true, true)
	if evaluator, reconcile := windowLoops(t, process); !evaluator || !reconcile {
		t.Fatalf("broker-only window evaluator running = %t, reconcile running = %t", evaluator, reconcile)
	}
	kept := windowOffPullRequestEnvelope(t, github, 9, "closed", "ACME-2", "kept", strings.Repeat("9", 40))
	readBefore := len(github.readsOfNoWindow())
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_settings (deploy_repo, deploy_workflow_path, production_job_names, pr_checks_workflow_path, population_authors, updated_by)
		values ('acme/window', '.github/workflows/deploy.yaml', array['deploy'], '.github/workflows/checks.yaml', array['octocat'], '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatalf("store the delivery settings: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, owed_since) values
		('a-merge', $1, $2, 'pr', 'closed', now()),
		('a-push', 'notifications.github.acme.window.push', $3, 'push', '', now()),
		('an-old-push', 'notifications.github.acme.window.push', $3, 'push', '', now() - interval '28 days 1 minute')`,
		kept.Topic, kept.Payload, `{"kind":"push","repo":"acme/window","ref":"refs/heads/gone","after":"cafef00d"}`); err != nil {
		t.Fatalf("keep the events: %v", err)
	}
	testwait.Until(t, "a pass without an App key to apply or expire the kept events", func() (withOutput[int], bool) {
		var saved int
		err := database.Pool.QueryRow(t.Context(), `select count(*) from delivery_owed_envelopes`).Scan(&saved)
		return readWith(saved, process.Output), err == nil && saved == 0
	})
	var state string
	var timeline bool
	if err := database.Pool.QueryRow(t.Context(), `
		select state, exists (select from delivery_pull_requests d where d.repo = h.repo and d.number = h.number)
		from pull_request_heads h where repo = $1 and number = 9`, windowOffRepo).Scan(&state, &timeline); err != nil || state != "merged" || !timeline {
		t.Fatalf("the head of the kept merge is %q and its timeline row is stored %t, %v; want merged, and the row", state, timeline, err)
	}
	for _, read := range github.readsOfNoWindow()[readBefore:] {
		if read != windowOffMetadataRead && !strings.HasPrefix(read, "GET "+windowOffRepoPath+"/pulls/") {
			t.Errorf("a pass without an App key asked GitHub for %s, which no kept event needs", read)
		}
	}
	settingsReadLine := logLine("dispatch delivery: deploy_repo setting")
	process.awaitLinesQueuedSoFar(t)
	if process.loggedLine(settingsReadLine) {
		t.Fatal("Dispatch logged a delivery settings refusal before the fixture wrote the invalid repository")
	}
	if _, err := database.Pool.Exec(t.Context(), `
		update delivery_settings set deploy_repo = 'invalid-repository'`); err != nil {
		t.Fatalf("write the invalid delivery settings after the broker-backed intake started: %v", err)
	}
	process.awaitLoggedLine(t, settingsReadLine)
	process.Terminate(t)
	process.WaitExit(t, "Dispatch to finish all GitHub activity with the scoped broker grants")
	if got := github.refusedRequests(); len(got) != 0 {
		t.Fatalf("Dispatch attempted requests outside its GitHub read boundary: %q", got)
	}
}

func (g *windowOffGitHub) waitForBrokerRead(t *testing.T, database *store.Store, publisher *envoybustest.Client) {
	t.Helper()
	f := g.broker
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	reviewPublished := false
	// last is the newest read that answered: the read after the deadline fails on the ended context,
	// so a failure names what the window had stored by then, not that read's error.
	var last struct {
		metadataBranch, windowBranch, base, readinessText, queueText string
		complete, queue, pull, readiness                             bool
	}
	var lastErr error
	for {
		var metadataBranch, windowBranch, base, readinessText, queueText string
		var complete, queue, pull, readiness bool
		err := database.Pool.QueryRow(ctx, `
			select b.default_branch, w.default_branch, w.base_sha, w.complete_read_at is not null,
				coalesce(q.entries = jsonb_build_array(jsonb_build_object('number', 8,
					'head', $4::text, 'group', $5::text, 'position', 1, 'state', 'AWAITING_CHECKS')), false)
					and exists (select from merge_window_merge_groups g where g.repo = b.repo
						and g.head_sha = $5 and g.base_sha = $2 and g.destroyed_at is null),
				coalesce(h.state = 'open' and h.base_ref = 'main' and h.head_sha = $4
					and peer.queued and peer.queue_head = $4 and peer.head_sha = $4, false),
				coalesce(subject.head_sha = $3 and subject.github_readiness @> jsonb_build_object(
					'head', $3::text, 'base', $2::text, 'base_ref', 'main', 'review', 'APPROVED',
					'conflict', 'MERGEABLE',
					'repository_id', 1, 'pull_id', 9007199254740993,
					'rules', '{"ref":"main","required":["gate"],"checks":{"CheckApps":{"gate":[15368]},"MergeQueue":true}}'::jsonb)
					and not subject.github_readiness ?| array['head_approvals', 'all_approvals_current', 'merge_commit', 'merge_checks', 'mergeability_pending']
					and subject.github_readiness->'head_checks' = jsonb_build_object('commit', $3::text,
						'contexts', jsonb_build_array(
							jsonb_build_object('name', 'gate', 'app', 15368, 'run', 7001, 'state', 'COMPLETED',
								'conclusion', 'SUCCESS', 'at', $6::text),
							jsonb_build_object('name', 'gate', 'state', 'SUCCESS', 'at', $6::text))), false),
				coalesce(subject.github_readiness::text, ''), coalesce(q.entries::text, '')
			from repository_default_branches b join merge_window_repositories w using (repo)
			left join merge_window_queues q using (repo)
			left join pull_request_heads h on h.repo = b.repo and h.number = 8
			left join pull_request_window_facts peer on peer.repo = b.repo and peer.number = 8
			left join pull_request_window_facts subject on subject.repo = b.repo and subject.number = 7
			where b.repo = $1`, windowOffRepo, f.base, f.head, f.peer, f.group, f.at).
			Scan(&metadataBranch, &windowBranch, &base, &complete, &queue, &pull, &readiness, &readinessText, &queueText)
		if err == nil {
			last.metadataBranch, last.windowBranch, last.base = metadataBranch, windowBranch, base
			last.readinessText, last.queueText = readinessText, queueText
			last.complete, last.queue, last.pull, last.readiness = complete, queue, pull, readiness
		} else if ctx.Err() == nil {
			lastErr = err
		}
		if err == nil && complete && windowBranch == "main" && base == f.base && !readiness && !reviewPublished {
			g.publishBrokerReview(ctx, publisher)
			reviewPublished = true
		}
		if refused := g.refusedRequests(); len(refused) != 0 {
			t.Fatalf("Dispatch attempted a request outside its GitHub read boundary: %q", refused[0])
		}
		requests := g.requests(false)
		seen := []string{
			windowOffMetadataRead, windowOffQueueRead, "GET " + windowOffRepoPath + "/rules/branches/main",
			windowOffReadinessRead, windowOffReaderFetchDenied, windowOffContentsFetch, windowOffBaseAnswered, windowOffConflictAnswered,
		}
		missing := slices.DeleteFunc(seen, func(want string) bool { return slices.Contains(requests, want) })
		if err == nil && metadataBranch == "main" && windowBranch == "main" && base == f.base &&
			complete && queue && pull && readiness && len(missing) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			recent := requests[max(0, len(requests)-8):]
			t.Fatalf("broker window, as last read: metadata branch=%q window branch=%q base=%q complete=%t queue=%t peer=%t readiness=%t missing=%q recent=%q review published=%t; stored queue %s; #7's stored readiness %s; last read error before the deadline: %v",
				last.metadataBranch, last.windowBranch, last.base, last.complete, last.queue, last.pull, last.readiness, missing, recent, reviewPublished, last.queueText, last.readinessText, lastErr)
		case <-ticker.C:
		}
	}
}

func windowTestReadBroker(t *testing.T, podToken string) string {
	t.Helper()
	const target = "https://github.com/" + windowOffRepo
	writeGrant := func(w http.ResponseWriter, profile, token string, installation int) {
		value := fmt.Sprintf(`{"installations":{"acme":{"installation_id":%d,"token":%q,"expires_at":%q}}}`,
			installation, token, time.Now().Add(time.Hour).Format(time.RFC3339))
		writeComparisonBrokerAnswer(t, w, map[string]any{"locations": []string{target},
			"values": map[string]string{profile: value}})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/launcher-credentials/token":
			body := readComparisonBrokerBody(t, r)
			claims, err := ciphertest.VerifyRequestObject(body["request"], "http://"+r.Host, time.Minute, time.Now())
			if err != nil || body["token"] != podToken || claims.Service() != comparisonTestService {
				t.Errorf("the launch did not authenticate the configured broker service: %v", err)
				http.Error(w, "invalid launch", http.StatusForbidden)
				return
			}
			fmt.Fprint(w, `{"credential_id":"window-reader"}`)
		case "POST /v1/enrollments":
			body := readComparisonBrokerBody(t, r)
			if body["pod_token"] != podToken || body["runtime_id"] != "pod-uid" || r.Header.Get("Proof") == "" {
				t.Error("the broker enrollment did not identify the projected pod")
				http.Error(w, "invalid enrollment", http.StatusForbidden)
				return
			}
			writeComparisonBrokerAnswer(t, w, map[string]any{"enrollment_id": "window-pod", "lease_expires_at": time.Now().Add(time.Hour)})
		case "POST /v1/requests":
			body := readComparisonBrokerBody(t, r)
			claims, err := ciphertest.VerifyRequestObject(body["request"], "http://"+r.Host, time.Minute, time.Now())
			if err != nil || len(claims.Details) != 1 || r.Header.Get("Proof") == "" ||
				!slices.Equal(claims.Details[0].Locations, []string{target}) {
				t.Error("the window did not sign a grant for the exact repository")
				http.Error(w, "invalid request", http.StatusForbidden)
				return
			}
			switch claims.Details[0].Identifier {
			case comparisonTestProfile:
				fmt.Fprintf(w, `{"state":"granted","request_id":"window-reader","grant_id":%q}`, comparisonGrantID)
			case windowOffContentsProfile:
				fmt.Fprintf(w, `{"state":"granted","request_id":"window-contents","grant_id":%q}`, comparisonNextGrantID)
			default:
				t.Error("the window requested an unexpected grant profile")
				http.Error(w, "invalid profile", http.StatusForbidden)
			}
		case "POST /v1/grants/" + comparisonGrantID + "/values":
			writeGrant(w, comparisonTestProfile, comparisonTestToken, 987)
		case "POST /v1/grants/" + comparisonNextGrantID + "/values":
			writeGrant(w, windowOffContentsProfile, windowOffContentsToken, 988)
		default:
			t.Errorf("unexpected broker request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func windowLoops(t *testing.T, process *dispatchProcess) (evaluator, reconcile bool) {
	t.Helper()
	running := process.goroutines(t)
	return len(holding(running, "/mergewindow.Run(")) != 0, len(holding(running, "/delivery.(*WindowReconcile).Run(")) != 0
}

func startWindowOffRun(t *testing.T, enabled, brokerRead bool) (*dispatchProcess, *windowOffGitHub, *store.Store) {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, default_repo)
		values ('ACME', 'Acme', 'alice', 'acme/window');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('ACME-1', 'ACME', 1, 'Window test', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed the issue for pull request attribution: %v", err)
	}
	handled := make(chan struct{})
	github := &windowOffGitHub{t: t, handled: handled}
	subjectHead := windowOffHead
	if brokerRead {
		github.broker = newWindowOffBrokerFixture(t)
		subjectHead = github.broker.head
		if _, err := database.Pool.Exec(t.Context(), `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('ACME-2', 'ACME', 2, 'Queued peer', '{"kind":"user","id":"alice"}', 'T')`); err != nil {
			t.Fatalf("seed the issue for the queued peer: %v", err)
		}
		if _, err := database.Pool.Exec(t.Context(), `
			insert into project_repository_ids (project, repo, repository_id) values ('ACME', $1, $2)`,
			windowOffRepo, windowOffRepositoryID); err != nil {
			t.Fatalf("record GitHub's id of %s for ACME: %v", windowOffRepo, err)
		}
	}
	_, natsURL := testnats.Start(t)
	ci := makeCIStateBucket(t, natsURL)
	if brokerRead {
		for i, head := range []string{subjectHead, github.broker.peer} {
			if _, err := ci.Record(t.Context(), contracts.CIObservation{
				Owner: windowOffOwner, Repo: windowOffName, Number: fmt.Sprint(7 + i), SHA: head,
				AppID: "15368", CheckName: "gate", CheckRunID: uint64(7001 + i*2),
				Status: "completed", Conclusion: "success", ObservedAt: github.broker.at, CompletedAt: github.broker.at,
			}); err != nil {
				t.Fatalf("record the passing gate for pull #%d: %v", 7+i, err)
			}
		}
	} else if _, err := ci.Record(t.Context(), contracts.CIObservation{
		Owner: windowOffOwner, Repo: windowOffName, Number: "7", SHA: windowOffHead, CheckName: "build",
		CheckRunID: 1, Status: "completed", Conclusion: "success", ObservedAt: time.Now().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("record a passing build for the pull request head: %v", err)
	}
	publisher := connectEventPublisher(t, natsURL)

	handler := http.HandlerFunc(github.serve)
	env := map[string]string{
		"DISPATCH_GITHUB_API_BASE":                  githubtest.Server(t, githubtest.Spec{Handle: handler}),
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": windowOffDeliveryReconcileInterval.String(),
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       "1h",
		// Run the delivery reconcile at startup to include its requests in the probe.
		"DISPATCH_TEST_RECONCILE_AT_START": "1",
		"DISPATCH_PPROF_PORT":              "0",
	}
	if brokerRead {
		podToken := comparisonPodToken("window-reader")
		env["DISPATCH_SERVER_URL"] = "http://127.0.0.1"
		env["DISPATCH_AGENT_SECRETS_URL"] = windowTestReadBroker(t, podToken)
		env["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = writeFile(t, "projected-window-token", podToken)
		env["DISPATCH_GITHUB_READ_BROKER_PROFILE"] = comparisonTestProfile
		env["DISPATCH_GITHUB_READ_REPOSITORY"] = windowOffRepo
		env["DISPATCH_GITHUB_READ_BROKER_SERVICE"] = comparisonTestService
		env["DISPATCH_TEST_LEASE_INTERVAL"] = "2s"
		env["DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE"] = windowOffContentsProfile
	} else {
		_, pemText := githubtest.Key(t)
		env["DISPATCH_APP_CLIENT_ID"] = "Iv1.window-off"
		env["DISPATCH_APP_PEM_B64"] = pemText
	}
	if enabled {
		env["DISPATCH_MERGE_WINDOW_REPOS"] = windowOffRepo
		if brokerRead {
			github.checkReadBoundary(t, env["DISPATCH_GITHUB_API_BASE"])
			env["DISPATCH_MERGE_WINDOW_WORKER_URL"] = github.startBrokerWorker(t)
			boot := resolveWith(t, mapWithout(env, testSettingNames...))
			for _, source := range []struct {
				name string
				read func(context.Context, string, string) (string, int64, time.Time, error)
			}{
				{"reader", boot.ResultsGitHubTokenSource},
				{"Contents", boot.MergeWindowContentsTokens},
			} {
				token, installation, expiry, err := source.read(t.Context(), windowOffOwner, "foreign")
				if err == nil || !strings.Contains(err.Error(), "outside the configured comparison repository") ||
					token != "" || installation != 0 || !expiry.IsZero() {
					t.Fatalf("the scoped %s did not refuse a foreign repository before issuing a credential", source.name)
				}
			}
		} else {
			env["DISPATCH_MERGE_WINDOW_WORKER_URL"] = startWindowOffWorker(t, func(conflicts.Request) {})
		}
	}
	options := dispatchOptions{NATSURL: natsURL, Env: env}
	var pipe *fillablePipe
	if brokerRead && runtime.GOOS == "linux" {
		pipe = newFillablePipe(t)
		options.Stderr = pipe.write
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	if pipe != nil {
		pipe.follow(process)
	}
	process.waitHealthy(t)
	consumer := func() (bound bool, acknowledged uint64) {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			return false, 0
		}
		return info.PushBound, info.AckFloor.Stream
	}
	testwait.Eventually(t, "the delivery intake to bind", func() bool {
		bound, _ := consumer()
		return bound
	})
	sequence := publishWindowOffPullRequest(t, publisher, github, 7, "ACME-1", "feature", subjectHead)
	if brokerRead {
		sequence = publishWindowOffPullRequest(t, publisher, github, 8, "ACME-2", "queued", github.broker.peer)
		testwait.Eventually(t, "delivery intake to acknowledge both pull requests", func() bool {
			_, acknowledged := consumer()
			return acknowledged >= sequence
		})
	} else {
		testwait.Until(t, "the delivery intake to acknowledge the pull request", func() (uint64, bool) {
			_, acknowledged := consumer()
			return acknowledged, acknowledged >= sequence
		})
	}
	var state, head string
	if err := database.Pool.QueryRow(t.Context(), `select state, head_sha from pull_request_heads where repo = $1 and number = 7`, windowOffRepo).Scan(&state, &head); err != nil || state != "open" || head != subjectHead {
		t.Fatalf("intake did not store the open pull request at %s: state=%q head=%q err=%v", subjectHead, state, head, err)
	}
	if pipe != nil {
		pipe.block(t)
	}
	close(handled)
	if brokerRead {
		github.waitForBrokerRead(t, database, publisher)
	}
	if pipe != nil {
		pipe.resume(t, process)
	}
	return process, github, database
}

func publishWindowOffPullRequest(t *testing.T, publisher *envoybustest.Client, github *windowOffGitHub, number int, issue, ref, head string) uint64 {
	t.Helper()
	envelope := windowOffPullRequestEnvelope(t, github, number, "opened", issue, ref, head)
	ack, err := publisher.PublishAckWithin(t.Context(), envelope)
	if err != nil {
		t.Fatalf("publish %s: %v", envelope.Topic, err)
	}
	return ack.Sequence
}

func windowOffPullRequestEnvelope(t *testing.T, github *windowOffGitHub, number int, action, issue, ref, head string) contracts.Envelope {
	t.Helper()
	state := "open"
	merged := action == "closed"
	if merged {
		state = "closed"
	}
	repo := map[string]any{"full_name": windowOffRepo, "name": windowOffName, "owner": map[string]any{"login": windowOffOwner}}
	suffix := ""
	if number != 7 {
		suffix = fmt.Sprintf("-%d", number)
	}
	pull := map[string]any{
		"number": float64(number),
		"state":  state, "title": issue + ": Window test", "user": map[string]any{"login": "octocat"},
		"body": "Dispatch: " + issue,
		"head": map[string]any{"sha": head, "ref": ref, "repo": repo},
		"base": map[string]any{"ref": "main", "repo": repo},
	}
	if merged {
		pull["merged"], pull["labels"] = true, []any{map[string]any{"name": "non-task"}}
		pull["created_at"], pull["updated_at"], pull["merged_at"] = "2024-01-01T00:00:00Z", "2024-01-01T02:00:00Z", "2024-01-01T02:00:00Z"
	}
	if github.broker != nil && !merged {
		repo["id"], pull["id"] = int64(windowOffRepositoryID), windowOffPullID+int64(number-7)
	}
	github.answerPull(number, pull)
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: "window-off-pr" + suffix, EventID: "window-off-event" + suffix, TraceID: "window-off-trace" + suffix,
		Body: map[string]any{
			"action": action, "number": float64(number), "repository": repo, "pull_request": pull,
		},
	}, "@legion")
	if len(items) != 1 || items[0].Topic != fmt.Sprintf("notifications.github.acme.window.pr.%d", number) {
		t.Fatalf("want one pull request envelope for acme/window#%d, got %+v", number, items)
	}
	return items[0]
}

type windowOffRequest struct {
	label  string
	window bool
}

type windowOffGitHub struct {
	t       *testing.T
	handled <-chan struct{}
	broker  *windowOffBrokerFixture
	mu      sync.Mutex
	seen    []windowOffRequest
	refused []string
	pulls   map[string]string
}

func (g *windowOffGitHub) answerPull(number int, pull map[string]any) {
	body, err := json.Marshal(pull)
	if err != nil {
		g.t.Fatalf("encode pull request #%d: %v", number, err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pulls == nil {
		g.pulls = map[string]string{}
	}
	g.pulls[fmt.Sprintf("%s/pulls/%d", windowOffRepoPath, number)] = string(body)
}

func (g *windowOffGitHub) pull(path string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pulls[path]
}

func (g *windowOffGitHub) requests(windowOnly bool) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, req := range g.seen {
		if !windowOnly || req.window {
			out = append(out, req.label)
		}
	}
	return out
}

func (g *windowOffGitHub) readsOfNoWindow() (labels []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, request := range g.seen {
		if !request.window {
			labels = append(labels, request.label)
		}
	}
	return labels
}

func (g *windowOffGitHub) recordRequest(label string, window bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.seen = append(g.seen, windowOffRequest{label, window})
}

func (g *windowOffGitHub) refusedRequests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.refused)
}

func (g *windowOffGitHub) refuse(w http.ResponseWriter, label string) {
	g.mu.Lock()
	g.refused = append(g.refused, label)
	g.mu.Unlock()
	w.WriteHeader(http.StatusForbidden)
}

func (g *windowOffGitHub) checkReadBoundary(t *testing.T, api string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, probe := range []struct {
		method, path, body, token string
		want                      int
	}{
		{http.MethodGet, windowOffRepoPath, "", comparisonTestToken, http.StatusOK},
		{http.MethodPost, windowOffRepoPath + "/check-runs", "{}", comparisonTestToken, http.StatusForbidden},
		{http.MethodGet, "/repos/acme/foreign", "", comparisonTestToken, http.StatusForbidden},
		{http.MethodGet, windowOffRepoPath, "", windowOffContentsToken, http.StatusForbidden},
		{http.MethodPost, "/graphql", `{"query":"mutation{enqueuePullRequest(input:{pullRequestId:\"x\"}){clientMutationId}}","variables":{"owner":"acme","name":"window"}}`, comparisonTestToken, http.StatusForbidden},
		{http.MethodPost, "/graphql", `{"query":"query($owner:String!,$name:String!){repository(owner:$owner,name:$name){nameWithOwner}}","variables":{"owner":"acme","name":"foreign"}}`, comparisonTestToken, http.StatusForbidden},
	} {
		req, err := http.NewRequestWithContext(ctx, probe.method, api+probe.path, strings.NewReader(probe.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+probe.token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("probe the GitHub read boundary: %v", err)
		}
		res.Body.Close()
		if res.StatusCode != probe.want {
			t.Fatalf("GitHub read boundary %s %s returned %d, want %d", probe.method, probe.path, res.StatusCode, probe.want)
		}
	}
	g.mu.Lock()
	g.refused, g.seen = nil, nil
	g.mu.Unlock()
}

func (g *windowOffGitHub) serve(w http.ResponseWriter, r *http.Request) {
	const installation = `{"id":1,"permissions":{"checks":"write","contents":"read","metadata":"read","pull_requests":"read"}}`
	label := r.Method + " " + r.URL.Path
	if g.broker != nil {
		get := r.Method == http.MethodGet && (r.URL.Path == windowOffRepoPath || strings.HasPrefix(r.URL.Path, windowOffRepoPath+"/"))
		query := r.Method == http.MethodPost && r.URL.Path == "/graphql"
		if (!get && !query) || r.Header.Get("Authorization") != "Bearer "+comparisonTestToken {
			g.refuse(w, label)
			return
		}
	}
	window, status, answer := true, http.StatusOK, ""
	switch label {
	case "GET /app/installations", "GET /app/hook/deliveries":
		window, answer = false, `[]`
	case "GET /app":
		window, answer = false, `{"id":1,"slug":"window-off"}`
	case "GET " + windowOffRepoPath + "/installation", "GET /app/installations/1":
		window, answer = false, installation
	case windowOffMetadataRead:
		window, answer = false, `{"id":1,"full_name":"`+windowOffRepo+`","default_branch":"main"}`
		if g.broker != nil {
			answer = `{"id":1,"full_name":"` + windowOffRepo + `","default_branch":"main","private":true}`
		}
	case "POST /app/installations/1/access_tokens":
		var grant struct {
			Permissions   map[string]string `json:"permissions"`
			RepositoryIDs []int             `json:"repository_ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&grant); err != nil {
			g.t.Errorf("decode the token request: %v", err)
		}
		token := "ghs_window_read"
		repositories := []map[string]any{}
		// The merge window mints a token scoped to the repository.
		window = len(grant.RepositoryIDs) != 0
		if window {
			token = "ghs_window_" + grant.Permissions["checks"] + grant.Permissions["contents"]
			if !slices.Equal(grant.RepositoryIDs, []int{1}) {
				g.t.Errorf("mint requested repositories %v, want only %s (1)", grant.RepositoryIDs, windowOffRepo)
			}
			repositories = append(repositories, map[string]any{"id": 1, "full_name": windowOffRepo})
		}
		body, err := json.Marshal(map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour), "permissions": grant.Permissions, "repositories": repositories})
		if err != nil {
			g.t.Errorf("encode the token answer: %v", err)
		}
		status, answer = http.StatusCreated, string(body)
	case "POST /graphql":
		var query struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
			g.t.Errorf("decode the GraphQL request: %v", err)
		}
		if g.broker != nil && (!strings.HasPrefix(strings.TrimSpace(query.Query), "query(") ||
			query.Variables["owner"] != windowOffOwner || query.Variables["name"] != windowOffName) {
			g.refuse(w, label+" (outside repository read)")
			return
		}
		kind, data := g.graphQL(query.Query, query.Variables)
		label += " (" + kind + ")"
		answer = `{"data":{` + data + `,"rateLimit":{"cost":1}}}`
	// The pull request intake reads them too, so a read here says nothing of the window.
	case "GET " + windowOffRepoPath + "/pulls/7", "GET " + windowOffRepoPath + "/pulls/8", "GET " + windowOffRepoPath + "/pulls/9":
		window, answer = false, g.pull(r.URL.Path)
	case "GET " + windowOffRepoPath + "/pulls/9/commits":
		window, answer = false, `[{"sha":"`+strings.Repeat("9", 40)+`","commit":{"message":"kept","author":{"date":"2024-01-01T00:00:00Z"}}}]`
	case "GET " + windowOffRepoPath + "/rules/branches/main":
		answer = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"build"}]}}]`
		if g.broker != nil {
			answer = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"gate","integration_id":15368}]}},{"type":"pull_request","parameters":{"required_approving_review_count":1}},{"type":"merge_queue"}]`
		}
	case "GET " + windowOffRepoPath + "/check-runs/1":
		answer = `{"id":1,"name":"build","head_sha":"` + windowOffHead + `","status":"completed","conclusion":"success","app":{"id":15368}}`
	case "GET " + windowOffRepoPath + "/commits/" + windowOffHead + "/check-runs":
		name := r.URL.Query().Get("check_name")
		label += " (check_name=" + name + ")"
		if name == checknames.MergeWindowCheck {
			answer = `{"total_count":0,"check_runs":[]}`
		}
	case "POST " + windowOffRepoPath + "/check-runs":
		var run struct {
			Name    string `json:"name"`
			Status  string `json:"status"`
			HeadSHA string `json:"head_sha"`
		}
		if err := json.NewDecoder(r.Body).Decode(&run); err != nil || run.Name != checknames.MergeWindowCheck || run.HeadSHA != windowOffHead || run.Status != "completed" {
			g.t.Errorf("unexpected check-run create: %+v, %v", run, err)
		}
		label += " (" + run.Name + ")"
		status, answer = http.StatusCreated, `{"id":1}`
	}
	g.recordRequest(label, window)
	if answer == "" {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	if label == windowOffQueueRead {
		select {
		case <-g.handled:
		case <-r.Context().Done():
			return
		}
	}
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, answer)
}

func (g *windowOffGitHub) graphQL(query string, variables map[string]any) (kind, data string) {
	if g.broker != nil {
		return g.brokerGraphQL(query, variables)
	}
	const page = `"pageInfo":{"hasNextPage":false}`
	const approval = `"databaseId":701,"state":"APPROVED","submittedAt":"2026-01-01T00:00:00Z","author":{"login":"alice"},"commit":{"oid":"` + windowOffHead + `"}`
	const merge = "cccccccccccccccccccccccccccccccccccccccc"
	rollup := func(sha string, run int) string {
		return fmt.Sprintf(`{"commit":{"oid":%q},"contexts":{"totalCount":1,"pageInfo":{"hasNextPage":false,"endCursor":null},
			"nodes":[{"__typename":"CheckRun","id":"check-%d","databaseId":%d,"name":"build","status":"COMPLETED","conclusion":"SUCCESS",
			"startedAt":"2026-01-01T00:00:00Z","completedAt":"2026-01-01T00:00:00Z","checkSuite":{"app":{"databaseId":15368}}}]}}`, sha, run, run)
	}
	pull := func(rollups bool) string {
		withHead := ""
		if rollups {
			withHead = `,"fullDatabaseId":"9007199254740993","repository":{"fullDatabaseId":"1"},"baseRefOid":"` + windowOffBase + `","readinessHead":` + rollup(windowOffHead, 7001)
		}
		return `{"number":7,"state":"OPEN","headRefOid":"` + windowOffHead + `","headRefName":"feature","baseRefName":"main",` +
			`"baseRef":{"target":{"oid":"` + windowOffBase + `"}},"isCrossRepository":false,"isDraft":false,"isInMergeQueue":false,` +
			`"mergeable":"MERGEABLE","reviewDecision":"APPROVED","reviewRequests":{"totalCount":0},"stack":null,` +
			`"labels":{"nodes":[]},"latestOpinionatedReviews":{` + page + `,"nodes":[{` + approval + `}]},` +
			`"potentialMergeCommit":{"oid":"` + merge + `","parents":{"nodes":[{"oid":"` + windowOffBase + `"},{"oid":"` + windowOffHead + `"}]}}` + withHead + `}`
	}
	const repo = `"repository":{"nameWithOwner":"` + windowOffRepo + `"`
	if variables["owner"] == windowOffOwner && variables["name"] == windowOffName {
		if strings.Contains(query, "pullRequests(states:OPEN") {
			return "open pull request list", repo + `,"pullRequests":{` + page + `,"totalCount":1,"nodes":[` + pull(false) + `]}}`
		}
		if strings.Contains(query, "mergeQueue") {
			return "merge queue", repo + `,"defaultBranchRef":{"name":"main","target":{"oid":"` + windowOffBase + `"}},"mergeQueue":{"entries":{` + page + `,"nodes":[]}}}`
		}
		if strings.Contains(query, "p0:pullRequest(") && variables["n0"] == float64(7) {
			if strings.Contains(query, "readinessHead:statusCheckRollup") {
				return "readiness", repo + `,"p0":` + pull(true) + `}`
			}
			return "direct pull request read", repo + `,"p0":` + pull(false) + `}`
		}
	}
	g.t.Errorf("unexpected GraphQL request %q with variables %v", query, variables)
	return "unexpected query", `"repository":null`
}

func (g *windowOffGitHub) brokerGraphQL(query string, variables map[string]any) (kind, data string) {
	const repo = `"repository":{"nameWithOwner":"` + windowOffRepo + `"`
	const page = `"pageInfo":{"hasNextPage":false,"endCursor":null}`
	f := g.broker
	switch {
	case strings.Contains(query, "mergeQueue"):
		return "merge queue", repo + fmt.Sprintf(`,"isPrivate":true,"defaultBranchRef":{"name":"main","target":{"oid":%q}},
			"mergeQueue":{"entries":{%s,"nodes":[{"headCommit":{"oid":%q},"position":1,"state":%q,
			"pullRequest":{"number":8,"headRefOid":%q}}]}}}`, f.base, page, f.group, windowOffQueueState, f.peer)
	case strings.Contains(query, "pullRequests(states:OPEN"):
		return "open pull request list", repo + `,"pullRequests":{` + page + `,"totalCount":2,"nodes":[` +
			f.pull(7, false) + `,` + f.pull(8, false) + `]}}`
	case strings.Contains(query, "p0:pullRequest("):
		rollups := strings.Contains(query, "readinessHead:statusCheckRollup")
		kind := "direct pull request read"
		if rollups {
			if strings.Count(query, "fullDatabaseId") < 2 || !strings.Contains(query, "repository{fullDatabaseId}") {
				g.t.Error("the broker readiness query omitted the pull or repository database ID")
			}
			kind = "readiness"
		}
		batch := repo
		for i := 0; ; i++ {
			number, ok := variables[fmt.Sprintf("n%d", i)].(float64)
			if !ok {
				break
			}
			if (number != 7 && number != 8) || !strings.Contains(query, fmt.Sprintf("p%d:pullRequest(number:$n%d)", i, i)) {
				g.t.Errorf("unexpected pull request in broker query alias p%d", i)
				return "unexpected query", `"repository":null`
			}
			batch += fmt.Sprintf(`,"p%d":%s`, i, f.pull(int(number), rollups))
		}
		return kind, batch + `}`
	}
	g.t.Error("unexpected GraphQL read at the broker fixture")
	return "unexpected query", `"repository":null`
}

type windowOffBrokerFixture struct {
	root, work       string
	base, head, peer string
	merge, group, at string
}

func (f *windowOffBrokerFixture) pull(number int, rollups bool) string {
	const page = `"pageInfo":{"hasNextPage":false,"endCursor":null}`
	head, ref, merge := f.head, "feature", f.merge
	if number == 8 {
		head, ref, merge = f.peer, "queued", f.group
	}
	withHead := ""
	if rollups {
		withHead = fmt.Sprintf(`,"fullDatabaseId":"%d","repository":{"fullDatabaseId":"%d"},"baseRefOid":%q,"readinessHead":%s`,
			windowOffPullID+int64(number-7), windowOffRepositoryID, f.base, f.rollup(head, 7001+(number-7)*2))
	}
	return fmt.Sprintf(`{"number":%d,"state":"OPEN","updatedAt":%q,"headRefOid":%q,"headRefName":%q,
		"baseRefName":"main","baseRef":{"target":{"oid":%q}},"isCrossRepository":false,"isDraft":false,"isInMergeQueue":%t,
		"mergeable":"MERGEABLE","reviewDecision":"APPROVED","reviewRequests":{"totalCount":0},"stack":null,"lastEditedAt":null,
		"labels":{%s,"nodes":[]},"latestOpinionatedReviews":{%s,"nodes":[{"databaseId":%d,"state":"APPROVED",
		"submittedAt":%q,"author":{"id":"alice-node","login":"alice"},"commit":{"oid":%q}}]},
		"potentialMergeCommit":{"oid":%q,"parents":{"nodes":[{"oid":%q},{"oid":%q}]}}%s}`,
		number, f.at, head, ref, f.base, number == 8, page, page, 700+number, f.at, head, merge, f.base, head, withHead)
}

func (f *windowOffBrokerFixture) rollup(sha string, run int) string {
	return fmt.Sprintf(`{"commit":{"oid":%q},"contexts":{"totalCount":2,"pageInfo":{"hasNextPage":false,"endCursor":null},
		"nodes":[{"__typename":"CheckRun","id":%q,"databaseId":%d,"name":"gate","status":"COMPLETED","conclusion":"SUCCESS",
		"startedAt":%q,"completedAt":%q,"checkSuite":{"app":{"databaseId":15368}}},
		{"__typename":"StatusContext","id":%q,"context":"gate","state":"SUCCESS","createdAt":%q}]}}`,
		sha, fmt.Sprintf("check-%d", run), run, f.at, f.at, fmt.Sprintf("status-%d", run), f.at)
}

func (g *windowOffGitHub) publishBrokerReview(ctx context.Context, publisher *envoybustest.Client) {
	g.t.Helper()
	f := g.broker
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "pull_request_review", Delivery: "window-off-review", EventID: "window-off-review-event",
		Body: map[string]any{
			"action": "submitted", "repository": map[string]any{"full_name": windowOffRepo, "name": windowOffName,
				"owner": map[string]any{"login": windowOffOwner}},
			"pull_request": map[string]any{"number": float64(7), "head": map[string]any{"sha": f.head}, "base": map[string]any{"ref": "main"}},
			"review": map[string]any{"id": float64(707), "state": "approved", "commit_id": f.head, "submitted_at": f.at,
				"node_id": "review-707", "user": map[string]any{"login": "alice", "node_id": "alice-node"}},
		},
	}, "@legion")
	if len(items) != 1 || items[0].Topic != "notifications.github.acme.window.pr.7.review" {
		g.t.Fatalf("build the exact approval delivery for %s#7: got %d envelopes", windowOffRepo, len(items))
	}
	if _, err := publisher.PublishAckWithin(ctx, items[0]); err != nil {
		g.t.Fatalf("publish the readiness approval delivery: %v", err)
	}
}

func newWindowOffBrokerFixture(t *testing.T) *windowOffBrokerFixture {
	t.Helper()
	f := &windowOffBrokerFixture{root: t.TempDir(), work: t.TempDir(), at: time.Now().UTC().Format(time.RFC3339)}
	f.git(t, "init", "--quiet", "--template=", "--object-format=sha1", "--initial-branch=main")
	commit := func(content string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.work, windowOffConflictFile), []byte(content+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.git(t, "add", windowOffConflictFile)
		f.git(t, "commit", "--quiet", "-m", content)
		return f.git(t, "rev-parse", "HEAD")
	}
	f.base = commit("base")
	f.git(t, "checkout", "--quiet", "-b", "feature", "main")
	f.head = commit("feature")
	f.git(t, "checkout", "--quiet", "-b", "queued", "main")
	f.peer = commit("queued")
	f.git(t, "checkout", "--quiet", "-b", "feature-merge", "main")
	f.git(t, "merge", "--quiet", "--no-ff", "--no-edit", "feature")
	f.merge = f.git(t, "rev-parse", "HEAD")
	f.git(t, "checkout", "--quiet", "-b", "merge-group", "main")
	f.git(t, "merge", "--quiet", "--no-ff", "--no-edit", "queued")
	f.group = f.git(t, "rev-parse", "HEAD")
	f.git(t, "checkout", "--quiet", "main")
	bare := filepath.Join(f.root, windowOffOwner, windowOffName+".git")
	if err := os.MkdirAll(filepath.Dir(bare), 0o700); err != nil {
		t.Fatal(err)
	}
	f.git(t, "clone", "--quiet", "--bare", "--no-local", f.work, bare)
	f.git(t, "-C", bare, "config", "uploadpack.allowFilter", "true")
	f.git(t, "-C", bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	return f
}

func (f *windowOffBrokerFixture) git(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = f.work
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Window Fixture", "GIT_AUTHOR_EMAIL=fixture@example.test", "GIT_AUTHOR_DATE=" + f.at,
		"GIT_COMMITTER_NAME=Window Fixture", "GIT_COMMITTER_EMAIL=fixture@example.test", "GIT_COMMITTER_DATE=" + f.at,
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %.512s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (g *windowOffGitHub) startBrokerWorker(t *testing.T) string {
	t.Helper()
	f := g.broker
	path := "/" + windowOffRepo + ".git"
	backend := &cgi.Handler{
		Path: filepath.Join(f.git(t, "--exec-path"), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + f.root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"},
	}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		advertise := r.Method == http.MethodGet && r.URL.Path == path+"/info/refs" && r.URL.RawQuery == "service=git-upload-pack"
		fetch := r.Method == http.MethodPost && r.URL.Path == path+"/git-upload-pack" && r.URL.RawQuery == ""
		if !advertise && !fetch {
			t.Errorf("unexpected request to the Git origin: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		user, token, ok := r.BasicAuth()
		if !ok || user != "x-access-token" || token != windowOffContentsToken {
			if ok && user == "x-access-token" && token == comparisonTestToken {
				g.recordRequest(windowOffReaderFetchDenied, true)
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		response := httptest.NewRecorder()
		backend.ServeHTTP(response, r)
		for key, values := range response.Header() {
			w.Header()[key] = values
		}
		if fetch && response.Code == http.StatusOK && response.Header().Get("Content-Type") == "application/x-git-upload-pack-result" {
			g.recordRequest(windowOffContentsFetch, true)
		}
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
	}))
	t.Cleanup(origin.Close)

	question := conflicts.Question{Head: f.head, Protected: f.peer}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	payload, err := json.Marshal(conflicts.Request{
		Repo: windowOffRepo, Base: f.base, Questions: []conflicts.Question{question}, FetchToken: comparisonTestToken,
	})
	if err != nil {
		t.Fatal(err)
	}
	denied := httptest.NewRecorder()
	conflicts.NewHandler(t.TempDir(), origin.URL, 1).ServeHTTP(denied,
		httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/conflicts", bytes.NewReader(payload)))
	var failure conflicts.Response
	if err := json.Unmarshal(denied.Body.Bytes(), &failure); err != nil || denied.Code != http.StatusOK ||
		len(failure.Answers) != 1 || failure.Answers[0].Question != question || failure.Answers[0].Verdict != conflicts.VerdictError ||
		!slices.Contains(g.requests(true), windowOffReaderFetchDenied) || slices.Contains(g.requests(true), windowOffContentsFetch) {
		t.Fatalf("cold conflict worker did not demonstrate that the reader token cannot fetch (status=%d, decode error=%t)", denied.Code, err != nil)
	}

	handler := conflicts.NewHandler(t.TempDir(), origin.URL, 1)
	return listenWindowOffWorker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/conflicts" {
			t.Errorf("unexpected request to the broker conflict worker: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		var request conflicts.Request
		if err != nil || json.Unmarshal(body, &request) != nil || request.Repo != windowOffRepo ||
			request.Base != f.base || request.FetchToken != windowOffContentsToken {
			t.Error("the window did not send the scoped Contents request for the exact repository and base")
			http.Error(w, "invalid conflict request", http.StatusBadRequest)
			return
		}
		// The window's pass first asks whether each head merges with main (the base questions, whose
		// protected head is main itself), then asks of the peer: each in a request of its own.
		base := len(request.Questions) > 0 && !slices.ContainsFunc(request.Questions, func(q conflicts.Question) bool {
			return q.Below != "" || q.Protected != f.base || q.Head != f.head && q.Head != f.peer
		})
		if !base && !slices.Equal(request.Questions, []conflicts.Question{question}) {
			t.Errorf("the window asked %+v, want the base questions of #7 and #8 or the question of #7 against the peer", request.Questions)
			http.Error(w, "invalid conflict request", http.StatusBadRequest)
			return
		}
		if base {
			r.Body = io.NopCloser(bytes.NewReader(body))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, r)
			var result conflicts.Response
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK || len(result.Answers) != len(request.Questions) ||
				slices.ContainsFunc(result.Answers, func(a conflicts.Answer) bool { return a.Verdict != conflicts.VerdictClean }) {
				t.Errorf("real conflict worker did not answer the base questions clean (status=%d, decode error=%t): %+v", response.Code, err != nil, result.Answers)
			} else {
				g.recordRequest(windowOffBaseAnswered, true)
			}
			w.Header().Set("Content-Type", response.Header().Get("Content-Type"))
			w.WriteHeader(response.Code)
			_, _ = w.Write(response.Body.Bytes())
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		var result conflicts.Response
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK || len(result.Answers) != 1 {
			t.Errorf("real conflict worker did not answer one question (status=%d, decode error=%t)", response.Code, err != nil)
		} else if got := result.Answers[0]; got.Question != question || got.Verdict != conflicts.VerdictConflict ||
			got.Method != conflicts.MethodVersion || got.FileCount != 1 || !slices.Equal(got.Files, []string{windowOffConflictFile}) {
			t.Errorf("real conflict worker answered verdict=%q method=%d file count=%d error=%q, want a conflict in %s",
				got.Verdict, got.Method, got.FileCount, got.Error, windowOffConflictFile)
		} else {
			g.recordRequest(windowOffConflictAnswered, true)
		}
		w.Header().Set("Content-Type", response.Header().Get("Content-Type"))
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
	}))
}

func startWindowOffWorker(t *testing.T, called func(conflicts.Request)) string {
	t.Helper()
	return listenWindowOffWorker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/conflicts" {
			t.Errorf("unexpected conflict worker request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var request conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Repo != windowOffRepo {
			t.Errorf("invalid conflict worker request for %q: %v", request.Repo, err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		called(request)
		answers := make([]conflicts.Answer, len(request.Questions))
		for i, question := range request.Questions {
			answers[i] = conflicts.Answer{Question: question, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(conflicts.Response{Answers: answers}); err != nil {
			t.Errorf("write conflict worker answer: %v", err)
		}
	}))
}

func listenWindowOffWorker(t *testing.T, handler http.Handler) string {
	t.Helper()
	worker := httptest.NewUnstartedServer(handler)
	_ = worker.Listener.Close()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the conflict worker: %v", err)
	}
	worker.Listener = listener
	worker.Start()
	t.Cleanup(worker.Close)
	return worker.URL
}
