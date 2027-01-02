//go:build testhooks

package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	webhookPullRepo    = "acme/widgets"
	webhookPullRenamed = "acme/widgets-next"
	webhookPullNumber  = 73
	webhookPullHead    = apitest.TaskWorkflowHead
	webhookPullNext    = "acac0001acac0002acac0003acac0004acac0005"
	webhookPullMerge   = "ba4eba4eba4eba4eba4eba4eba4eba4eba4eba4e"
	webhookPullBase    = apitest.OriginalPullBaseCommit
)

type webhookPull struct {
	repo           string
	repoID, pullID int64
	head           string
	action         string
	at             time.Time
}

func (p webhookPull) repository() map[string]any {
	owner, name, _ := strings.Cut(p.repo, "/")
	return map[string]any{"id": p.repoID, "name": name, "full_name": p.repo, "owner": map[string]string{"login": owner}, "default_branch": "main"}
}

func (p webhookPull) payload(issue string) map[string]any {
	repository := p.repository()
	pull := map[string]any{
		"id": p.pullID, "number": webhookPullNumber, "state": "open", "merged": false,
		"title": "Update widget support", "body": "Dispatch: " + issue, "user": map[string]string{"login": "octocat"},
		"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", p.repo, webhookPullNumber),
		"created_at": p.at.Add(-time.Hour).Format(time.RFC3339), "updated_at": p.at.Format(time.RFC3339),
		"head": map[string]any{"ref": "legion/widgets", "sha": p.head, "repo": repository},
		"base": map[string]any{"ref": "main", "sha": webhookPullBase, "repo": repository},
	}
	if p.pullID == 0 {
		delete(pull, "id")
	}
	if p.action == "closed" {
		pull["state"], pull["merged"] = "closed", true
		pull["closed_at"], pull["merged_at"], pull["merge_commit_sha"] = p.at.Format(time.RFC3339), p.at.Format(time.RFC3339), webhookPullMerge
	}
	return map[string]any{
		"action": p.action, "number": webhookPullNumber, "repository": repository, "pull_request": pull,
		"installation": map[string]int{"id": int(apitest.TourInstallation)}, "sender": map[string]string{"login": "octocat"},
	}
}

func (p webhookPull) subject() string {
	owner, name, _ := strings.Cut(p.repo, "/")
	return contracts.GithubResourceSubject(owner, name, "pr", strconv.Itoa(webhookPullNumber))
}

type webhookPullRig struct {
	workflow    testserver.TaskWorkflowRig
	server      *dispatchProcess
	listener    *rulesListener
	js          natsgo.JetStreamContext
	bus         *natsgo.Conn
	natsURL     string
	env         map[string]string
	durable     string
	attempt     string
	binding     report.Binding
	worker      testserver.TourCaller
	pull        webhookPull
	githubURL   string
	githubReads *atomic.Int64
	leases      *pgx.Conn
}

type webhookPullConfig struct {
	window, body, noConsumer, report, github bool
}

