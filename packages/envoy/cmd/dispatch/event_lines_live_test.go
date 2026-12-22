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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/linequery"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The test build of Dispatch that TestDispatchWritesOneLineForEachAcknowledgementAndRoleRoute
// starts: its marks come every eventLinesMarkEvery, so a mark follows the run's last line within
// the run, and its delivery intake gives an envelope whose head row is not stored up at its
// eventLinesHeadWriteCap-th delivery, each hand-back redelivered after eventLinesRedeliverAfter
// (main's build settings; cmd/dispatch/BUILD.bazel declares the same build as
// dispatch_test_event_lines).
const (
	eventLinesMarkEvery      = 2 * time.Second
	eventLinesHeadWriteCap   = 2
	eventLinesRedeliverAfter = 10 * time.Millisecond
	// eventLinesRefusedHead is the pull request whose head row the test's database refuses.
	eventLinesRefusedHead = 9301
)

// eventLinesCommand is that build.
func eventLinesCommand() cmdtest.Command {
	return cmdtest.Command{Name: "envoy-dispatch-event-lines", Flags: []string{
		"-tags", serverTag, "-ldflags",
		"-X main.eventMarkIntervalBuild=" + eventLinesMarkEvery.String() +
			" -X main.headWriteMaxDeliveriesBuild=" + strconv.Itoa(eventLinesHeadWriteCap) +
			" -X main.headWriteRedeliverAfterBuild=" + eventLinesRedeliverAfter.String(),
	}}
}

// The roles of the twelve role routes, one each but the deleted comment's, which is the row
// route's own issue and so its role, and the sessions that hold them.
const (
	heldRole         = "evl-held"
	unclaimedRole    = "evl-unclaimed"
	unackedRole      = "evl-unacknowledged"
	unresponsiveRole = "evl-unresponsive"
	echoRole         = "evl-echo"
	invalidRole      = "-evl-invalid"
	droppedRole      = "evl-dropped"
	blockedRole      = "evl-blocked"
	rowRole          = "evl-row"
	twinRole         = "evl-twin"
	releasedRole     = "evl-released"
	// The two roles the row route's comment mentions, which no claim holds and whose lookups the
	// listener does not answer, so their attempts name no session.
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
// the moments it marked as the number of lines kept by then, the answers to the durables, and the
// 10014 answers the wire carried to the held durables' lookups (notFound) and to the reads of
// their creates (createNotFound).
type eventLinesRun struct {
	mu             sync.Mutex
	replica        string
	routes         map[string]routeFact
	marks          map[string]int
	acks           []ackFact
	notFound       int
	createNotFound int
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

// TestDispatchWritesOneLineForEachAcknowledgementAndRoleRoute runs l-v-dispatch-lines: Dispatch's
// server, a test build of it (eventLinesCommand), on a NATS server and a Postgres database of the
// test's own, with a stand-in listener and a stand-in GitHub. It keeps every line Dispatch writes
// and makes it answer a message on each of its three service durables, hand one back and give one
// up at the head-write cap; its outbox works out twelve role routes, each staged by a subtest; and
// its held durables' first lookups on the fresh server get 10014. Then it checks the lines (check),
// runs the docs' query files over them, and shows that each control of the check fails the lines
// or the queries.
// Each route's subtest runs alone too (-run '<name>/<route>'), but for deleted, which deletes the
// row route's comment, and controls, which reads what every subtest caused.
func TestDispatchWritesOneLineForEachAcknowledgementAndRoleRoute(t *testing.T) {
	t.Parallel()
	rig := newEventLinesRig(t)

	t.Run("10014", rig.notFoundLines)
	t.Run("acknowledgements", rig.acknowledgements)
	t.Run("held", func(t *testing.T) { rig.plainRoute(t, "held", heldRole) })
	t.Run("unclaimed", func(t *testing.T) { rig.plainRoute(t, "unclaimed", unclaimedRole) })
	t.Run("unacknowledged", rig.unacknowledged)
	t.Run("unresponsive", rig.unresponsive)
	t.Run("echo", rig.echo)
	t.Run("invalid", func(t *testing.T) { rig.plainRoute(t, "invalid", invalidRole) })
	t.Run("dropped", rig.dropped)
	t.Run("blocked", rig.blocked)
	t.Run("row", rig.row)
	t.Run("deleted", rig.deleted)
	t.Run("twin", rig.twin)
	t.Run("released", rig.released)
	t.Run("lines", rig.checkLines)
	t.Run("queries", rig.queries)
	t.Run("controls", rig.controls)
	if t.Failed() {
		t.Logf("Dispatch's output:\n%s", rig.process.Output.String())
	}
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

func newEventLinesRig(t *testing.T) *eventLinesRig {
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
	// Watched from before Dispatch starts, so its held durables' first lookups are on the wire.
	watch := watchConsumerInfoAnswers(t, natsURL)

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
		NATSURL:       natsURL,
		SkipProvision: true,
		Binary:        cmdtest.BuildCommand(t, eventLinesCommand()),
		Env:           env,
	})
	rig.process.waitHealthy(t)
	for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable} {
		rig.process.waitForLog(t, time.Minute, `msg="dispatch delivery: NATS consumer bound"`, "name="+durable)
	}
	rig.run.notFound, rig.run.createNotFound = watch.notFound()
	rig.run.mark("10014", len(rig.keptLines(t)))

	rig.publisher = bustest.Client(t, natsURL)
	conn := bustest.Connect(t, natsURL)
	rig.roles = listenertest.OpenRoleRegistry(t, conn)
	rig.sessions = listenertest.OpenSessionRegistry(t, conn)
	rig.live = map[string]bool{}
	rig.heartbeat(t)
	rig.stageIssues(t)
	return rig
}

