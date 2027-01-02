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
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func takeNamedMerger(r *tasksRig, client *dispatch.HTTPClient, id, head string, pull int) attestationTask {
	t := r.t
	t.Helper()
	var task attestationTask
	var received shimwire.Prompt
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the native "+id+" prompt", func() bool {
		r.attach()
		for _, c := range r.claims {
			if c.issue != r.key || c.role != claim.RoleMerger {
				continue
			}
			select {
			case p := <-c.prompts:
				text, body, ok := strings.Cut(p.Message, "\n\nTask report identity: ")
				if !ok || !strings.HasPrefix(text, "Work on task ") {
					if before, begun := c.begunAt(p); begun {
						c.awaitTurn(p, before)
					} else {
						c.startTurn(p)
					}
					c.endTurn()
					continue
				}
				var identity reportTaskIdentity
				if err := json.NewDecoder(strings.NewReader(body)).Decode(&identity); err != nil || identity.Run == "" ||
					identity.Launch == 0 || identity.BindingID != p.DeliveryID {
					t.Fatalf("native %s delivery lacks its launch identity: %+v (%v)", id, p, err)
				}
				view := readTypedPlan(t, client, r.key)
				attempt := attestationAttempt(t, view, identity.Run)
				if attempt.Definition.ID != id {
					c.prompts <- p
					continue
				}
				slot := typedPlanSlot(t, view, id)
				if !attempt.Current || slot.Attempt != identity.Run || attempt.Definition.Role != string(claim.RoleMerger) {
					t.Fatalf("the %s prompt names a different selected attempt: %+v, slot %+v", id, attempt, slot)
				}
				for _, launch := range attempt.Launches {
					if launch.Number != identity.Launch {
						continue
					}
					if launch.Retired || launch.BindingID != "" || launch.Session != c.session ||
						launch.ReportWriteRoute != report.DurableWriteRoute || launch.Placement == nil ||
						!strings.EqualFold(launch.Placement.Repository, liveRepo) ||
						launch.Placement.Revision != head || launch.Placement.PullRequest != pull {
						t.Fatalf("the %s prompt lacks the exact durable binding for %s#%d at %s: %+v, placement %+v", id, liveRepo, pull, head, launch, launch.Placement)
					}
					task.placement = *launch.Placement
					break
				}
				if task.placement.Repository == "" {
					t.Fatalf("the %s prompt names no confirmed launch: %+v", id, attempt)
				}
				saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, identity.Run)
				if err != nil || !found || saved.Launch != identity.Launch || saved.BindingID != identity.BindingID ||
					saved.Claim != c.token || saved.Session != c.session || saved.ProcessLocator == nil || saved.ProcessGeneration == 0 {
					t.Fatalf("the %s prompt lacks its exact saved process: %+v (%v)", id, saved, err)
				}
				task.worker, task.start, task.saved, task.message, received = c, identity, saved, p.Message, p
				return true
			default:
			}
		}
		return false
	})
	if before, begun := task.worker.begunAt(received); begun {
		task.worker.awaitTurn(received, before)
	} else {
		task.worker.startTurn(received)
	}
	return task
}

const (
	outstandingSmoke   = "merge-smoke"
	outstandingStorage = "merge-storage"
	outstandingDocs    = "merge-docs"
	outstandingWait    = 30 * time.Second

	productionVerificationEnded record.NoticeKind = "production-verification-ended"
)

var errCloseHeld = errors.New("Dispatch holds the close request and never answers it")

type heldCloseRequests struct {
	mu      sync.Mutex
	asked   []dispatch.CloseRequest
	arrived chan struct{}
	release chan struct{}
}

func newHeldCloseRequests() *heldCloseRequests {
	return &heldCloseRequests{arrived: make(chan struct{}, 1), release: make(chan struct{})}
}

func (h *heldCloseRequests) request(ctx context.Context, _ string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	h.mu.Lock()
	h.asked = append(h.asked, request)
	release := h.release
	h.mu.Unlock()
	select {
	case h.arrived <- struct{}{}:
	default:
	}
	select {
	case <-release:
		return dispatch.CloseRecord{}, errCloseHeld
	case <-ctx.Done():
		return dispatch.CloseRecord{}, ctx.Err()
	}
}

