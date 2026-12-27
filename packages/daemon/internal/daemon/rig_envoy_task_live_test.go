package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestDeferredTurnOutcomeWaitsForCommit(t *testing.T) {
	t.Parallel()
	const task = "publish a different task while the host reports the previous turn"
	releasePublish := make(chan struct{})
	published := make(chan outcomePublication, 1)
	rig := newIdleWakeRigWith(t, idleRigOptions{holdAPIPort: true, BeforeBoot: func(r *idleWakeRig) {
		r.cfg.WorkerRPCTimeout = 30 * time.Second
		r.cfg.EnvoyURL = holdOutcomePublication(t, r.listener.url, task, published, releasePublish)
	}}, nil, "deferred-outcome")
	letPublishReturn := sync.OnceFunc(func() { close(releasePublish) })
	defer letPublishReturn()

	issue := rig.issues[0]
	token := rig.token(issue)
	rig.awaitStartTask(issue)
	previous := rig.agents.prompts(issue.key, string(issue.role))[0]
	if previous.Delivery == "" || previous.ID == "" {
		t.Fatalf("previous task has no delivery or Envoy event: %+v", previous)
	}
	observer := outcomeObserver(t, rig)
	idleRigEventually(t, "the previous task to retire", func() bool {
		var pending bool
		err := observer.QueryRow(t.Context(), `select exists (
			select from pending_task_deliveries where claim_token = $1)`, string(token)).Scan(&pending)
		if err != nil {
			t.Fatal(err)
		}
		return !pending
	})
	rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{WithholdsDone: true})
	rig.deliver(issue, task)
	publication := testwait.Receive(t, "the real listener's held publish result", published)
	agent := rig.agents.role(issue.key, string(issue.role))
	if publication.status != http.StatusOK || publication.event == "" || publication.holder != agent.Session ||
		publication.token != string(token) || publication.generation == 0 || publication.delivery == "" ||
		publication.delivery == previous.Delivery || publication.event == previous.ID {
		t.Fatalf("held result = %+v; want a new delivery and event for %s in the same session as the previous task", publication, token)
	}

	request := claim.TurnOutcomeRequest{
		AgentCaller: claim.AgentCaller{ClaimToken: token, SessionID: agent.Session, Secret: agent.Secret},
		Generation:  publication.generation, Sequence: 1, Outcome: claim.TurnRefused,
		HTTPStatus: http.StatusTooManyRequests, Unprompted: true, Carried: previous.ID,
	}
	const lock = int32(77101)
	unlock := holdOutcomeCommit(t, observer, lock, fmt.Sprintf(`
		create constraint trigger outcome_commit after insert or update on pending_task_deliveries
		deferrable initially deferred for each row
		when (new.claim_token = %s and new.delivery_id = %s and new.event_id = %s)
		execute function test_outcome_commit()`, outcomeLiteral(string(token)), outcomeLiteral(publication.delivery), outcomeLiteral(publication.event)))
	defer unlock()

	answer := postOutcome(t, rig, request)
	awaitDeferredOutcome(t, answer)
	letPublishReturn()
	waitForOutcomeCommit(t, observer, lock)
	if got := readOutcomeReceipts(t, observer, request); len(got) != 0 {
		t.Fatalf("receipt committed while the resolving delivery write was held: %+v", got)
	}

	select {
	case got := <-answer:
		receipts := readOutcomeReceipts(t, observer, request)
		t.Fatalf("turn-outcome returned HTTP %d %s (error %v) while PostgreSQL held the resolving write; independent receipt query found %d rows",
			got.status, got.body, got.err, len(receipts))
	case <-time.After(500 * time.Millisecond):
	}
	unlock()
	wantOutcomeAnswer(t, testwait.Receive(t, "the report after the commit", answer), 1, false)
	wantOutcomeReceipt(t, observer, request, 1, false)
	var delivery, event string
	var retries int
	var confirmed, ran bool
	err := observer.QueryRow(t.Context(), `select delivery_id, event_id, provider_error_retries, confirmed_at is not null, carried_ran
		from pending_task_deliveries where claim_token = $1`, string(token)).Scan(&delivery, &event, &retries, &confirmed, &ran)
	if err != nil || delivery != publication.delivery || event != publication.event || retries != 0 || confirmed || ran {
		t.Fatalf("the unrelated refusal changed the published task: delivery=%q event=%q retries=%d confirmed=%t ran=%t error=%v",
			delivery, event, retries, confirmed, ran, err)
	}
	proof := &envoyRelaunchProof{t: t, ctx: t.Context(), rig: rig, token: token}
	if copies := proof.storedOn(idleRigAgentSubjectPrefix+agent.Session, delivery); len(copies) != 1 || copies[0].envelope.EventID != event {
		t.Fatalf("the listener holds %s for the published task; want only %s", envoyRelaunchEvents(copies), event)
	}
	assertOutcomeReplayAfterRestart(t, rig, observer, request)
}

