package daemon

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
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type nextChangeRun struct {
	*besideRun
	architect *stepClaimant
	bus       *nats.Conn
	inbox     <-chan idleRigEnvelope
	fences    chan string
	relayed   []idleRigEnvelope
	receipts  []string
	fixes     []string
	db        *pgx.Conn
	applied   atomic.Int64
	began     time.Time
}

const nextChangeFenceHeader = "Legion-Test-Relay-Fence"

type nextChangeWait struct {
	id         string
	wakeAt     time.Time
	declaredAt time.Time
	attempt    string
	launch     uint64
	task       string
	session    string
}

type nextChangeRunning struct {
	name, id string
	task     attestationTask
}

func (s *nextChangeRun) architectInbox(bus *nats.Conn) <-chan idleRigEnvelope {
	t := s.t
	t.Helper()
	session := s.architect.session
	messages := make(chan idleRigEnvelope, 128)
	sub, err := bus.Subscribe(idleRigDeliverSubjectPrefix+session, func(msg *nats.Msg) {
		if fence := msg.Header.Get(nextChangeFenceHeader); fence != "" {
			s.fences <- fence
			return
		}
		if msg.Header.Get(idleRigProbeHeader) != "1" {
			var envelope idleRigEnvelope
			if err := json.Unmarshal(msg.Data, &envelope); err != nil {
				t.Errorf("decode the Envoy relay of %s: %v", session, err)
				return
			}
			messages <- envelope
		}
		_ = msg.Respond([]byte(idleRigRelayDone))
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := bus.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/interests/subscribe", map[string]any{"session_id": session, "topics": []string{}, "self_subscribed": true,
			"capabilities": []string{"aside", "steer"},
			"delivery":     map[string]any{"consumer": true, "epoch": fmt.Sprint(s.r.d.claim(s.architect.token).Generation)}}},
		{"/v1/roles/set", map[string]any{"session_id": session, "role": string(s.architect.token)}},
	} {
		encoded, err := json.Marshal(call.body)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.listener.url+call.path, bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+besideListenerToken)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("%s of %s = %d %s (%v)", call.path, session, response.StatusCode, answer, err)
		}
	}
	return messages
}

func (s *nextChangeRun) running(name, id string, task attestationTask) nextChangeRunning {
	s.t.Helper()
	if starts := launchesOfToken(s.r.rt, task.worker.token); starts != 1 {
		s.t.Fatalf("UNKNOWN: the process of %s started %d times before it ran beside A's merge, want once", name, starts)
	}
	return nextChangeRunning{name: name, id: id, task: task}
}

func (s *nextChangeRun) currentWait(id string) *report.TaskWait {
	s.t.Helper()
	for _, wait := range readTypedPlan(s.t, s.client, s.r.key).TaskWaits() {
		if wait.ID == id && wait.Current && wait.EndedAt == nil {
			return &wait
		}
	}
	return nil
}

func (s *nextChangeRun) stillWaits(wait nextChangeWait, task attestationTask) {
	t := s.t
	t.Helper()
	held := s.currentWait(wait.id)
	if held == nil || held.Attempt != wait.attempt || held.Launch != wait.launch || held.Task != wait.task ||
		held.Session != wait.session || !held.DeclaredAt.Equal(wait.declaredAt) || !held.WakeAt.Equal(wait.wakeAt) {
		t.Fatalf("after B merged, Y is no longer in its declared wait %s: %+v", wait.id, held)
	}
	view := readTypedPlan(t, s.client, s.r.key)
	if attempt := attestationAttempt(t, view, task.start.Run); !attempt.Current || attempt.Report != nil || typedPlanSlot(t, view, "y").Attempt != attempt.ID {
		t.Fatalf("after B merged, Y's original attempt %s does not wait: %+v", task.start.Run, attempt)
	}
	if slot := typedPlanSlot(t, view, "w"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("after B merged, W no longer needs Y: %+v", slot)
	}
}

