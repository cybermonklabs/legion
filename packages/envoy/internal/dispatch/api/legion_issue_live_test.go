package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The live view of one issue's Legion state (dispatch://INFRA-4869's R2, a-c-live): a page that
// subscribes the legion_issue kind is answered GET /api/v1/issues/{key}/legion's body, and then a
// delta for each store that moves it, at the hub of the process that stored it and at a second
// process's hub on the same database. The frames are read as the hub sends them to a socket
// (fakeLiveConn), each through the shared wait, and every body a page holds after a delta is the
// GET body of that moment (requireLandsOnGET). The product promises each delta within 5 seconds of
// its store; that service level is read on the machine's clock, which is a loaded machine's load
// as much as the hub's work, so only the rows' twin in the timing lane holds it
// (TestAnIssuesLegionLiveViewOnTheClock), and every run logs the reading. A view of an issue of a
// project that names no daemon is never refused: its body says so (configured false) and still
// moves with the issue's runs and with the setting.

// legionIssueSubscription is a subscribe frame's view of one issue's Legion state.
func legionIssueSubscription(key string) DeliveryLiveView {
	return DeliveryLiveView{Kind: issueLegionKind, Issue: issueMember(key)}
}

// legionIssueSub is the sub every page of these tests holds its issue's view under.
const legionIssueSub = "i"

// legionIssueDeltaDue is how soon after a store the live view promises the delta of it (R2).
const legionIssueDeltaDue = 5 * time.Second

// listenerConnected is the note a hub makes once its listener holds its LISTEN.
func listenerConnected(note deliveryHubNote) bool { return note.what == "connected" }

// notified matches the note a hub makes once it has routed the notification on channel with
// payload, every mark it makes for it made (onNotify).
func notified(channel, payload string) func(deliveryHubNote) bool {
	return func(note deliveryHubNote) bool {
		return note.what == "notified" && note.channel == channel && note.payload == payload
	}
}

// legionIssuePage is one page's view of an issue at one hub: the hub it subscribed at (named A or
// B in failures), the socket it reads, the key the hub holds its view under, which the hub's notes
// name (deliveryHubNote.view), the body it holds, and the lane its deltas' send times are read in
// (next).
type legionIssuePage struct {
	hub  string
	rig  *hubRig
	conn *fakeLiveConn
	key  string
	view string
	held json.RawMessage
	lane benchtime.Lane
}

// openLegionIssuePage subscribes a page to key's view at rig, and requires its snapshot to be
// GET /api/v1/issues/{key}/legion's body (L-1, L-15) and to name key alone (L-14). Read the retained
// view key from the subscription so unread matches the notes of exactly the view the hub holds.
// lane is the lane next reads the page's deltas' send times in.
func openLegionIssuePage(t *testing.T, hub string, rig *hubRig, key string, lane benchtime.Lane) *legionIssuePage {
	t.Helper()
	page := &legionIssuePage{hub: hub, rig: rig, conn: newFakeLiveConn(), key: key, lane: lane}
	if !rig.hub.Subscribe(page.conn, subscribeFrame(legionIssueSub, legionIssueSubscription(key))) {
		t.Fatalf("the legion issue subscription of %s was refused", key)
	}
	rig.hub.mu.Lock()
	if generation := rig.hub.generation; generation != nil {
		if sub := generation.conns[page.conn][legionIssueSub]; sub != nil {
			page.view = sub.view.spec.key
		}
	}
	rig.hub.mu.Unlock()
	if page.view == "" {
		t.Fatalf("no retained view for the legion issue subscription of %s", key)
	}
	snapshot := page.conn.snapshot(t, legionIssueSub)
	requireLegionNames(t, key, decodeLegionIssue(t, snapshot.Body))
	requireSameBody(t, "hub "+hub+"'s snapshot of "+key, snapshot.Body,
		getBody(t, rig.handler, "/api/v1/issues/"+key+"/legion"))
	page.held = snapshot.Body
	return page
}

// answer is the body the page holds, decoded.
func (p *legionIssuePage) answer(t *testing.T) wireLegionIssue {
	t.Helper()
	return decodeLegionIssue(t, p.held)
}

// what names the page in a failure: its issue and its hub.
func (p *legionIssuePage) what() string { return p.key + " at hub " + p.hub }

// next reads the page's next frame, which must be a delta; requires it to set exactly the members
// set names and nothing of another issue (L-14), and the body it leaves to be the GET body of the
// moment; and answers that body. The read is the shared wait's (fakeLiveConn.deltaSent), whose one
// bound is the test binary's deadline, so a delta that never comes fails by name. stored is the
// moment the delta's store returned: the hub's send is read against it, on the moment the hub sent
// the frame rather than when the test reads it, since every row gives all its pages one store and
// reads them in turn, so page B's frame is read only after page A's checks, however long those
// take. The page's lane decides what the reading is held to: on the clock (benchtime.OnTheClock)
// a delta sent more than the 5 seconds after its store that the live view promises (R2) fails
// here; in the lane every run makes (benchtime.EveryRun) the reading is logged and held to no
// figure.
func (p *legionIssuePage) next(t *testing.T, stored time.Time, set ...string) wireLegionIssue {
	t.Helper()
	delta, sent := p.conn.deltaSent(t, legionIssueSub)
	took := sent.Sub(stored)
	t.Logf("hub %s sent %s's delta %v after its store", p.hub, p.key, took.Round(time.Millisecond))
	if late := took - legionIssueDeltaDue; p.lane == benchtime.OnTheClock && late > 0 {
		t.Fatalf("hub %s sent %s's delta %v past the %v after its store that the live view promises", p.hub, p.key, late.Round(time.Millisecond), legionIssueDeltaDue)
	}
	raw, err := json.Marshal(delta)
	if err != nil {
		t.Fatalf("encode %s's delta: %v", p.what(), err)
	}
	if len(delta.Items) != 0 || len(delta.Maps) != 0 || len(delta.Counts) != 0 ||
		len(delta.Revs.Items) != 0 || len(delta.Revs.Maps) != 0 || len(delta.Revs.Counts) != 0 {
		t.Fatalf("L-14: %s's delta carries a list, a map or a count, which the issue's body has none of: %s", p.what(), raw)
	}
	for _, members := range [][]string{slices.Collect(maps.Keys(delta.Set)), slices.Collect(maps.Keys(delta.Revs.Fields))} {
		for _, member := range members {
			if !slices.Contains(wireLegionIssueMembers, member) {
				t.Fatalf("L-14: %s's delta names %q, which is no member of the issue's body: %s", p.what(), member, raw)
			}
		}
	}
	if got, want := slices.Sorted(maps.Keys(delta.Set)), slices.Sorted(slices.Values(set)); !slices.Equal(got, want) {
		t.Fatalf("%s's delta sets %v, want %v: %s", p.what(), got, want, raw)
	}
	p.held = requireLandsOnGET(t, p.rig.handler, issueLegionKind, p.held, delta, "")
	answer := p.answer(t)
	requireLegionNames(t, p.key, answer)
	return answer
}