// refuseHeadWrites has the test's database refuse every write of the head row of pull request
// eventLinesRefusedHead, so the delivery intake hands its envelope back until the cap gives it up.
func (r *eventLinesRig) refuseHeadWrites(t *testing.T) {
	t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), `
		create function event_lines_refuse_head() returns trigger language plpgsql as $$
		begin
			raise exception 'the event lines test refuses the head row of pull request %', new.number;
		end
		$$;
		create trigger event_lines_refuse_head before insert or update on pull_request_heads
		for each row when (new.number = `+strconv.Itoa(eventLinesRefusedHead)+`) execute function event_lines_refuse_head();
	`); err != nil {
		t.Fatalf("have the database refuse the head row of pull request %d: %v", eventLinesRefusedHead, err)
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
		droppedRole, blockedRole, rowRole, twinRole, releasedRole} {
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
	for _, role := range []string{heldRole, unackedRole, echoRole, droppedRole, blockedRole, rowRole, twinRole, releasedRole} {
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
	if _, err := r.roles.SetRole(holder, "event-lines", role, false); err != nil {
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

// plainRoute is a route whose comment the outbox settles at once: a forward to a held role, a keep
// for a role no claim holds, the skip of a role name no claim can name.
func (r *eventLinesRig) plainRoute(t *testing.T, name, role string) {
	_, eventID := r.comment(t, r.issues[role], "For the "+name+" route.")
	fact := routeFact{name: name, role: role, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, eventID, "published", "published_at is not null")
	r.requireRoleSend(t, fact, "its event is published")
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

// unacknowledged is the route to a held role whose first forward the stream does not
// acknowledge (uncapture). Once the subscriber has the forward, the stream captures the subject
// again, and the outbox sends the event again after its back-off.
func (r *eventLinesRig) unacknowledged(t *testing.T) {
	forwards, restore := r.uncapture(t, unackedRole)
	_, eventID := r.comment(t, r.issues[unackedRole], "For the unacknowledged route.")
	fact := routeFact{name: "unacknowledged", role: unackedRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	testwait.Receive(t, "the first forward of the unacknowledged route", forwards)
	restore()
	r.awaitEvent(t, eventID, "published once the stream captures its holder's subject again, after a failed attempt",
		"published_at is not null and attempt_count >= 1")
	r.requireRoleSend(t, fact, "its event is published")
}

// unresponsive is the route to a role whose holder is unresponsive, which the outbox backs off
// with nothing sent; the holder then comes back, and the route's forward reaches it.
func (r *eventLinesRig) unresponsive(t *testing.T) {
	holder := holderOf(unresponsiveRole)
	conn := bustest.Connect(t, r.server.URL())
	past := listenertest.OpenSessionRegistry(t, conn, session.WithSessionClock(func() time.Time {
		return time.Now().Add(-session.LiveWindow - 5*time.Minute)
	}))
	if err := past.Put(holder, session.SessionEntry{MachineID: "event-lines", Title: holder, SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s as last seen past the live window: %v", holder, err)
	}
	if _, err := r.roles.SetRole(holder, "event-lines", unresponsiveRole, false); err != nil {
		t.Fatalf("claim %s for %s: %v", unresponsiveRole, holder, err)
	}
	_, eventID := r.comment(t, r.issues[unresponsiveRole], "For the unresponsive route.")
	fact := routeFact{name: "unresponsive", role: unresponsiveRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, eventID, "backed off for its holder", "published_at is null and attempt_count >= 1")
	r.requireRoleSend(t, fact, "its event is backed off for its holder")
	r.run.mark("unresponsive back", len(r.keptLines(t)))
	r.register(t, holder)
	r.awaitEvent(t, eventID, "published once its holder is back", "published_at is not null")
}

// echo is the route whose role's holder is the event's actor: the holder files the echo issue's
// child under the issue, whose child.added event notifies the issue's route.
func (r *eventLinesRig) echo(t *testing.T) {
	holder := holderOf(echoRole)
	parent := r.issues[echoRole]
	body := fmt.Sprintf(`{"parent":%q,"actor":{"kind":"session","id":%q}}`, parent, holder)
	if answer := r.process.send(t, http.MethodPatch, "/api/v1/issues/"+r.child, body, agentBearer()); answer.status != http.StatusOK {
		t.Fatalf("file %s under %s as %s: %s", r.child, parent, holder, answer)
	}
	var id int64
	if err := r.database.Pool.QueryRow(context.Background(), `
		select id from events where issue_key = $1 and type = 'child.added' order by id desc limit 1
	`, parent).Scan(&id); err != nil {
		t.Fatalf("read the child.added event of %s: %v", parent, err)
	}
	fact := routeFact{name: "echo", role: echoRole, eventID: strconv.FormatInt(id, 10), actor: holder}
	r.run.route(fact)
	r.awaitEvent(t, fact.eventID, "published", "published_at is not null")
	r.requireRoleSend(t, fact, "its event is published")
}

// dropped is the route the batch drops because the holder's own mention, which the listener takes
// at once, leaves the copy to that mention: the comment mentions the role, whose lookup names its
// holder, so the comment suppresses its route's copy for that session.
func (r *eventLinesRig) dropped(t *testing.T) {
	r.listener.names(droppedRole, holderOf(droppedRole))
	r.listener.takes(holderOf(droppedRole))
	_, eventID := r.comment(t, r.issues[droppedRole], "@role:"+droppedRole+" for the dropped route.", "role:"+droppedRole)
	fact := routeFact{name: "dropped", role: droppedRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, eventID, "published with its route left to the mention, the role's topic not reached",
		fmt.Sprintf("published_at is not null and not (%s = any(coalesce(published_destinations, '{}')))", quoteSQL(contracts.RoleTopicPrefix+droppedRole)))
	r.requireRoleSend(t, fact, "its event is published with its route dropped")
	r.run.mark("dropped published", len(r.keptLines(t)))
}

// blocked is the forward a mention of its holder holds while the mention is being sent: the
// listener holds the mention's send, so the batch reads the event again and again and leaves the
// forward waiting. Once the batch has read it three times, the attempt settles sent, and the next
// read publishes the forward.
func (r *eventLinesRig) blocked(t *testing.T) {
	holder := holderOf(blockedRole)
	commentID, eventID := r.comment(t, r.issues[blockedRole], "For the blocked route.", "session:"+holder)
	fact := routeFact{name: "blocked", role: blockedRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	seen := map[time.Time]struct{}{}
	testwait.Until(t, "the batch to read the blocked route's event three times, each leaving it blocked (the reads seen)", func() (int, bool) {
		var next *time.Time
		if err := r.database.Pool.QueryRow(context.Background(), `select next_attempt_at from events where id = $1::bigint`, eventID).Scan(&next); err != nil {
			t.Fatalf("read event %s: %v", eventID, err)
		}
		if next != nil {
			seen[*next] = struct{}{}
		}
		return len(seen), len(seen) >= 3
	})
	if r.published(t, eventID) {
		t.Fatalf("event %s was published while its holder's mention is still being sent", eventID)
	}
	r.run.mark("blocked", len(r.keptLines(t)))
	if _, err := r.database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'sent' where comment_id = $1
	`, commentID); err != nil {
		t.Fatalf("settle the blocked route's mention sent: %v", err)
	}
	r.awaitEvent(t, eventID, "published once its holder's mention is sent", "published_at is not null")
	r.requireRoleSend(t, fact, "its event is published")
}

// row is the forward that waits past unnamedForwardBound: the comment mentions two roles no claim
// holds and whose lookups the listener never answers, so their attempts name no session and no one
// key stands for them, and the forward waits for them. The attempts are aged past the bound, as
// agedUnnamedAttempts (internal/dispatch/outbox) ages them, with their claims written a claim
// lapse ahead: such a claim reads live to the outbox and to the delivery sweep, as that fixture's
// claim written just now does, and lies past the window the mention sender's own writes are scoped
// to (model.DeliveryClaimSinceSQL), so the sender, whose lookups end unanswered, leaves the
// attempts pending whenever its writes come. The batch then holds the forward as a
// comment_fallback_copies row; the attempts stay owed, so no fallback pass publishes the row.
func (r *eventLinesRig) row(t *testing.T) {
	commentID, eventID := r.comment(t, r.issues[rowRole], "For the row route.", "role:"+unnamedFirst, "role:"+unnamedSecond)
	r.rowComment = commentID
	fact := routeFact{name: "row", role: rowRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	if _, err := r.database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'pending', created_at = now() - interval '3 minutes', claimed_at = now() + $2::interval
		where comment_id = $1
	`, commentID, model.DeliveryClaimLapse); err != nil {
		t.Fatalf("age the row route's attempts past the bound with live claims: %v", err)
	}
	roleTopic := contracts.RoleTopicPrefix + rowRole
	testwait.Until(t, "the row route's forward held as a comment_fallback_copies row", func() (bool, bool) {
		var held bool
		if err := r.database.Pool.QueryRow(context.Background(), `
			select exists (select 1 from comment_fallback_copies where comment_id = $1 and destination = $2)
		`, commentID, roleTopic).Scan(&held); err != nil {
			t.Fatalf("read the row route's fallback rows: %v", err)
		}
		return held, held
	})
	r.requireRoleSend(t, fact, "the batch holds its forward as a row")
	r.run.mark("row held", len(r.keptLines(t)))
}

// deleted is the comment.deleted event of the row route's comment, which a person deletes once
// the row holds its forward: its own role route.
func (r *eventLinesRig) deleted(t *testing.T) {
	if r.rowComment == "" {
		t.Fatal("deleted deletes the row route's comment: run row first")
	}
	r.run.mark("row deleted", len(r.keptLines(t)))
	r.process.call(t, http.MethodDelete, "/api/v1/comments/"+r.rowComment, "", http.StatusOK)
	fact := routeFact{name: "deleted", role: rowRole, eventID: r.eventOf(t, "comment.deleted", r.rowComment), actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, fact.eventID, "published", "published_at is not null")
	r.requireRoleSend(t, fact, "its event is published")
}

// twin is the event with two copies: its role route goes to a holder the comment does not
// mention, which the outbox forwards, while its other copy, the copy of the issue's claimant, waits
// on the comment's mention of the claimant, whose send the listener holds.
func (r *eventLinesRig) twin(t *testing.T) {
	_, eventID := r.comment(t, r.issues[twinRole], "For the twin route.", "session:"+twinClaimant)
	fact := routeFact{name: "twin", role: twinRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, eventID, "its role route reached while the event waits on its claimant's mention",
		fmt.Sprintf("published_at is null and %s = any(published_destinations)", quoteSQL(contracts.RoleTopicPrefix+twinRole)))
	r.requireRoleSend(t, fact, "its route is forwarded while its event waits on a mention")
	if r.published(t, eventID) {
		t.Fatalf("event %s was published while its claimant's copy waits on the claimant's mention", eventID)
	}
	r.run.mark("twin waiting", len(r.keptLines(t)))
}

// released is the route a re-read leaves released: the route's first forward goes unanswered
// (uncapture), and once the subscriber has it, and the stream captures the subject again, the
// server closes Dispatch's own connection, the one the outbox publishes on, while the forward
// waits for its acknowledgement. The forward was lost with its connection (bus.ErrUnavailable),
// so the batch releases the event with no attempt counted (scanBatch). The client reconnects at
// once to the server, which runs on, and the reconnect's wake sends the forward again, which
// reaches the holder. Every other connection, the pings of each among them, carries on meanwhile.
func (r *eventLinesRig) released(t *testing.T) {
	forwards, restore := r.uncapture(t, releasedRole)
	_, eventID := r.comment(t, r.issues[releasedRole], "For the released route.")
	fact := routeFact{name: "released", role: releasedRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	testwait.Receive(t, "the first forward of the released route", forwards)
	restore()
	if closed := r.server.DisconnectClient(t, "dispatch"); closed != 1 {
		t.Fatalf("closed %d connections named dispatch, want Dispatch's one", closed)
	}
	r.process.waitForLog(t, time.Minute, `msg="dispatch outbox: event released"`, "event_id="+eventID)
	r.awaitEvent(t, eventID, "published once its client reconnected, with no attempt counted", "published_at is not null and attempt_count = 0")
	r.requireRoleSend(t, fact, "its event is published")
}

// quoteSQL is s as an SQL string literal.
func quoteSQL(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// acknowledgements makes Dispatch acknowledge a message on each of its three service durables,
// hand one back and give it up at the head-write cap. The job message is acknowledged on the
// delivery durable too, whose filters take GitHub's job subjects (githubIntakeSubjects in
// internal/dispatch/delivery).
func (r *eventLinesRig) acknowledgements(t *testing.T) {
	ctx := testwait.Context(t)
	publish := func(topic, payload string) uint64 {
		t.Helper()
		id := fmt.Sprintf("event-lines-%s-%d", strings.ReplaceAll(topic, ".", "-"), time.Now().UnixNano())
		stored, err := r.publisher.PublishAckWithin(ctx, contracts.Envelope{
			EventID: id, Source: "github", SourceEventID: id, Topic: topic, Payload: payload,
			TraceID: id, IssuedAt: time.Now().Unix(),
		})
		if err != nil {
			t.Fatalf("publish on %s: %v", topic, err)
		}
		return stored.Sequence
	}
	encode := func(fields map[string]string) string {
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatalf("encode %v: %v", fields, err)
		}
		return string(encoded)
	}
	workflow := publish(contracts.GithubWorkflowSubject("acme", "widgets", "lint.yml", "in_progress"), encode(map[string]string{
		"kind": "workflow", "action": "in_progress", "repo": "acme/widgets", "path": ".github/workflows/lint.yml", "run_id": "9300",
	}))
	refused := publish(contracts.GithubResourceSubject("acme", "widgets", "pr", strconv.Itoa(eventLinesRefusedHead)), encode(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": strconv.Itoa(eventLinesRefusedHead), "author": "octocat", "base_ref": "integration/x",
		"head_sha":         "7777777777777777777777777777777777777777",
		"merge_commit_sha": "8888888888888888888888888888888888888888",
	}))
	job := publish("notifications.github.acme.elsewhere.job.9302.completed", encode(map[string]string{
		"kind": "job", "repo": "acme/elsewhere", "run_id": "9302",
	}))
	state := publish(contracts.LegionStateSubject(strings.ToLower(r.project)), "not a state message")
	r.run.answered(
		ackFact{bus.DispatchDeliveryDurable, workflow, "github", "ack", 1},
		ackFact{bus.DispatchDeliveryDurable, refused, "github", "nak", 1},
		ackFact{bus.DispatchDeliveryDurable, refused, "github", "give_up", eventLinesHeadWriteCap},
		ackFact{bus.DispatchDeliveryDurable, job, "github", "ack", 1},
		ackFact{bus.DispatchJobDurable, job, "github", "ack", 1},
		ackFact{bus.DispatchLegionStateDurable, state, "legion", "ack", 1},
	)
	for durable, last := range map[string]uint64{
		bus.DispatchDeliveryDurable: max(workflow, refused, job), bus.DispatchJobDurable: job, bus.DispatchLegionStateDurable: state,
	} {
		testwait.Until(t, durable+" to acknowledge through stream sequence "+strconv.FormatUint(last, 10)+" (its state)", func() (string, bool) {
			info, err := r.publisher.JS().ConsumerInfo(bus.Stream, durable)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("%+v", info), info.AckFloor.Stream >= last && info.NumAckPending == 0
		})
	}
	var failures []string
	if !testwait.Holds(eventLinesCopyBound, testwait.Poll, func() bool {
		r.run.mu.Lock()
		defer r.run.mu.Unlock()
		failures = r.run.checkAnswers(r.keptLines(t))
		return len(failures) == 0
	}) {
		t.Fatalf("once every message was answered:\n%s", strings.Join(failures, "\n"))
	}
}

// countAnswers is how many lines of lines are fact's: its durable, stream sequence and outcome.
func countAnswers(lines []keptLine, fact ackFact) int {
	n := 0
	for _, line := range lines {
		f := line.fields
		if f["event"] == "envoy.durable_ack" && f["durable"] == fact.durable && f["stream_seq"] == float64(fact.seq) && f["outcome"] == fact.outcome {
			n++
		}
	}
	return n
}

// notFoundLines checks the 10014 answers of the held durables' first lookups, on the server the
// test started for Dispatch: one line for each, naming the request's family, the code and its
// caller.
func (r *eventLinesRig) notFoundLines(t *testing.T) {
	if want := heldLookups * 3; r.run.notFound != want {
		t.Fatalf("%d of the held durables' first lookups got 10014 on a fresh server, want each of the three durables' %d: lookupDurable's and readDurable's",
			r.run.notFound, heldLookups)
	}
	if r.run.createNotFound != 3 {
		t.Fatalf("%d of the held durables' creates read 10014 on a fresh server, want each of the three durables' one", r.run.createNotFound)
	}
	if failures := r.run.checkNotFound(r.keptLines(t)); len(failures) > 0 {
		t.Fatal(strings.Join(failures, "\n"))
	}
}

// checkLines checks every line the run kept (check).
func (r *eventLinesRig) checkLines(t *testing.T) {
	lines := r.awaitMarkAfterTheLast(t)
	if failures := r.run.check(lines); len(failures) > 0 {
		t.Fatal(strings.Join(failures, "\n"))
	}
}

// awaitMarkAfterTheLast waits for a mark that names the number of every line before it, which a
// line after the run's last writes within eventLinesMarkEvery, and answers the lines kept then.
func (r *eventLinesRig) awaitMarkAfterTheLast(t *testing.T) []keptLine {
	t.Helper()
	var last float64
	for _, line := range r.keptLines(t) {
		if line.fields["event"] != "envoy.mark" {
			last = max(last, number(line.fields["line"]))
		}
	}
	return testwait.Until(t, "a mark naming the last line of the run", func() ([]keptLine, bool) {
		lines := r.keptLines(t)
		return lines, slices.ContainsFunc(lines, func(line keptLine) bool {
			return line.fields["event"] == "envoy.mark" && number(line.fields["last_line"]) >= last
		})
	})
}

func number(value any) float64 {
	n, _ := value.(float64)
	return n
}

// check is every failure of lines against what the run caused: the stamp, each answer to a
// durable, each route's role-send line, the moments the check names, and the 10014 lines.
func (r *eventLinesRun) check(lines []keptLine) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	failures := r.checkStamp(lines)
	failures = append(failures, r.checkAnswers(lines)...)
	failures = append(failures, r.checkRoutes(lines)...)
	failures = append(failures, r.checkNotFoundLocked(lines)...)
	return failures
}

// checkStamp: one lifetime of Dispatch's, its replica the host's name, a line sequence with no
// gap from 1, and a mark that names the last line before it.
func (r *eventLinesRun) checkStamp(lines []keptLine) []string {
	var failures []string
	if len(lines) == 0 {
		return []string{"Dispatch wrote no line"}
	}
	lifetime := lines[0].fields["lifetime_id"]
	var numbers []int
	var last float64
	for _, line := range lines {
		f := line.fields
		if f["program"] != "dispatch" || f["replica"] != r.replica || f["lifetime_id"] != lifetime || f["severity"] != "INFO" || f["message"] != f["event"] {
			failures = append(failures, "a line without Dispatch's stamp of one lifetime and replica "+r.replica+": "+line.raw)
		}
		numbers = append(numbers, int(number(f["line"])))
		if f["event"] != "envoy.mark" {
			last = max(last, number(f["line"]))
		}
	}
	slices.Sort(numbers)
	for i, n := range numbers {
		if n != i+1 {
			failures = append(failures, fmt.Sprintf("the line sequence has a gap or a repeat: %d lines numbered %v", len(numbers), numbers))
			break
		}
	}
	if !slices.ContainsFunc(lines, func(line keptLine) bool {
		return line.fields["event"] == "envoy.mark" && number(line.fields["last_line"]) >= last
	}) {
		failures = append(failures, fmt.Sprintf("no mark names the last line, %v", last))
	}
	return failures
}

// checkAnswers: each answer the test caused has exactly one line, with its durable, stream
// sequence, subject family, outcome and delivery count, and the message given up has no ack line.
func (r *eventLinesRun) checkAnswers(lines []keptLine) []string {
	var failures []string
	for _, fact := range r.acks {
		var matching []string
		for _, line := range lines {
			f := line.fields
			if f["event"] == "envoy.durable_ack" && f["durable"] == fact.durable && f["stream_seq"] == float64(fact.seq) && f["outcome"] == fact.outcome {
				matching = append(matching, line.raw)
				if f["subject_family"] != fact.family || f["delivery_count"] != float64(fact.count) {
					failures = append(failures, fmt.Sprintf("the %s line of %s's message at %d is not of family %s and delivery %d: %s",
						fact.outcome, fact.durable, fact.seq, fact.family, fact.count, line.raw))
				}
			}
		}
		if len(matching) != 1 {
			failures = append(failures, fmt.Sprintf("%s's message at %d has %d %s lines, want one: %q", fact.durable, fact.seq, len(matching), fact.outcome, matching))
		}
		if fact.outcome == "give_up" {
			if acks := countAnswers(lines, ackFact{durable: fact.durable, seq: fact.seq, outcome: "ack"}); acks != 0 {
				failures = append(failures, fmt.Sprintf("%s's message at %d, given up, has %d ack lines beside its give_up line", fact.durable, fact.seq, acks))
			}
		}
	}
	return failures
}

// checkRoutes: each route has its pair in a role-send line of the outbox with the role, class
// dispatch, Dispatch its caller and the event's actor; the lines fall where the check says; and
// the day's count of pairs is the routes'.
func (r *eventLinesRun) checkRoutes(lines []keptLine) []string {
	var failures []string
	for _, name := range slices.Sorted(maps.Keys(r.routes)) {
		fact := r.routes[name]
		first := firstRoleSend(lines, fact)
		if first < 0 {
			failures = append(failures, fmt.Sprintf("the %s route (event %s, role %s) has no role-send line", name, fact.eventID, fact.role))
			continue
		}
		for _, line := range lines {
			if !roleSendOf(line, fact) {
				continue
			}
			f := line.fields
			if f["role"] != fact.role || f["caller_class"] != "dispatch" || f["caller"] != "dispatch" || f["actor"] != fact.actor {
				failures = append(failures, fmt.Sprintf("the %s route's line does not name the role %s, class and caller dispatch and the actor %s: %s", name, fact.role, fact.actor, line.raw))
			}
		}
		before := func(mark string) (int, bool) {
			at, ok := r.marks[mark]
			return at, ok
		}
		switch name {
		case "unresponsive":
			if at, ok := before("unresponsive back"); ok && first >= at {
				failures = append(failures, "the unresponsive route has no line before its holder came back")
			}
		case "dropped":
			if at, ok := before("dropped published"); ok && first >= at {
				failures = append(failures, "the dropped route has no line by the time the batch dropped it and published its event")
			}
		case "blocked":
			if at, ok := before("blocked"); ok && first < at {
				failures = append(failures, "the blocked route has a line while it is still blocked")
			}
		case "row":
			if at, ok := before("row held"); ok && first >= at {
				failures = append(failures, "the row route has no line by the time the batch held it as a row")
			}
			if at, ok := before("row deleted"); ok && first >= at {
				failures = append(failures, "the row route has no line before its comment was deleted")
			}
		case "twin":
			if at, ok := before("twin waiting"); ok && first >= at {
				failures = append(failures, "the twin route has no line at its forward, while its event waits on a mention")
			}
		case "released":
			// Two passes settle the route: the one that released its event and the one that sent
			// it again, so a line of the first is a second line.
			if n := countRoleSends(lines, fact); n != 1 {
				failures = append(failures, fmt.Sprintf("the released route has %d lines, want the one of the pass that sent it again, none for the re-read that left it released", n))
			}
		}
	}
	pairs := map[[2]any]struct{}{}
	for _, line := range lines {
		if f := line.fields; f["event"] == "envoy.role_send" && f["path"] == "outbox" {
			pairs[[2]any{f["event_id"], f["role_route"]}] = struct{}{}
		}
	}
	if len(pairs) != len(r.routes) {
		failures = append(failures, fmt.Sprintf("the outbox's role-send lines name %d pairs of event id and role route, want the %d routes'", len(pairs), len(r.routes)))
	}
	return failures
}

// checkNotFound is checkNotFoundLocked under the run's lock.
func (r *eventLinesRun) checkNotFound(lines []keptLine) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkNotFoundLocked(lines)
}

// checkNotFoundLocked: the lines kept by the moment the held durables were bound hold one 10014
// line of CONSUMER.INFO from heldDurable.consumerInfo for each 10014 answer the wire carried to
// their lookups, one from refusalReads.AddConsumer for each the wire carried to the read their
// create makes before it creates the durable, and no other 10014 line.
func (r *eventLinesRun) checkNotFoundLocked(lines []keptLine) []string {
	at, ok := r.marks["10014"]
	if !ok {
		return nil
	}
	lookups, creates := 0, 0
	var failures []string
	for _, line := range lines[:min(at, len(lines))] {
		f := line.fields
		if f["event"] != "envoy.jetstream_api_error" || f["code"] != float64(10014) {
			continue
		}
		switch {
		case f["family"] == "CONSUMER.INFO" && f["caller"] == "heldDurable.consumerInfo":
			lookups++
		case f["family"] == "CONSUMER.INFO" && f["caller"] == "refusalReads.AddConsumer":
			creates++
		default:
			failures = append(failures, "a 10014 line of neither a held durable's lookup nor its create's read: "+line.raw)
		}
	}
	if lookups != r.notFound {
		failures = append(failures, fmt.Sprintf("%d lines of CONSUMER.INFO 10014 from heldDurable.consumerInfo, want one for each of the %d 10014 answers the held durables' lookups got", lookups, r.notFound))
	}
	if creates != r.createNotFound {
		failures = append(failures, fmt.Sprintf("%d lines of CONSUMER.INFO 10014 from refusalReads.AddConsumer, want one for each of the %d 10014 answers the held durables' creates read", creates, r.createNotFound))
	}
	return failures
}

// queries runs the docs' query files for R9's acknowledgements and for role sends over the kept
// lines, fed as the copy writes them (linequery), over a window that holds the run.
func (r *eventLinesRig) queries(t *testing.T) {
	in := r.queryInput(t)
	r.run.mu.Lock()
	defer r.run.mu.Unlock()
	if failures := r.run.checkQueries(t, in, linequery.Query(t, "durable_acks.sql"), linequery.Query(t, "role_sends.sql")); len(failures) > 0 {
		t.Fatal(strings.Join(failures, "\n"))
	}
}

func (r *eventLinesRig) queryInput(t *testing.T) linequery.Input {
	t.Helper()
	in := linequery.Input{WindowStart: r.started.Add(-time.Minute), WindowEnd: time.Now().Add(time.Minute)}
	for _, line := range r.keptLines(t) {
		in.Entries = append(in.Entries, linequery.Entry{Line: line.raw})
	}
	return in
}

// checkQueries runs acks and sends, the text of the acknowledgement and role-send query files, over
// in: the acknowledgement query counts each acknowledged message once for each durable and stream
// sequence, its give-up not among them, and the role-send query counts each route once.
func (r *eventLinesRun) checkQueries(t *testing.T, in linequery.Input, acks, sends string) []string {
	t.Helper()
	var failures []string
	want := map[string]int{}
	for _, fact := range r.acks {
		if fact.outcome == "ack" {
			want[fmt.Sprintf(`{"durable":%q,"subject_family":%q`, fact.durable, fact.family)]++
		}
	}
	var wantAcks []string
	for _, prefix := range slices.Sorted(maps.Keys(want)) {
		wantAcks = append(wantAcks, fmt.Sprintf(`%s,"acks":%d}`, prefix, want[prefix]))
	}
	gotAcks, err := linequery.Rows(t, acks, in)
	if err != nil {
		return []string{"durable_acks.sql: " + err.Error()}
	}
	if !slices.Equal(gotAcks, wantAcks) {
		failures = append(failures, fmt.Sprintf("durable_acks.sql answers %q, want %q", gotAcks, wantAcks))
	}
	byRole := map[string]int{}
	for _, fact := range r.routes {
		byRole[fact.role]++
	}
	var wantSends []string
	for _, role := range slices.Sorted(maps.Keys(byRole)) {
		wantSends = append(wantSends, fmt.Sprintf(`{"path":"outbox","role":%q,"caller_class":"dispatch","caller":"dispatch","sends":%d}`, role, byRole[role]))
	}
	gotSends, err := linequery.Rows(t, sends, in)
	if err != nil {
		return append(failures, "role_sends.sql: "+err.Error())
	}
	if !slices.Equal(gotSends, wantSends) {
		failures = append(failures, fmt.Sprintf("role_sends.sql answers %q, want %q", gotSends, wantSends))
	}
	return failures
}

// controls shows that the check fails each copy of the code the check's controls name, as the
// lines that copy would have written, and each copy of the query files they name.
func (r *eventLinesRig) controls(t *testing.T) {
	lines := r.keptLines(t)
	r.run.mu.Lock()
	routes := maps.Clone(r.run.routes)
	r.run.mu.Unlock()
	for _, name := range []string{"held", "unclaimed", "unacknowledged", "unresponsive", "echo", "invalid", "dropped", "blocked", "row", "deleted", "twin", "released"} {
		if _, ok := routes[name]; !ok {
			t.Fatalf("the controls read every route, and the %s route was not staged: run the whole test", name)
		}
	}
	if len(r.run.acks) == 0 {
		t.Fatal("the controls read the answers to the durables, which were not staged: run the whole test")
	}
	if failures := r.run.check(lines); len(failures) > 0 {
		t.Fatalf("each control copies the run's lines, which the check must pass first:\n%s", strings.Join(failures, "\n"))
	}
	isRoute := func(line keptLine, names ...string) bool {
		for _, name := range names {
			if roleSendOf(line, routes[name]) {
				return true
			}
		}
		return false
	}
	giveUp := func(line keptLine) bool {
		return line.fields["event"] == "envoy.durable_ack" && line.fields["outcome"] == "give_up"
	}
	without := func(drop func(int, keptLine) bool) []keptLine {
		var kept []keptLine
		for i, line := range lines {
			if !drop(i, line) {
				kept = append(kept, line)
			}
		}
		return kept
	}
	withAt := func(at int, extra keptLine) []keptLine {
		return slices.Insert(slices.Clone(lines), min(at, len(lines)), extra)
	}
	relabel := func(line keptLine, change map[string]any) keptLine {
		fields := maps.Clone(line.fields)
		maps.Copy(fields, change)
		raw, _ := json.Marshal(fields)
		return keptLine{raw: string(raw), fields: fields}
	}
	firstOf := func(name string) keptLine {
		return lines[firstRoleSend(lines, routes[name])]
	}
	r.run.mu.Lock()
	marks := maps.Clone(r.run.marks)
	r.run.mu.Unlock()
	codeControls := []struct {
		name  string
		lines []keptLine
	}{
		{"no line for the give-up", without(func(_ int, line keptLine) bool { return giveUp(line) })},
		{"an acknowledgement line beside the give_up line", func() []keptLine {
			at := slices.IndexFunc(lines, giveUp)
			return withAt(at+1, relabel(lines[at], map[string]any{"outcome": "ack"}))
		}()},
		{"the role-send line only for a forward to a held role", without(func(_ int, line keptLine) bool {
			return isRoute(line, "unclaimed", "echo", "invalid", "dropped")
		})},
		{"the line at each re-read of a blocked forward", withAt(marks["blocked"], firstOf("blocked"))},
		{"no line where the batch first holds a route as a row", without(func(i int, line keptLine) bool {
			return isRoute(line, "row") && i < marks["row deleted"]
		})},
		{"no line where the batch drops a route for its holder's own mention", without(func(_ int, line keptLine) bool {
			return isRoute(line, "dropped")
		})},
		{"the line on the outcome of the route's event", without(func(i int, line keptLine) bool {
			return isRoute(line, "twin") && i < marks["twin waiting"]
		})},
		{"the line only at a route's first forward or keep", without(func(i int, line keptLine) bool {
			return isRoute(line, "echo", "invalid", "dropped") || (isRoute(line, "unresponsive") && i < marks["unresponsive back"])
		})},
	}
	for _, control := range codeControls {
		t.Run(control.name, func(t *testing.T) {
			if failures := r.run.check(control.lines); len(failures) == 0 {
				t.Errorf("the check passes the lines of a copy that writes %s", control.name)
			}
		})
	}
	in := r.queryInput(t)
	acks, sends := linequery.Query(t, "durable_acks.sql"), linequery.Query(t, "role_sends.sql")
	queryControls := []struct {
		name, acks, sends string
	}{
		{"the give_up lines counted as acknowledgements",
			strings.Replace(acks, "payload->>'outcome' = 'ack'", "payload->>'outcome' IN ('ack', 'give_up')", 1), sends},
		{"every outbox line counted", acks,
			strings.Replace(sends, "WHEN 'outbox' THEN ['outbox', payload->>'event_id', payload->>'role_route']",
				"WHEN 'outbox' THEN ['line', payload->>'lifetime_id', payload->>'line']", 1)},
	}
	for _, control := range queryControls {
		t.Run(control.name, func(t *testing.T) {
			if control.acks == acks && control.sends == sends {
				t.Fatal("the control's edit changed nothing of the query files")
			}
			r.run.mu.Lock()
			defer r.run.mu.Unlock()
			if failures := r.run.checkQueries(t, in, control.acks, control.sends); len(failures) == 0 {
				t.Errorf("the queries' answers pass a copy of the query files with %s", control.name)
			}
		})
	}
}

// eventLinesListener is a stand-in Envoy listener for the comment mentions of the role routes:
// every session it is asked about is live and takes a steer; a role it names the holder of answers
// that holder, the row route's two unnamed roles are held until the lookup's request ends, and
// every other role is one no claim names; a send to a session it takes is answered at once, and
// every other send it holds until its request ends, which leaves the mention's attempt pending
// under its sender's claim.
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
		case r.Method == http.MethodGet && roleLookup && (role == unnamedFirst || role == unnamedSecond):
			<-r.Context().Done()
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
				<-r.Context().Done()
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

// consumerInfoAnswers is what a test's connection saw of the CONSUMER.INFO requests of the held
// durables and their answers: the reply subject of each request, in the order the requests of each
// durable came, and each answer that carries 10014, by its subject.
type consumerInfoAnswers struct {
	mu       sync.Mutex
	requests map[string][]string
	answers  map[string]int
}

// heldLookups is how many CONSUMER.INFO requests a held durable's first attempt makes on a fresh
// server before its create, each answered 10014: lookupDurable's and readDurable's, both through
// heldDurable.consumerInfo. The create then reads the durable once more through the bus
// (bus.refusalReads.AddConsumer), which answers 10014 too and has its line there.
const heldLookups = 2

// watchConsumerInfoAnswers watches, on the server at url, every CONSUMER.INFO request of the three
// held durables of Dispatch's and every answer that carries the error code 10014.
func watchConsumerInfoAnswers(t *testing.T, url string) *consumerInfoAnswers {
	t.Helper()
	watch := &consumerInfoAnswers{requests: map[string][]string{}, answers: map[string]int{}}
	conn := testnats.Connect(t, url)
	held := map[string]bool{bus.DispatchDeliveryDurable: true, bus.DispatchJobDurable: true, bus.DispatchLegionStateDurable: true}
	if _, err := conn.Subscribe("$JS.API.CONSUMER.INFO."+bus.Stream+".*", func(msg *natsgo.Msg) {
		durable := msg.Subject[strings.LastIndex(msg.Subject, ".")+1:]
		if held[durable] && msg.Reply != "" {
			watch.mu.Lock()
			watch.requests[durable] = append(watch.requests[durable], msg.Reply)
			watch.mu.Unlock()
		}
	}); err != nil {
		t.Fatalf("watch the CONSUMER.INFO requests: %v", err)
	}
	if _, err := conn.Subscribe(">", func(msg *natsgo.Msg) {
		if bytes.Contains(msg.Data, []byte(`"err_code":10014`)) {
			watch.mu.Lock()
			watch.answers[msg.Subject]++
			watch.mu.Unlock()
		}
	}); err != nil {
		t.Fatalf("watch the answers: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the watch's subscriptions: %v", err)
	}
	return watch
}

// notFound is how many of the first heldLookups CONSUMER.INFO requests of each held durable got
// an answer carrying 10014, and how many of the request after them, its create's read, did.
func (w *consumerInfoAnswers) notFound() (lookups, creates int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, replies := range w.requests {
		for i, reply := range replies[:min(heldLookups+1, len(replies))] {
			if i < heldLookups {
				lookups += w.answers[reply]
			} else {
				creates += w.answers[reply]
			}
		}
	}
	return lookups, creates
}