func (s *nextChangeRun) endWait(wait nextChangeWait, task attestationTask) {
	t := s.t
	t.Helper()
	task.worker.mu.Lock()
	secret := task.worker.secret
	task.worker.mu.Unlock()
	status, body := s.r.d.request(http.MethodPost, "/legion/v1/claims/wait-news", api.WaitNewsRequest{ClaimToken: task.worker.token,
		SessionID: task.worker.session, Secret: secret, WaitID: wait.id}, false)
	var news api.WaitNewsResponse
	if err := json.Unmarshal(body, &news); status != http.StatusOK || err != nil || !news.Ended {
		t.Fatalf("UNKNOWN: the end of Y's wait %s = %d %s (%v)", wait.id, status, body, err)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to end Y's wait", func() bool { return s.currentWait(wait.id) == nil })
	var attempt, session, taskKey string
	var launch int64
	var declaredAt, wakeAt time.Time
	var endedAt *time.Time
	if err := s.db.QueryRow(t.Context(), `select w.attempt::text, w.launch, w.session, a.task_key, w.declared_at, w.wake_at, w.ended_at
		from workflow_task_waits w join workflow_task_attempts a on a.issue_key = w.issue_key and a.id = w.attempt
		where w.issue_key = $1 and w.id = $2::uuid`, s.r.key, wait.id).Scan(&attempt, &launch, &session, &taskKey, &declaredAt, &wakeAt, &endedAt); err != nil {
		t.Fatalf("read Y's wait %s after its end: %v", wait.id, err)
	}
	if attempt != wait.attempt || launch < 0 || uint64(launch) != wait.launch || session != wait.session || taskKey != wait.task ||
		!declaredAt.Equal(wait.declaredAt) || !wakeAt.Equal(wait.wakeAt) || endedAt == nil {
		t.Fatalf("after its end, Y's wait %s is not the wait Y declared with an end: attempt %s, launch %d, session %s, task %s, declared %s, wake %s, ended %v; declared %+v",
			wait.id, attempt, launch, session, taskKey, declaredAt, wakeAt, endedAt, wait)
	}
}

func (s *nextChangeRun) phase(name string) {
	s.t.Logf("+%.2fs %s", time.Since(s.began).Seconds(), name)
}

func newNextChangeRun(t *testing.T) *nextChangeRun {
	t.Helper()
	var envoy atomic.Pointer[url.URL]
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		target := envoy.Load()
		if target == nil {
			http.Error(w, "the Envoy listener has not started", http.StatusServiceUnavailable)
			return
		}
		httputil.NewSingleHostReverseProxy(target).ServeHTTP(w, req)
	}))
	t.Cleanup(relay.Close)
	issuer, identity := besideDispatchIdentity(t)
	s := &nextChangeRun{besideRun: &besideRun{t: t}, began: time.Now()}
	s.r, s.client = newNextChangeRig(t, func(r *tasksRig) {
		s.listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "defect-beside-run", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1", "ENVOY_API_TOKEN="+besideListenerToken,
			"ENVOY_OIDC_ISSUER="+issuer, "ENVOY_OIDC_AUDIENCE="+besideListenerAudience,
			"ENVOY_OIDC_ACCOUNTS="+besideDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL="+besideDispatchPrincipal)
		r.cfg.EnvoyURL = s.listener.url
		r.cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "envoy-token")
		if err := os.WriteFile(r.cfg.EnvoyTokenFile, []byte(besideListenerToken+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		target, err := url.Parse(s.listener.url)
		if err != nil {
			t.Fatal(err)
		}
		envoy.Store(target)
		issue := r.key
		r.tune = func(o *overrides) {
			o.taskQueue = func(q *taskIssueQueue) {
				apply := q.apply
				q.apply = func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
					err := apply(ctx, snapshot)
					for err == nil && snapshot.Issue == issue {
						seen := s.applied.Load()
						if seen >= snapshot.Revision || s.applied.CompareAndSwap(seen, snapshot.Revision) {
							break
						}
					}
					return err
				}
			}
		}
	}, "ENVOY_URL="+relay.URL, "ENVOY_ACCOUNT_TOKEN_FILE="+identity)
	s.phase("the daemon booted")
	s.architect = s.r.worker(claim.RoleArchitect)
	bus, err := nats.Connect(s.r.cfg.NatsURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	s.bus, s.fences = bus, make(chan string, 8)
	s.inbox = s.architectInbox(bus)
	s.db, err = pgx.Connect(t.Context(), s.r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	t.Cleanup(func() { _ = s.db.Close(testwait.Context(t)) })
	return s
}

func newNextChangeRig(t *testing.T, configure func(*tasksRig), dispatchEnv ...string) (*tasksRig, *dispatch.HTTPClient) {
	t.Helper()
	started := time.Now()
	natsURL := testnats.InProcessURL(t)
	testnats.CreateStream(t, workflowJetStream(t, natsURL), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	proof := newLiveProofOn(t, natsURL)
	r := newTasksPodRig(t, &proof, false)
	t.Logf("+%.2fs the pod rig started", time.Since(started).Seconds())
	r.repo.Identify(attestationRepositoryID)

	repository := "/repos/" + liveRepo
	app := newRigGitHubCore(t, r.repo.Head(t, "main"))
	routes := http.NewServeMux()
	app.registerRoutes(routes, repository)
	roleContents := repository + "/contents/" + repositoryRolesDir
	routes.HandleFunc("GET "+roleContents, func(w http.ResponseWriter, req *http.Request) {
		out, err := r.git.Try(r.repo.Dir(), "git", "ls-tree", "--name-only", req.URL.Query().Get("ref")+":"+repositoryRolesDir)
		if err != nil {
			app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		var entries []map[string]string
		for name := range strings.Lines(out) {
			entries = append(entries, map[string]string{"name": strings.TrimSpace(name), "type": "file"})
		}
		app.write(w, http.StatusOK, entries)
	})
	routes.HandleFunc("GET "+roleContents+"/{name}", func(w http.ResponseWriter, req *http.Request) {
		out, err := r.git.Try(r.repo.Dir(), "git", "show", "--no-ext-diff", req.URL.Query().Get("ref")+":"+repositoryRolesDir+"/"+req.PathValue("name"))
		if err != nil {
			app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		_, _ = fmt.Fprint(w, out)
	})
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			if suffix, found := strings.CutPrefix(req.URL.Path, repository+"/pulls/"); found && !strings.Contains(suffix, "/") {
				r.pullAnswers(w, req)
				return
			}
			if ref, found := strings.CutPrefix(req.URL.Path, repository+"/commits/"); found && strings.HasSuffix(ref, "/pulls") {
				commitPulls(r, app, w, req, strings.TrimSuffix(ref, "/pulls"))
				return
			}
		}
		if r.repo.Handler(w, req) {
			return
		}
		if ref, commit := strings.CutPrefix(req.URL.Path, repository+"/commits/"); req.Method == http.MethodGet && commit {
			out, err := r.git.Try(r.repo.Dir(), "git", "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
			if err != nil {
				http.NotFound(w, req)
				return
			}
			sha := strings.TrimSpace(out)
			if strings.Contains(req.Header.Get("Accept"), "vnd.github.sha") {
				_, _ = fmt.Fprint(w, sha)
				return
			}
			app.write(w, http.StatusOK, map[string]string{"sha": sha})
			return
		}
		routes.ServeHTTP(w, req)
	}})
	t.Logf("+%.2fs the GitHub stand-in started", time.Since(started).Seconds())
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: r.githubURL, env: append(slices.Clone(createsStaged), dispatchEnv...)})
	t.Logf("+%.2fs Dispatch started", time.Since(started).Seconds())
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, config.Project{}, nil)
	t.Logf("+%.2fs the owner steps were seeded", time.Since(started).Seconds())
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	if configure != nil {
		configure(r)
	}
	client := typedPlanDispatchClient(t, r.cfg)
	r.boot()
	r.registerArchitects()
	return r, client
}