// step reads the page's delta of one store, which returned at stored, which sets exactly set,
// and requires the body it leaves to hold body; it answers that body.
func (p *legionIssuePage) step(t *testing.T, stored time.Time, body legionIssueBody, set ...string) wireLegionIssue {
	t.Helper()
	answer := p.next(t, stored, set...)
	requireLegionBody(t, p.what(), answer, body)
	return answer
}

// runsRise reads the page's delta of a run's write, which returned at stored, which sets the
// runs' revision alone, and requires the revision to rise and the rest of the body to hold body.
func (p *legionIssuePage) runsRise(t *testing.T, stored time.Time, body legionIssueBody, what string) {
	t.Helper()
	before := p.answer(t).RunsRevision
	if after := p.step(t, stored, body, "runs_revision").RunsRevision; after <= before {
		t.Fatalf("%s: %s's runs revision went from %d to %d, want it to rise", what, p.what(), before, after)
	}
}

// mark settles the page's hub, so nothing a store before it left owed is still to run, and
// answers how many notes the hub has made, which unread counts from.
func (p *legionIssuePage) mark(t *testing.T) int {
	t.Helper()
	settleLegionHub(t, p.rig)
	return p.rig.mark()
}

// settleLegionHub runs every recompute owed so far. On a clock standing still it follows dirty
// Legion views through their scheduled due moments, including late marks and failed-read retries
// (passLegionDue). On the timing lane's wall clock those recomputes run by themselves.
func settleLegionHub(t *testing.T, rig *hubRig) {
	t.Helper()
	if rig.clock.standsStill() {
		passLegionDue(t, rig)
		return
	}
	rig.settle(t)
}

// legionLiveHubClock is the hub clock of the live rows in lane. In the lane every run makes it
// stands still at noon UTC, and a row moves it through each quiet window once the hub has routed
// the store's notification (passLegionQuietWindow). On the clock it runs with the wall clock from
// noon and nothing moves it, so the twin reads each delta's send time on the path production
// takes, quiet window and all.
func legionLiveHubClock(lane benchtime.Lane) *fakeHubClock {
	if lane == benchtime.OnTheClock {
		return newNoonHubClock()
	}
	return newStillHubClock()
}

// unread requires that row's store, made after start, the page's mark, left the page's hub owing
// its view nothing. The hub routes the store's notification, on channel with payload, on its
// listener's goroutine, and marks every view that notification moves before it notes it routed
// it (a "notified" note, onNotify), so the row waits for that note and then reads the hub's own
// state: a hub that took the notification for the view has by then marked it dirty or begun the
// recompute the mark made due, and a recompute begun since start, ended or not, left a "recompute
// begin" note. A store that moves nothing the view shows sends the page nothing even where the hub
// marks the view for it, since the recompute finds no change; so the page's silence alone could
// not tell a hub that filtered the store's notification from one that did not, and the hub's state
// and its notes can. Once the hub owes the view nothing, unread also reads the page's connection,
// which must be empty then (fakeLiveConn.empty): the hub queues every frame it sends before it owes
// nothing, so a frame there is one the store should not have sent.
func (p *legionIssuePage) unread(t *testing.T, start int, row, channel, payload string) {
	t.Helper()
	p.rig.waitFor(t, start, fmt.Sprintf("%s: hub %s to route the notification on %s of %q", row, p.hub, channel, payload), notified(channel, payload))
	if owed := p.rig.owesView(p.view); owed != "" {
		t.Fatalf("%s: once hub %s routed the notification on %s of %q, it owes %s's view (%s) %s, want nothing", row, p.hub, channel, payload, p.key, p.view, owed)
	}
	p.conn.empty(t, row+", at "+p.what())
	p.requireNoRecomputeSince(t, start, row)
}

// requireNoRecomputeSince requires that the page's hub began no recompute of the page's view since
// start, the page's mark.
func (p *legionIssuePage) requireNoRecomputeSince(t *testing.T, start int, row string) {
	t.Helper()
	if n := p.rig.count(start, func(note deliveryHubNote) bool {
		return note.what == "recompute begin" && note.view == p.view
	}); n != 0 {
		t.Fatalf("%s: hub %s began %d recomputes of %s's view (%s) since its mark, want 0", row, p.hub, n, p.key, p.view)
	}
}

// owesView names what the hub owes the view whose key is key: empty when nothing, a recompute
// under way, a dirty view, or an answer whose expiry the clock has reached. A dirty view is owed
// whatever the clock (viewOwes read as on a clock that runs): on a clock standing still its
// recompute waits for the test's move, and a mark a row requires the hub not to make must not
// pass for nothing owed while that move has not come. The clock and the generation's views are
// read as waitNothingOwed reads them: the clock first, the views in one hold of the hub's lock.
func (r *hubRig) owesView(key string) string {
	now := r.clock.Now()
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	if r.hub.generation == nil {
		return "no generation running"
	}
	view, held := r.hub.generation.views[key]
	if !held {
		return "no view held under its key"
	}
	return viewOwes(view, now, false)
}

// announce sends the notification one record of project's daemon's state sends
// (legion.StateChannel), as the Legion intake does after it records a read or a batch, and answers
// the moment it returned, which a delta of it is read against (next).
func announce(t *testing.T, rig *hubRig, project string) time.Time {
	t.Helper()
	notifyChannel(t, rig.database, legion.StateChannel, project)
	return time.Now()
}