func newWebhookPullRig(t *testing.T, config webhookPullConfig) *webhookPullRig {
	t.Helper()
	db := storetest.Open(t)
	rig := &webhookPullRig{workflow: testserver.NewTaskWorkflowRigOnStore(t, db), durable: "delivery-pull-requests"}
	rig.workflow.HoldSettlementRepository(t)
	id, pull := apitest.TestPullIDs(webhookPullRepo, webhookPullNumber)
	rig.pull = webhookPull{webhookPullRepo, id, pull, webhookPullHead, "opened", time.Now().UTC().Truncate(time.Second).Add(-time.Minute)}
	team := uuid.NewString()
	rig.binding = report.Binding{TeamRun: team, BindingID: uuid.NewString(), Repository: webhookPullRepo}
	if config.report {
		rig.workflow.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
		rig.attempt = rig.workflow.Take(t, "work", team)
		rig.worker = rig.workflow.Worker(t, "webhook-pull-implementer")
	} else {
		body := "Dispatch: " + rig.workflow.Issue.Key
		testserver.ServeOriginalPullWithBody(t, rig.workflow, http.StatusOK, webhookPullRepo, body)
		rig.workflow.SetPlan(t, map[string]any{"id": "check", "role": "tester", "repository": webhookPullRepo, "pull_request": webhookPullNumber})
		rig.attempt = rig.workflow.Take(t, "check", team)
		rig.worker = rig.workflow.Worker(t, "webhook-pull-checker")
		rig.binding.PullRequest, rig.binding.Revision = webhookPullNumber, webhookPullHead
		apitest.SeedExec(t, db, "remove the provider's head read during plan setup", `delete from pull_request_heads where repo = $1 and number = $2`, webhookPullRepo, webhookPullNumber)
		apitest.SeedExec(t, db, "leave the assignment with its repository and number", `update workflow_task_pull_requests
			set original_repository_id = null, original_pull_request_id = null where issue_key = $1`, rig.workflow.Issue.Key)
	}

	_, rig.natsURL = testnats.Start(t)
	envoybustest.ProvisionURL(t, rig.natsURL, 1)
	observer, err := envoybustest.Connect([]string{rig.natsURL}, envoybustest.WithName("signed-pull-webhook-test"), envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observer.Close)
	rig.js = observer.JS()
	rig.bus = observer.Connection()
	rig.env = map[string]string{
		"DISPATCH_SERVER_URL": apitest.TestServerURL, "DISPATCH_AGENT_SECRETS_URL": rig.workflow.BrokerTokens.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "dispatch-broker-account", "webhook-test-account"),
	}
	if config.window || config.report || config.github {
		rig.startGitHub(t)
		rig.durable = consumernames.DispatchDeliveryDurable
	}
	if config.window {
		rig.env["DISPATCH_MERGE_WINDOW_REPOS"] = webhookPullRepo
		rig.env["DISPATCH_MERGE_WINDOW_WORKER_URL"] = "http://127.0.0.1:1"
	}
	if config.noConsumer {
		rig.env["DISPATCH_NATS_DISABLED"] = "1"
	}
	rig.leases = holdBackgroundLeases(t, db.Pool.Config().ConnString())
	rig.startDispatch(t, !config.noConsumer)
	var settings []string
	if config.body {
		settings = append(settings, "ENVOY_GITHUB_BODIES=on")
	}
	if config.window {
		settings = append(settings, "ENVOY_MERGE_WINDOW_APP_ID="+rulesDispatchAppID)
	}
	rig.listener = startRulesListener(t, rig.natsURL, settings...)
	return rig
}

func (r *webhookPullRig) startGitHub(t *testing.T) {
	t.Helper()
	r.githubReads = new(atomic.Int64)
	fallback := newRulesGitHub(t)
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == webhookPullIdentityPath {
			r.githubReads.Add(1)
			w.Header().Set("Content-Type", "application/json")
			pull := r.pull.payload(r.workflow.Issue.Key)["pull_request"]
			if err := json.NewEncoder(w).Encode(pull); err != nil {
				t.Errorf("serve GitHub pull: %v", err)
			}
			return
		}
		fallback.serve(w, req)
	}})
	for name, value := range githubAppEnv(t, r.githubURL) {
		r.env[name] = value
	}
}

func (r *webhookPullRig) startDispatch(t *testing.T, withConsumer bool) {
	t.Helper()
	options := dispatchOptions{Env: r.env}
	if withConsumer {
		options.NATSURL = r.natsURL
	}
	r.server = startDispatchProcessWith(t, r.workflow.Database.Pool.Config().ConnString(), options)
	logOutputOnFailure(t, "Dispatch signed pull intake", r.server)
	r.server.waitHealthy(t)
}

func (r *webhookPullRig) stopDispatch(t *testing.T) {
	t.Helper()
	r.server.Terminate(t)
	r.server.WaitExit(t, "SIGTERM")
}