func commitPulls(r *tasksRig, app *rigGitHubCore, w http.ResponseWriter, req *http.Request, sha string) {
	listed := httptest.NewRecorder()
	all := req.Clone(req.Context())
	all.URL.Path, all.URL.RawQuery = "/repos/"+liveRepo+"/pulls", "state=all&per_page=100"
	r.pullAnswers(listed, all)
	var pulls []map[string]any
	if err := json.Unmarshal(listed.Body.Bytes(), &pulls); listed.Code != http.StatusOK || err != nil {
		http.Error(w, "the pull requests of the repository could not be read", http.StatusInternalServerError)
		return
	}
	_, onMain := r.git.Try(r.repo.Dir(), "git", "merge-base", "--is-ancestor", sha, "main")
	r.githubMu.Lock()
	merged := maps.Clone(r.merged)
	r.githubMu.Unlock()
	found := []map[string]any{}
	for _, pull := range pulls {
		number, _ := pull["number"].(float64)
		head, _ := pull["head"].(map[string]any)
		atHead := head != nil && head["sha"] == sha
		merge, wasMerged := merged[int(number)]
		if onMain == nil && wasMerged && (merge == sha || atHead) || onMain != nil && atHead {
			found = append(found, pull)
		}
	}
	app.write(w, http.StatusOK, found)
}

func (s *nextChangeRun) repositoryRead() {
	t := s.t
	t.Helper()
	var id int64
	var branch string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to read "+liveRepo+" from GitHub at the project's setup", func() bool {
		err := s.db.QueryRow(t.Context(), `select coalesce((select repository_id from project_repository_ids where project = $1 and repo = $2), 0),
			coalesce((select default_branch from repository_default_branches where repo = $2), '')`, s.r.cfg.Project, liveRepo).Scan(&id, &branch)
		if err != nil {
			t.Fatal(err)
		}
		return id == attestationRepositoryID && branch == "main"
	})
}

func (s *nextChangeRun) open(id, base string) besideWork {
	t := s.t
	t.Helper()
	branch := claim.IssueBranch(s.r.key) + "." + id
	head := s.r.repo.Commit(t, branch, map[string]string{id + ".txt": id + "\n"}, "Implement "+id)
	var pull map[string]any
	s.r.hub("join", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"head": branch, "base": "main", "title": s.r.key + " " + id},
		http.StatusCreated, &pull)
	number, _ := pull["number"].(float64)
	if number == 0 {
		t.Fatalf("GitHub opened no pull request of %s: %+v", branch, pull)
	}
	pull["user"] = map[string]any{"login": "fixture-worker", "type": "User"}
	s.webhook("pull_request", fmt.Sprintf("open-%s-%d", s.r.key, int(number)), map[string]any{"action": "opened", "number": int(number), "pull_request": pull})
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to record pull request #%d of %s from its webhook", int(number), id), func() bool {
		var recorded bool
		err := s.db.QueryRow(t.Context(), `select exists (select from pull_request_heads where lower(repo) = lower($1) and number = $2
			and head_sha = $3 and issue_key = $4 and state = 'open' and attribution_complete)`, liveRepo, int(number), head, s.r.key).Scan(&recorded)
		if err != nil {
			t.Fatal(err)
		}
		return recorded
	})
	if base != "" {
		if pulled := s.r.repo.Head(t, "main"); pulled != base {
			t.Fatalf("UNKNOWN: main moved from %s to %s while %s opened", base, pulled, id)
		}
	}
	return besideWork{id: id, branch: branch, head: head, pull: int(number)}
}

func (s *nextChangeRun) webhook(event, delivery string, payload map[string]any) {
	t := s.t
	t.Helper()
	payload["repository"] = map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
		"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}}
	payload["installation"] = map[string]int{"id": 77}
	payload["sender"] = map[string]string{"login": "fixture-worker", "type": "User"}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(findingWebhookSecret))
	mac.Write(body)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.listener.url+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		answer, _ := io.ReadAll(response.Body)
		t.Fatalf("Envoy webhook %s %s = %d %s", event, delivery, response.StatusCode, answer)
	}
}

func (s *nextChangeRun) take(id string, role claim.Role, head string, pulls ...int) attestationTask {
	s.t.Helper()
	return takeAttestationTask(s.r, s.client, id, role, head, pulls...)
}

func (s *nextChangeRun) passed(w besideWork, id string) {
	s.t.Helper()
	review := s.take(id, claim.RoleReviewer, w.head, w.pull)
	review.submit(s.t, s.client, report.Facts{Summary: "Independent review of " + w.id + ".", Verdict: "pass", Commit: w.head, Body: "{}"})
	review.worker.endTurn()
}