func (h *heldCloseRequests) letGo() {
	h.mu.Lock()
	defer h.mu.Unlock()
	close(h.release)
	h.release = make(chan struct{})
}

func (h *heldCloseRequests) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.asked)
}

func outstandingList(repo string, pull int, merge, check string) string {
	return fmt.Sprintf("%s#%d at %s still needs a passing result for %s.", repo, pull, merge, check)
}

func productionEnded(notices []record.Notice) []record.Notice {
	var ended []record.Notice
	for _, notice := range notices {
		if notice.Kind == productionVerificationEnded {
			ended = append(ended, notice)
		}
	}
	return ended
}

func verificationChecks(checks ...string) string {
	var text strings.Builder
	for _, check := range checks {
		fmt.Fprintf(&text, ":::check{#%s when=\"after_merge\"}\nVerify %s on a build that contains the merge.\n:::\n\n", check, check)
	}
	return text.String()
}

type outstandingListCopy struct {
	project   string
	issue     string
	token     claim.Token
	session   string
	epoch     uint64
	after     uint64
	mail      *realServiceRig
	publisher notify.Roles
	boot      *store.Store
	pool      *store.Pool
	records   record.Store
	runner    func() *outbox
}

func (c *outstandingListCopy) receive(t *testing.T, label string) []record.Notice {
	t.Helper()
	ctx := t.Context()
	for range 2 {
		if err := c.runner().RunOnce(ctx); err != nil {
			t.Fatalf("deliver the notices of %s after %s: %v", c.issue, label, err)
		}
	}
	barrier := "after " + label
	if sent, err := c.publisher.Publish(ctx, notify.RoleTopicPrefix+string(c.token), barrier, nil, "outstanding-list-"+c.issue+"-"+label); err != nil ||
		sent.Holder != c.session || sent.Epoch != c.epoch {
		t.Fatalf("send the barrier to %s after %s: %+v, %v", c.session, label, sent, err)
	}
	request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{
		HeldRole: native.HeldRole{Role: string(c.token), Project: c.project, HolderEpoch: c.epoch}, After: c.after})
	if err != nil {
		t.Fatal(err)
	}
	page, err := native.DecodeRoleCatchupAnswer(c.mail.calls(t, c.session, native.RoleCallVerbCatchup, request))
	if err != nil || page.Result != native.RoleCatchupResultPage || page.More || page.GapAt != 0 || len(page.Copies) == 0 {
		t.Fatalf("read the mailbox of %s after %s: %+v, %v", c.session, label, page, err)
	}
	var notices []record.Notice
	for i, copy := range page.Copies {
		var envelope idleRigEnvelope
		if err := json.Unmarshal([]byte(copy.Body), &envelope); err != nil {
			t.Fatalf("decode a message to %s: %v", c.session, err)
		}
		if envelope.PayloadSummary == barrier {
			if i != len(page.Copies)-1 {
				t.Fatalf("%s received messages after the barrier for %s: %+v", c.session, label, page.Copies[i+1:])
			}
			c.after = page.Next
			return notices
		}
		var notice record.Notice
		if err := json.Unmarshal([]byte(envelope.Payload), &notice); err != nil {
			t.Fatalf("%s received payload %s after %s, want a notice: %v", c.session, envelope.Payload, label, err)
		}
		t.Logf("%s mailbox after %s: %s %q", c.session, label, notice.Kind, notice.Reason)
		notices = append(notices, notice)
	}
	t.Fatalf("%s did not receive the barrier after %s: %+v", c.session, label, page)
	return nil
}

type deliveryCheckRun struct {
	t       *testing.T
	r       *tasksRig
	client  *dispatch.HTTPClient
	closes  *heldCloseRequests
	signed  *provenSessionsRun
	topic   string
	subject string
	pull    int
	merge   string
}

type settledCheckTask struct {
	result  string
	receipt string
}

