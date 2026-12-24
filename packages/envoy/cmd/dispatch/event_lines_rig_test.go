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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The test build of Dispatch that each live line test of event_lines_live_test.go
// starts: its marks come every eventLinesMarkEvery, so a mark follows the run's last line within
// the run, and its delivery intake stops handing back an envelope whose head row is not stored at
// its eventLinesHeadWriteCap-th delivery, each hand-back redelivered after eventLinesRedeliverAfter;
// its github_rate pass first runs eventLinesGitHubRateFirstAfter after its start, so a rig that
// waits for the pass's first read of ClickHouse's durable waits that long, not up to a minute
// (main's build settings; cmd/dispatch/BUILD.bazel declares the same build as
// dispatch_test_event_lines).
const (
	eventLinesMarkEvery            = 2 * time.Second
	eventLinesHeadWriteCap         = 2
	eventLinesRedeliverAfter       = 10 * time.Millisecond
	eventLinesGitHubRateFirstAfter = time.Second
	// The pull requests whose head rows the test's database refuses: eventLinesOwedHead's merged
	// close, which the intake keeps for reconcile once its deliveries are spent, and
	// eventLinesGivenUpHead's opening, which needs no replay, so the intake gives it up.
	eventLinesOwedHead    = 9301
	eventLinesGivenUpHead = 9303
)

// eventLinesCommand is that build.
func eventLinesCommand() cmdtest.Command {
	return cmdtest.Command{Name: "envoy-dispatch-event-lines", Flags: []string{
		"-tags", serverTag, "-ldflags",
		"-X main.eventMarkIntervalBuild=" + eventLinesMarkEvery.String() +
			" -X main.headWriteMaxDeliveriesBuild=" + strconv.Itoa(eventLinesHeadWriteCap) +
			" -X main.headWriteRedeliverAfterBuild=" + eventLinesRedeliverAfter.String() +
			" -X main.githubRateFirstAfterBuild=" + eventLinesGitHubRateFirstAfter.String(),
	}}
}

// The roles of the fourteen role routes, one each but the deleted comment's, which is the row
// route's own issue and so its role, and the sessions that hold them.
const (
	heldRole         = "evl-held"
	unclaimedRole    = "evl-unclaimed"
	unackedRole      = "evl-unacknowledged"
	unresponsiveRole = "evl-unresponsive"
	echoRole         = "evl-echo"
	invalidRole      = "-evl-invalid"
	droppedRole      = "evl-dropped"
	skippedRole      = "evl-skipped"
	blockedRole      = "evl-blocked"
	behindRole       = "evl-behind"
	rowRole          = "evl-row"
	twinRole         = "evl-twin"
	releasedRole     = "evl-released"
	// The two roles the row route's comment mentions, which no claim holds, so their attempts
	// name no session.
	unnamedFirst  = "evl-unnamed-first"
	unnamedSecond = "evl-unnamed-second"
	// twinClaimant claims the twin route's issue; its copy waits on the comment's mention of it.
	twinClaimant = "ses_evl_twin_claimant"
)

// holderOf is the session that holds role.
func holderOf(role string) string {
	return "ses_" + strings.ReplaceAll(role, "-", "_") + "_holder"
}

// routeFact is one role route the test worked out: the route's name in the check, its role, the
// event's id and its actor's id, which the route's role-send line names.
type routeFact struct {
	name, role, eventID, actor string
}

// ackFact is one answer the test made Dispatch send a service durable, which its line names.
type ackFact struct {
	durable string
	seq     uint64
	family  string
	outcome string
	count   uint64
}