func (s *nextChangeRun) generatedBy(role string, of attestationTask, w besideWork) attestationTask {
	s.t.Helper()
	return s.take("generated/"+role+"/1/"+of.saved.Task, claim.Role(role), w.head, w.pull)
}

func (s *nextChangeRun) retroDone(of attestationTask, w besideWork) {
	s.t.Helper()
	retro := s.generatedBy("retro", of, w)
	retro.submit(s.t, s.client, report.Facts{Summary: "Retro of " + w.id + ".", Rating: new(4), RatingReason: new("The plan gave " + w.id + " an independent review.")})
	retro.worker.endTurn()
}

func (s *nextChangeRun) declareExactWait(task attestationTask, wakeAt time.Time) nextChangeWait {
	t := s.t
	t.Helper()
	task.worker.mu.Lock()
	secret := task.worker.secret
	task.worker.mu.Unlock()
	status, body := s.r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: task.worker.token,
		SessionID: task.worker.session, Secret: secret, WaitingOn: "the service y needs", WakeAt: wakeAt.Format(time.RFC3339)}, false)
	var declared api.WaitResponse
	if err := json.Unmarshal(body, &declared); status != http.StatusOK || err != nil || declared.Wait == nil ||
		declared.Wait.TaskAttempt != task.start.Run || declared.Wait.TaskLaunch != task.start.Launch || !declared.Wait.WakeAt.Equal(wakeAt) {
		t.Fatalf("UNKNOWN: Y's wait of 24 hours on attempt %s = %d %s (%v)", task.start.Run, status, body, err)
	}
	wait := s.currentWait(declared.Wait.ID)
	if wait == nil || wait.Attempt != task.start.Run || wait.Launch != task.start.Launch || wait.Session != task.saved.Session ||
		!wait.WakeAt.Equal(wakeAt) {
		t.Fatalf("UNKNOWN: Dispatch holds no current wait %s on Y's attempt %s until %s, as Y declared: %+v",
			declared.Wait.ID, task.start.Run, wakeAt.Format(time.RFC3339), wait)
	}
	return nextChangeWait{id: wait.ID, wakeAt: wait.WakeAt, declaredAt: wait.DeclaredAt, attempt: wait.Attempt, launch: wait.Launch,
		task: wait.Task, session: wait.Session}
}

func (s *nextChangeRun) stops(token claim.Token) int {
	stops := 0
	for _, call := range s.r.rt.Calls() {
		if call.Method == "Stop" && call.Locator.Claim == token || call.Method == "Release" && call.Released.Claim == token {
			stops++
		}
	}
	return stops
}

func (s *nextChangeRun) runState(view dispatch.WorkflowSnapshot, run nextChangeRunning, receipt string) string {
	t := s.t
	t.Helper()
	attempt := attestationAttempt(t, view, run.task.start.Run)
	slot := typedPlanSlot(t, view, run.id)
	attempts := 0
	for _, each := range view.Attempts {
		if each.Definition.ID == run.id {
			attempts++
		}
	}
	starts, stops := launchesOfToken(s.r.rt, run.task.worker.token), s.stops(run.task.worker.token)
	held, found, err := s.r.st.ReadClaim(t.Context(), run.task.worker.token)
	if err != nil {
		t.Fatal(err)
	}
	_, inTurn := held.OpenTurn()
	goesOn := attempts == 1 && slot.Attempt == attempt.ID && slot.Key == run.task.saved.Task && len(attempt.Launches) == 1 &&
		attempt.Launches[0].Number == run.task.start.Launch && attempt.Launches[0].Session == run.task.saved.Session &&
		!attempt.Launches[0].Retired && starts == 1
	if receipt == "" {
		goesOn = goesOn && attempt.Current && attempt.Report == nil && attempt.Launches[0].EndedAt == nil &&
			attempt.Launches[0].ScopeEndedAt == nil && slot.ClosedAt == nil && !slot.Cancelled && !slot.ReleaseRequired &&
			stops == 0 && found && inTurn
	} else {
		goesOn = goesOn && attempt.Report != nil && attempt.Report.ID == receipt
	}
	if goesOn {
		return run.name + " goes on"
	}
	return fmt.Sprintf("%s ended: attempt %+v, slot %+v, %d attempts of %s, %d process starts (want 1), %d process stops, in a turn %t",
		run.name, attempt, slot, attempts, run.id, starts, stops, found && inTurn)
}

func (s *nextChangeRun) goesOn(view dispatch.WorkflowSnapshot, when string, run nextChangeRunning, receipt string) {
	s.t.Helper()
	if state := s.runState(view, run, receipt); state != run.name+" goes on" {
		s.t.Fatalf("%s: %s", when, state)
	}
}

func (s *nextChangeRun) appliedThrough(when string, mark int64) {
	s.t.Helper()
	testwait.WithinPolling(s.t, stepRecordsWait, testwait.Poll, fmt.Sprintf("the daemon to apply a read of the issue at revision %d or later %s", mark, when), func() bool {
		return s.applied.Load() >= mark
	})
}

func (s *nextChangeRun) holdsWhile(when string, runs ...nextChangeRunning) {
	t := s.t
	t.Helper()
	mark := s.maxSeq()
	s.appliedThrough(when, mark)
	parts := []string{s.nextChangeStart()}
	failed := parts[0] != "the next change did not start"
	view := readTypedPlan(t, s.client, s.r.key)
	for _, run := range runs {
		state := s.runState(view, run, "")
		failed = failed || state != run.name+" goes on"
		parts = append(parts, state)
	}
	if failed {
		t.Fatalf("%s: %s", when, strings.Join(parts, "; "))
	}
	t.Logf("%s: %s, judged after the daemon applied revision %d, at or after revision %d", when, strings.Join(parts, "; "), s.applied.Load(), mark)
}

