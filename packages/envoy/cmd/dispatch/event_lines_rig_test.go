package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	eventLinesMarkEvery            = 2 * time.Second
	eventLinesHeadWriteCap         = 2
	eventLinesRedeliverAfter       = 10 * time.Millisecond
	eventLinesGitHubRateFirstAfter = time.Second
	eventLinesOwedHead             = 9301
)

func eventLinesCommand() cmdtest.Command {
	return cmdtest.Command{Name: "envoy-dispatch-event-lines", Flags: []string{
		"-tags", serverTag, "-ldflags",
		"-X main.eventMarkIntervalBuild=" + eventLinesMarkEvery.String() +
			" -X main.headWriteMaxDeliveriesBuild=" + strconv.Itoa(eventLinesHeadWriteCap) +
			" -X main.headWriteRedeliverAfterBuild=" + eventLinesRedeliverAfter.String() +
			" -X main.githubRateFirstAfterBuild=" + eventLinesGitHubRateFirstAfter.String(),
	}}
}

const (
	heldRole         = "evl-held"
	unclaimedRole    = "evl-unclaimed"
	unackedRole      = "evl-unacknowledged"
	unresponsiveRole = "evl-unresponsive"
	echoRole         = "evl-echo"
	invalidRole      = "-evl-invalid"
	skippedRole      = "evl-skipped"
	behindRole       = "evl-behind"
	twinRole         = "evl-twin"
	releasedRole     = "evl-released"
	twinClaimant     = "ses_evl_twin_claimant"
)

func holderOf(role string) string {
	return "ses_" + strings.ReplaceAll(role, "-", "_") + "_holder"
}

type routeFact struct {
	name, role, eventID, actor string
}

type ackFact struct {
	durable string
	seq     uint64
	family  string
	outcome string
	count   uint64
}

type eventLinesRun struct {
	mu      sync.Mutex
	replica string
	routes  map[string]routeFact
	marks   map[string]int
	acks    []ackFact
	held    []infoRequest
}

func (r *eventLinesRun) route(fact routeFact) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.routes[fact.name] = fact
}

func (r *eventLinesRun) mark(name string, at int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.marks[name] = at
}

func (r *eventLinesRun) answered(facts ...ackFact) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.acks = append(r.acks, facts...)
}

type eventLinesRig struct {
	server    *testnats.Server
	database  *store.Store
	process   *dispatchProcess
	listener  *eventLinesListener
	publisher *envoybustest.Client
	roles     *roleresolutiontest.Registry
	sessions  *roleresolutiontest.SessionRegistry
	started   time.Time
	project   string
	issues    map[string]string
	child     string
	keptRole  string
	run       *eventLinesRun
	liveMu    sync.Mutex
	live      map[string]bool
}

