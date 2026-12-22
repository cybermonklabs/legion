//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func init() {
	controllerInboundScenarios["retire-agent-contact"] = func(t *testing.T) {
		r, quiet, board := startControllerIngressRig(t)
		r.step("agent-http-ingress", func() { checkControllerAgentIngress(r, board) })
		r.step("fresh-quiet-tree", func() { quiet.check(r) })
		r.step("historical-kept-notice", func() { checkHistoricalControllerNotice(r) })
	}
}

// The retirement stack must convert the notice, not merely finish the listener's drain.
func TestControllerInboundKeptNoticeConversionLive(t *testing.T) {
	if os.Getenv("LIVE_RIG_LISTENER") != "checkout" || os.Getenv("LEGION_E2E_RIG_DISPATCH_BINARY") == "" {
		t.Skip("run through scripts/e2e/lib/live-rig.sh with both checkout services")
	}
	r := startControllerInboundRig(t, controllerInboundScript, "INBOUNDCUT", nil)
	if _, err := r.st.Pool().Exec(t.Context(), `select 1 from operator_faults limit 0`); err != nil {
		t.Fatalf("conversion needs the daemon retirement stack: %v", err)
	}
	body := checkHistoricalControllerNotice(r)
	var count int
	r.await("the historical escalation to become an operator fault", paneReady, func() bool {
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from operator_faults
			where project = $1 and issue = $2 and kind = 'escalation' and evidence->>'reason' = $3`,
			r.cfg.Project, r.rootIssue, body).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count > 0
	})
	if count != 1 {
		t.Fatalf("%s: %d operator faults carry historical body %q, want one", r.rootIssue, count, body)
	}
	t.Logf("%s: converted historical body %q to one operator fault", r.rootIssue, body)
}

type quietTreeIngress struct {
	issue string
	hold  atomic.Bool
	apply chan func(context.Context, string, string, intake.Fact) (intake.Result, error)
	posts chan quietTreePublish
}

type quietTreePublish struct {
	request listenerwire.PublishRequest
	broker  bool
}

type controllerBoardIngress struct {
	message string
	posts   chan controllerBoardPublish
}

type controllerBoardPublish struct {
	request listenerwire.PublishRequest
	caller  ciphertest.Introspection
	status  int
	reply   string
}

const controllerBoardTitle = "Add a board report"

func (b *controllerBoardIngress) observe(req *http.Request, post listenerwire.PublishRequest, worker *scratchWorkerExchange) (*http.Response, error) {
	seen := controllerBoardPublish{request: post, caller: worker.presented(req)}
	res, err := http.DefaultTransport.RoundTrip(req)
	if err == nil {
		var body []byte
		body, err = io.ReadAll(res.Body)
		res.Body.Close()
		res.Body = io.NopCloser(bytes.NewReader(body))
		seen.status, seen.reply = res.StatusCode, string(body)
	}
	if err != nil {
		seen.reply = err.Error()
	}
	select {
	case b.posts <- seen:
	default:
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

func startControllerIngressRig(t *testing.T) (*controllerInboundRig, *quietTreeIngress, *controllerBoardIngress) {
	t.Helper()
	const project = "INBOUNDS"
	quiet := &quietTreeIngress{
		issue: project + "-913",
		apply: make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1),
		posts: make(chan quietTreePublish, 1),
	}
	quiet.hold.Store(true)
	board := &controllerBoardIngress{
		message: "inbound-agent-" + randomSuffix(t) + "-valid-board-request",
		posts:   make(chan controllerBoardPublish, 1),
	}
	broker := sharedScratchBroker()
	worker := broker.workerExchange(t, project)
	issuer, identity := firstMessageIdentity(t)
	front := httptest.NewUnstartedServer(nil)
	t.Cleanup(front.Close)
	origin := "http://" + front.Listener.Addr().String()
	r := &controllerInboundRig{rig: startRig(t, rigOptions{
		script: controllerInboundScript, model: rigModelStandin, scriptTools: true, project: project, dispatch: true,
		dispatchTokenFile: identity,
		dispatchEnv:       []string{"DISPATCH_IDENTITY=cookie", "DISPATCH_DEV_SIGNIN=1", "DISPATCH_INSECURE_COOKIE=1"},
		listenerEnv: []string{
			"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal,
			"ENVOY_AGENT_SECRETS_URL=" + broker.url, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + broker.accountFile,
			"ENVOY_PUBLIC_URL=" + origin,
		},
	})}
	target, err := url.Parse(r.front.url)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	// Both origins reach the real listener. Only this front also serves the worker's exchange.
	proxy.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			return http.DefaultTransport.RoundTrip(req)
		}
		body, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		var post listenerwire.PublishRequest
		if json.Unmarshal(body, &post) == nil {
			switch post.Message {
			case "tree-stalled on " + quiet.issue:
				select {
				case quiet.posts <- quietTreePublish{post, strings.HasPrefix(req.Header.Get("Authorization"), "DPoP ")}:
				default:
				}
			case board.message:
				return board.observe(req, post, worker)
			}
		}
		return http.DefaultTransport.RoundTrip(req)
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/oauth/token", worker.serve)
	mux.Handle("/", proxy)
	front.Config.Handler = mux
	front.Start()

	r.person = controllerInboundSignIn(t, r.scratch.base)
	r.person.request(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Controller message test"}, http.StatusCreated, nil)
	var created struct{ Key string }
	r.person.request(t, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": project, "title": "Controller inbound root", "labels": []string{"legion"}, "repo": liveRepo,
	}, http.StatusCreated, &created)
	if !claim.KeyOfProject(project, created.Key) {
		t.Fatalf("Dispatch created %q outside %s", created.Key, project)
	}
	r.rootIssue = created.Key
	r.person.request(t, http.MethodPatch, "/api/v1/issues/"+r.rootIssue, map[string]string{"status": "in_progress"}, http.StatusOK, nil)
	r.architect = r.token(r.rootIssue, claim.RoleArchitect)
	r.seed(rigSeed{issue: r.rootIssue, phase: phase.Admitted, role: claim.RoleArchitect, task: "Acknowledge this root architect assignment."})
	serveFirstMessageGitHub(t, r.rig, r.rootIssue, firstMessageLiveRepository)

	// Only the architect receives the worker subject token. The controller keeps the
	// scratch bearer so that the replacement scenario can use the same launch path.
	bearerFile := r.cfg.EnvoyTokenFile
	r.rt.claimEnvironment = func(token claim.Token) []string {
		if token != r.architect {
			return []string{"ENVOY_TOKEN_FILE=" + bearerFile}
		}
		return []string{
			"AGENT_SECRETS_URL=" + origin,
			"AGENT_SECRETS_MACHINE_IDENTITY=kubernetes",
			"AGENT_SECRETS_MACHINE_TOKEN_FILE=" + worker.tokenFile,
		}
	}
	r.rt.envoyURL = origin
	r.cfg.EnvoyURL, r.cfg.EnvoyTokenFile = origin, ""
	r.cfg.Runtime.Kubernetes = &config.Kubernetes{AgentSecrets: &config.AgentSecretsConfig{URL: broker.url, ExchangeAudience: "controller-ingress"}}
	r.cfg.DispatchURL, r.cfg.DispatchTokenFile, r.cfg.DispatchTokenBroker = r.scratch.base, r.rt.dispatchTokenFile, true
	r.cfg.ControllerLaunch, r.cfg.ControllerP0 = config.ControllerLaunchDaemon, false
	r.cfg.StalledTreeNotice = time.Hour
	r.controller = claim.ControllerToken(r.project)
	r.bootWith(func(o *overrides) {
		o.outboxSweep = time.Second
		o.holdOutbox = func(row record.OutboxRow) bool {
			return row.Kind == record.OutboxKindControllerNotice && row.Issue == quiet.issue && quiet.hold.Load()
		}
		o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			quiet.apply <- apply
		}
	})
	r.inboundRoleSession(r.architect)
	r.inboundRoleSession(r.controller)
	r.awaitInboundIdle(r.architect)
	r.awaitInboundIdle(r.controller)
	return r, quiet, board
}

func checkControllerAgentIngress(r *controllerInboundRig, accepted *controllerBoardIngress) {
	t := r.t
	session := r.controllerSession()
	observer := r.observe(r.controller)
	agent := r.inboundRoleSession(r.architect)
	present := r.agent(agent).present
	topic := notify.RoleTopicPrefix + string(r.controller)
	const publish = "/v1/messages/publish"
	const send = "/v1/messages/send"
	board := fmt.Sprintf(`{"board_request":"file","title":%q,"parent":%q}`, controllerBoardTitle, r.rootIssue)
	wrongProject := `{"board_request":"triage","issue":"OTHER-1"}`
	missingTitle := fmt.Sprintf(`{"board_request":"file","parent":%q}`, r.rootIssue)
	prefix := "inbound-agent-" + randomSuffix(t) + "-"
	var refused []string
	for _, tc := range []struct {
		name, path, target string
		payload            *string
	}{
		{"plain-role", publish, string(r.controller), nil},
		{"plain-session", send, session, nil},
		{"board-to-session", send, session, &board},
		{"foreign-issue", publish, string(r.controller), &wrongProject},
		{"missing-title", publish, string(r.controller), &missingTitle},
	} {
		body := prefix + tc.name
		refused = append(refused, body)
		message := listenerwire.MessageBody{Source: "agent", SourceSession: agent, Message: body, Payload: tc.payload}
		var request any = listenerwire.PublishRequest{MessageBody: message, Topic: topic, Keep: new(false)}
		if tc.path == send {
			request = listenerwire.SendRequest{MessageBody: message, TargetSession: session}
		}
		status, reply := dispatchAnswerWith(t, r.cfg.EnvoyURL, http.MethodPost, tc.path, request, present)
		text := strings.ToLower(string(reply))
		if status != http.StatusForbidden || !strings.Contains(string(reply), tc.target) ||
			!strings.Contains(text, "board request") || !strings.Contains(text, "priority") || !strings.Contains(text, "architect") {
			t.Errorf("%s to %s with body %q: HTTP %d %s, want 403 naming the target and permitted alternatives", tc.path, tc.target, body, status, reply)
		} else {
			t.Logf("%s to %s with body %q: HTTP %d %s", tc.path, tc.target, body, status, reply)
		}
	}
	defer assertNoControllerIngress(r, observer, refused...)
	r.awaitInboundIdle(r.controller)
	task := "File the scratch board request for " + r.rootIssue + ". " + randomSuffix(t)
	r.scripted.callTool(promptCarrying(task), "envoy_publish", map[string]any{
		"topic": topic, "message": accepted.message, "payload": board, "expects_reply": false,
	})
	status, reply := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.architect)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		t.Fatalf("deliver the scratch task to architect session %s: HTTP %d %s", agent, status, reply)
	}
	var seen controllerBoardPublish
	select {
	case seen = <-accepted.posts:
	case <-time.After(time.Minute):
		t.Fatalf("no envoy_publish for %q from architect session %s", accepted.message, agent)
	}
	architect := r.observe(r.architect)
	if architect.session != agent {
		t.Fatalf("the listed architect session changed from %s to %s during the publish", agent, architect.session)
	}
	architect.await(t, controllerInboundTurnWith(task))
	post, caller := seen.request, seen.caller
	if !caller.Active || caller.Session != agent || caller.ProjectScope != "named" ||
		!slices.Equal(caller.Projects, []string{r.cfg.Project}) || caller.Scope != "" {
		t.Fatalf("publish did not use the listed architect %s's exchange: active=%t session=%q project_scope=%q projects=%v scope=%q",
			agent, caller.Active, caller.Session, caller.ProjectScope, caller.Projects, caller.Scope)
	}
	if post.Source != "agent" || post.SourceSession != agent || post.Topic != topic || post.Payload == nil || *post.Payload != board {
		t.Fatalf("architect's actual publish did not carry its session and board request: %+v", post)
	}
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal([]byte(seen.reply), &answer); err != nil || seen.status != http.StatusOK ||
		answer.Holder != session || answer.Kept || answer.SourceSession != agent || answer.EventID == "" ||
		answer.Topic != topic || answer.PayloadSummary != accepted.message || answer.Payload != board {
		t.Fatalf("architect session %s's board publish to %s for %s: HTTP %d %s, decode error %v",
			agent, topic, session, seen.status, seen.reply, err)
	}
	t.Logf("architect session %s traded for project %s and published event %s: HTTP %d holder=%s message=%q payload=%s",
		agent, r.cfg.Project, answer.EventID, seen.status, answer.Holder, answer.PayloadSummary, answer.Payload)
	observer.await(t, func(input controllerInboundInput) bool {
		if !input.Card || !input.StartedTurn || input.EventID != answer.EventID {
			return false
		}
		lines := strings.Split(input.Text, "\n")
		return slices.Contains(lines, "  summary: "+accepted.message) &&
			slices.Contains(lines, "    board_request: file") &&
			slices.Contains(lines, "    title: "+controllerBoardTitle) &&
			slices.Contains(lines, "    parent: "+r.rootIssue)
	})
}

func (q *quietTreeIngress) check(r *controllerInboundRig) {
	t, pool := r.t, r.st.Pool()
	ctx := t.Context()
	r.awaitInboundIdle(r.controller)
	observer := r.observe(r.controller)
	moved := time.Now().Add(-2 * time.Hour)
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: q.issue, Tree: q.issue, Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main",
			Project: r.cfg.Project, Title: "Quiet fixture tree", Rank: "U", Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true,
		}, phase.Implementing); err != nil {
			return err
		}
		if _, err := r.records.OpenTreeLifecycle(ctx, tx, r.project, q.issue, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		if err := r.admit(ctx, tx, q.issue); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set moved_at = $2 where key = $1`, q.issue, moved)
		return err
	}); err != nil {
		t.Fatalf("seed quiet tree %s: %v", q.issue, err)
	}
	select {
	case apply := <-q.apply:
		if _, err := apply(ctx, "controller-ingress", randomSuffix(t), intake.ProjectResumed{}); err != nil {
			t.Fatalf("run the daemon's admission pass: %v", err)
		}
	default:
		t.Fatal("the daemon did not expose its live fact handler")
	}
	var rowID int64
	var createdAt time.Time
	var body string
	if err := pool.QueryRow(ctx, `select id, created_at, payload->>'reason' from outbox
		where issue = $1 and kind = 'controller_notice' and payload->>'kind' = 'tree-stalled'`, q.issue).Scan(&rowID, &createdAt, &body); err != nil {
		t.Fatalf("admission did not queue the quiet-tree notice for %s: %v", q.issue, err)
	}
	if want := q.issue + " has stopped. The tree has been quiet for 2.0 hours."; !strings.HasPrefix(body, want) {
		t.Fatalf("unexpected quiet-tree body %q, want prefix %q", body, want)
	}
	key := record.OutboxPublishKey(rowID, createdAt)
	t.Logf("queued quiet-tree notice for %s under %s: %q", q.issue, key, body)
	q.hold.Store(false)
	var sent quietTreePublish
	select {
	case sent = <-q.posts:
	case <-time.After(time.Minute):
		t.Fatalf("the daemon did not publish quiet-tree row %d", rowID)
	}
	topic := notify.RoleTopicPrefix + string(r.controller)
	post := sent.request
	if !sent.broker || post.Topic != topic || post.DedupeKey != key || post.Keep == nil || *post.Keep {
		t.Errorf("quiet-tree row %d was not a fresh daemon publish to %s: broker=%t request=%+v", rowID, topic, sent.broker, post)
	}
	if want := dispatch.DaemonSession(r.cfg.Project); post.SourceSession != want {
		t.Errorf("the daemon's HTTP request names sender %q, want %q", post.SourceSession, want)
	}
	if post.Payload == nil {
		t.Fatal("the quiet-tree publish contained no notice")
	}
	var notice struct{ Kind, Reason string }
	if err := json.Unmarshal([]byte(*post.Payload), &notice); err != nil || notice.Kind != "tree-stalled" || notice.Reason != body {
		t.Fatalf("the quiet-tree publish did not carry queued row %d's exact body: %s (%v)", rowID, *post.Payload, err)
	}
	var delivered listenerwire.Envelope
	r.await("the fresh quiet-tree notice in the controller's inbox", time.Minute, func() bool {
		for _, stored := range r.storedFor(observer.session) {
			var item listenerwire.Envelope
			if json.Unmarshal(stored.data, &item) == nil && item.Topic == topic && item.KeptAt == nil &&
				item.Payload == *post.Payload && item.EventID != "" {
				delivered = item
				return true
			}
		}
		return false
	})
	if want := dispatch.DaemonSession(r.cfg.Project); delivered.SourceSession != want {
		t.Errorf("the fresh frame to %s names sender %q, want verified daemon %s", observer.session, delivered.SourceSession, want)
	}
	awaitControllerIngressCard(r, observer, delivered.EventID, q.issue+" has stopped.")
}