func (s *nextChangeRun) busy(waiting attestationTask) []string {
	t := s.t
	t.Helper()
	var busy []string
	for _, attempt := range readTypedPlan(t, s.client, s.r.key).Attempts {
		if attempt.ID != waiting.start.Run && !slices.Contains(s.fixes, attempt.Definition.ID) && attempt.Current && attempt.Report == nil && len(attempt.Launches) != 0 {
			busy = append(busy, "attempt "+attempt.Definition.ID+" has no report")
		}
	}
	architect, found, err := s.r.st.ReadClaim(t.Context(), s.architect.token)
	if err != nil || !found {
		t.Fatalf("UNKNOWN: the daemon holds no claim of the architect %s (%v)", s.architect.token, err)
	}
	claims, err := s.r.st.IssueClaims(t.Context(), architect.Project, s.r.key)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(claims, func(held supervise.Claim) bool { return held.Token == s.architect.token }) {
		t.Fatalf("UNKNOWN: the daemon holds no claim of the architect %s among the claims of %s in project %s: %+v", s.architect.token, s.r.key, architect.Project, claims)
	}
	for _, held := range claims {
		if _, inTurn := held.OpenTurn(); inTurn {
			busy = append(busy, string(held.Token)+" takes a turn")
		}
	}
	return busy
}

func (s *nextChangeRun) idleWhileWaits(when string, wait nextChangeWait, waiting attestationTask) {
	t := s.t
	t.Helper()
	var busy []string
	var mark int64
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		s.architectTurnsEnd()
		if busy = s.busy(waiting); len(busy) != 0 {
			return false
		}
		mark = s.maxSeq()
		s.appliedThrough(when, mark)
		busy = s.busy(waiting)
		return len(busy) == 0 && s.maxSeq() == mark
	}) {
		t.Fatalf("UNKNOWN: an agent still works %s: %q", when, busy)
	}
	s.stillWaits(wait, waiting)
	if start := s.nextChangeStart(); start != "the next change did not start" {
		t.Fatalf("%s: %s", when, start)
	}
	t.Logf("%s: no claim of the issue takes a turn and the next change did not start, judged after the daemon applied revision %d, at or after revision %d",
		when, s.applied.Load(), mark)
}

func (s *nextChangeRun) fixStarts() []string {
	t := s.t
	t.Helper()
	view := readTypedPlan(t, s.client, s.r.key)
	var started []string
	for _, id := range s.fixes {
		slot := typedPlanSlot(t, view, id)
		launches, err := s.r.st.TaskLaunches(t.Context(), s.r.key, slot.Key)
		if err != nil {
			t.Fatal(err)
		}
		for _, launch := range launches {
			if starts := launchesOfToken(s.r.rt, launch.Claim); starts != 0 {
				started = append(started, fmt.Sprintf("%s launch %d of attempt %s, process %s started %d times", id, launch.Launch, launch.Attempt, launch.Claim, starts))
			}
		}
	}
	return started
}

func (s *nextChangeRun) nextChangeStart() string {
	t := s.t
	t.Helper()
	var granted, ready, started []string
	read := func() {
		view := readTypedPlan(t, s.client, s.r.key)
		granted, ready = nil, nil
		for _, attempt := range view.Attempts {
			if slices.Contains(s.fixes, attempt.Definition.ID) {
				granted = append(granted, fmt.Sprintf("%s attempt %s", attempt.Definition.ID, attempt.ID))
			}
		}
		for _, id := range s.fixes {
			if slot := typedPlanSlot(t, view, id); slot.Ready || slot.LaunchReady {
				ready = append(ready, fmt.Sprintf("%s is %+v", id, slot))
			}
		}
		started = s.fixStarts()
	}
	read()
	if len(granted) == 0 && len(ready) == 0 && len(started) == 0 {
		return "the next change did not start"
	}
	testwait.Holds(15*time.Second, testwait.Poll, func() bool { read(); return len(started) != 0 })
	switch {
	case len(started) != 0:
		return "the next change started: Dispatch granted " + strings.Join(granted, ", ") + ", and " + strings.Join(started, ", ")
	case len(granted) != 0:
		return "the next change was granted and did not start: Dispatch granted " + strings.Join(granted, ", ")
	}
	return "the next change became ready and did not start: " + strings.Join(ready, ", ")
}

func (s *nextChangeRun) mergerEvidence(merger attestationTask, receipt string, a besideWork) {
	t := s.t
	t.Helper()
	kept, err := s.client.RunReportReceipt(t.Context(), s.r.key, merger.start.Run, receipt)
	if err != nil || kept.ID != receipt || !kept.ForLaunch(s.r.key, merger.start.Run, merger.start.Launch, merger.saved.Session) ||
		kept.Facts.Verdict != "fail" || kept.Facts.Commit != a.head || !slices.Equal(kept.Facts.FailedTasks, []string{a.id}) {
		t.Fatalf("the merger's defect report after the merge is not A's merger's failure of %s at %s: %+v (%v)", a.id, a.head, kept, err)
	}
}

func (s *nextChangeRun) maxSeq() int64 {
	var seq int64
	for _, event := range scratchEventsOf(s.t, s.r.dispatch.base, s.r.key) {
		seq = max(seq, event.Seq)
	}
	return seq
}