func activateOutstandingDispatch(t *testing.T, board *scratchDispatch) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatalf("connect to the isolated Dispatch database: %v", err)
	}
	defer conn.Close(ctx)
	fence := uuid.NewString()
	var known []string
	if err := conn.QueryRow(ctx, `select public.begin_named_merge_activation($1)::text[]`, fence).Scan(&known); err != nil || known == nil || len(known) != 0 {
		t.Fatalf("fence the named-merge rollout of the isolated Dispatch database: %v, %v", known, err)
	}
	var activated bool
	if err := conn.QueryRow(ctx, `select public.finish_named_merge_activation($1, array[]::uuid[])`, fence).Scan(&activated); err != nil || !activated {
		t.Fatalf("activate named merges with the one compatible serving Dispatch: %t, %v", activated, err)
	}
}

func newHeldCloseAttestationRig(t *testing.T, closes *heldCloseRequests) (*tasksRig, *dispatch.HTTPClient) {
	t.Helper()
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	r := newTasksPodRig(t, &proof, false)
	r.repo.Identify(attestationRepositoryID)

	repository := "/repos/" + liveRepo
	app := newRigGitHubCore(t, r.repo.Head(t, "main"))
	routes := http.NewServeMux()
	app.registerRoutes(routes, repository)
	routes.HandleFunc("GET "+repository+"/contents/"+repositoryRolePath(claim.RolePlanner), func(w http.ResponseWriter, _ *http.Request) {
		app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	})
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if suffix, found := strings.CutPrefix(req.URL.Path, repository+"/pulls/"); req.Method == http.MethodGet && found && !strings.Contains(suffix, "/") {
			r.pullAnswers(w, req)
			return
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
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: r.githubURL, env: createsStaged})
	upstream, err := url.Parse(board.base)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(upstream)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if issue, closing := strings.CutSuffix(strings.TrimPrefix(req.URL.EscapedPath(), "/api/v2/issues/"), "/close"); req.Method == http.MethodPost &&
			closing && strings.HasPrefix(req.URL.EscapedPath(), "/api/v2/issues/") && !strings.Contains(issue, "/") {
			var request dispatch.CloseRequest
			_ = json.NewDecoder(req.Body).Decode(&request)
			_, held := closes.request(req.Context(), issue, request)
			http.Error(w, held.Error(), http.StatusServiceUnavailable)
			return
		}
		forward.ServeHTTP(w, req)
	}))
	t.Cleanup(front.Close)
	t.Cleanup(closes.letGo)
	board.acceptProofsAt(front.URL)
	activateOutstandingDispatch(t, board)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, config.Project{}, nil)
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	r.cfg.DispatchURL = front.URL
	client := typedPlanDispatchClient(t, r.cfg)
	r.boot()
	r.registerArchitects()
	return r, client
}