func newEventLinesRig(t *testing.T, clickHouse bool) *eventLinesRig {
	t.Helper()
	server, natsURL := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	envoybustest.ProvisionURL(t, natsURL, 1)
	replica, err := os.Hostname()
	if err != nil {
		t.Fatalf("read the host name Dispatch names as its replica: %v", err)
	}
	rig := &eventLinesRig{
		server: server, started: time.Now(), issues: map[string]string{},
		run: &eventLinesRun{replica: replica, routes: map[string]routeFact{}, marks: map[string]int{}},
	}
	proxy := testnats.StartProxy(t, natsURL)
	watch := watchInfoAnswers(t, natsURL, proxy)

	rig.database = storetest.Open(t)
	seedDeliverySettings(t, rig.database)
	rig.refuseHeadWrites(t)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(github.Close)
	rig.listener = newEventLinesListener(t)
	env := githubAppEnv(t, github.URL)
	env["ENVOY_URL"] = rig.listener.url
	// With the gate off, Dispatch withholds a routine role copy (outbox
	// TestGateOffLeavesARoutineRoleCopyPendingAndDeliversADeliberateCopy), so the routes run with it on.
	env[envoybustest.ControllerDeliveryGateEnvVar] = "on"
	rig.process = startDispatchProcessWith(t, rig.database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL:       proxy.URL(),
		SkipProvision: true,
		Binary:        cmdtest.BuildCommand(t, eventLinesCommand()),
		Env:           env,
	})
	rig.process.waitHealthy(t)
	for _, durable := range heldDurables {
		rig.process.awaitLoggedLine(t, logLine("dispatch delivery: NATS consumer bound", "name", durable))
	}
	firstAnswers := "Dispatch's first read of each CI lane's durable, and of the stream where the server holds none, to be answered"
	if clickHouse {
		firstAnswers += ", and its first read through " + clickHouseReadCaller + " to receive 10014"
	}
	testwait.Until(t, firstAnswers, func() ([]string, bool) {
		var waiting []string
		for _, lane := range ciLanes {
			for _, name := range lane.reads() {
				if watch.answeredReads(name) == 0 {
					waiting = append(waiting, name.String())
				}
			}
		}
		if clickHouse && !slices.ContainsFunc(watch.answered(time.Now()), func(request infoRequest) bool {
			return request.caller == clickHouseReadCaller
		}) {
			waiting = append(waiting, clickHouseConsumer.String())
		}
		return waiting, len(waiting) == 0
	})
	bound := time.Now()
	answered := map[lineKind]int{}
	for _, request := range watch.answered(bound) {
		if request.required && slices.Contains(asynchronousReaders, request.caller) {
			answered[lineKind{request.caller, request.code}]++
		}
	}
	untilWithin(t, copyBound(t), testwait.Poll, "Dispatch to log a line for each not-found answer it has had", func() (string, bool) {
		lines := map[lineKind]int{}
		for _, line := range notFoundOf(rig.keptLines(t)) {
			lines[kindOf(line)]++
		}
		var missing []string
		for kind, n := range answered {
			if lines[kind] < n {
				missing = append(missing, fmt.Sprintf("%+v: %d of %d", kind, lines[kind], n))
			}
		}
		return strings.Join(missing, "\n"), len(missing) == 0
	})
	marked := time.Now()
	rig.run.mark("10014", rig.linesBefore(t, marked))
	testwait.Until(t, "the watch to see the answer to each watched CONSUMER.INFO and STREAM.INFO request Dispatch sent before the 10014 mark", func() (int, bool) {
		unanswered := watch.unanswered(marked)
		return unanswered, unanswered == 0
	})
	rig.run.held = watch.answered(bound)

	rig.publisher = envoybustest.TestClient(t, natsURL)
	conn := envoybustest.ConnectFixture(t, natsURL)
	rig.roles = roleresolutiontest.OpenRoleRegistry(t, conn)
	rig.sessions = roleresolutiontest.OpenSessionRegistry(t, conn)
	rig.live = map[string]bool{}
	rig.heartbeat(t)
	rig.stageIssues(t)
	return rig
}

func (r *eventLinesRig) refuseHeadWrites(t *testing.T) {
	t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), `
		create function event_lines_refuse_head() returns trigger language plpgsql as $$
		begin
			raise exception 'the event lines test refuses the head row of pull request %', new.number;
		end
		$$;
		create trigger event_lines_refuse_head before insert or update on pull_request_heads
		for each row when (new.number = `+strconv.Itoa(eventLinesOwedHead)+`) execute function event_lines_refuse_head();
	`); err != nil {
		t.Fatalf("have the database refuse the head row of pull request %d: %v", eventLinesOwedHead, err)
	}
}

func (r *eventLinesRig) stageIssues(t *testing.T) {
	t.Helper()
	r.project = uniqueProjectKey(t, "EVL")
	r.process.createProject(t, r.project, "Event lines")
	for _, role := range []string{heldRole, unclaimedRole, unackedRole, unresponsiveRole, echoRole, invalidRole,
		skippedRole, behindRole, twinRole, releasedRole} {
		key, _ := r.process.createIssueIn(t, r.project, "Routed to "+role, "The issue routed to "+role+".")
		r.issues[role] = key
	}
	ownIssue, _ := r.process.createIssueIn(t, r.project, "Routed to a role of its own", "The issue routed to its implementer.")
	r.keptRole = legionclaim.RoleToken(strings.ToLower(r.project), ownIssue, "implementer")
	r.issues[r.keptRole] = ownIssue
	r.child, _ = r.process.createIssueIn(t, r.project, "The echo route's child", "A child the echo route's holder files.")
	waitForEveryEventPublished(t, r.database)
	ctx := context.Background()
	for role, key := range r.issues {
		if _, err := r.database.Pool.Exec(ctx, `update issues set route = $2 where key = $1`, key, "role:"+role); err != nil {
			t.Fatalf("route %s to role:%s: %v", key, role, err)
		}
	}
	if _, err := r.database.Pool.Exec(ctx, `update issues set claimed_by = $2::jsonb, claimed_at = now() where key = $1`,
		r.issues[twinRole], fmt.Sprintf(`{"kind":"session","id":%q}`, twinClaimant)); err != nil {
		t.Fatalf("claim the twin route's issue for %s: %v", twinClaimant, err)
	}
	for _, role := range []string{heldRole, unackedRole, echoRole, skippedRole, behindRole, twinRole, releasedRole} {
		r.hold(t, role, holderOf(role))
	}
}