// eventLinesRun is what the test caused, which the lines it kept must show (check): the routes,
// the moments it marked as the number of lines before each, the answers to the durables, and each
// CONSUMER.INFO request of the readers readerOf names that the wire carried a not-found answer to,
// 10014 or 10059 (held).
type eventLinesRun struct {
	mu      sync.Mutex
	replica string
	routes  map[string]routeFact
	marks   map[string]int
	acks    []ackFact
	held    []consumerInfoRequest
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

// eventLinesRig is the test's servers, Dispatch, and what the test caused.
type eventLinesRig struct {
	server    *testnats.Server
	database  *store.Store
	process   *dispatchProcess
	listener  *eventLinesListener
	publisher *bus.Client
	roles     *envoystore.Registry
	sessions  *session.SessionRegistry
	started   time.Time
	project   string
	// issues is each route's issue by role, and children the echo route's child issue.
	issues map[string]string
	child  string
	// rowComment is the row route's comment, which deleted deletes.
	rowComment string
	run        *eventLinesRun
	// live is each session the rig registers again every eventLinesHeartbeat (heartbeat).
	liveMu sync.Mutex
	live   map[string]bool
}

// newEventLinesRig starts the rig's servers and Dispatch, marks the 10014 bound once Dispatch's
// held durables are bound and each lane of its CI intake has its first read of its durable
// answered, and stages the routes' issues. With clickHouse it waits first for the github_rate
// pass's first read of ClickHouse's durable too, which the 10014 clause then requires a line of; a
// rig without it requires the line of a read only where one came before the bound.
func newEventLinesRig(t *testing.T, clickHouse bool) *eventLinesRig {
	t.Helper()
	server, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	bustest.ProvisionURL(t, natsURL, 1)
	replica, err := os.Hostname()
	if err != nil {
		t.Fatalf("read the host name Dispatch names as its replica: %v", err)
	}
	rig := &eventLinesRig{
		server: server, started: time.Now(), issues: map[string]string{},
		run: &eventLinesRun{replica: replica, routes: map[string]routeFact{}, marks: map[string]int{}},
	}
	// Only Dispatch goes through the proxy, so the captures exclude the rig's consumer-info reads.
	proxy := testnats.StartProxy(t, natsURL)
	watch := watchConsumerInfoAnswers(t, natsURL, proxy)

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
	rig.process = startDispatchProcessWith(t, rig.database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL:       proxy.URL(),
		SkipProvision: true,
		Binary:        cmdtest.BuildCommand(t, eventLinesCommand()),
		Env:           env,
	})
	rig.process.waitHealthy(t)
	for _, durable := range heldDurables {
		rig.process.awaitLog(t, `msg="dispatch delivery: NATS consumer bound"`, "name="+durable)
	}
	// Each asynchronous reader's first answer is observed before the bound, never inferred from
	// its schedule: each lane of the CI intake reads its durable on a goroutine of its own, and the
	// test build runs the github_rate pass first eventLinesGitHubRateFirstAfter after its start.
	// Waiting for ClickHouse's makes its missing-line control exercise an actual answer rather than
	// an empty window.
	for _, lane := range ciLanes {
		testwait.Until(t, "Dispatch's first read of "+lane.name.String()+" to be answered", func() (int, bool) {
			reads := watch.answeredReads(lane.name)
			return reads, reads > 0
		})
	}
	if clickHouse {
		testwait.Until(t, "Dispatch's first read through "+clickHouseReadCaller+" to receive 10014", func() (int, bool) {
			reads := 0
			for _, request := range watch.answered(time.Now()) {
				if request.caller == clickHouseReadCaller {
					reads++
				}
			}
			return reads, reads > 0
		})
	}
	// The answer can arrive before Dispatch stamps its line. The mark waits for the line of each
	// asynchronous reader's answer seen before the bound, which the check requires
	// (consumerInfoAnswers.answered); taking another request snapshot afterward includes a later
	// answer, which it does not require, whose line may cross the mark.
	bound := time.Now()
	answered := map[lineKind]int{}
	for _, request := range watch.answered(bound) {
		if request.required && slices.Contains(asynchronousReaders, request.caller) {
			answered[lineKind{request.caller, request.code}]++
		}
	}
	testwait.Holds(eventLinesCopyBound, testwait.Poll, func() bool {
		lines := map[lineKind]int{}
		for _, line := range notFoundOf(rig.keptLines(t)) {
			lines[kindOf(line)]++
		}
		for kind, n := range answered {
			if lines[kind] < n {
				return false
			}
		}
		return true
	})
	// Dispatch's log reaches standard error at once and its event lines through the Log's queue, so
	// a line written before the bound log can reach the copy after it.
	marked := time.Now()
	rig.run.mark("10014", rig.linesBefore(t, marked))
	// A line before the mark answers a request sent before marked, and the copy and receipt lanes
	// send one every durableBindInterval, so the snapshot waits until the watch has seen the answer
	// to each such request, or a line of one the watch saw late would answer no request.
	testwait.Until(t, "the watch to see the answer to each CONSUMER.INFO request Dispatch sent before the 10014 mark", func() (int, bool) {
		unanswered := watch.unanswered(marked)
		return unanswered, unanswered == 0
	})
	rig.run.held = watch.answered(bound)

	rig.publisher = bustest.Client(t, natsURL)
	conn := bustest.Connect(t, natsURL)
	rig.roles = listenertest.OpenRoleRegistry(t, conn)
	rig.sessions = listenertest.OpenSessionRegistry(t, conn)
	rig.live = map[string]bool{}
	rig.heartbeat(t)
	rig.stageIssues(t)
	return rig
}