func checkHistoricalControllerNotice(r *controllerInboundRig) string {
	t, ctx := r.t, r.t.Context()
	r.awaitInboundIdle(r.controller)
	previous := r.controllerSession()
	old := r.observe(r.controller)
	controllerFeedOperator(t, r, "suspend", nil)
	r.await("the previous controller to release its role", paneReady, func() bool {
		held, found := r.heldClaim(r.controller)
		holder, state, err := r.roleHolder(r.controller)
		return found && held.State == string(supervise.StateSuspended) && !held.SuspensionHeld &&
			holder == "" && state != notify.StateUnresponsive && err == nil
	})

	const kind = "architect-escalation"
	body := "Historical escalation " + randomSuffix(t)
	at := time.Now().UTC().Add(-time.Minute)
	var rowID int64
	if err := r.st.Pool().QueryRow(ctx, `select nextval('outbox_id_seq')`).Scan(&rowID); err != nil {
		t.Fatal(err)
	}
	key := record.OutboxPublishKey(rowID, at)
	payload, err := json.Marshal(markedNotice{
		Notice: record.Notice{Kind: kind, Role: claim.RoleArchitect, Reason: body},
		Origin: "daemon", Class: record.ClassEscalation, Key: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The daemon needs the old publish record to recover the payload from a dead letter.
	if err := store.RetainControllerNotice(ctx, r.st.Pool(), r.cfg.Project, rowID, r.rootIssue, payload, at); err != nil {
		t.Fatal(err)
	}
	role := string(r.controller)
	topic := notify.RoleTopicPrefix + role
	kept := "notifications.envoy.kept.role." + role
	event := uuid.NewString()
	item := listenerwire.Envelope{EventID: event, SourceEventID: uuid.NewString(), Source: "agent", SourceSession: dispatch.DaemonSession(r.cfg.Project),
		Topic: topic, DedupeKey: key, IssuedAt: at.UnixMilli(), TraceID: uuid.NewString(),
		PayloadSummary: kind + " on " + r.rootIssue, Payload: string(payload)}
	if err := item.Validate(); err != nil {
		t.Fatalf("invalid historical notice fixture: %v", err)
	}
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	// Seed the old listener's kept wire record. A new publish would exercise the fresh gate instead.
	msg := nats.NewMsg(kept)
	msg.Header.Set("Envoy-Keep-Receipts", "true")
	msg.Header.Set("Nats-Msg-Id", key+":"+kept)
	msg.Data = encoded
	ack, err := r.nats.js.PublishMsg(ctx, msg)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(r.nats.storedOn(kept), func(stored storedMessage) bool {
		return stored.seq == ack.Sequence && bytes.Equal(stored.data, encoded)
	}) {
		t.Fatalf("the unclaimed role %s did not have historical event %s at sequence %d", role, event, ack.Sequence)
	}
	t.Logf("seeded historical event %s at %s sequence %d to role %s: %q", event, kept, ack.Sequence, role, body)

	controllerFeedOperator(t, r, "forget-session", map[string]string{"session": previous})
	controllerFeedOperator(t, r, "resume", nil)
	r.await("a distinct controller to claim the role", paneReady, func() bool {
		holder, state, err := r.roleHolder(r.controller)
		return err == nil && holder != "" && holder != previous && state == notify.StateLive
	})
	r.awaitInboundIdle(r.controller)
	next := r.observe(r.controller)
	if next.session == previous || next.session != r.controllerSession() {
		t.Fatalf("transcript session %s is not the live replacement for %s", next.session, previous)
	}
	r.await("the new controller's claim to settle the historical copy", time.Minute, func() bool {
		for _, stored := range r.nats.storedOn("notifications.envoy.kept.cursor." + role) {
			var cursor struct{ Kept uint64 }
			if err := json.Unmarshal(stored.data, &cursor); err != nil {
				t.Fatalf("read %s's keeper cursor: %v", role, err)
			}
			if cursor.Kept >= ack.Sequence {
				return true
			}
		}
		return false
	})
	reportTopic := "notifications.legion." + r.cfg.Project + ".reports"
	r.await("the daemon's report with the historical event and original key", time.Minute, func() bool {
		for _, stored := range r.nats.storedOn(reportTopic) {
			var letter listenerwire.Envelope
			if err := json.Unmarshal(stored.data, &letter); err != nil {
				t.Fatal(err)
			}
			if letter.SourceEventID == event && letter.SourceDedupeKey == key {
				t.Logf("dead letter for historical event %s preserves outbox key %s", event, key)
				return true
			}
		}
		return false
	})
	canary := "Human contact after controller claim " + randomSuffix(t)
	r.person.request(t, http.MethodPost, "/api/v2/agents/"+next.session+"/messages",
		map[string]string{"body": canary, "delivery": "steer"}, http.StatusCreated, nil)
	next.await(t, controllerInboundTurnWith(canary))
	assertNoControllerIngress(r, old, event, body)
	assertNoControllerIngress(r, next, event, body)
	return body
}

func awaitControllerIngressCard(r *controllerInboundRig, observer controllerInboundObserver, event, body string) {
	r.t.Helper()
	observer.await(r.t, func(input controllerInboundInput) bool {
		return input.Card && input.StartedTurn && input.EventID == event && strings.Contains(input.Text, body)
	})
}

func assertNoControllerIngress(r *controllerInboundRig, observer controllerInboundObserver, markers ...string) {
	r.t.Helper()
	inputs := observer.snapshot(r.t)
	stored := r.storedFor(observer.session)
	for _, marker := range markers {
		if slices.ContainsFunc(inputs, func(input controllerInboundInput) bool {
			return input.EventID == marker || strings.Contains(input.Text, marker)
		}) || slices.ContainsFunc(stored, func(message storedMessage) bool {
			return bytes.Contains(message.data, []byte(marker))
		}) {
			r.t.Errorf("refused input %q reached the inbox or transcript of %s", marker, observer.session)
		}
	}
}