const eventLinesHeartbeat = 30 * time.Second

func (r *eventLinesRig) heartbeat(t *testing.T) {
	t.Helper()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(eventLinesHeartbeat)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				r.liveMu.Lock()
				sessions := slices.Collect(maps.Keys(r.live))
				r.liveMu.Unlock()
				for _, id := range sessions {
					_ = r.sessions.Put(id, roleresolution.SessionEntry{MachineID: "event-lines", Title: id, SelfSubscribed: true})
				}
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
}

func (r *eventLinesRig) register(t *testing.T, id string) {
	t.Helper()
	if err := r.sessions.Put(id, roleresolution.SessionEntry{MachineID: "event-lines", Title: id, SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", id, err)
	}
	r.liveMu.Lock()
	defer r.liveMu.Unlock()
	r.live[id] = true
}

func (r *eventLinesRig) hold(t *testing.T, role, holder string) {
	t.Helper()
	r.register(t, holder)
	if _, _, err := r.roles.SetRole(holder, "event-lines", role, false); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}
}

type keptLine struct {
	raw    string
	fields map[string]any
}

func eventLinesOf(output string) []keptLine {
	var lines []keptLine
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) != nil {
			continue
		}
		event, _ := fields["event"].(string)
		if _, stamped := fields["lifetime_id"]; !stamped || !strings.HasPrefix(event, "envoy.") {
			continue
		}
		lines = append(lines, keptLine{raw: line, fields: fields})
	}
	return lines
}

func (r *eventLinesRig) keptLines(t *testing.T) []keptLine {
	t.Helper()
	return eventLinesOf(r.process.Output.String())
}

func roleSendOf(line keptLine, fact routeFact) bool {
	f := line.fields
	return f["event"] == "envoy.role_send" && f["path"] == "outbox" && f["event_id"] == fact.eventID &&
		f["role_route"] == "role:"+fact.role
}

func firstRoleSend(lines []keptLine, fact routeFact) int {
	return slices.IndexFunc(lines, func(line keptLine) bool { return roleSendOf(line, fact) })
}

func countRoleSends(lines []keptLine, fact routeFact) int {
	n := 0
	for _, line := range lines {
		if roleSendOf(line, fact) {
			n++
		}
	}
	return n
}

const eventLinesCopyBound = 10 * time.Second

func copyBound(t *testing.T) time.Duration {
	return testwait.Bounded(t, eventLinesCopyBound, testwait.Margin())
}

func (r *eventLinesRig) requireRoleSend(t *testing.T, fact routeFact, what string) {
	t.Helper()
	untilWithin(t, copyBound(t), testwait.Poll, fmt.Sprintf("a role-send line of the %s route (event %s, role %s) once %s", fact.name, fact.eventID, fact.role, what), func() (int, bool) {
		first := firstRoleSend(r.keptLines(t), fact)
		return first, first >= 0
	})
}

func (r *eventLinesRig) linesBefore(t *testing.T, at time.Time) int {
	t.Helper()
	return testwait.Until(t, "a line Dispatch stamped after "+at.Format(time.RFC3339Nano), func() (int, bool) {
		index := slices.IndexFunc(r.keptLines(t), func(line keptLine) bool {
			stamp, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line.fields["time"]))
			return err == nil && !stamp.Before(at)
		})
		return index, index >= 0
	})
}

func (r *eventLinesRig) awaitEvent(t *testing.T, eventID, what, condition string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("event %s: %s", eventID, what), func() (bool, bool) {
		var holds bool
		if err := r.database.Pool.QueryRow(context.Background(), `select `+condition+` from event_delivery where id = $1::bigint`, eventID).Scan(&holds); err != nil {
			t.Fatalf("read event %s: %v", eventID, err)
		}
		return holds, holds
	})
}