// refuseHeadWrites has the test's database refuse every write of the head rows of pull requests
// eventLinesOwedHead and eventLinesGivenUpHead, so the delivery intake hands each of their
// envelopes back until the cap.
func (r *eventLinesRig) refuseHeadWrites(t *testing.T) {
	t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), `
		create function event_lines_refuse_head() returns trigger language plpgsql as $$
		begin
			raise exception 'the event lines test refuses the head row of pull request %', new.number;
		end
		$$;
		create trigger event_lines_refuse_head before insert or update on pull_request_heads
		for each row when (new.number in (`+strconv.Itoa(eventLinesOwedHead)+`, `+strconv.Itoa(eventLinesGivenUpHead)+`)) execute function event_lines_refuse_head();
	`); err != nil {
		t.Fatalf("have the database refuse the head rows of pull requests %d and %d: %v", eventLinesOwedHead, eventLinesGivenUpHead, err)
	}
}

// stageIssues creates the project and an issue for each role, and the echo route's child, waits
// for every event of that to be published, and only then routes each issue to its role and claims
// the twin route's issue, in the database, so no event of the setup has a role route.
func (r *eventLinesRig) stageIssues(t *testing.T) {
	t.Helper()
	r.project = uniqueProjectKey(t, "EVL")
	r.process.createProject(t, r.project, "Event lines")
	for _, role := range []string{heldRole, unclaimedRole, unackedRole, unresponsiveRole, echoRole, invalidRole,
		droppedRole, skippedRole, blockedRole, behindRole, rowRole, twinRole, releasedRole} {
		key, _ := r.process.createIssueIn(t, r.project, "Routed to "+role, "The issue routed to "+role+".")
		r.issues[role] = key
	}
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
	for _, role := range []string{heldRole, unackedRole, echoRole, droppedRole, skippedRole, blockedRole, behindRole, rowRole, twinRole, releasedRole} {
		r.hold(t, role, holderOf(role))
	}
}

// eventLinesHeartbeat is how often the rig registers each live session again, as a session
// plugin's heartbeat does: well inside session.LiveWindow, so a holder stays live however long the
// run takes.
const eventLinesHeartbeat = 30 * time.Second

// heartbeat registers each session of r.live again every eventLinesHeartbeat until the test ends.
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
					_ = r.sessions.Put(id, session.SessionEntry{MachineID: "event-lines", Title: id, SelfSubscribed: true})
				}
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
}

// register registers id as a live session, which the heartbeat keeps live.
func (r *eventLinesRig) register(t *testing.T, id string) {
	t.Helper()
	if err := r.sessions.Put(id, session.SessionEntry{MachineID: "event-lines", Title: id, SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", id, err)
	}
	r.liveMu.Lock()
	defer r.liveMu.Unlock()
	r.live[id] = true
}

// hold registers holder as a live session and makes it role's holder.
func (r *eventLinesRig) hold(t *testing.T, role, holder string) {
	t.Helper()
	r.register(t, holder)
	if _, _, err := r.roles.SetRole(holder, "event-lines", role, false); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}
}

// keptLines is every line of eventline that Dispatch has written so far, in the order written:
// each JSON object of its output with an envoy. event and a lifetime id.
func (r *eventLinesRig) keptLines(t *testing.T) []keptLine {
	t.Helper()
	return eventLinesOf(r.process.Output.String())
}

// keptLine is one line of eventline Dispatch wrote: its text and its keys.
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

// roleSendOf reports whether line is a role-send line of the outbox for fact's pair.
func roleSendOf(line keptLine, fact routeFact) bool {
	f := line.fields
	return f["event"] == "envoy.role_send" && f["path"] == "outbox" && f["event_id"] == fact.eventID &&
		f["role_route"] == "role:"+fact.role
}

// firstRoleSend is the index of the first line of lines for fact's pair, -1 for none.
func firstRoleSend(lines []keptLine, fact routeFact) int {
	return slices.IndexFunc(lines, func(line keptLine) bool { return roleSendOf(line, fact) })
}