func (r *webhookPullRig) webhook(t *testing.T, name, delivery, key string, payload any) httpAnswer {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, r.listener.url("/webhook/github"), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", name)
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
	request.Header.Set("X-GitHub-Hook-Installation-Target-ID", rulesDispatchAppID)
	if key != "" {
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write(body)
		request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return httpAnswer{status: response.StatusCode, body: answer, header: response.Header}
}

func (r *webhookPullRig) sendPull(t *testing.T, p webhookPull, delivery string) *natsgo.RawStreamMsg {
	t.Helper()
	if answer := r.webhook(t, "pull_request", delivery, rulesWebhookSecret, p.payload(r.workflow.Issue.Key)); answer.status != http.StatusOK {
		t.Fatalf("signed GitHub %s delivery %s: got %s, want HTTP 200", p.action, delivery, answer)
	}
	msg, err := r.js.GetLastMsg(testnatsstream.NotificationsStream, p.subject(), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("listener did not store the signed GitHub %s delivery %s: %v", p.action, delivery, err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.SourceEventID != delivery {
		t.Fatalf("last pull event source ID = %q, want signed delivery %q", envelope.SourceEventID, delivery)
	}
	return msg
}

func (r *webhookPullRig) awaitConsumption(t *testing.T, msg *natsgo.RawStreamMsg) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 6*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, r.durable, natsgo.Context(ctx))
		if err == nil && info.AckFloor.Stream >= msg.Sequence {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("Dispatch did not acknowledge signed pull event %d on %s: %v", msg.Sequence, r.durable, err)
		case <-ticker.C:
		}
	}
}

func (r *webhookPullRig) observe(t *testing.T, p webhookPull) {
	t.Helper()
	r.awaitConsumption(t, r.sendPull(t, p, uuid.NewString()))
}

func (r *webhookPullRig) holdIntake(t *testing.T) (release func()) {
	t.Helper()
	subject := "$JS.API.CONSUMER.PAUSE." + testnatsstream.NotificationsStream + "." + r.durable
	set := func(body string, paused bool) func() bool {
		return func() bool {
			reply, err := r.bus.RequestWithContext(testwait.Context(t), subject, []byte(body))
			var answer struct {
				Paused bool            `json:"paused"`
				Error  json.RawMessage `json:"error"`
			}
			return err == nil && json.Unmarshal(reply.Data, &answer) == nil && answer.Error == nil && answer.Paused == paused
		}
	}
	until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	testwait.Eventually(t, "Dispatch's durable "+r.durable+" to pause", set(`{"pause_until":"`+until+`"}`, true))
	return func() {
		t.Helper()
		testwait.Eventually(t, "Dispatch's durable "+r.durable+" to resume", set(`{}`, false))
	}
}

type pullIdentity struct {
	repo           string
	number         int
	repoID, pullID int64
	head           string
}

func (p webhookPull) identity() pullIdentity {
	return pullIdentity{p.repo, webhookPullNumber, p.repoID, p.pullID, p.head}
}

func placementIdentity(p *report.Placement) pullIdentity {
	return pullIdentity{p.Repository, p.PullRequest, p.RepositoryID, p.PullID, p.Revision}
}

func (p pullIdentity) String() string {
	return fmt.Sprintf("%s#%d with repository ID %d, pull ID %d and head %s", p.repo, p.number, p.repoID, p.pullID, p.head)
}

func identityDiff(want, got pullIdentity) error {
	if got != want {
		return fmt.Errorf("got %s, want %s", got, want)
	}
	return nil
}

func (r *webhookPullRig) storedPull(t *testing.T, repo string) pullIdentity {
	t.Helper()
	var got pullIdentity
	err := r.workflow.Database.Pool.QueryRow(t.Context(), `select repo, number, coalesce(pull_repository_id, 0),
		coalesce(pull_request_id, 0), coalesce(head_sha, '') from pull_request_heads where lower(repo) = lower($1) and number = $2`,
		repo, webhookPullNumber).Scan(&got.repo, &got.number, &got.repoID, &got.pullID, &got.head)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	return got
}

func (r *webhookPullRig) savedPlacement(t *testing.T) report.Placement {
	t.Helper()
	var saved report.Placement
	if err := r.workflow.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = 1`, r.workflow.Issue.Key, r.attempt).Scan(&saved); err != nil {
		t.Fatalf("read the saved launch placement: %v", err)
	}
	return saved
}

func (r *webhookPullRig) stored(t *testing.T, p webhookPull, state, merge string) bool {
	t.Helper()
	var count int
	err := r.workflow.Database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_heads
		where repo = $1 and number = $2 and pull_repository_id = $3 and pull_request_id = $4
		  and head_sha = $5 and base_sha = $6 and state = $7 and coalesce(merge_commit_sha, '') = $8
		  and event_at = $9 and issue_key = $10 and attribution_complete`,
		p.repo, webhookPullNumber, p.repoID, p.pullID, p.head, webhookPullBase, state, merge, p.at, r.workflow.Issue.Key).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count == 1
}