func (r *eventLinesRig) comment(t *testing.T, key, body string, targets ...string) (commentID, eventID string) {
	t.Helper()
	commentID = r.process.mention(t, key, body, targets...)
	return commentID, r.eventOf(t, commentID)
}

func (r *eventLinesRig) eventOf(t *testing.T, commentID string) string {
	t.Helper()
	var id int64
	if err := r.database.Pool.QueryRow(context.Background(), `
		select id from events where type = 'comment.created' and payload ->> 'id' = $1 order by id limit 1
	`, commentID).Scan(&id); err != nil {
		t.Fatalf("read the comment.created event of comment %s: %v", commentID, err)
	}
	return strconv.FormatInt(id, 10)
}

func (r *eventLinesRig) published(t *testing.T, eventID string) bool {
	t.Helper()
	var published bool
	if err := r.database.Pool.QueryRow(context.Background(), `select published_at is not null from event_delivery where id = $1::bigint`, eventID).Scan(&published); err != nil {
		t.Fatalf("read whether event %s is published: %v", eventID, err)
	}
	return published
}

func (r *eventLinesRig) uncapture(t *testing.T, role string) (forwards <-chan *natsgo.Msg, restore func()) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(holderOf(role))
	js := r.publisher.JS()
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the stream's subjects: %v", err)
	}
	narrowed := slices.DeleteFunc(slices.Clone(info.Config.Subjects), func(stored string) bool {
		return stored == contracts.AgentTopicPrefix+">"
	})
	for other := range r.issues {
		if other != role {
			narrowed = append(narrowed, contracts.LegacyAgentSubject(holderOf(other)))
		}
	}
	before := envoybustest.SetStreamSubjects(t, js, narrowed)
	taken := make(chan *natsgo.Msg, 8)
	observer := testnats.Connect(t, r.server.URL())
	sub, err := observer.ChanSubscribe(subject, taken)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("confirm the subscription to %s: %v", subject, err)
	}
	// sync.Once and not sync.OnceFunc: a give-up in the restore ends the test with t.FailNow, and
	// sync.OnceFunc turns that runtime.Goexit into panic(nil), which stops the whole test binary.
	var once sync.Once
	restore = func() {
		once.Do(func() {
			_ = sub.Unsubscribe()
			envoybustest.SetStreamSubjects(t, js, before.Subjects)
		})
	}
	t.Cleanup(restore)
	return taken, restore
}