// awaitStartTask and deliver stood in the idle-release files main deleted. Neither is part of the
// idle release: one waits for the task a start leaves pending, the other is the operator's deliver.
func (r *idleWakeRig) awaitStartTask(issue idleRigIssue) {
	r.t.Helper()
	idleRigEventually(r.t, "the start task of "+issue.key+"'s role", func() bool {
		return len(r.agents.prompts(issue.key, string(issue.role))) > 0
	})
}

func (r *idleWakeRig) deliver(issue idleRigIssue, task string) {
	r.t.Helper()
	token := r.token(issue)
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("deliver to %s = %d %s", token, status, body)
	}
}

type outcomePublication struct {
	status     int
	token      string
	delivery   string
	event      string
	holder     string
	generation uint64
}

func holdOutcomePublication(t *testing.T, listenerURL, task string, entered chan<- outcomePublication, release <-chan struct{}) string {
	t.Helper()
	target, err := url.Parse(listenerURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var held atomic.Bool
	stop := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
			proxy.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var send listenerwire.PublishRequest
		var payload struct {
			Task       string `json:"task"`
			Claim      string `json:"claim"`
			Delivery   string `json:"delivery_id"`
			Generation uint64 `json:"generation"`
		}
		if json.Unmarshal(body, &send) != nil || send.Payload == nil ||
			json.Unmarshal([]byte(*send.Payload), &payload) != nil || !strings.Contains(payload.Task, task) ||
			!held.CompareAndSwap(false, true) {
			proxy.ServeHTTP(w, r)
			return
		}
		result := httptest.NewRecorder()
		proxy.ServeHTTP(result, r)
		var recv struct {
			Event  string `json:"event_id"`
			Holder string `json:"holder"`
		}
		_ = json.Unmarshal(result.Body.Bytes(), &recv)
		entered <- outcomePublication{status: result.Code, token: payload.Claim, delivery: payload.Delivery,
			event: recv.Event, holder: recv.Holder, generation: payload.Generation}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		case <-stop:
			return
		}
		for key, values := range result.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(result.Code)
		_, _ = w.Write(result.Body.Bytes())
	}))
	t.Cleanup(func() {
		close(stop)
		server.Close()
	})
	return server.URL
}

func awaitDeferredOutcome(t *testing.T, answer <-chan outcomeHTTPAnswer) {
	t.Helper()
	idleRigEventually(t, "the authenticated outcome handler to wait for the publish result", func() bool {
		select {
		case got := <-answer:
			t.Fatalf("turn-outcome returned HTTP %d %s (error %v) while the listener's publish result was held", got.status, got.body, got.err)
		default:
		}
		var stacks bytes.Buffer
		if err := pprof.Lookup("goroutine").WriteTo(&stacks, 2); err != nil {
			t.Fatal(err)
		}
		for stack := range strings.SplitSeq(stacks.String(), "\n\n") {
			_, frames, _ := strings.Cut(stack, "\n")
			if strings.HasPrefix(frames, "github.com/sjawhar/legion/daemon/internal/supervise.(*Machine).HandleTurnOutcome(") &&
				strings.Contains(stack, "[select]") && strings.Contains(frames, "/internal/api.(*server).turnOutcome(") {
				return true
			}
		}
		return false
	})
}