func (r *webhookPullRig) requireStored(t *testing.T, p webhookPull, state, merge string) {
	t.Helper()
	if !r.stored(t, p, state, merge) {
		t.Errorf("Dispatch did not store the signed %s observation for %s#%d, repository ID %d, pull ID %d, head %s, base %s, merge %q at %s",
			state, p.repo, webhookPullNumber, p.repoID, p.pullID, p.head, webhookPullBase, merge, p.at)
	}
}

func (r *webhookPullRig) launch(t *testing.T) httpAnswer {
	t.Helper()
	r.binding.ReadinessRevision = r.workflow.LaunchRevision(t, r.attempt)
	return r.call(t, http.MethodPut, "/runs/"+r.attempt+"/launches/1"+apitest.DurableReportBind, r.workflow.Daemon, r.binding, "")
}

func (r *webhookPullRig) call(t *testing.T, method, path string, caller testserver.TourCaller, request any, key string) httpAnswer {
	t.Helper()
	raw := r.workflow.RequestFor(t, method, path, caller, request)
	if key != "" {
		raw.Header.Set("Idempotency-Key", key)
	}
	var body []byte
	if raw.Body != nil {
		var err error
		body, err = io.ReadAll(raw.Body)
		if err != nil {
			t.Fatal(err)
		}
	}
	return r.server.send(t, method, raw.URL.RequestURI(), string(body), raw.Header)
}

func (r *webhookPullRig) launchCount(t *testing.T) int64 {
	t.Helper()
	return apitest.CountRows(t, r.workflow.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, r.workflow.Issue.Key, r.attempt)
}

func (r *webhookPullRig) requirePendingLaunch(t *testing.T) {
	t.Helper()
	if got := r.launch(t); got.status != http.StatusServiceUnavailable || got.code() != "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE" {
		t.Errorf("launch without matching signed evidence = %s, want HTTP 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", got)
	}
	if count := r.launchCount(t); count != 0 {
		t.Errorf("launch without matching signed evidence wrote %d launch bindings, want 0", count)
	}
}

func (r *webhookPullRig) requireBinding(t *testing.T, want webhookPull) *report.Placement {
	t.Helper()
	answer := r.launch(t)
	var got report.Confirmation
	if err := json.Unmarshal(answer.body, &got); err != nil || answer.status != http.StatusOK || got.Placement == nil {
		t.Fatalf("signed pull launch = %s, want HTTP 200 with a placement: %v", answer, err)
	}
	p := got.Placement
	if err := identityDiff(want.identity(), placementIdentity(p)); err != nil {
		t.Errorf("launch bound %+v: %v", p, err)
	}
	return p
}

func TestSignedPullWebhookConfiguration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		window, body bool
	}{
		{"MergeWindowWithBody", true, true},
		{"NoWindowOrReaderWithBody", false, true},
		{"NoWindowOrReaderNormalized", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWebhookPullRig(t, webhookPullConfig{window: tc.window, body: tc.body})
			p := r.pull
			msg := r.sendPull(t, p, uuid.NewString())
			var envelope contracts.Envelope
			if err := json.Unmarshal(msg.Data, &envelope); err != nil || (envelope.GithubBody != "") != tc.body {
				t.Fatalf("event body present = %t, want %t: %v", envelope.GithubBody != "", tc.body, err)
			}
			r.awaitConsumption(t, msg)
			r.requireStored(t, p, "open", "")
			r.requireBinding(t, p)
		})
	}
}