func (s *nextChangeRun) failedCheck(commit string) string {
	t := s.t
	t.Helper()
	var recorded struct {
		Result struct {
			ID        string `json:"id"`
			CommitSHA string `json:"commit_sha"`
			Verdict   string `json:"verdict"`
		} `json:"result"`
	}
	s.r.person(http.MethodPost, "/api/v1/issues/"+s.r.key+"/results", map[string]string{
		"check": "proof", "verdict": "fail", "commit": commit, "surface": "cli", "run": "check a",
		"observed": "The proof of a failed after its merge.", "negative_control": "Break the change and require a failure.",
	}, http.StatusCreated, &recorded)
	if recorded.Result.ID == "" || recorded.Result.CommitSHA != commit || recorded.Result.Verdict != "fail" {
		t.Fatalf("UNKNOWN: Dispatch recorded the failed check after the merge as %+v, want a failure at %s", recorded.Result, commit)
	}
	return recorded.Result.ID
}

func (s *nextChangeRun) settlement(after int64, tasks ...string) int64 {
	t := s.t
	t.Helper()
	var settled int64
	var seen []string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to settle %q from the failed check", tasks), func() bool {
		seen = seen[:0]
		for _, event := range scratchEventsOf(t, s.r.dispatch.base, s.r.key) {
			if event.Seq <= after {
				continue
			}
			var changed struct {
				Task string `json:"task"`
			}
			_ = json.Unmarshal(event.Payload, &changed)
			seen = append(seen, fmt.Sprintf("%d %s %s %s", event.Seq, event.Type, event.Actor.ID, changed.Task))
			if event.Type == report.TaskChangedEvent && event.Actor.ID == "dispatch-check-states" && slices.Contains(tasks, changed.Task) {
				settled = event.Seq
				return true
			}
		}
		return false
	})
	s.t.Logf("Dispatch settled %q at sequence %d; events after %d: %q", tasks, settled, after, seen)
	return settled
}

func (s *nextChangeRun) testedFailure(tester attestationTask, result string) {
	t := s.t
	t.Helper()
	var results []string
	if err := s.db.QueryRow(t.Context(), `select coalesce(array(select jsonb_array_elements_text(task #> '{tested_failure,results}')), '{}')
		from workflow_task_attempts where issue_key = $1 and id = $2`, s.r.key, tester.start.Run).Scan(&results); err != nil {
		t.Fatalf("read the tested failure of %s: %v", tester.start.Run, err)
	}
	if !slices.Equal(results, []string{result}) {
		t.Fatalf("the tester's defect after the merge rests on results %q, want the failed check %s", results, result)
	}
}