func newDeliveryCheckRun(t *testing.T, checks []string, assigned [][2]string) *deliveryCheckRun {
	t.Helper()
	closes := newHeldCloseRequests()
	r, client := newHeldCloseAttestationRig(t, closes)
	recordOutboxWrites(t, r.st.Pool())
	d := &deliveryCheckRun{t: t, r: r, client: client, closes: closes, signed: &provenSessionsRun{stepRecordsRig: r.stepRecordsRig},
		topic: notify.RoleTopicPrefix + string(r.worker(claim.RoleArchitect).token), subject: "notifications.dispatch.issue." + r.cfg.Project + "." + r.key + "."}
	verification := r.document("verification.md", verificationChecks(checks...))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)

	planRef := "dispatch://" + r.key + "/artifact/plan-md#b-"
	plan := ":::plan_task{#work role=\"implementer\" workspace=\"worktree\"}\nImplement the change.\n:::\n\n" +
		fmt.Sprintf(":::plan_task{#review role=\"reviewer\" needs=%q attests=%q}\nReview the change independently.\n:::\n\n", planRef+"work", planRef+"work") +
		fmt.Sprintf(":::plan_task{#deliver role=\"merger\" merge_of=\"work\" needs=%q}\nDeliver the reviewed change.\n:::\n", planRef+"review")
	for _, task := range assigned {
		plan += fmt.Sprintf("\n:::plan_task{#%s role=\"tester\" needs=%q check=%q}\nRun the approved check %s on the protected delivery of work and record its result.\n:::\n",
			task[0], planRef+"deliver "+planRef+"review", "dispatch://"+r.key+"/artifact/verification-md#b-"+task[1], task[1])
	}
	status, answer := r.dispatchRequest(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts",
		map[string]string{"name": "plan.md", "content": plan}, "X-Dispatch-User", "step-records")
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &created) != nil || created.Artifact.ID == "" {
		t.Fatalf("stage upload: Dispatch refused a plan_task with a valid R13 check assignment (spec R13/R14): POST /api/v1/issues/%s/artifacts = %d %s",
			r.key, status, answer)
	}
	if status, body := r.registerPlan(created.Artifact.ID, 1); status != http.StatusOK {
		t.Fatalf("stage register: register_plan of the plan with check tasks %v = %d %s, want 200", assigned, status, body)
	}
	approveTypedPlan(r)

	base := r.repo.Head(t, "main")
	producer := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	named := briefBranch.FindStringSubmatch(producer.message)
	if len(named) != 2 {
		t.Fatalf("stage work: the implementer's launch names no branch: %q", producer.message)
	}
	head := r.repo.Commit(t, named[1], map[string]string{"change.txt": "the change\n"}, "Implement the change")
	provider, pull := attestationPull(r, named[1], head, base)
	protectedBase := func(sha string) {
		t.Helper()
		if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', $2, '{}', now())
			on conflict (repo) do update set default_branch = excluded.default_branch, base_sha = excluded.base_sha, read_at = excluded.read_at`,
			liveRepo, sha); err != nil {
			t.Fatalf("stage merge: record the provider's default branch at %s: %v", sha, err)
		}
	}
	protectedBase(base)
	producer.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	producer.worker.endTurn()

	reviewer := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, pull)
	reviewer.submit(t, client, report.Facts{Summary: "Reviewed the change.", Commit: head, Verdict: "pass", Body: "{}"})
	reviewer.worker.endTurn()

	merger := takeNamedMerger(r, client, "deliver", head, pull)
	landed := mergeAttestationInput(r, "main", named[1])
	protectedBase(landed)
	landOutstandingPull(r, pull, head, landed)
	merger.submit(t, client, report.Facts{Summary: "Delivered the reviewed change.", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull, MergeCommit: landed}})
	merger.worker.endTurn()
	testwait.WithinPolling(t, outstandingWait, testwait.Poll, "stage merge: Dispatch to confirm the protected delivery", func() bool {
		view := readTypedPlan(t, client, r.key)
		return attestationAttempt(t, view, producer.start.Run).Delivered && containsPull(view.PullRequests, pull, landed)
	})
	d.pull, d.merge = pull, landed
	return d
}

const outstandingWebhookSecret = "outstanding-merge-fixture"

func landOutstandingPull(r *tasksRig, number int, head, merge string) {
	t := r.t
	t.Helper()
	listener := startIdleRigListener(t, r.cfg.NatsURLs[0], "outstanding-merge", "ENVOY_WEBHOOKS=github",
		"ENVOY_GITHUB_WEBHOOK_SECRET="+outstandingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number)
	var pull map[string]any
	r.hub("merge", http.MethodGet, pullPath, nil, http.StatusOK, &pull)
	r.hub("merge", http.MethodPatch, pullPath, map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merge
	r.githubMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pull["state"], pull["merged"], pull["merge_commit_sha"] = "closed", true, merge
	pull["merged_at"], pull["closed_at"], pull["updated_at"] = now, now, now
	pull["user"] = map[string]string{"login": "fixture-worker", "type": "User"}
	body, err := json.Marshal(map[string]any{
		"action": "closed", "number": number, "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker", "type": "User"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(outstandingWebhookSecret))
	mac.Write(body)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, listener.url+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", "outstanding-merge-"+r.key)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		answer, _ := io.ReadAll(response.Body)
		t.Fatalf("stage merge: the signed webhook of the merged %s#%d = %d %s", liveRepo, number, response.StatusCode, answer)
	}
	testwait.WithinPolling(t, outstandingWait, testwait.Poll, "stage merge: Dispatch to record the protected finalization from the webhook", func() bool {
		for _, event := range scratchEventsOf(t, r.dispatch.base, r.key) {
			var final struct {
				Number    int    `json:"number"`
				Head      string `json:"head"`
				Merge     string `json:"merge"`
				Protected bool   `json:"protected"`
			}
			if event.Type == "pull_request.finalized" && json.Unmarshal(event.Payload, &final) == nil &&
				final.Number == number && final.Head == head && final.Merge == merge && final.Protected {
				return true
			}
		}
		return false
	})
}

func containsPull(pulls []dispatch.WorkflowPull, number int, merge string) bool {
	for _, pull := range pulls {
		if pull.Number == number && pull.Protected && pull.Merge == merge && pull.State == "merged" {
			return true
		}
	}
	return false
}

func (d *deliveryCheckRun) lists() []record.Notice {
	d.t.Helper()
	var notices []record.Notice
	for _, entry := range d.r.notices.acceptedOn(d.topic) {
		if entry.Payload == "" {
			continue
		}
		var notice record.Notice
		if err := json.Unmarshal([]byte(entry.Payload), &notice); err != nil {
			d.t.Fatalf("decode the architect's notice %s: %v", entry.DedupeKey, err)
		}
		notices = append(notices, notice)
	}
	return productionEnded(notices)
}

func (d *deliveryCheckRun) written() []record.Notice {
	d.t.Helper()
	return writtenNotices(d.t, d.r.st.Pool(), d.r.key, productionVerificationEnded)
}

func (d *deliveryCheckRun) requireNoList(stage string) {
	d.t.Helper()
	if sent, written := d.lists(), d.written(); len(sent) != 0 || len(written) != 0 {
		d.t.Fatalf("stage %s: the original architect received %+v and the daemon wrote %+v, want no outstanding list", stage, sent, written)
	}
}

func (d *deliveryCheckRun) requireOneList(stage, want string) {
	d.t.Helper()
	sent, written := d.lists(), d.written()
	if len(sent) != 1 || sent[0].Role != claim.RoleArchitect || sent[0].Reason != want || len(written) != 1 || written[0].Reason != want {
		d.t.Fatalf("stage %s: the original architect received %+v and the daemon wrote %+v, want exactly one notice %q", stage, sent, written, want)
	}
}

func (d *deliveryCheckRun) awaitOneList(stage, want string) {
	d.t.Helper()
	deadline := time.Now().Add(outstandingWait)
	for len(d.lists()) == 0 && time.Now().Before(deadline) {
		time.Sleep(testwait.Poll)
	}
	if held := d.closes.count(); held != 0 {
		d.t.Logf("stage %s: %d close requests were held and never answered", stage, held)
	}
	d.requireOneList(stage, want)
}

func (d *deliveryCheckRun) streamLast() uint64 {
	d.t.Helper()
	stream, err := d.r.js.Stream(d.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		d.t.Fatal(err)
	}
	info, err := stream.Info(d.t.Context())
	if err != nil {
		d.t.Fatal(err)
	}
	return info.State.LastSeq
}

func (d *deliveryCheckRun) daemonSettled(stage, kind string, after uint64) {
	d.t.Helper()
	ctx := d.t.Context()
	stream, err := d.r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		d.t.Fatal(err)
	}
	var published uint64
	testwait.WithinPolling(d.t, outstandingWait, testwait.Poll, "stage "+stage+": Dispatch to publish its "+kind+" event", func() bool {
		msg, err := stream.GetLastMsgForSubject(ctx, d.subject+kind)
		if err != nil || msg.Sequence <= after {
			return false
		}
		published = msg.Sequence
		return true
	})
	testwait.WithinPolling(d.t, outstandingWait, testwait.Poll, "stage "+stage+": the daemon to settle the "+kind+" event", func() bool {
		consumer, err := stream.Consumer(ctx, "legion-go-"+d.r.cfg.Project+"-dispatch")
		return err == nil && consumer.CachedInfo().AckFloor.Stream >= published
	})
}

func (d *deliveryCheckRun) replay(stage, kind, field, value string) {
	d.t.Helper()
	events, err := d.client.EventsAfter(d.t.Context(), d.r.key, 0)
	if err != nil {
		d.t.Fatal(err)
	}
	for _, raw := range events {
		var event struct {
			ID      int64           `json:"id"`
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		var payload map[string]any
		if json.Unmarshal(raw, &event) != nil || event.Type != kind || json.Unmarshal(event.Payload, &payload) != nil || payload[field] != value {
			continue
		}
		d.publishAgain(stage, event.ID, event.Type, raw)
		return
	}
	d.t.Fatalf("stage %s: Dispatch's issue log holds no %s event with %s %s to replay", stage, kind, field, value)
}

func (d *deliveryCheckRun) publishAgain(stage string, id int64, kind string, raw json.RawMessage) {
	d.t.Helper()
	topic := d.subject + kind
	d.r.publishEnvelope(topic, "dispatch", intake.DispatchEventID(id), string(raw))
	stream, err := d.r.js.Stream(d.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		d.t.Fatal(err)
	}
	replayed, err := stream.GetLastMsgForSubject(d.t.Context(), topic)
	if err != nil {
		d.t.Fatal(err)
	}
	testwait.WithinPolling(d.t, outstandingWait, testwait.Poll, "stage "+stage+": the daemon to settle the replayed "+kind+" event", func() bool {
		consumer, err := stream.Consumer(d.t.Context(), "legion-go-"+d.r.cfg.Project+"-dispatch")
		return err == nil && consumer.CachedInfo().AckFloor.Stream >= replayed.Sequence
	})
}

func (d *deliveryCheckRun) replaySettled(stage string, settled settledCheckTask) {
	d.t.Helper()
	d.replay(stage, "result.recorded", "result_id", settled.result)
	d.replay(stage, "workflow.report.accepted", "receipt", settled.receipt)
}

func (d *deliveryCheckRun) settle(id, check string) settledCheckTask {
	d.t.Helper()
	t, r := d.t, d.r
	task := takeAttestationTask(r, d.client, id, claim.RoleTester, d.merge, 0)
	before := d.streamLast()
	status, answer := d.signed.provenAs(task.saved.Session, http.MethodPost, "/api/v2/issues/"+r.key+"/results",
		map[string]any{"check": check, "verdict": "pass", "commit": d.merge, "observed": "The approved procedure ran on a build that contains the merge.",
			"negative_control": "Remove the merged change and verify that the check no longer passes."})
	var recorded struct {
		Result struct{ ID string }
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &recorded) != nil || recorded.Result.ID == "" {
		t.Fatalf("stage %s-result: the signed pass of %s by the agent of %s at %s answered %d %s, want 201", id, check, id, d.merge, status, answer)
	}
	d.daemonSettled(id+"-result", "result.recorded", before)
	if attempt := attestationAttempt(t, readTypedPlan(t, d.client, r.key), task.start.Run); attempt.Report != nil || attempt.Decision != "" {
		t.Fatalf("stage %s-result: task %s settled before its agent reported: %+v", id, id, attempt)
	}
	d.requireNoList(id + "-result")

	before = d.streamLast()
	receipt := task.submit(t, d.client, report.Facts{Summary: "Ran " + check + " on the protected delivery.", Commit: d.merge, Verdict: "pass", Body: "{}"})
	testwait.WithinPolling(t, outstandingWait, testwait.Poll, "stage "+id+"-decision: Dispatch to settle task "+id+" on the pass of "+check, func() bool {
		return attestationAttempt(t, readTypedPlan(t, d.client, r.key), task.start.Run).Decision == string(report.TaskPass)
	})
	d.daemonSettled(id+"-decision", "workflow.report.accepted", before)
	task.worker.endTurn()
	return settledCheckTask{result: recorded.Result.ID, receipt: receipt.ID}
}

func TestTaskDecisionTellsTheOriginalArchitectWhatStillLacksAPass(t *testing.T) {
	t.Parallel()

	t.Run("direct-result", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		const project, repo, pull = "LEGION", "acme/widgets", 42
		merge := fmt.Sprintf("%040x", 1000)
		github := newDoneByChecksGitHub(t)
		board := startScratchDispatchOn(t, scratchDispatchOptions{github: github.url})
		issue := createScratchDispatchIssue(t, board.base, "legion")
		dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"default_repository": repo}, nil)
		setDispatchStatus(t, board.base, issue, "in_progress")
		github.open(pull, claim.IssueBranch(issue), fmt.Sprintf("%040x", pull))
		github.merge(pull, merge)
		recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: issue})
		fixture := &personHandoverRig{t: t, baseURL: board.base}
		fixture.approve(fixture.uploadDocument(issue, "verification.md", verificationChecks(outstandingSmoke, outstandingStorage)))
		token := mustClaimToken(t, issue, claim.RoleArchitect)
		mail := newRealServiceRigFor(t, project, nil, string(token))
		conn := mail.daemon(t, tokenAccount, true)
		service, err := notify.NewRoleService(project, func() *nats.Conn { return conn })
		if err != nil {
			t.Fatal(err)
		}
		publisher := notify.BySide(service, notify.New(mail.listener.url, mail.listener.bearer))
		client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
		signed := &provenSessionsRun{stepRecordsRig: &stepRecordsRig{liveProof: liveProof{t: t, cfg: config.Config{Project: project}}, dispatch: board}}
		engine := func(records record.Store) *workflow.Engine {
			return workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
		}
		session, epoch := mail.claims(t, string(token))
		st := openOutboxStore(t, isolatedOutboxPool(t))
		pool, records := st.Pool(), record.NewStore()
		putOutboxIssue(t, pool, records, record.Issue{
			Key: issue, Project: project, Tree: issue, Title: issue, Repo: repo, GitHubRepo: repo, DefaultBranch: "main",
			Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Phase: phase.Verifying, Rank: "U",
		})
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaimOn(t, sup, issue, supervise.StateWorking, session)
		if err := client.PutRoleHolders(ctx, issue, []dispatch.RoleHolder{{Role: string(claim.RoleArchitect), Session: session, Claim: string(token)}}); err != nil {
			t.Fatalf("publish the role holders of %s: %v", issue, err)
		}
		c := &outstandingListCopy{project: project, issue: issue, token: token, session: session, epoch: epoch, mail: mail, publisher: publisher,
			boot: st, pool: pool, records: records,
			runner: func() *outbox {
				return &outbox{pool: pool, records: records, project: "legion", dispatchProject: project, supervisor: sup,
					notices: publisher, dispatch: client, closeState: client.ReadCloseState, log: quietLogger(),
					now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			},
		}
		closes := newHeldCloseRequests()
		t.Cleanup(closes.letGo)
		work := &workflowRuntime{pool: pool, bootStore: st, records: records, dispatch: client, engine: engine(records), projectID: "legion",
			dispatchProject: project, log: quietLogger(), now: time.Now, requestClose: closes.request}
		queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, current dispatch.WorkflowSnapshot) error {
			return work.applyTaskSnapshot(ctx, current, client, nil)
		})
		if err != nil {
			t.Fatal(err)
		}
		work.taskIssues = queue

		before, err := client.ReadCloseState(ctx, issue)
		if err != nil {
			t.Fatal(err)
		}
		status, answer := signed.provenAs(session, http.MethodPost, "/api/v2/issues/"+issue+"/results",
			map[string]any{"check": outstandingSmoke, "verdict": "pass", "commit": merge, "observed": "The approved procedure ran on a build that contains the merge.",
				"negative_control": "Remove the merged change and verify that the check no longer passes."})
		var recorded struct {
			Result struct{ ID, Role string }
		}
		if status != http.StatusCreated || json.Unmarshal(answer, &recorded) != nil || recorded.Result.ID == "" || recorded.Result.Role != string(claim.RoleArchitect) {
			t.Fatalf("stage direct-result: the architect's signed pass of %s at %s answered %d %s, want 201 with role architect", outstandingSmoke, merge, status, answer)
		}
		events, err := client.EventsAfter(ctx, issue, before.Revision)
		if err != nil {
			t.Fatal(err)
		}
		var hint intake.IssueHint
		for _, raw := range events {
			var event dispatch.Event
			var payload struct {
				Result string `json:"result_id"`
			}
			if json.Unmarshal(raw, &event) == nil && event.Type == "result.recorded" &&
				json.Unmarshal(event.Payload, &payload) == nil && payload.Result == recorded.Result.ID && event.Actor.ID == session && event.Actor.Proven {
				hint = intake.IssueHint{Issue: issue, Event: event.ID, Revision: event.Seq, Kind: event.Type}
			}
		}
		if hint.Event == 0 {
			t.Fatalf("stage direct-result: Dispatch recorded result %s without its proved event", recorded.Result.ID)
		}
		observe := func(label string) (whileHeld, afterwards []record.Notice) {
			t.Helper()
			fact, err := intake.ReadTaskIssueFact(ctx, client.IssueEvent, hint)
			if err != nil {
				t.Fatalf("stage %s: decode stored result event %d: %v", label, hint.Event, err)
			}
			if result, err := intake.ApplyFact(ctx, pool, "direct-verification-result", intake.DispatchEventID(hint.Event), fact, engine(records)); err != nil || result.Refusal != nil {
				t.Fatalf("stage %s: apply stored result event %d: %+v, %v", label, hint.Event, result, err)
			}
			done := make(chan error, 1)
			if !queue.offerIssue(ctx, hint, nil, func(err error) { done <- err }) {
				t.Fatalf("stage %s: the issue worker refused the result event", label)
			}
			held := false
			select {
			case <-closes.arrived:
				held = true
			case err := <-done:
				if err != nil {
					t.Fatalf("stage %s: reconcile: %v", label, err)
				}
			case <-time.After(outstandingWait):
				t.Fatalf("stage %s: the reconcile neither ended nor asked Dispatch to close within %s", label, outstandingWait)
			}
			whileHeld = c.receive(t, label+"-close-held")
			if held {
				closes.letGo()
				select {
				case err := <-done:
					if err != nil && !errors.Is(err, errCloseHeld) {
						t.Fatalf("stage %s: reconcile: %v", label, err)
					}
				case <-time.After(outstandingWait):
					t.Fatalf("stage %s: the reconcile did not end within %s of its unanswered close request", label, outstandingWait)
				}
			}
			return whileHeld, c.receive(t, label+"-after")
		}

		want := outstandingList(repo, pull, merge, outstandingStorage)
		whileHeld, afterwards := observe("direct-result")
		if got := productionEnded(whileHeld); len(got) != 1 || got[0].Role != claim.RoleArchitect || got[0].Reason != want {
			t.Fatalf("stage direct-result: before any close request was answered, %s received %+v, want exactly one notice %q", session, got, want)
		}
		if got := productionEnded(afterwards); len(got) != 0 {
			t.Fatalf("stage direct-result: after the held close request, %s received the list again: %+v", session, got)
		}
		replayHeld, replayAfter := observe("direct-result-replay")
		if got := productionEnded(append(replayHeld, replayAfter...)); len(got) != 0 {
			t.Fatalf("stage direct-result-replay: a replay of the architect's signed pass sent %s %+v, want nothing", session, got)
		}
		t.Logf("the signed pass of %s told %s %q once, with %d close requests held", outstandingSmoke, session, want, closes.count())
	})

	t.Run("task-decision", func(t *testing.T) {
		t.Parallel()
		d := newDeliveryCheckRun(t, []string{outstandingSmoke, outstandingStorage}, [][2]string{{"check-smoke", outstandingSmoke}})
		settled := d.settle("check-smoke", outstandingSmoke)
		want := outstandingList(liveRepo, d.pull, d.merge, outstandingStorage)
		d.awaitOneList("check-smoke-decision", want)
		d.replaySettled("check-smoke-replay", settled)
		d.requireOneList("check-smoke-replay", want)
		t.Logf("the settled decision of check-smoke told the original architect %q once", want)
	})

	for _, order := range [][2][2]string{
		{{"check-smoke", outstandingSmoke}, {"check-storage", outstandingStorage}},
		{{"check-storage", outstandingStorage}, {"check-smoke", outstandingSmoke}},
	} {
		t.Run("two-tasks-"+order[0][0]+"-first", func(t *testing.T) {
			t.Parallel()
			d := newDeliveryCheckRun(t, []string{outstandingSmoke, outstandingStorage, outstandingDocs}, order[:])
			first := d.settle(order[0][0], order[0][1])
			d.replaySettled(order[0][0]+"-replay", first)
			d.requireNoList(order[0][0] + "-replay")
			second := d.settle(order[1][0], order[1][1])
			want := outstandingList(liveRepo, d.pull, d.merge, outstandingDocs)
			d.awaitOneList(order[1][0]+"-decision", want)
			d.replaySettled(order[0][0]+"-second-replay", first)
			d.replaySettled(order[1][0]+"-replay", second)
			d.requireOneList("both-replayed", want)
			t.Logf("the last settled assigned check told the original architect %q once", want)
		})
	}
}