func TestSignedPullWebhookDelayReplayAndRestart(t *testing.T) {
	t.Parallel()
	for _, configuration := range []struct {
		name   string
		window bool
	}{{"MergeWindow", true}, {"NoWindowOrReader", false}} {
		t.Run(configuration.name, func(t *testing.T) {
			for _, form := range []struct {
				name string
				body bool
			}{{"ActualBody", true}, {"NormalizedForm", false}} {
				t.Run(form.name, func(t *testing.T) {
					t.Parallel()
					r := newWebhookPullRig(t, webhookPullConfig{window: configuration.window, body: form.body})
					p := r.pull
					former, conflict := p, p
					former.repoID, former.pullID, former.at, former.action = p.repoID-1, p.pullID-1, p.at.Add(-time.Second), "closed"
					conflict.repo, conflict.pullID, conflict.at = webhookPullRenamed, p.pullID+1, p.at.Add(time.Second)
					unread := func(step string) {
						t.Helper()
						if r.githubReads != nil && r.githubReads.Load() != 0 {
							t.Errorf("Dispatch asked GitHub for the pull's identity %d times %s, want 0", r.githubReads.Load(), step)
						}
					}

					refused := func(step string) {
						t.Helper()
						if got := r.launch(t); got.status < http.StatusBadRequest || r.launchCount(t) != 0 {
							t.Errorf("launch %s = %s with %d launch bindings, want a refusal with none", step, got, r.launchCount(t))
						}
					}
					bind := func(step string) *report.Placement {
						t.Helper()
						answer := r.launch(t)
						var got report.Confirmation
						if err := json.Unmarshal(answer.body, &got); err != nil || answer.status != http.StatusOK || got.Placement == nil {
							t.Fatalf("launch %s = %s, want HTTP 200 with a placement: %v", step, answer, err)
						}
						stored, bound := r.storedPull(t, p.repo), placementIdentity(got.Placement)
						stored.repoID, stored.pullID, bound.repoID, bound.pullID = 0, 0, 0, 0
						if err := identityDiff(stored, bound); err != nil {
							t.Errorf("binding %s against the stored event: %v", step, err)
						}
						return got.Placement
					}

					refused("before any signed event")
					release := r.holdIntake(t)
					id := uuid.NewString()
					first := r.sendPull(t, p, id)
					var envelope contracts.Envelope
					if err := json.Unmarshal(first.Data, &envelope); err != nil || (envelope.GithubBody != "") != form.body {
						t.Fatalf("event body present = %t, want %t: %v", envelope.GithubBody != "", form.body, err)
					}
					r.requireNoStoredPull(t, p)
					refused("while the signed event waited")
					unread("while the signed event waited")
					release()
					r.awaitConsumption(t, first)
					if err := identityDiff(p.identity(), r.storedPull(t, p.repo)); err != nil {
						t.Fatalf("stored event once the delayed delivery arrived: %v", err)
					}
					r.requireStored(t, p, "open", "")
					binding := bind("once the event was stored")
					same := func(step string) {
						t.Helper()
						if err := identityDiff(p.identity(), r.storedPull(t, p.repo)); err != nil {
							t.Errorf("stored event %s: %v", step, err)
						}
						r.requireStored(t, p, "open", "")
						if after := bind(step); *after != *binding {
							t.Errorf("binding %s = %+v, want %+v", step, after, binding)
						}
						if saved, count := r.savedPlacement(t), r.launchCount(t); saved != *binding || count != 1 {
							t.Errorf("saved placement %s = %+v in %d launches, want %+v in 1", step, saved, count, binding)
						}
						unread(step)
					}
					same("after the first binding")

					if replay := r.sendPull(t, p, id); replay.Sequence != first.Sequence {
						t.Errorf("the same delivery was stored again at %d after %d", replay.Sequence, first.Sequence)
					}
					same("after the replay")

					r.observe(t, former)
					same("after the late event from the former repository")

					r.observe(t, conflict)
					if err := identityDiff(conflict.identity(), r.storedPull(t, conflict.repo)); err != nil {
						t.Errorf("stored conflicting event: %v", err)
					}
					r.requireStored(t, conflict, "open", "")
					same("after the conflicting event")

					r.stopDispatch(t)
					r.startDispatch(t, true)
					same("after the restart")
				})
			}
		})
	}
}

func TestSignedPullWebhookBypassIntakeWithInsertedRow(t *testing.T) {
	t.Parallel()
	t.Run("PlantedRowWithoutSignedDelivery", func(t *testing.T) {
		r := newWebhookPullRig(t, webhookPullConfig{body: true})
		p := r.pull
		apitest.SeedExec(t, r.workflow.Database, "plant a matching row without a signed GitHub delivery", `insert into pull_request_heads
		(repo, number, head_sha, base_ref, base_sha, head_ref, state, issue_key, attribution_complete,
		 pull_repository_id, pull_request_id, event_at, verified_head_repository, verified_repository_head_sha,
		 verified_repository_event_at, verified_repository_pull_repository_id, verified_repository_pull_request_id)
		values ($1, $2, $3, 'main', $4, 'legion/widgets', 'open', $5, true, $6, $7, $8, $1, $3, $8, $6, $7)`,
			p.repo, webhookPullNumber, p.head, webhookPullBase, r.workflow.Issue.Key, p.repoID, p.pullID, p.at)
		r.requireNoWebhook(t, p)
		r.requirePendingLaunch(t)
	})
}