func quoteSQL(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func answersMessage(line keptLine, fact ackFact) bool {
	f := line.fields
	return f["event"] == "envoy.durable_ack" && f["durable"] == fact.durable && f["stream_seq"] == float64(fact.seq)
}

func answerOf(line keptLine, fact ackFact) bool {
	return answersMessage(line, fact) && line.fields["outcome"] == fact.outcome
}

func (r *eventLinesRig) frozenLines(t *testing.T) []keptLine {
	t.Helper()
	var last float64
	for _, line := range r.keptLines(t) {
		if line.fields["event"] != "envoy.mark" {
			last = max(last, number(line.fields["line"]))
		}
	}
	return testwait.Until(t, "a mark naming the last line of the run", func() ([]keptLine, bool) {
		lines := r.keptLines(t)
		at := slices.IndexFunc(lines, func(line keptLine) bool {
			return line.fields["event"] == "envoy.mark" && number(line.fields["last_line"]) >= last
		})
		if at < 0 {
			return lines, false
		}
		return lines[:at+1], true
	})
}

func number(value any) float64 {
	n, _ := value.(float64)
	return n
}

type eventLinesListener struct {
	url string

	mu      sync.Mutex
	holders map[string]string
	taken   map[string]bool
	kept    map[string]bool
}

func newEventLinesListener(t *testing.T) *eventLinesListener {
	t.Helper()
	l := &eventLinesListener{holders: map[string]string{}, taken: map[string]bool{}, kept: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		session, lookup := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		role, roleLookup := strings.CutPrefix(r.URL.Path, "/v1/roles/")
		switch {
		case r.Method == http.MethodGet && lookup:
			_, _ = fmt.Fprintf(w, `{"session_id":%q,"title":"agent","capabilities":["steer"]}`, session)
		case r.Method == http.MethodGet && roleLookup:
			l.mu.Lock()
			holder := l.holders[role]
			l.mu.Unlock()
			if holder == "" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = fmt.Fprintf(w, `{"error":"no session holds role %s","reason":"unclaimed"}`, role)
				return
			}
			_, _ = fmt.Fprintf(w, `{"holder":%q,"holder_state":"live","title":"agent","dir":"","host":"","capabilities":["steer"],"claim_revision":1}`, holder)
		case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/send" || r.URL.Path == "/v1/messages/publish"):
			var request struct {
				TargetSession string `json:"target_session"`
				Topic         string `json:"topic"`
			}
			body := new(bytes.Buffer)
			_, _ = body.ReadFrom(r.Body)
			_ = json.Unmarshal(body.Bytes(), &request)
			l.mu.Lock()
			taken := request.TargetSession != "" && l.taken[request.TargetSession]
			kept := l.kept[request.Topic]
			l.mu.Unlock()
			if kept {
				w.WriteHeader(http.StatusAccepted)
				_, _ = fmt.Fprintf(w, `{"event_id":"kept-envelope","topic":%q,"kept":true,"kept_reason":"unclaimed","kept_until":%d}`,
					request.Topic, time.Now().Add(time.Hour).UnixMilli())
				return
			}
			if !taken {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = fmt.Fprint(w, `{"error":"service starting"}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"event_id":"mention-envelope","recipient":%q}`, request.TargetSession)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	l.url = server.URL
	return l
}

func (l *eventLinesListener) names(role, holder string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holders[role] = holder
}

func (l *eventLinesListener) keeps(role string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kept[subjectnamestest.RoleTopic(role)] = true
}

func (l *eventLinesListener) takes(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.taken[session] = true
}

type infoAnswers struct {
	mu      sync.Mutex
	proxy   *testnats.Proxy
	answers map[string]infoAnswer
}

type infoAnswer struct {
	at   time.Time
	code int
}

const (
	consumerNotFound = 10014
	streamNotFound   = 10059
)

var notFoundCodes = []int{consumerNotFound, streamNotFound}

// infoName is what a read asks the state of: a stream's durable, or the stream itself where
// durable is empty.
type infoName struct{ stream, durable string }

func (n infoName) String() string {
	if n.durable == "" {
		return n.stream
	}
	return n.stream + "." + n.durable
}

var heldDurables = []string{consumernames.DispatchDeliveryDurable, envoybustest.DispatchLegionStateDurable}

const heldLookups = 2

type ciIntakeLane struct {
	name infoName
	code int
}

func (l ciIntakeLane) binds() bool { return l.code == consumerNotFound }

// reads is what the lane reads the state of on the rig's fresh server: its durable, and then the
// stream itself where the server holds none.
func (l ciIntakeLane) reads() []infoName {
	if l.binds() {
		return []infoName{l.name}
	}
	return []infoName{l.name, {stream: l.name.stream}}
}

var ciLanes = [...]ciIntakeLane{
	{infoName{cievidence.CopiesStream, envoybustest.DispatchCIDurable}, streamNotFound},
	{infoName{cievidence.ReceiptsStream, cievidence.ReceiptsDurable}, streamNotFound},
	{infoName{testnatsstream.NotificationsStream, cievidence.NotificationsDurable}, consumerNotFound},
}

var clickHouseConsumer = infoName{testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable}

const (
	heldLookupCaller     = "heldDurable.consumerInfo"
	heldCreateCaller     = "refusalReads.AddConsumer"
	ciReadCaller         = "Client.CIConsumerInfoOn"
	ciStreamReadCaller   = "Client.CIStreamInfo"
	clickHouseReadCaller = "Client.ClickHouseDurableReads"
	jobRemovalCaller     = "Reconcile.deleteJobConsumerNobodyHolds"
)

var asynchronousReaders = []string{ciReadCaller, ciStreamReadCaller, clickHouseReadCaller}

func familyOf(caller string) string {
	switch caller {
	case ciStreamReadCaller:
		return "STREAM.INFO"
	case jobRemovalCaller:
		return "CONSUMER.DELETE"
	}
	return "CONSUMER.INFO"
}

func ciLaneDurable(name infoName) bool {
	return slices.ContainsFunc(ciLanes[:], func(lane ciIntakeLane) bool { return lane.name == name })
}

func ciLaneStream(name infoName) bool {
	return name.durable == "" && slices.ContainsFunc(ciLanes[:], func(lane ciIntakeLane) bool { return slices.Contains(lane.reads(), name) })
}

func heldDurable(name infoName) bool {
	return name.stream == testnatsstream.NotificationsStream && slices.Contains(heldDurables, name.durable)
}

func watched(name infoName) bool {
	return ciLaneDurable(name) || ciLaneStream(name) || name == clickHouseConsumer || heldDurable(name)
}

func readerOf(name infoName, index int) string {
	switch {
	case ciLaneDurable(name):
		return ciReadCaller
	case ciLaneStream(name):
		return ciStreamReadCaller
	case name == clickHouseConsumer:
		return clickHouseReadCaller
	case index == heldLookups:
		return heldCreateCaller
	default:
		return heldLookupCaller
	}
}

func watchInfoAnswers(t *testing.T, url string, proxy *testnats.Proxy) *infoAnswers {
	t.Helper()
	watch := &infoAnswers{proxy: proxy, answers: map[string]infoAnswer{}}
	conn := testnats.Connect(t, url)
	if _, err := conn.Subscribe(">", func(msg *natsgo.Msg) {
		if !bytes.Contains(msg.Data, []byte(`"type":"io.nats.jetstream.api.v1.consumer_info_response"`)) &&
			!bytes.Contains(msg.Data, []byte(`"type":"io.nats.jetstream.api.v1.stream_info_response"`)) {
			return
		}
		var answer struct {
			Error struct {
				Code int `json:"err_code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(msg.Data, &answer); err != nil {
			return
		}
		watch.mu.Lock()
		if _, ok := watch.answers[msg.Subject]; !ok {
			watch.answers[msg.Subject] = infoAnswer{at: time.Now(), code: answer.Error.Code}
		}
		watch.mu.Unlock()
	}); err != nil {
		t.Fatalf("watch the answers: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the watch's subscriptions: %v", err)
	}
	return watch
}

type infoRequest struct {
	name     infoName
	index    int
	caller   string
	code     int
	after    time.Time
	before   time.Time
	required bool
}

func (h infoRequest) holds(stamp time.Time) bool {
	return (h.after.IsZero() || !stamp.Before(h.after)) && (h.before.IsZero() || stamp.Before(h.before))
}

func (w *infoAnswers) requests() map[infoName][]testnats.APIRequest {
	requests := map[infoName][]testnats.APIRequest{}
	for _, request := range w.proxy.Traffic().APIRequests {
		named, ok := strings.CutPrefix(request.Subject, "$JS.API.CONSUMER.INFO.")
		if !ok {
			named, ok = strings.CutPrefix(request.Subject, "$JS.API.STREAM.INFO.")
		}
		stream, durable, _ := strings.Cut(named, ".")
		name := infoName{stream, durable}
		if ok && request.Reply != "" && watched(name) {
			requests[name] = append(requests[name], request)
		}
	}
	return requests
}

func (w *infoAnswers) answeredReads(name infoName) int {
	requests := w.requests()[name]
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, request := range requests {
		if _, ok := w.answers[request.Reply]; ok {
			n++
		}
	}
	return n
}

func (w *infoAnswers) unanswered(at time.Time) int {
	requests := w.requests()
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, replies := range requests {
		for _, request := range replies {
			if _, ok := w.answers[request.Reply]; !ok && request.At.Before(at) {
				n++
			}
		}
	}
	return n
}

func (w *infoAnswers) answered(bound time.Time) []infoRequest {
	requests := w.requests()
	w.mu.Lock()
	defer w.mu.Unlock()
	var held []infoRequest
	for _, name := range slices.SortedFunc(maps.Keys(requests), func(a, b infoName) int {
		return strings.Compare(a.String(), b.String())
	}) {
		replies := requests[name]
		first := replies
		if heldDurable(name) {
			first = replies[:min(heldLookups+1, len(replies))]
		}
		for i, reply := range first {
			answer, ok := w.answers[reply.Reply]
			if !ok || !slices.Contains(notFoundCodes, answer.code) {
				continue
			}
			request := infoRequest{name: name, index: i, caller: readerOf(name, i), code: answer.code, after: reply.At, required: true}
			if slices.Contains(asynchronousReaders, request.caller) {
				request.required = answer.at.Before(bound)
			}
			if i+1 < len(replies) {
				request.before = replies[i+1].At
			}
			held = append(held, request)
		}
	}
	return held
}