func (s *nextChangeRun) deployedCheck(a besideWork, merge string) string {
	t := s.t
	t.Helper()
	hub := func(path string, into any) error {
		request, err := http.NewRequest(http.MethodGet, s.r.githubURL+path, nil)
		if err != nil {
			return err
		}
		request.Header.Set("Authorization", "Bearer agent-of-deploy")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return fmt.Errorf("GET %s = %s", path, response.Status)
		}
		return json.NewDecoder(response.Body).Decode(into)
	}
	deployed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/healthz" {
			http.NotFound(w, req)
			return
		}
		var ref struct {
			Object struct {
				SHA string `json:"sha"`
			} `json:"object"`
		}
		var tree struct {
			Tree []struct {
				Path string `json:"path"`
			} `json:"tree"`
		}
		if err := errors.Join(hub("/repos/"+liveRepo+"/git/ref/heads/main", &ref), hub("/repos/"+liveRepo+"/git/trees/"+ref.Object.SHA, &tree)); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("X-Build-Revision", ref.Object.SHA)
		if slices.ContainsFunc(tree.Tree, func(entry struct {
			Path string `json:"path"`
		}) bool {
			return entry.Path == a.id+".txt"
		}) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(deployed.Close)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, deployed.URL+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	health, err := deployed.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := health.Body.Close(); err != nil {
		t.Fatal(err)
	}
	revision := health.Header.Get("X-Build-Revision")
	var pull struct {
		Merged         bool   `json:"merged"`
		MergeCommitSHA string `json:"merge_commit_sha"`
	}
	if err := hub(fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, a.pull), &pull); err != nil {
		t.Fatal(err)
	}
	if !pull.Merged || pull.MergeCommitSHA != merge || revision != pull.MergeCommitSHA || health.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("UNKNOWN: the deployed build answered %s at revision %q; GitHub merged %s#%d (%t) at %q, want a failure at A's merge %s",
			health.Status, revision, liveRepo, a.pull, pull.Merged, pull.MergeCommitSHA, merge)
	}
	status, body := s.r.agent(http.MethodPost, "/api/v1/issues/"+s.r.key+"/results", map[string]any{
		"actor": map[string]string{"kind": "session", "id": s.architect.session}, "check": "deployed-health", "verdict": "fail",
		"commit": revision, "surface": "api", "run": "GET /healthz", "observed": health.Status,
		"negative_control": "Deploy a build whose health endpoint fails and require a failure.",
	})
	var recorded struct {
		Result struct {
			ID           string `json:"id"`
			Session      string `json:"session"`
			Role         string `json:"role"`
			CheckBlockID string `json:"check_block_id"`
			CommitSHA    string `json:"commit_sha"`
			Verdict      string `json:"verdict"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &recorded); status != http.StatusCreated || err != nil || recorded.Result.ID == "" ||
		recorded.Result.Session != s.architect.session || recorded.Result.Role != "architect" || recorded.Result.CheckBlockID != "deployed-health" ||
		recorded.Result.CommitSHA != merge || recorded.Result.Verdict != "fail" {
		t.Fatalf("UNKNOWN: the architect's failed check of the deployed build = %d %s (%v)", status, body, err)
	}
	return recorded.Result.ID
}

func (s *nextChangeRun) besideDefect(what, receipt string, first *dispatch.WorkflowSnapshot, running ...nextChangeRunning) {
	t := s.t
	t.Helper()
	if first != nil {
		if want := (dispatch.WorkflowDefect{Attempt: s.aRun, Receipt: receipt}); !slices.Contains(first.Defects, want) {
			t.Fatalf("%s is not on the issue at the first read after it came: defects %+v, want %+v", what, first.Defects, want)
		}
	} else if open := s.openDefects(); !slices.Contains(open, receipt) {
		t.Fatalf("%s is not on the issue at the first read after it came: open defects %q, want %s", what, open, receipt)
	}
	view := readTypedPlan(t, s.client, s.r.key)
	for _, run := range running {
		s.goesOn(view, "after "+what+" while B runs", run, "")
	}
	s.receipts = append(s.receipts, receipt)
	s.noticedOnce(receipt)
}

func (s *nextChangeRun) openDefects() []string {
	var state struct {
		Blockers []struct {
			Rule string   `json:"rule"`
			Keys []string `json:"keys"`
		} `json:"blockers"`
	}
	s.r.person(http.MethodGet, "/api/v2/issues/"+s.r.key+"/close", nil, http.StatusOK, &state)
	var open []string
	for _, blocker := range state.Blockers {
		if blocker.Rule == "CLOSE_DEFECT_OPEN" {
			open = append(open, blocker.Keys...)
		}
	}
	return open
}

type besideNotice struct {
	kind, post, state string
	attempt, event    int64
	settled           bool
}

type besideRelay struct {
	envelope idleRigEnvelope
	post     string
	attempt  int64
	event    int64
}

func (s *nextChangeRun) notices(receipt string) ([]besideNotice, int) {
	t := s.t
	t.Helper()
	var posts []byte
	var unsettled int
	if err := s.db.QueryRow(t.Context(), `with posts as (
			select i.post_kind as kind, i.post_id::text as post, i.state, i.attempt::bigint as attempt, i.event_id::bigint as event,
				i.settled_at is not null as settled
			from delivery_intents i
			left join comments c on i.post_kind = 'comment' and c.id = i.post_id
			left join messages m on i.post_kind = 'message' and m.id = i.post_id
			where i.event_owner = $1 and i.target = $2 and position($3 in coalesce(c.body, m.body, '')) > 0
			union all
			select 'message', m.id::text, 'unrelayed', 0, 0, false from messages m
			where m.issue_key = $4 and m.target = $2 and position($3 in m.body) > 0
				and not exists (select from delivery_intents i where i.post_kind = 'message' and i.post_id = m.id))
		select coalesce((select jsonb_agg(to_jsonb(p) order by p.post, p.attempt) from posts p), '[]'::jsonb),
			(select count(*) from delivery_intents where settled_at is null and event_owner = $1)`,
		"issue:"+s.r.key, "session:"+s.architect.session, "`"+receipt+"`", s.r.key).Scan(&posts, &unsettled); err != nil {
		t.Fatalf("read the posts to the architect %s: %v", s.architect.session, err)
	}
	var rows []struct {
		Kind    string `json:"kind"`
		Post    string `json:"post"`
		State   string `json:"state"`
		Attempt int64  `json:"attempt"`
		Event   int64  `json:"event"`
		Settled bool   `json:"settled"`
	}
	if err := json.Unmarshal(posts, &rows); err != nil {
		t.Fatalf("decode the posts to the architect %s: %v", s.architect.session, err)
	}
	notices := make([]besideNotice, 0, len(rows))
	for _, row := range rows {
		notices = append(notices, besideNotice{kind: row.Kind, post: row.Post, state: row.State, attempt: row.Attempt, event: row.Event, settled: row.Settled})
	}
	return notices, unsettled
}

func (s *nextChangeRun) fence() {
	t := s.t
	t.Helper()
	id := fmt.Sprintf("%d", time.Now().UnixNano())
	msg := nats.NewMsg(idleRigDeliverSubjectPrefix + s.architect.session)
	msg.Header.Set(nextChangeFenceHeader, id)
	if err := s.bus.PublishMsg(msg); err != nil {
		t.Fatal(err)
	}
	if err := s.bus.Flush(); err != nil {
		t.Fatal(err)
	}
	timeout := time.After(stepRecordsWait)
	for {
		select {
		case got := <-s.fences:
			if got == id {
				return
			}
		case <-timeout:
			t.Fatalf("UNKNOWN: the fence %s did not reach the relay inbox of the architect %s", id, s.architect.session)
		}
	}
}

func (s *nextChangeRun) drainRelays() {
	for {
		select {
		case envelope := <-s.inbox:
			s.relayed = append(s.relayed, envelope)
		default:
			return
		}
	}
}

func (s *nextChangeRun) relaysOf(receipt string) []besideRelay {
	s.drainRelays()
	var relays []besideRelay
	for _, envelope := range s.relayed {
		if !strings.Contains(envelope.text(), "`"+receipt+"`") {
			continue
		}
		var relayed struct {
			Event struct {
				ID int64 `json:"id"`
			} `json:"event"`
			Delivery struct {
				Attempt   int64  `json:"attempt"`
				CommentID string `json:"comment_id"`
				MessageID string `json:"message_id"`
			} `json:"delivery"`
		}
		_ = json.Unmarshal([]byte(envelope.Payload), &relayed)
		relays = append(relays, besideRelay{envelope: envelope, post: relayed.Delivery.CommentID + relayed.Delivery.MessageID,
			attempt: relayed.Delivery.Attempt, event: relayed.Event.ID})
	}
	return relays
}

func (s *nextChangeRun) noticedOnce(receipt string) {
	t := s.t
	t.Helper()
	var notices []besideNotice
	var unsettled int
	var relays []besideRelay
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		relays = s.relaysOf(receipt)
		notices, unsettled = s.notices(receipt)
		return len(notices) != 0 && unsettled == 0 && len(relays) != 0 &&
			!slices.ContainsFunc(notices, func(notice besideNotice) bool { return !notice.settled })
	}) {
		t.Fatalf("the architect %s got no delivered message for defect %s: posts %+v, %d unsettled deliveries of the issue, relays %+v",
			s.architect.session, receipt, notices, unsettled, relays)
	}
	s.fence()
	relays = s.relaysOf(receipt)
	notices, unsettled = s.notices(receipt)
	if len(notices) != 1 || len(relays) != 1 || unsettled != 0 {
		t.Fatalf("the architect %s got %d messages for defect %s with %d relays and %d unsettled deliveries of the issue, want one delivered: posts %+v, relays %+v",
			s.architect.session, len(notices), receipt, len(relays), unsettled, notices, relays)
	}
	notice, relay := notices[0], relays[0]
	if notice.state != "sent" || !notice.settled || relay.post != notice.post || relay.attempt != notice.attempt || relay.event != notice.event {
		t.Fatalf("the architect %s's message for defect %s is not the one Envoy relayed: post %+v, relay %+v",
			s.architect.session, receipt, notice, relay)
	}
}

func (s *nextChangeRun) architectTurnsEnd() {
	for {
		select {
		case p := <-s.architect.prompts:
			if before, begun := s.architect.begunAt(p); begun {
				s.architect.awaitTurn(p, before)
			} else {
				s.architect.startTurn(p)
			}
			s.architect.endTurn()
		default:
			return
		}
	}
}

func (s *nextChangeRun) teamSeq(attempt string) int64 {
	t := s.t
	t.Helper()
	var granted int64
	if err := s.db.QueryRow(t.Context(), `select (task->>'team_seq')::bigint from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
		s.r.key, attempt).Scan(&granted); err != nil {
		t.Fatalf("read the grant of attempt %s: %v", attempt, err)
	}
	return granted
}