// countRoleSends is how many lines of lines are role-send lines of fact's pair.
func countRoleSends(lines []keptLine, fact routeFact) int {
	n := 0
	for _, line := range lines {
		if roleSendOf(line, fact) {
			n++
		}
	}
	return n
}

// eventLinesCopyBound is how long a line Dispatch wrote before a fact the test read in the
// database may take to reach the test's copy of its output: the pipe's, which os/exec copies on a
// goroutine of its own. The outbox writes a route's line as it settles the event, before its
// record of the event, so a line missing past this bound was never written.
const eventLinesCopyBound = 10 * time.Second

// requireRoleSend fails the test unless a role-send line of fact's pair reaches the copy of
// Dispatch's output within eventLinesCopyBound, once the fact what names has been read.
func (r *eventLinesRig) requireRoleSend(t *testing.T, fact routeFact, what string) {
	t.Helper()
	if !testwait.Holds(eventLinesCopyBound, testwait.Poll, func() bool { return firstRoleSend(r.keptLines(t), fact) >= 0 }) {
		t.Fatalf("the %s route (event %s, role %s) has no role-send line once %s", fact.name, fact.eventID, fact.role, what)
	}
}

// linesBefore is how many lines Dispatch had written before at, a moment the test read: the index
// of the first kept line stamped at or after at, once one reaches the copy of Dispatch's output,
// as a mark does within eventLinesMarkEvery. The Log stamps a line as it takes its number, under
// one lock, so each line before that one was written before at.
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

// awaitEvent waits for the event eventID's row to satisfy condition, a predicate on the events
// table, which what names.
func (r *eventLinesRig) awaitEvent(t *testing.T, eventID, what, condition string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("event %s: %s", eventID, what), func() (bool, bool) {
		var holds bool
		if err := r.database.Pool.QueryRow(context.Background(), `select `+condition+` from events where id = $1::bigint`, eventID).Scan(&holds); err != nil {
			t.Fatalf("read event %s: %v", eventID, err)
		}
		return holds, holds
	})
}

// comment writes a comment of the test's login on issue key with body, mentioning each of
// targets, and answers its id and the id of its comment.created event.
func (r *eventLinesRig) comment(t *testing.T, key, body string, targets ...string) (commentID, eventID string) {
	t.Helper()
	commentID = r.process.mention(t, key, body, targets...)
	return commentID, r.eventOf(t, "comment.created", commentID)
}

// olderBuildMention is one mention of a comment olderBuildComment writes: its target, the session
// its lookup named, "" for one that went unanswered, and whether its sender delivered it there.
type olderBuildMention struct {
	target, session string
	sent            bool
}