func outcomeObserver(t *testing.T, rig *idleWakeRig) *pgx.Conn {
	t.Helper()
	return databaseSession(t, rig.cfg.PostgresDSN, "turn-outcome-observer")
}

func outcomeLiteral(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "''") + "'"
}

func holdOutcomeCommit(t *testing.T, observer *pgx.Conn, lock int32, trigger string) func() {
	t.Helper()
	function := fmt.Sprintf(`create function test_outcome_commit() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(%d, 1);
			return null;
		end;
		$$`, lock)
	if _, err := observer.Exec(t.Context(), function); err != nil {
		t.Fatalf("create PostgreSQL commit gate: %v", err)
	}
	if _, err := observer.Exec(t.Context(), trigger); err != nil {
		t.Fatalf("install deferred PostgreSQL trigger: %v", err)
	}
	return lockOutcomeCommit(t, observer, lock)
}

func lockOutcomeCommit(t *testing.T, observer *pgx.Conn, lock int32) func() {
	t.Helper()
	if _, err := observer.Exec(t.Context(), "select pg_advisory_lock($1, 1)", lock); err != nil {
		t.Fatalf("hold the commit gate: %v", err)
	}
	return sync.OnceFunc(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var released bool
		if err := observer.QueryRow(ctx, "select pg_advisory_unlock($1, 1)", lock).Scan(&released); err != nil || !released {
			t.Errorf("release the PostgreSQL commit gate: unlocked=%t error=%v", released, err)
		}
	})
}

func waitForOutcomeCommit(t *testing.T, observer *pgx.Conn, lock int32) {
	t.Helper()
	var pid int32
	idleRigEventually(t, "the resolving transaction to reach the deferred PostgreSQL trigger", func() bool {
		err := observer.QueryRow(t.Context(), `select coalesce(min(pid), 0) from pg_locks
			where locktype = 'advisory' and classid = $1::integer::oid and objid = 1 and objsubid = 2
			  and not granted and pg_backend_pid() = any(pg_blocking_pids(pid))`, lock).Scan(&pid)
		if err != nil {
			t.Fatal(err)
		}
		return pid != 0
	})
	t.Logf("PostgreSQL backend %d reached the deferred trigger and is waiting on advisory lock (%d, 1)", pid, lock)
}

type outcomeHTTPAnswer struct {
	status int
	body   []byte
	err    error
}