// TestAnIssuesLegionLiveView is the plan's live rows (legionLiveViewRows) in the lane every run
// makes: each delta's send time after its store is logged and held to no figure, and each hub's
// quiet window is passed once it has routed the store's notification (passQuietWindow).
func TestAnIssuesLegionLiveView(t *testing.T) {
	t.Parallel()
	legionLiveViewRows(t, benchtime.EveryRun)
}

// TestAnIssuesLegionLiveViewOnTheClock is TestAnIssuesLegionLiveView's twin in the timing lane
// (benchtime.TimedRow): the same rows, with each delta held to the 5 seconds after its store that
// the live view promises, read on the machine's clock. It skips unless DISPATCH_BENCH_TIMING is
// set, which CI never sets: a reading of a shared runner's clock is the runner's load as much as
// the hub's work, so a person runs it on a quiet machine.
func TestAnIssuesLegionLiveViewOnTheClock(t *testing.T) {
	t.Parallel()
	benchtime.TimedRow(t, os.Getenv(benchtime.TimingEnv), legionLiveViewRows)
}

// legionLiveViewRows is the plan's live rows, one after another on one view of LIVE-1 and one of
// BARE-1, each at hub A and at hub B: L-1 to L-12 on an issue of a project with a daemon, L-15 to
// L-19 on an issue of a project whose daemon was removed and is named again and removed again,
// and L-13, the listener of hub A cut and back, last. L-1 also opens a view of LIVE-5, which waits
// on an ask, so the view carries the read's waiting_on (dispatch://INFRA-4870's D3). L-14 holds
// every frame of the test (next, openLegionIssuePage). lane is what each delta's send time after
// its store is held to (next).
func legionLiveViewRows(t *testing.T, lane benchtime.Lane) {
	// Hub A's listener's own connections, so L-13 ends the one it listens on by its backend's pid
	// (terminateListener), and a switch that keeps it from dialing again until the test says.
	var blind atomic.Bool
	var dials listenerDials
	handlerA, databaseA, depsA := newTestServer(t, testServerOptions{})
	rig := hubOn(t, handlerA, databaseA, depsA, legionLiveHubClock(lane), func(hub *deliveryHub) {
		dial := hub.dial
		hub.dial = dials.wrap(func(ctx context.Context) (*pgx.Conn, error) {
			if blind.Load() {
				return nil, context.DeadlineExceeded
			}
			return dial(ctx)
		})
		hub.backoff = func(int) time.Duration { return 50 * time.Millisecond }
	})
	// Hub B is a second Dispatch process on the same database: a pool, a server and a hub of its
	// own, which hears what hub A's process writes only through Postgres.
	handlerB, databaseB, depsB := newTestServer(t, testServerOptions{store: storetest.SecondProcess(t, rig.database)})
	rigB := hubOn(t, handlerB, databaseB, depsB, legionLiveHubClock(lane), nil)
	// notesAt answers how many notes each hub, A then B, has made, which passQuietWindow reads the
	// notes after.
	notesAt := func() [2]int { return [2]int{rig.mark(), rigB.mark()} }
	// passQuietWindow spares a row the hub's quiet window in the lane every run makes
	// (passLegionQuietWindow at each hub), whose clocks only the rows move. On the clock the hub's
	// clock runs with the wall clock alone (legionLiveHubClock), so the twin reads each delta's send
	// time on the path production takes, quiet window and all.
	passQuietWindow := func(from [2]int, channel, payload string) {
		t.Helper()
		if lane == benchtime.OnTheClock {
			return
		}
		for i, hub := range []*hubRig{rig, rigB} {
			passLegionQuietWindow(t, hub, fmt.Sprintf("hub %c", 'A'+i), from[i], channel, payload)
		}
	}

	seedLegionProjects(t, rig.handler, "LIVE", "OTHER", "BARE")
	for _, project := range []string{"LIVE", "OTHER", "BARE"} {
		nameLegionDaemon(t, rig.handler, project, "http://legion-"+strings.ToLower(project)+".internal:13370")
	}
	for number, title := range map[int]string{
		1: "The issue the page shows", 2: "Another issue of its project",
		3: "The first root in the line", 4: "The second root in the line",
		5: "The root waiting on an ask",
	} {
		seedLegionIssue(t, rig.database, "LIVE", number, title, string(rune('a'+number)), nil, "")
	}
	seedLegionIssue(t, rig.database, "OTHER", 1, "An issue of another project", "a", nil, "")
	seedLegionIssue(t, rig.database, "BARE", 1, "An issue of a project that names no daemon", "a", nil, "")
	at := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	tick := func() time.Time {
		at = at.Add(time.Minute)
		return at
	}
	observe := func(project, key, field, value string, when time.Time) {
		t.Helper()
		seedLegionObservation(t, rig.database, project, key, field, value, when)
	}
	claim := legion.ClaimFieldPrefix
	started := tick()
	observe("LIVE", "LIVE-1", legion.FieldPhase, `"planning"`, started)
	observe("LIVE", "LIVE-1", claim+"architect", `"working"`, started)
	observe("LIVE", "LIVE-1", claim+"tester", `"idle"`, started)
	for _, key := range []string{"LIVE-2", "LIVE-3", "LIVE-4"} {
		observe("LIVE", key, legion.FieldPhase, `"admitted"`, started)
	}
	observe("LIVE", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap": 2, "active": [], "waiting": ["LIVE-3", "LIVE-4", "LIVE-1"], "blocked": []}`, started)
	observe("LIVE", "LIVE-5", legion.FieldPhase, `"awaiting_person"`, started)
	observe("LIVE", "LIVE-5", legion.FieldWaitingOn, `{"kind":"ask","ask":"8e7d6c5b-4a3f-4e2d-9c1b-0a9f8e7d6c5b",`+
		`"since":"2026-11-23T08:40:00Z","answeredAt":"2026-11-23T08:55:00Z","answeredBy":"ask","url":"https://dispatch.example/asks/1"}`, started)
	observe("OTHER", "OTHER-1", legion.FieldPhase, `"planning"`, started)
	// BARE's daemon recorded BARE-1 and was removed, which leaves its rows.
	observe("BARE", "BARE-1", legion.FieldPhase, `"implementing"`, started)
	observe("BARE", "BARE-1", claim+"implementer", `"working"`, started)
	observe("BARE", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap": 1, "active": ["BARE-1"], "waiting": [], "blocked": []}`, started)
	firstRead := tick()
	for _, project := range []string{"LIVE", "OTHER", "BARE"} {
		seedLegionRead(t, rig.database, project, firstRead, "")
	}
	if removed := dispatchRequest(t, rig.handler, http.MethodDelete, "/api/v1/projects/BARE/legion/daemon", nil, "alice"); removed.Code != http.StatusNoContent {
		t.Fatalf("remove BARE's daemon: status=%d body=%s, want 204", removed.Code, removed.Body.String())
	}

	// L-1: the snapshot of LIVE-1 at each hub is the GET body, and holds what was seeded.
	state := legionIssueWant{
		phase: "planning", since: started,
		roles: []wireLegionRole{{"architect", "working"}, {"tester", "idle"}},
		line:  &wireLegionWaitingLine{Place: 3, Length: 3}, blockedBy: []string{},
	}
	body := legionIssueBody{configured: true, state: &state, read: &wireLegionRead{At: firstRead, OK: true}}
	pages := []*legionIssuePage{openLegionIssuePage(t, "A", rig, "LIVE-1", lane), openLegionIssuePage(t, "B", rigB, "LIVE-1", lane)}
	for _, page := range pages {
		requireLegionBody(t, page.what(), page.answer(t), body)
	}
	// L-1 of an issue that waits on an ask (dispatch://INFRA-4870's D3): the view's snapshot is the
	// read's answer, whose waiting_on holds the stored wait's members under the API's names.
	waits := legionIssueBody{configured: true, read: &wireLegionRead{At: firstRead, OK: true}, state: &legionIssueWant{
		phase: "awaiting_person", since: started, roles: []wireLegionRole{}, blockedBy: []string{},
		waitingOn: map[string]any{
			"kind": "ask", "ask": "8e7d6c5b-4a3f-4e2d-9c1b-0a9f8e7d6c5b", "since": "2026-11-23T08:40:00Z",
			"answered_at": "2026-11-23T08:55:00Z", "answered_by": "ask",
		},
	}}
	for _, page := range []*legionIssuePage{openLegionIssuePage(t, "A", rig, "LIVE-5", lane), openLegionIssuePage(t, "B", rigB, "LIVE-5", lane)} {
		requireLegionBody(t, page.what(), page.answer(t), waits)
	}
	// No store below comes before each hub's listener holds its LISTEN, so none is sent unheard,
	// and none before each hub ran the recompute that connection and its event feed mark every
	// Legion view for, so no store of two rows is read half made by that recompute.
	rig.waitFor(t, 0, "hub A's listener's first connection", listenerConnected)
	rigB.waitFor(t, 0, "hub B's listener's first connection", listenerConnected)
	settleLegionHub(t, rig)
	settleLegionHub(t, rigB)

	// L-2: a new phase, stored with a good read, and its notify.
	state.phase, state.since, state.seen = "implementing", tick(), true
	observe("LIVE", "LIVE-1", legion.FieldPhase, `"implementing"`, state.since)
	body.read = &wireLegionRead{At: tick(), OK: true}
	seedLegionRead(t, rig.database, "LIVE", body.read.At, "")
	from := notesAt()
	stored := announce(t, rig, "LIVE")
	passQuietWindow(from, legion.StateChannel, "LIVE")
	for _, page := range pages {
		page.step(t, stored, body, "read", "state")
	}

	// L-3: a role's claim moves.
	state.roles = []wireLegionRole{{"architect", "working"}, {"tester", "working"}}
	observe("LIVE", "LIVE-1", claim+"tester", `"working"`, tick())
	from = notesAt()
	stored = announce(t, rig, "LIVE")
	passQuietWindow(from, legion.StateChannel, "LIVE")
	for _, page := range pages {
		page.step(t, stored, body, "state")
	}

	// L-4: the issue takes a slot.
	state.slot = new(1)
	observe("LIVE", "LIVE-1", legion.FieldSlot, `1`, tick())
	from = notesAt()
	stored = announce(t, rig, "LIVE")
	passQuietWindow(from, legion.StateChannel, "LIVE")
	for _, page := range pages {
		page.step(t, stored, body, "state")
	}

	// L-5: an admission row that moves only this issue, from third to second.
	state.line = &wireLegionWaitingLine{Place: 2, Length: 3}
	observe("LIVE", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap": 2, "active": [], "waiting": ["LIVE-3", "LIVE-1", "LIVE-4"], "blocked": []}`, tick())
	from = notesAt()
	stored = announce(t, rig, "LIVE")
	passQuietWindow(from, legion.StateChannel, "LIVE")
	for _, page := range pages {
		page.step(t, stored, body, "state")
	}

	// L-6: a failed read.
	failure := "the Legion daemon could not be read: context deadline exceeded"
	body.read = &wireLegionRead{At: tick(), OK: false, Error: &failure}
	seedLegionRead(t, rig.database, "LIVE", body.read.At, failure)
	from = notesAt()
	stored = announce(t, rig, "LIVE")
	passQuietWindow(from, legion.StateChannel, "LIVE")
	for _, page := range pages {
		page.step(t, stored, body, "read")
	}

	// L-7: a good read that moves nothing else.
	body.read = &wireLegionRead{At: tick(), OK: true}
	seedLegionRead(t, rig.database, "LIVE", body.read.At, "")
	from = notesAt()
	stored = announce(t, rig, "LIVE")
	passQuietWindow(from, legion.StateChannel, "LIVE")
	for _, page := range pages {
		page.step(t, stored, body, "read")
	}

	// L-8: a run's step write through hub A's process.
	from = notesAt()
	putStepOK(t, rig.handler, "LIVE-1", uuid.NewString(), implementerStart(daemonSessionOf("LIVE")))
	stored = time.Now()
	passQuietWindow(from, workflowstore.RunsChannel, "LIVE-1")
	for _, page := range pages {
		page.runsRise(t, stored, body, "L-8, a step write that makes a run")
	}

	// L-9: a rating write alone, which makes a retro's record.
	from = notesAt()
	putRatingOK(t, rig.handler, "LIVE-1", uuid.NewString(), withFields(retroIdentity(daemonSessionOf("LIVE"), 1),
		map[string]any{"rating": 4, "rating_reason": "The plan fit the work."}))
	stored = time.Now()
	passQuietWindow(from, workflowstore.RunsChannel, "LIVE-1")
	for _, page := range pages {
		page.runsRise(t, stored, body, "L-9, a rating write that makes a retro's record")
	}

	// L-10: a stored change of another project, and its notify. Each hub settles first; then, once
	// each hub has routed the notify, it owes LIVE-1's view nothing and began no recompute of it
	// (unread), which the page's silence alone does not show.
	marks := map[*legionIssuePage]int{}
	for _, page := range pages {
		marks[page] = page.mark(t)
	}
	observe("OTHER", "OTHER-1", legion.FieldPhase, `"testing"`, tick())
	seedLegionRead(t, rig.database, "OTHER", tick(), "")
	announce(t, rig, "OTHER")
	for _, page := range pages {
		page.unread(t, marks[page], "L-10, a notify of another project", legion.StateChannel, "OTHER")
	}

	// L-11: a run of another issue of the same project, read as L-10 is once each hub has routed
	// the run's notify (workflowstore.RunsChannel, which names the run's issue).
	for _, page := range pages {
		marks[page] = page.mark(t)
	}
	putStepOK(t, rig.handler, "LIVE-2", uuid.NewString(), implementerStart(daemonSessionOf("LIVE")))
	for _, page := range pages {
		page.unread(t, marks[page], "L-11, a run of another issue", workflowstore.RunsChannel, "LIVE-2")
	}

	// L-12: two run writes of the issue that overlap. Run A's write is made the way the route
	// makes it (lockRecordedIssue's shared lock, then workflowstore.PutStep) and held open; run B
	// is written and committed through the route meanwhile; then A commits. Each commit brings a
	// new revision.
	ctx := t.Context()
	held, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("L-12: begin run A's write: %v", err)
	}
	defer func() { _ = held.Rollback(context.Background()) }()
	if err := store.LockOwnersShared(ctx, held, store.IssueOwner("LIVE-1")); err != nil {
		t.Fatalf("L-12: lock LIVE-1 for run A's write: %v", err)
	}
	if _, err := workflowstore.PutStep(ctx, held, workflowstore.StepWrite{
		ID: uuid.NewString(), Issue: "LIVE-1", Project: new("LIVE"), Task: new("default"), Place: new(3),
		Kind: new(workflowstore.StepKindStep), Role: new("tester"), Type: new("testing"),
		Agent: new("legion-live-live-1-tester"), Generation: new(int64(1)), StartedAt: new(stepStart),
	}, model.Actor{Kind: "session", ID: legionDaemonSessionPrefix + "LIVE"}, time.Now()); err != nil {
		t.Fatalf("L-12: write run A: %v", err)
	}
	from = notesAt()
	putStepOK(t, rig.handler, "LIVE-1", uuid.NewString(), implementerStart(daemonSessionOf("LIVE")))
	stored = time.Now()
	passQuietWindow(from, workflowstore.RunsChannel, "LIVE-1")
	for _, page := range pages {
		page.runsRise(t, stored, body, "L-12, run B's write, committed while run A's is open")
	}
	from = notesAt()
	if err := held.Commit(ctx); err != nil {
		t.Fatalf("L-12: commit run A's write: %v", err)
	}
	stored = time.Now()
	passQuietWindow(from, workflowstore.RunsChannel, "LIVE-1")
	for _, page := range pages {
		page.runsRise(t, stored, body, "L-12, run A's write, which began first and committed last")
	}

	// L-15: the view of an issue of a project that names no daemon, which an earlier daemon left
	// rows of, is that GET body, and no refusal.
	bare := legionIssueBody{configured: false}
	barePages := []*legionIssuePage{openLegionIssuePage(t, "A", rig, "BARE-1", lane), openLegionIssuePage(t, "B", rigB, "BARE-1", lane)}
	for _, page := range barePages {
		answer := page.answer(t)
		requireLegionBody(t, page.what(), answer, bare)
		if answer.RunsRevision != 0 {
			t.Fatalf("L-15: %s's runs revision is %d, want 0: no run of it was written", page.what(), answer.RunsRevision)
		}
	}

	// L-16: a run of it.
	from = notesAt()
	putStepOK(t, rig.handler, "BARE-1", uuid.NewString(), implementerStart(daemonSessionOf("BARE")))
	stored = time.Now()
	passQuietWindow(from, workflowstore.RunsChannel, "BARE-1")
	for _, page := range barePages {
		page.runsRise(t, stored, bare, "L-16, a run of an issue of a project that names no daemon")
	}

	// L-17: its project names a daemon again (PUT .../legion/daemon, which announces itself), and
	// the rows the earlier daemon left are its state and its read.
	from = notesAt()
	nameLegionDaemon(t, rig.handler, "BARE", "http://legion-bare.internal:13370")
	stored = time.Now()
	passQuietWindow(from, legion.StateChannel, "BARE")
	named := legionIssueBody{configured: true, state: &legionIssueWant{
		phase: "implementing", since: started, roles: []wireLegionRole{{"implementer", "working"}}, blockedBy: []string{},
	}, read: &wireLegionRead{At: firstRead, OK: true}}
	for _, page := range barePages {
		page.step(t, stored, named, "configured", "read", "state")
	}

	// L-18: the daemon is removed again (DELETE .../legion/daemon, which announces itself): the
	// view says so and keeps its runs' revision, and is not refused.
	revisions := map[*legionIssuePage]int64{}
	for _, page := range barePages {
		revisions[page] = page.answer(t).RunsRevision
	}
	from = notesAt()
	if removed := dispatchRequest(t, rig.handler, http.MethodDelete, "/api/v1/projects/BARE/legion/daemon", nil, "alice"); removed.Code != http.StatusNoContent {
		t.Fatalf("L-18: remove BARE's daemon: status=%d body=%s, want 204", removed.Code, removed.Body.String())
	}
	stored = time.Now()
	passQuietWindow(from, legion.StateChannel, "BARE")
	for _, page := range barePages {
		if after := page.step(t, stored, bare, "configured", "read", "state").RunsRevision; after != revisions[page] {
			t.Fatalf("L-18: %s's runs revision went from %d to %d as its daemon was removed, want it kept", page.what(), revisions[page], after)
		}
	}

	// L-19: another run, with no daemon again.
	from = notesAt()
	putStepOK(t, rig.handler, "BARE-1", uuid.NewString(), implementerStart(daemonSessionOf("BARE")))
	stored = time.Now()
	passQuietWindow(from, workflowstore.RunsChannel, "BARE-1")
	for _, page := range barePages {
		page.runsRise(t, stored, bare, "L-19, a run once the daemon was removed again")
	}

	// L-13: hub A's listener loses its connection and cannot dial again; a phase is stored with
	// no notify while it is down, once its backend is gone (terminateListener); the listener comes
	// back, and the view sends the phase it missed. The hub settles first, so no recompute still
	// owed reads the phase as though the listener had heard it.
	settleLegionHub(t, rig)
	start := rig.mark()
	blind.Store(true)
	terminateListener(t, rig.database, &dials)
	state.phase, state.since = "testing", tick()
	observe("LIVE", "LIVE-1", legion.FieldPhase, `"testing"`, state.since)
	// No notification of the phase is sent, and terminateListener has returned with no dial of the
	// listener's in flight, so the hub's listener can hear nothing until the reconnection below, and
	// nothing the hub holds says whether it hears the phase some other way. A hub that marked the
	// view by the phase's store would begin its recompute within viewMaxWait of that mark (dueAt)
	// on the wall clock of the timing lane, and would hold the view dirty on the clock standing
	// still of the lane every run makes, whose recompute waits for a move: the span is exactly
	// viewMaxWait from the store, and the recompute count after it catches a recompute begun in it
	// whose delta is not sent yet, as the view's debt after it (owesView) catches a mark made in
	// it. The reconnection is what makes the hub hear the phase, so the later action whose effect
	// would prove the absence is the one that ends it.
	testwait.Quiet(t, "the frames of "+pages[0].what()+" while hub A's listener is down", pages[0].conn.frames, viewMaxWait,
		"L-13: no state of the hub tells a phase it cannot hear from one it hears some other way, and the only later "+
			"action whose effect would, the listener's reconnection, is what makes it hear the phase; the span is "+
			"viewMaxWait from the store, the latest a hub that marked the view by then would begin its recompute")
	pages[0].requireNoRecomputeSince(t, start, "L-13, while hub A's listener is down")
	if owed := rig.owesView(pages[0].view); owed != "" {
		t.Fatalf("L-13: while hub A's listener is down, it owes %s's view (%s) %s, want nothing", pages[0].what(), pages[0].view, owed)
	}
	blind.Store(false)
	rig.waitFor(t, start, "L-13, hub A's listener's reconnection", listenerConnected)
	// The delta is read against the moment the test saw the reconnection, the first at which the
	// hub can hear the phase. The reconnection marks every Legion view before its note
	// (dirtyLegionViews); the still-clock lane follows those marks and any failed-read retry
	// through their due moments, as passLegionQuietWindow does for a routed notification.
	heard := time.Now()
	if lane != benchtime.OnTheClock {
		passLegionDue(t, rig)
	}
	pages[0].step(t, heard, body, "state")
}

// TestAnIssuesLegionLiveViewOfAKeyDispatchDoesNotHoldIsRefusedAsTheRouteRefusesIt: a view of a key
// Dispatch holds no issue of is told what GET /api/v1/issues/{key}/legion answers it, ISSUE_NOT_FOUND in
// its words, once, without starting a hub generation or sending another frame.
func TestAnIssuesLegionLiveViewOfAKeyDispatchDoesNotHoldIsRefusedAsTheRouteRefusesIt(t *testing.T) {
	t.Parallel()
	rig := newHubRig(t, nil)
	seedLegionProjects(t, rig.handler, "LIVE")
	nameLegionDaemon(t, rig.handler, "LIVE", "http://legion-live.internal:13370")
	conn := newFakeLiveConn()
	if rig.hub.Subscribe(conn, subscribeFrame(legionIssueSub, legionIssueSubscription("LIVE-999"))) {
		t.Fatal("the missing issue took a subscription")
	}
	refusal := conn.refusal(t, legionIssueSub, "ISSUE_NOT_FOUND")
	rig.hub.mu.Lock()
	started := rig.hub.generation != nil
	rig.hub.mu.Unlock()
	if started {
		t.Fatal("refusing the missing issue started a hub generation")
	}
	conn.empty(t, "the refusal of a key Dispatch does not hold")
	routed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/LIVE-999/legion", nil, "alice")
	var answer refusalAnswer
	if err := json.Unmarshal(routed.Body.Bytes(), &answer); err != nil || routed.Code != http.StatusNotFound || answer.Code != "ISSUE_NOT_FOUND" {
		t.Fatalf("GET /api/v1/issues/LIVE-999/legion: status=%d body=%s, want 404 ISSUE_NOT_FOUND", routed.Code, routed.Body.String())
	}
	if refusal.Message != answer.Error {
		t.Errorf("the refusal's message = %q, want the route's %q", refusal.Message, answer.Error)
	}
}

func TestLegionIssueHTTPAndLiveHidePrivateIssue(t *testing.T) {
	t.Parallel()
	rig := newHubRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "VAULT", "Private issue", "Private issue notes")
	seedExec(t, rig.database, "make Legion issue private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	path := "/api/v1/issues/" + issue.Key + "/legion"
	owner := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
	hidden := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
	expectRefusal(t, "the hidden Legion issue", hidden, http.StatusNotFound, "ISSUE_NOT_FOUND", issue.Key)
	if owner.Code != http.StatusOK {
		t.Fatalf("owner could not read the Legion issue: %d %s", owner.Code, owner.Body.String())
	}
	alice, bob := newFakeLiveConn(), newFakeLiveConn()
	rig.hub.Subscribe(alice, subscribeFrame(legionIssueSub, legionIssueSubscription(issue.Key)))
	alice.snapshot(t, legionIssueSub)
	frame := subscribeFrame(legionIssueSub, legionIssueSubscription(issue.Key))
	frame.caller = model.BrowserActor("bob")
	rig.hub.Subscribe(bob, frame)
	refusal := bob.refusal(t, legionIssueSub, "ISSUE_NOT_FOUND")
	if want := decodeBody[refusalAnswer](t, hidden).Error; refusal.Message != want {
		t.Errorf("live refusal = %q, want the HTTP refusal %q", refusal.Message, want)
	}
}

func TestLegionIssueLiveRefusesMissingAndHiddenBeforeResume(t *testing.T) {
	t.Parallel()
	rig := newHubRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "VAULT", "Private issue", "Private issue notes")
	seedExec(t, rig.database, "make Legion issue private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	for _, key := range []string{issue.Key, "VAULT-999"} {
		for _, probe := range []struct {
			name   string
			resume *DeliveryLiveResume
		}{
			{"valid frame", nil},
			{"bad resume", &DeliveryLiveResume{Seq: "not a sequence"}},
		} {
			t.Run(key+"/"+probe.name, func(t *testing.T) {
				conn := newFakeLiveConn()
				frame := subscribeFrame(legionIssueSub, legionIssueSubscription(key))
				frame.caller = model.BrowserActor("bob")
				frame.Resume = probe.resume
				if rig.hub.Subscribe(conn, frame) {
					t.Error("the hub admitted an unseen issue")
				}
				refusal := conn.refusal(t, legionIssueSub, "ISSUE_NOT_FOUND")
				if want := "no issue " + key; refusal.Message != want {
					t.Errorf("refusal was %q, want %q", refusal.Message, want)
				}
				rig.hub.mu.Lock()
				var retained bool
				if generation := rig.hub.generation; generation != nil {
					retained = generation.conns[conn][legionIssueSub] != nil
				}
				rig.hub.mu.Unlock()
				if retained {
					t.Error("the hub retained a subscription for an unseen issue")
				}
			})
		}
	}
}

type legionAdmissionProbe struct {
	statements  atomic.Int32
	resolutions atomic.Int32
	failNext    atomic.Bool
	failed      atomic.Bool
}

func (p *legionAdmissionProbe) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	p.statements.Add(1)
	if data.SQL != access.VisibleProjectsSQL {
		return ctx
	}
	p.resolutions.Add(1)
	if p.failNext.CompareAndSwap(true, false) {
		p.failed.Store(true)
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		return canceled
	}
	return ctx
}