// olderBuildComment writes a comment of the test's login on issue key with body, mentioning each
// of mentions, as a build before delivery intents committed it, in one transaction: the comment;
// each mention, naming the session its lookup named; its attempt 1 as its sender left it, claimed
// now, naming that session, sent there or still pending; and its comment.created event, whose
// payload suppresses the issue's route where a mention's target is that route (routeSuppression
// in internal/dispatch/api). It writes no delivery intent: this build's API commits one for each
// mention, and the batch drops a route for a mention, holds a forward back in the event's list
// while its holder's mention is being sent (destination.waiting), holds a copy as a
// comment_fallback_copies row and waits for an unnamed mention only on an event that has none
// (destinations.hasIntents). It answers the comment's id and its event's id.
func (r *eventLinesRig) olderBuildComment(t *testing.T, key, body string, mentions ...olderBuildMention) (commentID, eventID string) {
	t.Helper()
	ctx := testwait.Context(t)
	author := model.Actor{Kind: "user", ID: dispatchTestLogin}
	encoded, err := json.Marshal(author)
	if err != nil {
		t.Fatalf("encode the comment's author: %v", err)
	}
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the older build's comment: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var route *string
	if err := tx.QueryRow(ctx, `select route from issues where key = $1`, key).Scan(&route); err != nil {
		t.Fatalf("read the route of %s: %v", key, err)
	}
	if err := tx.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ($1, $2, $3) returning id::text
	`, key, encoded, body).Scan(&commentID); err != nil {
		t.Fatalf("write the older build's comment on %s: %v", key, err)
	}
	payload := model.CommentEventPayload{Comment: model.Comment{ID: commentID, IssueKey: &key, Author: author, Body: body}}
	for _, mention := range mentions {
		var session *string
		if mention.session != "" {
			session = &mention.session
		}
		state := "pending"
		if mention.sent {
			state = "sent"
		}
		payload.Mentions = append(payload.Mentions, model.Mention{Target: mention.target, Delivery: "steer", SessionID: session})
		if route != nil && *route == mention.target {
			payload.SuppressRoute, payload.SuppressedRoute, payload.SuppressedRouteSessionID = true, *route, session
		}
		if _, err := tx.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, $2, 'steer', $3)
		`, commentID, mention.target, session); err != nil {
			t.Fatalf("write the mention of %s: %v", mention.target, err)
		}
		if _, err := tx.Exec(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at)
			values ($1, $2, 1, 'steer', $3, $4, now())
		`, commentID, mention.target, session, state); err != nil {
			t.Fatalf("write the attempt of the mention of %s: %v", mention.target, err)
		}
	}
	event, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: &key, Type: "comment.created", Actor: author, Payload: payload,
	})
	if err != nil {
		t.Fatalf("append the comment.created event of %s: %v", commentID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the older build's comment: %v", err)
	}
	return commentID, strconv.FormatInt(event.ID, 10)
}

// eventOf is the id of the event of type typ about comment commentID.
func (r *eventLinesRig) eventOf(t *testing.T, typ, commentID string) string {
	t.Helper()
	var id int64
	if err := r.database.Pool.QueryRow(context.Background(), `
		select id from events where type = $1 and payload ->> 'id' = $2 order by id limit 1
	`, typ, commentID).Scan(&id); err != nil {
		t.Fatalf("read the %s event of comment %s: %v", typ, commentID, err)
	}
	return strconv.FormatInt(id, 10)
}

// published reports whether the event eventID is published.
func (r *eventLinesRig) published(t *testing.T, eventID string) bool {
	t.Helper()
	var published bool
	if err := r.database.Pool.QueryRow(context.Background(), `select published_at is not null from events where id = $1::bigint`, eventID).Scan(&published); err != nil {
		t.Fatalf("read whether event %s is published: %v", eventID, err)
	}
	return published
}

// uncapture has the stream stop capturing the agent subject of role's holder, where a subscriber of
// the test's takes each forward and answers nothing, so a forward's request waits out
// roleForwardAckTimeout. It answers the forwards the subscriber takes and the func that ends the
// subscription and has the stream capture the subject again, which runs once however often it is
// called, and at the test's end.
func (r *eventLinesRig) uncapture(t *testing.T, role string) (forwards <-chan *natsgo.Msg, restore func()) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(holderOf(role))
	js := r.publisher.JS()
	info, err := js.StreamInfo(bus.Stream)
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
	before := bustest.SetStreamSubjects(t, js, narrowed)
	taken := make(chan *natsgo.Msg, 8)
	sub, err := testnats.Connect(t, r.server.URL()).ChanSubscribe(subject, taken)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	restore = sync.OnceFunc(func() {
		_ = sub.Unsubscribe()
		bustest.SetStreamSubjects(t, js, before.Subjects)
	})
	t.Cleanup(restore)
	return taken, restore
}

// quoteSQL is s as an SQL string literal.
func quoteSQL(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// countAnswers is how many lines of lines are fact's (answerOf).
func countAnswers(lines []keptLine, fact ackFact) int {
	n := 0
	for _, line := range lines {
		if answerOf(line, fact) {
			n++
		}
	}
	return n
}

// answerOf reports whether line is fact's: its durable, stream sequence and outcome.
func answerOf(line keptLine, fact ackFact) bool {
	f := line.fields
	return f["event"] == "envoy.durable_ack" && f["durable"] == fact.durable && f["stream_seq"] == float64(fact.seq) && f["outcome"] == fact.outcome
}

// frozenLines waits for a mark that names the number of every line kept before the wait, which a
// line after the run's last writes within eventLinesMarkEvery, and answers the kept lines through
// that mark. The line checks, the query input and the controls all read this one prefix, so a line
// Dispatch writes after it, such as the 10014 line of its github_rate pass's next read, reaches
// none of them.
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

// eventLinesListener is a stand-in Envoy listener for the comment mentions of the role routes:
// every session it is asked about is live and takes a steer; a role it names the holder of answers
// that holder, and every other role is one no claim names; a send to a session it takes is
// answered at once, and every other send at once with the 503 of a listener behind its starting
// gate, an outage Dispatch sends again after its back-off, which leaves the mention's attempt
// pending under its sender's claim.
type eventLinesListener struct {
	url string

	mu      sync.Mutex
	holders map[string]string
	taken   map[string]bool
}

func newEventLinesListener(t *testing.T) *eventLinesListener {
	t.Helper()
	l := &eventLinesListener{holders: map[string]string{}, taken: map[string]bool{}}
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
			}
			body := new(bytes.Buffer)
			_, _ = body.ReadFrom(r.Body)
			_ = json.Unmarshal(body.Bytes(), &request)
			l.mu.Lock()
			taken := request.TargetSession != "" && l.taken[request.TargetSession]
			l.mu.Unlock()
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

// names has the listener answer role's lookup with holder.
func (l *eventLinesListener) names(role, holder string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holders[role] = holder
}

// takes has the listener answer every send to session at once.
func (l *eventLinesListener) takes(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.taken[session] = true
}

// A subscriber can see a request after the client has already received its answer. Request
// timestamps therefore come from the proxy before it forwards the final bytes; the observer
// connection correlates answers by reply subject.
type consumerInfoAnswers struct {
	mu      sync.Mutex
	proxy   *testnats.Proxy
	answers map[string]consumerInfoAnswer
}

// consumerInfoAnswer is when the watch saw an answer to a CONSUMER.INFO request and the error code
// the answer carries, 0 for none.
type consumerInfoAnswer struct {
	at   time.Time
	code int
}

// The error codes of the answers the 10014 clause reads, and of the lines it reads: a durable that
// is not on its stream, and a stream that is not on the server.
const (
	consumerNotFound = 10014
	streamNotFound   = 10059
)

var notFoundCodes = []int{consumerNotFound, streamNotFound}

// consumerName is a durable of a stream, as a CONSUMER.INFO request's subject names it.
type consumerName struct{ stream, durable string }

func (n consumerName) String() string { return n.stream + "." + n.durable }

// heldDurables are Dispatch's held durables, all on bus.Stream.
var heldDurables = []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable}

// heldLookups is how many CONSUMER.INFO requests a held durable's first attempt makes on a fresh
// server before its create, each answered 10014: lookupDurable's and readDurable's, both through
// heldDurable.consumerInfo. The create then reads the durable once more through the bus
// (bus.refusalReads.AddConsumer), which answers 10014 too and has its line there.
const heldLookups = 2

// ciIntakeLane is a lane of Dispatch's CI intake (dedicatedCILanes in internal/dispatch/delivery),
// which reads its durable on a goroutine of its own every durableBindInterval until it binds it,
// and the code of the rig's server's answer to such a read.
type ciIntakeLane struct {
	name consumerName
	code int
	// binds reports whether the lane binds its durable once its first read has found none, so
	// that read alone gets a not-found answer.
	binds bool
}

// ciLanes are the CI intake's lanes. The rig's server holds no copy or receipt stream, so those two
// lanes never bind and each of their reads finds no stream; it holds the notification stream, where
// the lane's first read finds no durable, and the lane then creates it.
var ciLanes = [...]ciIntakeLane{
	{consumerName{cievidence.CopiesStream, bus.DispatchCIDurable}, streamNotFound, false},
	{consumerName{cievidence.ReceiptsStream, cievidence.ReceiptsDurable}, streamNotFound, false},
	{consumerName{bus.Stream, bus.DispatchCINotificationsDurable}, consumerNotFound, true},
}

// The callers whose not-found lines answer a held durable's lookups and its create's read, a read
// of a CI lane's durable (ciLanes), and the read of ClickHouse's durable (bus.ClickHouseDurable)
// that each pass of Dispatch's github_rate messages makes on its own clock, which finds none on the
// rig's server, which has no ClickHouse.
const (
	heldLookupCaller     = "heldDurable.consumerInfo"
	heldCreateCaller     = "refusalReads.AddConsumer"
	ciReadCaller         = "Client.CIConsumerInfoOn"
	clickHouseReadCaller = "Client.ClickHouseDurableReads"
)

// asynchronousReaders are the callers above whose reads come from a goroutine of their own, not
// before the held durables are bound: a request of theirs is required a line only where its answer
// came before the bound (consumerInfoAnswers.answered), the bound the rig's mark waits for the
// lines of those answers at (newEventLinesRig).
var asynchronousReaders = []string{ciReadCaller, clickHouseReadCaller}

// readerOf is the caller whose line answers name's CONSUMER.INFO request index, "" for a durable
// whose reads the 10014 clause does not read.
func readerOf(name consumerName, index int) string {
	switch {
	case slices.ContainsFunc(ciLanes[:], func(lane ciIntakeLane) bool { return lane.name == name }):
		return ciReadCaller
	case name == (consumerName{bus.Stream, bus.ClickHouseDurable}):
		return clickHouseReadCaller
	case name.stream != bus.Stream || !slices.Contains(heldDurables, name.durable):
		return ""
	case index == heldLookups:
		return heldCreateCaller
	default:
		return heldLookupCaller
	}
}

// watchConsumerInfoAnswers watches, on the server at url, every answer to a CONSUMER.INFO request.
func watchConsumerInfoAnswers(t *testing.T, url string, proxy *testnats.Proxy) *consumerInfoAnswers {
	t.Helper()
	watch := &consumerInfoAnswers{proxy: proxy, answers: map[string]consumerInfoAnswer{}}
	conn := testnats.Connect(t, url)
	if _, err := conn.Subscribe(">", func(msg *natsgo.Msg) {
		if !bytes.Contains(msg.Data, []byte(`"type":"io.nats.jetstream.api.v1.consumer_info_response"`)) {
			return
		}
		seen := time.Now()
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
			watch.answers[msg.Subject] = consumerInfoAnswer{at: seen, code: answer.Error.Code}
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

// Each sequential durable's window starts at its own proxy capture and ends at the next one.
// The capture precedes forwarding the request's completion, so the server cannot answer before
// it; Dispatch stamps the resulting line before issuing the next request. Subscriber scheduling
// therefore cannot move either edge across a valid line.
type consumerInfoRequest struct {
	name     consumerName
	index    int
	caller   string
	code     int
	after    time.Time
	before   time.Time
	required bool
}

// holds reports whether a line stamped at stamp falls in the request's window.
func (h consumerInfoRequest) holds(stamp time.Time) bool {
	return (h.after.IsZero() || !stamp.Before(h.after)) && (h.before.IsZero() || stamp.Before(h.before))
}

// requests is each CONSUMER.INFO request Dispatch sent of a durable whose reads the 10014 clause
// reads (readerOf), by the durable, in the order the proxy read them.
func (w *consumerInfoAnswers) requests() map[consumerName][]testnats.APIRequest {
	requests := map[consumerName][]testnats.APIRequest{}
	for _, request := range w.proxy.Traffic().APIRequests {
		named, ok := strings.CutPrefix(request.Subject, "$JS.API.CONSUMER.INFO.")
		stream, durable, _ := strings.Cut(named, ".")
		name := consumerName{stream, durable}
		if ok && request.Reply != "" && readerOf(name, 0) != "" {
			requests[name] = append(requests[name], request)
		}
	}
	return requests
}

// answeredReads is how many of name's CONSUMER.INFO requests the watch has seen answered.
func (w *consumerInfoAnswers) answeredReads(name consumerName) int {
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

// unanswered is how many of the requests (requests) that the proxy read before at the watch has
// not seen answered.
func (w *consumerInfoAnswers) unanswered(at time.Time) int {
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

// answered is each of the requests (requests) that got a not-found answer, of a held durable only
// its first heldLookups+1, in the order of the durables' names and then of their requests. The
// check requires a line for each of the held durables', which come before the held durables are
// bound, and for each of an asynchronous reader's (asynchronousReaders) that the test saw answered
// before bound: one answered after it may have its line before the 10014 mark or after it.
func (w *consumerInfoAnswers) answered(bound time.Time) []consumerInfoRequest {
	requests := w.requests()
	w.mu.Lock()
	defer w.mu.Unlock()
	var held []consumerInfoRequest
	for _, name := range slices.SortedFunc(maps.Keys(requests), func(a, b consumerName) int {
		return strings.Compare(a.String(), b.String())
	}) {
		replies := requests[name]
		first := replies
		if readerOf(name, 0) == heldLookupCaller {
			first = replies[:min(heldLookups+1, len(replies))]
		}
		for i, reply := range first {
			answer, ok := w.answers[reply.Reply]
			if !ok || !slices.Contains(notFoundCodes, answer.code) {
				continue
			}
			request := consumerInfoRequest{name: name, index: i, caller: readerOf(name, i), code: answer.code, after: reply.At, required: true}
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