func postOutcome(t *testing.T, rig *idleWakeRig, report claim.TurnOutcomeRequest) <-chan outcomeHTTPAnswer {
	t.Helper()
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, rig.api.base+"/legion/v1/claims/turn-outcome", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	reply := make(chan outcomeHTTPAnswer, 1)
	go func() {
		response, err := rig.api.client.Do(req)
		if err != nil {
			reply <- outcomeHTTPAnswer{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		reply <- outcomeHTTPAnswer{status: response.StatusCode, body: body, err: err}
	}()
	return reply
}

type outcomeResult struct {
	RefusedRun *int  `json:"refusedRun"`
	Failed     *bool `json:"failed"`
}

func wantOutcomeAnswer(t *testing.T, answer outcomeHTTPAnswer, refusedRun int, failed bool) {
	t.Helper()
	var result outcomeResult
	if answer.err != nil || answer.status != http.StatusOK || json.Unmarshal(answer.body, &result) != nil ||
		result.RefusedRun == nil || *result.RefusedRun != refusedRun || result.Failed == nil || *result.Failed != failed {
		t.Fatalf("turn-outcome answered HTTP %d %s (error %v); want explicit refusedRun=%d failed=%t",
			answer.status, answer.body, answer.err, refusedRun, failed)
	}
}

func readOutcomeReceipts(t *testing.T, observer *pgx.Conn, report claim.TurnOutcomeRequest) [][]byte {
	t.Helper()
	rows, err := observer.Query(t.Context(), `select receipt from claims
		cross join lateral jsonb_array_elements(turn_outcomes) as outcomes(receipt)
		where token = $1 and (receipt->>'generation')::bigint = $2 and (receipt->>'sequence')::bigint = $3`,
		string(report.ClaimToken), int64(report.Generation), int64(report.Sequence))
	if err != nil {
		t.Fatal(err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	return values
}

func wantOutcomeReceipt(t *testing.T, observer *pgx.Conn, report claim.TurnOutcomeRequest, refusedRun int, failed bool) {
	t.Helper()
	receipts := readOutcomeReceipts(t, observer, report)
	if len(receipts) != 1 {
		t.Fatalf("claims.turn_outcomes has %d receipts for (%s, %d, %d); want one",
			len(receipts), report.ClaimToken, report.Generation, report.Sequence)
	}
	var receipt struct {
		outcomeResult
		Carried string `json:"carried"`
		Refused *bool  `json:"refused"`
	}
	if err := json.Unmarshal(receipts[0], &receipt); err != nil || receipt.Carried != report.Carried ||
		receipt.Refused == nil || *receipt.Refused != (report.Outcome == claim.TurnRefused) ||
		receipt.RefusedRun == nil || *receipt.RefusedRun != refusedRun || receipt.Failed == nil || *receipt.Failed != failed {
		t.Fatalf("stored receipt %s (decode error %v); want carried=%q refused=%t refusedRun=%d failed=%t",
			receipts[0], err, report.Carried, report.Outcome == claim.TurnRefused, refusedRun, failed)
	}
}

const envoyRelaunchUnwritten = "resumed-card-unwritten"

const envoyRelaunchRPCBound = 15 * time.Second

const envoyRelaunchForward = "envoy.role.forward."

var envoyRelaunchEventID = regexp.MustCompile(`^[0-9a-f]{32}$`)

const (
	envoyRelaunchPublishedLine = "supervise: the task was published to the claim's role"
	envoyRelaunchLaunchedLine  = "supervise: launched"
	envoyRelaunchTookLine      = "supervise: the agent took the task from its Envoy card"
	envoyRelaunchKeptLine      = "supervise: the turn that took the task ended in a provider error; the task is kept and published again after the ladder's wait"
	envoyRelaunchEndedLine     = "supervise: the relaunch ended work the agent had running"
)

func TestAResumedSessionTakesTheUnwrittenCardFromTheRelayAndNoNewCopyGoes(t *testing.T) {
	t.Parallel()
	names := []string{envoyRelaunchUnwritten}
	plans := map[string]idleRigPlan{
		envoyRelaunchUnwritten: {TakeTurn: false, WithholdsDone: true},
	}
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, BeforeBoot: func(r *idleWakeRig) {
		r.cfg.WorkerRPCTimeout = envoyRelaunchRPCBound
	}}, plans, names...)
	ctx := testwait.Context(t)
	proofs := map[string]*envoyRelaunchProof{}
	firsts := map[string]envoyRelaunchFirst{}
	for _, issue := range rig.issues {
		token := rig.token(issue)
		p := &envoyRelaunchProof{t: t, ctx: ctx, rig: rig, issue: issue, token: token, role: string(issue.role)}
		proofs[issue.name], firsts[issue.name] = p, p.firstPublish(envoyRelaunchTask(t, ctx, rig, token))
	}
	ends := map[string]envoyRelaunchEnd{}
	unwritten := proofs[envoyRelaunchUnwritten]
	unwrittenFirst := firsts[envoyRelaunchUnwritten]
	unwrittenConsumer := unwritten.relayConsumer(unwrittenFirst.session)
	if info, err := unwrittenConsumer.Info(ctx); err != nil || info.AckFloor.Stream >= unwrittenFirst.sequence {
		t.Fatalf("consumer of the unwritten card at sequence %d: info %+v, error %v; want it delivered but not acknowledged", unwrittenFirst.sequence, info, err)
	}
	ends[envoyRelaunchUnwritten] = unwritten.stopped(unwrittenFirst)
	for _, issue := range rig.issues {
		p, first, end := proofs[issue.name], firsts[issue.name], ends[issue.name]
		t.Run(issue.name, func(t *testing.T) {
			defer func() {
				if t.Failed() {
					t.Log(rig.diagnose())
				}
			}()
			p.t = t
			switch issue.name {
			case envoyRelaunchUnwritten:
				again := p.resumed(first, end, idleRigPlan{TakeTurn: true})
				p.unwrittenCardIsTakenFromTheRelay(first, end, again)
			}
		})
	}
}

func envoyRelaunchTask(t *testing.T, ctx context.Context, rig *idleWakeRig, token claim.Token) string {
	t.Helper()
	var id string
	idleRigEventually(t, "the task the claim "+string(token)+" holds", func() bool {
		err := rig.pool.QueryRow(ctx, "select delivery_id from pending_task_deliveries where claim_token = $1", string(token)).Scan(&id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the task the claim %s holds: %v", token, err)
		}
		return id != ""
	})
	return id
}

type envoyRelaunchProof struct {
	t     *testing.T
	ctx   context.Context
	rig   *idleWakeRig
	issue idleRigIssue
	token claim.Token
	role  string
}

type envoyRelaunchCopy struct {
	envelope listenerwire.Envelope
	sequence uint64
	payload  struct {
		DeliveryID string `json:"delivery_id"`
		Claim      string `json:"claim"`
		Generation uint64 `json:"generation"`
		Task       string `json:"task"`
	}
}

type envoyRelaunchFirst struct {
	line       int
	delivery   string
	session    string
	eventID    string
	generation string
	sequence   uint64
}

type envoyRelaunchEnd struct {
	line int
	at   time.Time
}

type envoyRelaunchAgain struct {
	line int
}

func (p *envoyRelaunchProof) firstPublish(delivery string) envoyRelaunchFirst {
	p.t.Helper()
	key, topic := envoyRelaunchForward+delivery, notify.RoleTopicPrefix+string(p.token)
	var lines []map[string]any
	published := -1
	idleRigEventually(p.t, "the first publish of task "+delivery+" to role topic "+topic, func() bool {
		lines = p.lines()
		published = envoyRelaunchLineAfter(lines, -1, envoyRelaunchPublishedLine, envoyRelaunchOfTask(delivery))
		return published >= 0
	})
	if published < 0 {
		p.t.Fatalf("the claim %s never had task %s published to role topic %s; the listener's stream holds %s of it on all sessions' agent subjects, want one under key %s",
			p.token, delivery, topic, envoyRelaunchEvents(p.storedOn(idleRigAgentSubjectPrefix+">", delivery)), key)
	}
	line := lines[published]
	session, eventID := envoyRelaunchField(line, "holder"), envoyRelaunchField(line, "eventID")
	if session == "" || eventID == "" || envoyRelaunchField(line, "key") != delivery || envoyRelaunchField(line, "repeat") != "false" {
		p.t.Fatalf("the first publish of task %s = %v; want it under the task's delivery id, answered with the holder and the event id of a copy the listener stored new", delivery, line)
	}
	launched := envoyRelaunchLineBefore(lines, published, envoyRelaunchLaunchedLine)
	if launched < 0 {
		p.t.Fatalf("the claim %s published task %s before any process of it was logged as launched", p.token, delivery)
	}
	first := envoyRelaunchFirst{line: published, delivery: delivery, session: session, eventID: eventID,
		generation: envoyRelaunchField(lines[launched], "generation")}
	first.sequence = p.copyHeld(first, session, delivery, eventID, first.generation).sequence
	idleRigEventually(p.t, "the process of session "+session+" to be relayed copy "+eventID+" of task "+delivery, func() bool {
		return len(p.relayed(eventID, delivery, session)) > 0
	})
	p.t.Logf("task %s was published to %s, stored for session %s as event %s and relayed to its process (generation %s)",
		delivery, topic, session, eventID, first.generation)
	return first
}

func (p *envoyRelaunchProof) relayConsumer(session string) jetstream.Consumer {
	p.t.Helper()
	stream, err := p.rig.js.Stream(p.ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		p.t.Fatalf("open the listener's stream: %v", err)
	}
	fixed := consumernames.SessionNaming().Fixed(session)
	listed := stream.ListConsumers(p.ctx)
	var name string
	for info := range listed.Info() {
		if info.Name != fixed && info.Config.Metadata[consumernames.SessionIDMetadataKey] != session {
			continue
		}
		if name != "" {
			p.t.Fatalf("consumers %s and %s both belong to session %s", name, info.Name, session)
		}
		name = info.Name
	}
	if err := listed.Err(); err != nil || name == "" {
		p.t.Fatalf("find the consumer of session %s: name %q, error %v", session, name, err)
	}
	consumer, err := stream.Consumer(p.ctx, name)
	if err != nil {
		p.t.Fatalf("open the consumer %s of session %s: %v", name, session, err)
	}
	return consumer
}

func (p *envoyRelaunchProof) stopped(first envoyRelaunchFirst) envoyRelaunchEnd {
	p.t.Helper()
	from := len(p.lines()) - 1
	path := "/legion/v1/operator/claims/" + string(p.token) + "/stop"
	if status, body := p.rig.api.request(http.MethodPost, path, nil, true); status != http.StatusOK && status != http.StatusAccepted {
		p.t.Fatalf("the operator's stop of %s = %d %s", p.token, status, body)
	}
	idleRigEventually(p.t, "the claim "+string(p.token)+" queued with its session ended", func() bool {
		return p.rig.api.claim(p.token).State == string(supervise.StateQueued)
	})
	at := time.Now()
	lines := p.lines()
	if ended := envoyRelaunchLineAfter(lines, from, envoyRelaunchEndedLine, nil); ended >= 0 {
		p.t.Fatalf("the stop of %s recorded work it ended (%v): the task's next text would carry its sentence, which this case, a relaunch with the task's text unchanged, does not set up",
			p.token, lines[ended])
	}
	for i := first.line + 1; i < len(lines); i++ {
		if lines[i]["msg"] == envoyRelaunchPublishedLine && envoyRelaunchField(lines[i], "delivery") == first.delivery &&
			envoyRelaunchField(lines[i], "key") != first.delivery {
			p.t.Fatalf("task %s went again under another key before the stop landed (%v): the stop came too late for this case's timing",
				first.delivery, lines[i])
		}
	}
	return envoyRelaunchEnd{line: from, at: at}
}

func (p *envoyRelaunchProof) resumed(first envoyRelaunchFirst, end envoyRelaunchEnd, plan idleRigPlan) envoyRelaunchAgain {
	p.t.Helper()
	p.rig.agents.setPlan(p.issue.key, p.role, plan)
	path := "/legion/v1/operator/claims/" + string(p.token) + "/retry"
	if status, body := p.rig.api.request(http.MethodPost, path, nil, true); status != http.StatusOK && status != http.StatusAccepted {
		p.t.Fatalf("the operator's retry of %s = %d %s", p.token, status, body)
	}
	var lines []map[string]any
	launched := -1
	idleRigEventually(p.t, "the relaunch of "+string(p.token)+" after its stop", func() bool {
		lines = p.lines()
		launched = envoyRelaunchLineAfter(lines, end.line, envoyRelaunchLaunchedLine, nil)
		return launched >= 0
	})
	if envoyRelaunchField(lines[launched], "resumedBy") != "file" {
		p.t.Fatalf("the relaunch after the stop = %v; want it to resume the session's file, the session %s", lines[launched], first.session)
	}
	return envoyRelaunchAgain{line: launched}
}

func (p *envoyRelaunchProof) unwrittenCardIsTakenFromTheRelay(first envoyRelaunchFirst, end envoyRelaunchEnd, again envoyRelaunchAgain) {
	p.t.Helper()
	idleRigEventually(p.t, "the resumed process of session "+first.session+" to be relayed copy "+first.eventID+" of task "+first.delivery+" again", func() bool {
		for _, relayed := range p.relayed(first.eventID, first.delivery, first.session) {
			if relayed.At.After(end.at) {
				return true
			}
		}
		return false
	})
	p.settled(first, again.line, first.eventID)
	lines := p.lines()
	for i := first.line + 1; i < len(lines); i++ {
		if lines[i]["msg"] == envoyRelaunchPublishedLine && envoyRelaunchField(lines[i], "delivery") == first.delivery &&
			envoyRelaunchField(lines[i], "key") != first.delivery {
			p.t.Fatalf("task %s was published under another key, a new card for a session that held the first one unwritten: %v", first.delivery, lines[i])
		}
	}
	if copies := p.storedOn(idleRigAgentSubjectPrefix+">", first.delivery); len(copies) != 1 ||
		copies[0].envelope.EventID != first.eventID || copies[0].envelope.DedupeKey != envoyRelaunchForward+first.delivery {
		p.t.Fatalf("the listener's stream holds %s of task %s on all sessions' agent subjects; want the first copy %s under key %s alone",
			envoyRelaunchEvents(copies), first.delivery, first.eventID, envoyRelaunchForward+first.delivery)
	}
}

func (p *envoyRelaunchProof) settled(first envoyRelaunchFirst, from int, eventID string) {
	p.t.Helper()
	var lines []map[string]any
	took := -1
	idleRigEventually(p.t, "the take of task "+first.delivery+" from card "+eventID, func() bool {
		lines = p.lines()
		took = envoyRelaunchLineAfter(lines, from, envoyRelaunchTookLine, envoyRelaunchOfTask(first.delivery))
		return took >= 0
	})
	if envoyRelaunchField(lines[took], "eventID") != eventID {
		p.t.Fatalf("the take of task %s = %v; want it from the card of event %s", first.delivery, lines[took], eventID)
	}
	kept := -1
	idleRigEventually(p.t, "the turn that took task "+first.delivery+" to settle it", func() bool {
		kept = envoyRelaunchLineAfter(p.lines(), took, envoyRelaunchKeptLine, envoyRelaunchOfTask(first.delivery))
		return kept >= 0 || p.ran(first.delivery)
	})
	if kept >= 0 {
		p.t.Fatalf("the turn that took task %s from card %s left it unworked, and the daemon kept it: %v", first.delivery, eventID, p.lines()[kept])
	}
}

func (p *envoyRelaunchProof) ran(delivery string) bool {
	p.t.Helper()
	var ran bool
	err := p.rig.pool.QueryRow(p.ctx, "select carried_ran from pending_task_deliveries where claim_token = $1 and delivery_id = $2",
		string(p.token), delivery).Scan(&ran)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return true
	case err != nil:
		p.t.Fatalf("read the task %s the claim %s holds: %v", delivery, p.token, err)
	}
	return ran
}

func (p *envoyRelaunchProof) copyHeld(first envoyRelaunchFirst, session, key, eventID, generation string) envoyRelaunchCopy {
	p.t.Helper()
	if !envoyRelaunchEventID.MatchString(eventID) {
		p.t.Fatalf("event id %q for session %s under key %s is not an Envoy event id", eventID, session, key)
	}
	topic := notify.RoleTopicPrefix + string(p.token)
	copies := envoyRelaunchUnder(p.storedOn(idleRigAgentSubjectPrefix+session, first.delivery), key)
	if len(copies) != 1 || copies[0].envelope.EventID != eventID {
		p.t.Fatalf("the listener's stream holds %s for session %s under key %s; want the one copy %s the daemon was answered with",
			envoyRelaunchEvents(copies), session, envoyRelaunchForward+key, eventID)
	}
	stored := copies[0]
	if stored.envelope.Topic != topic || stored.payload.DeliveryID != first.delivery || stored.payload.Claim != string(p.token) ||
		strconv.FormatUint(stored.payload.Generation, 10) != generation {
		p.t.Fatalf("the copy %s stored for session %s came from topic %q naming %+v; want it from %s naming task %s, claim %s and generation %s",
			eventID, session, stored.envelope.Topic, stored.payload, topic, first.delivery, p.token, generation)
	}
	return stored
}

func (p *envoyRelaunchProof) storedOn(subject, delivery string) []envoyRelaunchCopy {
	p.t.Helper()
	stream, err := p.rig.js.Stream(p.ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		p.t.Fatalf("open the listener's stream: %v", err)
	}
	info, err := stream.Info(p.ctx, jetstream.WithSubjectFilter(subject))
	if err != nil {
		p.t.Fatalf("read the listener's stream on %s: %v", subject, err)
	}
	var held uint64
	for _, count := range info.State.Subjects {
		held += count
	}
	if held == 0 {
		return nil
	}
	consumer, err := stream.OrderedConsumer(p.ctx, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{subject}, DeliverPolicy: jetstream.DeliverAllPolicy, InactiveThreshold: 30 * time.Second,
	})
	if err != nil {
		p.t.Fatalf("read %s: %v", subject, err)
	}
	forward := envoyRelaunchForward + delivery
	derived := forward + "."
	var copies []envoyRelaunchCopy
	for read := uint64(0); read < held; {
		batch, err := consumer.Fetch(int(held-read), jetstream.FetchContext(p.ctx))
		if err != nil {
			p.t.Fatalf("fetch %s: %v", subject, err)
		}
		got := 0
		for msg := range batch.Messages() {
			got++
			var stored envoyRelaunchCopy
			if err := json.Unmarshal(msg.Data(), &stored.envelope); err != nil {
				p.t.Fatalf("decode a message the stream holds on %s: %v", msg.Subject(), err)
			}
			if key := stored.envelope.DedupeKey; key != forward && !strings.HasPrefix(key, derived) {
				continue
			}
			if err := json.Unmarshal([]byte(stored.envelope.Payload), &stored.payload); err != nil {
				p.t.Fatalf("decode the payload of copy %s on %s: %v", stored.envelope.EventID, msg.Subject(), err)
			}
			meta, err := msg.Metadata()
			if err != nil || meta.Sequence.Stream == 0 {
				p.t.Fatalf("read the stream sequence of event %s: %+v, %v", stored.envelope.EventID, meta, err)
			}
			stored.sequence = meta.Sequence.Stream
			copies = append(copies, stored)
		}
		if err := batch.Error(); err != nil && got == 0 {
			p.t.Fatalf("fetch %s: %v", subject, err)
		}
		read += uint64(got)
	}
	return copies
}