func (*legionAdmissionProbe) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestLegionIssueAdmissionResolvesSightForMissingAndHiddenKeys(t *testing.T) {
	t.Parallel()
	probe := &legionAdmissionProbe{}
	handler, database, deps := newTestServer(t, testServerOptions{tracer: probe})
	rig := hubOn(t, handler, database, deps, newNoonHubClock(), nil)
	issue := createInteractionIssue(t, handler, "VAULT", "Private issue", "Private issue notes")
	seedExec(t, database, "make Legion issue private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	var wanted int32
	for _, key := range []string{issue.Key, "VAULT-999"} {
		conn := newFakeLiveConn()
		frame := subscribeFrame(legionIssueSub, legionIssueSubscription(key))
		frame.caller = model.BrowserActor("bob")
		before := probe.resolutions.Load()
		allBefore := probe.statements.Load()
		if rig.hub.Subscribe(conn, frame) {
			t.Fatalf("%s took a subscription", key)
		}
		conn.refusal(t, legionIssueSub, "ISSUE_NOT_FOUND")
		if reads := probe.resolutions.Load() - before; reads != 1 {
			t.Errorf("%s resolved access %d times, want once", key, reads)
		}
		if count := probe.statements.Load() - allBefore; count == 0 || (wanted != 0 && count != wanted) {
			t.Errorf("%s ran %d queries; hidden and missing keys must run the same queries", key, count)
		} else {
			wanted = count
		}
	}
}

func TestLegionIssueReconnectRecoversFromAdmissionFailure(t *testing.T) {
	t.Parallel()
	probe := &legionAdmissionProbe{}
	handler, database, deps := newTestServer(t, testServerOptions{tracer: probe})
	rig := hubOn(t, handler, database, deps, newNoonHubClock(), nil)
	issue := createInteractionIssue(t, handler, "VAULT", "Private issue", "Private issue notes")
	seedExec(t, database, "make Legion issue private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	first := newFakeLiveConn()
	frame := subscribeFrame(legionIssueSub, legionIssueSubscription(issue.Key))
	if !rig.hub.Subscribe(first, frame) {
		t.Fatal("owner could not subscribe before reconnect")
	}
	held := first.snapshot(t, legionIssueSub)
	rig.hub.Close(first)
	frame.Resume = &DeliveryLiveResume{Seq: held.Seq, Revs: held.Revs}
	probe.failNext.Store(true)
	reconnected := newFakeLiveConn()
	accepted := rig.hub.Subscribe(reconnected, frame)
	if !probe.failed.Load() {
		t.Fatal("control did not fail the reconnect's access read")
	}
	if !accepted {
		t.Fatal("one failed access read ended the reconnect subscription")
	}
	recovered := reconnected.snapshot(t, legionIssueSub)
	requireSameBody(t, "recovered Legion snapshot", recovered.Body,
		getBody(t, handler, "/api/v1/issues/"+issue.Key+"/legion"))
}

func TestLegionIssuePendingAdmissionKeepsSocketAndHubInSync(t *testing.T) {
	t.Parallel()
	probe := &legionAdmissionProbe{}
	rig := newLiveSocketRig(t, testServerOptions{tracer: probe}, nil)
	issue := createInteractionIssue(t, rig.handler, "VAULT", "Private issue", "Private issue notes")
	seedExec(t, rig.database, "restrict VAULT", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	socketOf := func(login string) *liveSocket {
		caller := model.BrowserActor(login)
		socket := newLiveSocket(t.Context(), nil, caller.Credential, nil)
		socket.actor = caller
		t.Cleanup(socket.cancel)
		t.Cleanup(func() { rig.served.deliveryHub.Close(socket) })
		return socket
	}
	admit := func(socket *liveSocket, sub, key string, resume json.RawMessage, fail bool) any {
		t.Helper()
		frame := deliverySubscribe(sub, legionIssueSubscription(key))
		frame.Resume = resume
		probe.failed.Store(false)
		probe.failNext.Store(fail)
		rig.served.subscribeLive(socket, frame)
		if fail && !probe.failed.Load() {
			t.Fatal("control did not fail the initial access read")
		}
		return testwait.Receive(t, "the answer for "+sub, socket.queue)
	}
	owner := socketOf("alice")
	snapshot, ok := admit(owner, "owner", issue.Key, nil, false).(DeliveryLiveSnapshot)
	if !ok {
		t.Fatal("owner did not receive its positive-control snapshot")
	}
	ownerAgain := socketOf("alice")
	bad := admit(ownerAgain, "bad", issue.Key, json.RawMessage(`{"seq":"bad","revs":{}}`), true)
	if refusal, ok := bad.(LiveError); !ok || refusal.Code != "INVALID_FRAME" || ownerAgain.subs["bad"] != nil {
		t.Errorf("pending admission parsed the bad resume incorrectly: %#v", bad)
	}
	bob := socketOf("bob")
	for _, key := range []string{issue.Key, "VAULT-999"} {
		answer := admit(bob, key, key, nil, true)
		if refusal, ok := answer.(LiveError); !ok || refusal.Code != "ISSUE_NOT_FOUND" {
			t.Errorf("%s returned %#v, want ISSUE_NOT_FOUND without the owner's cached body", key, answer)
		}
		hub := rig.served.deliveryHub
		hub.mu.Lock()
		generation := hub.generation
		var retained *deliverySub
		if generation != nil {
			retained = generation.conns[bob][key]
		}
		hub.mu.Unlock()
		if bob.subs[key] == nil || retained == nil {
			t.Errorf("%s refusal must leave both maps holding the subscription", key)
		}
	}
	validResume, err := json.Marshal(DeliveryLiveResume{Seq: snapshot.Seq, Revs: snapshot.Revs})
	if err != nil {
		t.Fatal(err)
	}
	if frame := admit(ownerAgain, "retry", issue.Key, validResume, true); frame == nil {
		t.Fatal("retry did not answer")
	} else if _, ok := frame.(DeliveryLiveSnapshot); !ok {
		t.Errorf("authorized retry returned %#v, want a fresh snapshot", frame)
	}
	hub := rig.served.deliveryHub
	hub.mu.Lock()
	generation := hub.generation
	original, pending := generation.conns[owner]["owner"], generation.conns[ownerAgain]["retry"]
	separate := original != nil && pending != nil && original.view != pending.view
	hub.mu.Unlock()
	if !separate {
		t.Error("retry reused another connection's cached view")
	}
}

// TestAnIssuesLegionLiveViewOfAnIssueTheDaemonDoesNotRecordAnswersNullThenItsState: a view of an
// issue of a project with a daemon, which the daemon does not record yet, is answered a snapshot
// that is configured with a null state, and a delta with the state once a phase row and its notify
// land. The delta is read in the lane every run makes, held to no figure: the 5 seconds of the
// same announce path are TestAnIssuesLegionLiveViewOnTheClock's.
func TestAnIssuesLegionLiveViewOfAnIssueTheDaemonDoesNotRecordAnswersNullThenItsState(t *testing.T) {
	t.Parallel()
	rig := newStillHubRig(t, nil)
	seedLegionProjects(t, rig.handler, "LIVE")
	nameLegionDaemon(t, rig.handler, "LIVE", "http://legion-live.internal:13370")
	key := seedLegionIssue(t, rig.database, "LIVE", 5, "An issue the daemon has not recorded", "a", nil, "")
	read := &wireLegionRead{At: time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC), OK: true}
	seedLegionRead(t, rig.database, "LIVE", read.At, "")

	page := openLegionIssuePage(t, "A", rig, key, benchtime.EveryRun)
	requireLegionBody(t, page.what(), page.answer(t), legionIssueBody{configured: true, read: read})
	// Before the store, the listener holds its LISTEN, so the store's notification is heard, and
	// the hub has run the recompute that connection and the event feed owe (settleLegionHub), so
	// no recompute of those marks reads the store before its notification is routed.
	rig.waitFor(t, 0, "the listener's first connection", listenerConnected)
	settleLegionHub(t, rig)

	phased := read.At.Add(time.Minute)
	seedLegionObservation(t, rig.database, "LIVE", key, legion.FieldPhase, `"planning"`, phased)
	from := rig.mark()
	stored := announce(t, rig, "LIVE")
	passLegionQuietWindow(t, rig, "the hub", from, legion.StateChannel, "LIVE")
	page.step(t, stored, legionIssueBody{configured: true, read: read, state: &legionIssueWant{
		phase: "planning", since: phased, roles: []wireLegionRole{}, blockedBy: []string{},
	}}, "state")
}

// passLegionQuietWindow waits for the hub to route the store's notification, on channel with
// payload, since from (its "notified" note), so every mark that notification makes is made
// (onNotify). It then runs the dirty Legion views through their scheduled due moments
// (passLegionDue), including a late event-feed apply, listener reconnection or failed-read retry.
// These rows prove nothing by the quiet window, which TestABurstCoalescesIntoOneRecompute holds.
// hub names the hub in a failure.
func passLegionQuietWindow(t *testing.T, rig *hubRig, hub string, from int, channel, payload string) {
	t.Helper()
	rig.waitFor(t, from, fmt.Sprintf("%s to route the notification on %s of %q", hub, channel, payload), notified(channel, payload))
	passLegionDue(t, rig)
}

// passLegionDue runs dirty Legion views to completion on rig's still clock. Each reading settles
// work already due, then moves the clock to the earliest dirty view's due moment, never backward.
// A late mark or failed read can schedule another recompute, so the next reading settles and
// reads those views again. Clean views move nothing: their expiry and freshness are not drained.
// The shared wait supplies the give-up and reports the dirty view keys and due moments.
func passLegionDue(t *testing.T, rig *hubRig) {
	t.Helper()
	testwait.Until(t, "the dirty Legion views to finish their scheduled recomputes (view keys and due moments)", func() ([]string, bool) {
		rig.settle(t)
		now := rig.clock.Now()
		rig.hub.mu.Lock()
		var at time.Time
		var dirty []string
		for key, view := range rig.hub.generation.views {
			if !view.dirty || view.spec.classes().reads != viewReadsLegion {
				continue
			}
			due, _, scheduled := view.dueAt()
			if !scheduled {
				dirty = append(dirty, key+"(computing)")
				continue
			}
			dirty = append(dirty, fmt.Sprintf("%s(due %s)", key, due.Format(time.RFC3339Nano)))
			if at.IsZero() || due.Before(at) {
				at = due
			}
		}
		rig.hub.mu.Unlock()
		slices.Sort(dirty)
		if !at.IsZero() {
			rig.clock.Advance(max(0, at.Sub(now)))
		}
		return dirty, len(dirty) == 0
	})
}