func TestSignedPullWebhookOmittedConsumerWithoutWindow(t *testing.T) {
	t.Parallel()
	t.Run("ConsumerOmittedUntilRestart", func(t *testing.T) {
		r := newWebhookPullRig(t, webhookPullConfig{body: true, noConsumer: true})
		p := r.pull
		msg := r.sendPull(t, p, uuid.NewString())
		r.requireNoStoredPull(t, p)
		r.requirePendingLaunch(t)
		r.stopDispatch(t)
		delete(r.env, "DISPATCH_NATS_DISABLED")
		r.startDispatch(t, true)
		r.awaitConsumption(t, msg)
		r.requireStored(t, p, "open", "")
		r.requireBinding(t, p)
	})
}

func TestSignedPullWebhookInvalidSignature(t *testing.T) {
	t.Parallel()
	r := newWebhookPullRig(t, webhookPullConfig{body: true})
	for _, tc := range []struct{ name, key string }{{"WrongSignature", "mismatched-test-signing-key"}, {"MissingSignature", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			p := r.pull
			id := uuid.NewString()
			if answer := r.webhook(t, "pull_request", id, tc.key, p.payload(r.workflow.Issue.Key)); answer.status != http.StatusUnauthorized {
				t.Errorf("listener accepted %s as %s, want HTTP 401", tc.name, answer)
			}
			r.requireNoWebhook(t, p)
			r.requireNoStoredPull(t, p)
			r.requirePendingLaunch(t)
		})
	}
}