func envoyRelaunchUnder(copies []envoyRelaunchCopy, key string) []envoyRelaunchCopy {
	var under []envoyRelaunchCopy
	for _, stored := range copies {
		if stored.envelope.DedupeKey == envoyRelaunchForward+key {
			under = append(under, stored)
		}
	}
	return under
}

func (p *envoyRelaunchProof) relayed(eventID, delivery, session string) []idleRigMessage {
	var relayed []idleRigMessage
	for _, message := range p.rig.agents.prompts(p.issue.key, p.role) {
		if message.ID == eventID && message.Delivery == delivery && message.Session == session {
			relayed = append(relayed, message)
		}
	}
	return relayed
}

func (p *envoyRelaunchProof) lines() []map[string]any {
	var lines []map[string]any
	for line := range strings.SplitSeq(p.rig.logs.String(), "\n") {
		var entry map[string]any
		if line == "" || json.Unmarshal([]byte(line), &entry) != nil || entry["claim"] != string(p.token) {
			continue
		}
		lines = append(lines, entry)
	}
	return lines
}

func envoyRelaunchLineAfter(lines []map[string]any, from int, msg string, match func(map[string]any) bool) int {
	for i := from + 1; i < len(lines); i++ {
		if lines[i]["msg"] == msg && (match == nil || match(lines[i])) {
			return i
		}
	}
	return -1
}

func envoyRelaunchLineBefore(lines []map[string]any, until int, msg string) int {
	for i := until - 1; i >= 0; i-- {
		if lines[i]["msg"] == msg {
			return i
		}
	}
	return -1
}

func envoyRelaunchOfTask(delivery string) func(map[string]any) bool {
	return func(line map[string]any) bool { return envoyRelaunchField(line, "delivery") == delivery }
}

func envoyRelaunchField(line map[string]any, name string) string {
	value, ok := line[name]
	if !ok {
		return ""
	}
	return fmt.Sprint(value)
}

func envoyRelaunchEvents(copies []envoyRelaunchCopy) string {
	events := make([]string, 0, len(copies))
	for _, stored := range copies {
		events = append(events, stored.envelope.DedupeKey+"="+stored.envelope.EventID)
	}
	return fmt.Sprintf("%d copies %v", len(copies), events)
}