func (s *nextChangeRun) reportedAt(after int64, reporter attestationTask, receipt string) int64 {
	t := s.t
	t.Helper()
	var seen []string
	var accepted []int64
	for _, event := range scratchEventsOf(t, s.r.dispatch.base, s.r.key) {
		if event.Seq <= after {
			continue
		}
		seen = append(seen, fmt.Sprintf("%d %s %s", event.Seq, event.Type, event.Actor.ID))
		var wake report.Wake
		if event.Type == report.Event && json.Unmarshal(event.Payload, &wake) == nil && wake == (report.Wake{Run: reporter.start.Run, Receipt: receipt}) {
			accepted = append(accepted, event.Seq)
		}
	}
	if len(accepted) != 1 {
		t.Fatalf("UNKNOWN: Dispatch holds %d events %s of run %s and report %s after sequence %d, want one: %q",
			len(accepted), report.Event, reporter.start.Run, receipt, after, seen)
	}
	return accepted[0]
}

type nextChangeBoundary struct {
	name string
	seq  int64
}

func (s *nextChangeRun) startedOnce(fix attestationTask, id, receipt string, mark int, boundaries []nextChangeBoundary, z attestationTask, zReport string, delivered ...attestationTask) {
	t := s.t
	t.Helper()
	view := readTypedPlan(t, s.client, s.r.key)
	for _, work := range delivered {
		if a := attestationAttempt(t, view, work.start.Run); !a.Delivered {
			t.Fatalf("the next change's %s started before %s was delivered: %+v", id, work.saved.Task, a)
		}
	}
	if a := attestationAttempt(t, view, z.start.Run); a.Report == nil || a.Report.ID != zReport {
		t.Fatalf("the next change's %s started before Dispatch took %s's report %s: %+v", id, z.saved.Task, zReport, a)
	}
	attempt := attestationAttempt(t, view, fix.start.Run)
	attempts := 0
	for _, each := range view.Attempts {
		if each.Definition.ID == id {
			attempts++
		}
	}
	if attempts != 1 || attempt.Definition.FixesDefect != receipt || len(attempt.Launches) != 1 ||
		attempt.Launches[0].Number != fix.start.Launch || attempt.Launches[0].Session != fix.saved.Session {
		t.Fatalf("the next change's %s is not one start bound to defect %s: %d attempts, attempt %+v", id, receipt, attempts, attempt)
	}
	requireAttestationDispatchBinding(s.r, fix.start, fix.saved.Session)
	var starts, early int
	for i, call := range s.r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == fix.worker.token {
			starts++
			if i < mark {
				early++
			}
		}
	}
	if starts != 1 || early != 0 {
		t.Fatalf("the next change's %s has %d process starts, %d of them before the last planned work was done, want exactly one after it", id, starts, early)
	}
	granted := s.teamSeq(fix.start.Run)
	for _, boundary := range boundaries {
		if granted < boundary.seq {
			t.Fatalf("Dispatch granted the next change's %s at sequence %d, before %s at sequence %d", id, granted, boundary.name, boundary.seq)
		}
	}
	fix.worker.endTurn()
}