func (r *webhookPullRig) requireNoStoredPull(t *testing.T, p webhookPull) {
	t.Helper()
	if n := apitest.CountRows(t, r.workflow.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = $2`, p.repo, webhookPullNumber); n != 0 {
		t.Errorf("Dispatch stored %d rows for %s#%d without a consumed signed event", n, p.repo, webhookPullNumber)
	}
}

func (r *webhookPullRig) requireNoWebhook(t *testing.T, p webhookPull) {
	t.Helper()
	if event, err := r.js.GetLastMsg(testnatsstream.NotificationsStream, p.subject(), natsgo.Context(testwait.Context(t))); err != natsgo.ErrMsgNotFound {
		t.Errorf("signed pull stream record exists without an accepted webhook: event=%v, error=%v", event != nil, err)
	}
}

func TestSignedPullWebhookIdentityAndSpelling(t *testing.T) {
	t.Parallel()
	t.Run("ReusedSpelling", func(t *testing.T) {
		r := newWebhookPullRig(t, webhookPullConfig{body: true})
		p := r.pull
		former := p
		former.repoID, former.pullID, former.at = p.repoID-1, p.pullID-1, p.at.Add(-time.Second)
		r.observe(t, former)
		candidate := r.storedPull(t, p.repo)
		if candidate != former.identity() {
			t.Errorf("Dispatch stored the former repository's event as %s, want %s", candidate, former.identity())
		}
		if identityDiff(p.identity(), candidate) == nil {
			t.Errorf("the stored event %s passes the identity comparison for the current pull", candidate)
		}
		if n := apitest.CountRows(t, r.workflow.Database, `select count(*) from pull_request_heads
			where lower(repo) = lower($1) and number = $2 and (pull_repository_id = $3 or pull_request_id = $4)`,
			p.repo, webhookPullNumber, p.repoID, p.pullID); n != 0 {
			t.Errorf("Dispatch stored %d rows that give the former repository's event an identifier of the current pull", n)
		}
		r.requirePendingLaunch(t)
		r.observe(t, p)
		r.requireStored(t, p, "open", "")
		binding := r.requireBinding(t, p)
		spelled := *binding
		spelled.RepositoryID, spelled.PullID = former.repoID, former.pullID
		if identityDiff(p.identity(), placementIdentity(&spelled)) == nil {
			t.Errorf("the binding %+v, named like the current pull with the former identifiers, passes the identity comparison", spelled)
		}
		former.action = "closed"
		r.observe(t, former)
		if err := identityDiff(p.identity(), r.storedPull(t, p.repo)); err != nil {
			t.Errorf("stored event after the late event from the former repository: %v", err)
		}
		r.requireStored(t, p, "open", "")
		if after := r.requireBinding(t, p); *after != *binding {
			t.Errorf("late event from %d/%d changed binding from %+v to %+v", former.repoID, former.pullID, binding, after)
		}
	})
	for _, tc := range []struct {
		name, action, newName string
		changes               map[string]any
	}{
		{"RenameKeepsIDs", "renamed", webhookPullRenamed, map[string]any{"repository": map[string]any{"name": map[string]string{"from": "widgets"}}}},
		{"TransferKeepsIDs", "transferred", "new-owner/widgets", map[string]any{"owner": map[string]any{"from": map[string]string{"login": "acme"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWebhookPullRig(t, webhookPullConfig{body: true})
			p := r.pull
			r.observe(t, p)
			r.requireStored(t, p, "open", "")
			binding := r.requireBinding(t, p)
			moved := p
			moved.repo, moved.action, moved.at = tc.newName, "synchronize", p.at.Add(time.Second)
			if answer := r.webhook(t, "repository", uuid.NewString(), rulesWebhookSecret, map[string]any{
				"action": tc.action, "repository": moved.repository(), "changes": tc.changes,
			}); answer.status != http.StatusOK {
				t.Fatalf("signed repository %s = %s, want HTTP 200", tc.action, answer)
			}
			r.observe(t, moved)
			r.requireStored(t, moved, "open", "")
			if after := r.requireBinding(t, p); *after != *binding {
				t.Errorf("repository %s changed binding from %+v to %+v", tc.action, binding, after)
			}
		})
	}
	t.Run("ConflictingSignedIDsOnReplay", func(t *testing.T) {
		r := newWebhookPullRig(t, webhookPullConfig{body: true})
		p := r.pull
		r.observe(t, p)
		r.requireStored(t, p, "open", "")
		binding := r.requireBinding(t, p)
		conflict := p
		conflict.repo, conflict.pullID, conflict.at = webhookPullRenamed, p.pullID+1, p.at.Add(time.Second)
		r.observe(t, conflict)
		r.requireStored(t, conflict, "open", "")
		if replayed := r.requireBinding(t, p); *replayed != *binding {
			t.Errorf("replay returned placement %+v, want the original %+v", replayed, binding)
		}
		if saved := r.savedPlacement(t); saved != *binding || r.launchCount(t) != 1 {
			t.Errorf("conflicting observation left placement %+v, want %+v", saved, binding)
		}
	})
	t.Run("ConflictingSignedIDsAtFreshLaunch", func(t *testing.T) {
		r := newWebhookPullRig(t, webhookPullConfig{body: true, github: true})
		p := r.pull
		conflict := p
		conflict.repo, conflict.pullID, conflict.at = webhookPullRenamed, p.pullID+1, p.at.Add(time.Second)
		r.observe(t, p)
		r.observe(t, conflict)
		r.requireStored(t, p, "open", "")
		r.requireStored(t, conflict, "open", "")

		answer := r.withNoIdentityRead(t, "fresh launch with conflicting signed identities", func() httpAnswer {
			return r.launch(t)
		})
		if answer.status != http.StatusConflict || answer.code() != "RUN_REPORT_CONFLICT" {
			t.Errorf("fresh launch with conflicting signed pull IDs = %s, want HTTP 409 RUN_REPORT_CONFLICT", answer)
		}
		if count := r.launchCount(t); count != 0 {
			t.Errorf("fresh launch with conflicting signed pull IDs wrote %d launch bindings, want 0", count)
		}
		r.acceptedReceipts(t, 0)
	})
}

func TestSignedPullWebhookMergedLifecycle(t *testing.T) {
	t.Parallel()
	r := newWebhookPullRig(t, webhookPullConfig{body: true})
	p := r.pull
	r.observe(t, p)
	r.requireStored(t, p, "open", "")
	p.action, p.head, p.at = "synchronize", webhookPullNext, p.at.Add(time.Second)
	r.observe(t, p)
	r.requireStored(t, p, "open", "")
	p.action, p.at = "closed", p.at.Add(time.Second)
	r.observe(t, p)
	r.requireStored(t, p, "merged", webhookPullMerge)
}
