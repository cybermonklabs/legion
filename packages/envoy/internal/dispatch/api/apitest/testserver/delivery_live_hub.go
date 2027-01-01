//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/horizontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type HubRig struct {
	Handler  http.Handler
	Database *store.Store
	Deps     core.Deps
	Hub      *core.DeliveryHubForTest
	Relay    *events.EventStreamRelay
	Notices  *apitest.NoticeHub
	hubStore *store.Store
	Clock    *FakeHubClock

	mu    sync.Mutex
	notes []core.DeliveryHubNoteForTest
	noted chan struct{}
	Stop  func()
	Join  func()
}

func NewHubRig(t *testing.T, configure func(*core.DeliveryHubForTest)) *HubRig {
	t.Helper()
	handler, database, deps := NewTestServer(t, TestServerOptions{})
	return HubOn(t, handler, database, deps, NewNoonHubClock(), configure)
}

func NewStillHubRig(t *testing.T, configure func(*core.DeliveryHubForTest)) *HubRig {
	t.Helper()
	handler, database, deps := NewTestServer(t, TestServerOptions{})
	return HubOn(t, handler, database, deps, NewStillHubClock(), configure)
}

func NewDeafHubRig(t *testing.T, clock *FakeHubClock, configure func(*core.DeliveryHubForTest)) *HubRig {
	t.Helper()
	handler, database, deps := NewTestServer(t, TestServerOptions{})
	return deafHubOnStore(t, handler, database, deps, deps.Store, clock, configure)
}

type FakeHubClock struct {
	On        clock.Clock
	Fake      *clocktest.Fake
	mu        sync.Mutex
	hookMu    sync.Mutex
	beforeArm func() bool
}

func NoonToday() time.Time { return core.NextUTCMidnightForTest(time.Now()).Add(-12 * time.Hour) }

func NewNoonHubClock() *FakeHubClock {
	offset := time.Until(NoonToday())
	return &FakeHubClock{On: clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(offset) })}
}

func NewStillHubClock() *FakeHubClock {
	fake := clocktest.New(NoonToday())
	return &FakeHubClock{On: fake, Fake: fake}
}

// Now reads the clock under mu, which a move holds whole (Advance, Set). A clocktest.Fake stands
// at each timer's deadline as that timer fires, and the worker a timer woke can read the clock
// while the move is still on its way to its target: an expiry recompute would then answer the
// timer's deadline, a moment the test never moved the clock to. Under mu that read waits for the
// move, so the hub reads the moment the test moved the clock to, as a real clock past its timer
// reads a moment past the timer.
func (c *FakeHubClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.On.Now().UTC()
}

func (c *FakeHubClock) StandsStill() bool { return c.Fake != nil }

func (c *FakeHubClock) At(at time.Time, f func()) core.HubTimerForTest {
	c.hookMu.Lock()
	hook := c.beforeArm
	c.hookMu.Unlock()
	if hook != nil && hook() {
		c.hookMu.Lock()
		c.beforeArm = nil
		c.hookMu.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.On.AfterFunc(at.Sub(c.On.Now()), f)
}

func (c *FakeHubClock) OnArm(f func() bool) {
	c.hookMu.Lock()
	defer c.hookMu.Unlock()
	c.beforeArm = f
}

// Advance moves the clock d forward and fires every timer due by then, returning once each has
// returned (clocktest.Fake.Advance).
func (c *FakeHubClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Fake.Advance(d)
}

// Set moves the clock to at, firing every timer due by then (clocktest.Fake.Set).
func (c *FakeHubClock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Fake.Set(at)
}

// AwaitArmedAt waits until a timer the hub armed for at is pending, and returns every deadline
// pending then (clocktest.Fake.AwaitArmedAt): it reads them again at each arm, so it returns at
// the arm itself.
func (c *FakeHubClock) AwaitArmedAt(t *testing.T, what string, at time.Time) []time.Time {
	t.Helper()
	return c.Fake.AwaitArmedAt(t, what, at)
}

func HubOn(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps, clock *FakeHubClock, configure func(*core.DeliveryHubForTest)) *HubRig {
	t.Helper()
	return HubOnStore(t, handler, database, deps, deps.Store, clock, configure)
}

func HubOnStore(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps, hubStore *store.Store, clock *FakeHubClock, configure func(*core.DeliveryHubForTest)) *HubRig {
	t.Helper()
	rig := deafHubOnStore(t, handler, database, deps, hubStore, clock, configure)
	rig.Notices.Run(t)
	return rig
}

func deafHubOnStore(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps, hubStore *store.Store, clock *FakeHubClock, configure func(*core.DeliveryHubForTest)) *HubRig {
	t.Helper()
	rig := &HubRig{Handler: handler, Database: database, Deps: deps, Notices: apitest.NewNoticeHub(database), hubStore: hubStore, Clock: clock}
	lifetime, cancel := context.WithCancel(context.Background())
	served := DirectServer(deps)
	rig.Relay = api.NewEventStreamRelayForTest(served, lifetime)
	(*api.ServerEventRelayForTest(served)) = rig.Relay
	hubDeps := deps
	hubDeps.Store = hubStore
	hubServed := DirectServer(hubDeps)
	(*api.ServerEventRelayForTest(hubServed)) = rig.Relay
	(*api.ServerDeliveryChangesForTest(hubServed)) = delivery.NewChangeMover(lifetime, hubStore.Pool)
	rig.Hub = api.NewDeliveryHubForTest(hubServed, lifetime, clock)
	hubServed.DeliveryHub = rig.Hub
	rig.Join = JoinOf(hubServed)
	rig.Hub.Listen(rig.Notices.Hub)
	rig.observeHub()
	if configure != nil {
		configure(rig.Hub)
	}
	rig.Stop = func() {
		cancel()
		testwait.Returns(t, "the goroutines of the hub (each generation's intake, worker and access check), of the relay (each generation's listener and run) and of the change mover to return once their lifetime ended", rig.Join)
	}
	testcleanup.Add(t, rig.Stop)
	return rig
}

func (r *HubRig) observeHub() {
	(*core.DeliveryHubObserveForTest(r.Hub)) = func(note core.DeliveryHubNoteForTest) {
		r.mu.Lock()
		r.notes = append(r.notes, note)
		if r.noted != nil {
			close(r.noted)
			r.noted = nil
		}
		r.mu.Unlock()
	}
}

func (r *HubRig) HubAcquires() int64 { return r.hubStore.Pool.Stat().AcquireCount() }

func (r *HubRig) ChangeCursor() int64 {
	core.DeliveryHubMuForTest(r.Hub).Lock()
	defer core.DeliveryHubMuForTest(r.Hub).Unlock()
	return core.HubGenerationChangeForTest(core.DeliveryHubGenerationForTest(r.Hub)).Seq
}

func (r *HubRig) Settle(t *testing.T) {
	t.Helper()
	head, err := delivery.ChangesHead(t.Context(), r.Database.Pool)
	if err != nil {
		t.Fatalf("read the newest delivery change: %v", err)
	}
	latest := head.Seq
	r.WaitChangeCursor(t, latest)
	r.WaitForEventCursor(t, apitest.EventHead(t, r.Database), "the log's head before the measurement")
	r.waitNothingOwed(t, latest)
}

func (r *HubRig) WaitChangeCursor(t *testing.T, latest int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the hub's change cursor to reach %d, the newest delivery change", latest), func() (int64, bool) {
		seq := r.ChangeCursor()
		return seq, seq >= latest
	})
}

func (r *HubRig) PassQuiet(t *testing.T) {
	t.Helper()
	r.Settle(t)
	r.Clock.Advance(core.ViewQuietForTest)
}

func (r *HubRig) SettlePastQuiet(t *testing.T) {
	t.Helper()
	r.PassQuiet(t)
	r.Settle(t)
}

func (r *HubRig) RequireNothingSentPastQuiet(t *testing.T, conn *FakeLiveConn, after string) {
	t.Helper()
	r.PassQuiet(t)
	r.RequireNothingSent(t, conn, after)
}

func (r *HubRig) waitNothingOwed(t *testing.T, latest int64) {
	t.Helper()
	owed := func() (int64, []string) {
		now, still := r.Clock.Now(), r.Clock.StandsStill()
		core.DeliveryHubMuForTest(r.Hub).Lock()
		defer core.DeliveryHubMuForTest(r.Hub).Unlock()
		generation := core.DeliveryHubGenerationForTest(r.Hub)
		var busy []string
		for key, view := range core.HubGenerationViewsForTest(generation) {
			if what := viewOwes(view, now, still); what != "" {
				busy = append(busy, key+"("+what+")")
			}
		}
		slices.Sort(busy)
		return core.HubGenerationChangeForTest(generation).Seq, busy
	}
	testwait.Until(t, fmt.Sprintf("the hub to owe nothing for the delivery changes through %d (what it still owed)", latest), func() (string, bool) {
		intake := r.IntakeOwes()
		core.DeliveryHubCatchUpNowForTest(r.Hub)
		changeSeq, busy := owed()
		return fmt.Sprintf("change cursor %d of %d, views owing work %v, the intake owes %q", changeSeq, latest, busy, intake),
			intake == "" && changeSeq >= latest && len(busy) == 0
	})
}

func viewOwes(view *core.DeliveryViewForTest, now time.Time, still bool) string {
	if core.DeliveryViewComputingForTest(view) {
		return "computing"
	}
	at, _, due := core.DeliveryViewDueAtForTest(view)
	switch {
	case !due:
		return ""
	case core.DeliveryViewDirtyForTest(view) && !still:
		return "dirty"
	case at.After(now):
		return ""
	case core.DeliveryViewDirtyForTest(view):
		return "dirty and due"
	}
	return "its answer's expiry reached"
}

func (r *HubRig) RequireNothingSent(t *testing.T, conn *FakeLiveConn, after string) {
	t.Helper()
	r.Settle(t)
	conn.Empty(t, after)
}

func (r *HubRig) WaitFreshnessHeard(t *testing.T, what string, matches func(core.DeliveryFreshnessHeardForTest) bool) {
	t.Helper()
	testwait.Until(t, what, func() (apitest.DeliveryFreshnessSnapshot, bool) {
		core.DeliveryHubMuForTest(r.Hub).Lock()
		defer core.DeliveryHubMuForTest(r.Hub).Unlock()
		heard := core.HubGenerationFreshForTest(core.DeliveryHubGenerationForTest(r.Hub))
		if matches(heard) {
			return apitest.DeliveryFreshnessSnapshot{}, true
		}
		return snapshotFreshness(heard), false
	})
}

func snapshotFreshness(heard core.DeliveryFreshnessHeardForTest) apitest.DeliveryFreshnessSnapshot {
	snapshot := apitest.DeliveryFreshnessSnapshot{LastEventAt: "<nil>", LastReconcileAt: "<nil>", LastError: "<nil>", Unfetchable: core.DeliveryFreshnessHeardUnfetchableForTest(&heard)}
	if core.DeliveryFreshnessHeardLastEventAtForTest(&heard) != nil {
		snapshot.LastEventAt = core.DeliveryFreshnessHeardLastEventAtForTest(&heard).String()
	}
	if core.DeliveryFreshnessHeardLastReconcileAtForTest(&heard) != nil {
		snapshot.LastReconcileAt = core.DeliveryFreshnessHeardLastReconcileAtForTest(&heard).String()
	}
	if core.DeliveryFreshnessHeardLastErrorForTest(&heard) != nil {
		snapshot.LastError = *core.DeliveryFreshnessHeardLastErrorForTest(&heard)
	}
	return snapshot
}

func (r *HubRig) inboxHeard() core.HubHeardForTest {
	core.DeliveryHubMuForTest(r.Hub).Lock()
	generation := core.DeliveryHubGenerationForTest(r.Hub)
	core.DeliveryHubMuForTest(r.Hub).Unlock()
	inbox := core.HubGenerationInboxForTest(generation)
	core.HubInboxMuForTest(inbox).Lock()
	defer core.HubInboxMuForTest(inbox).Unlock()
	return *core.HubInboxHeardForTest(inbox)
}

func (r *HubRig) WaitErrorFreeRowInInbox(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		heard := r.inboxHeard()
		return "the hub's inbox holds no freshness row without an error", core.HubHeardErrorFreeRowForTest(&heard)
	})
}

func (r *HubRig) IntakeOwes() string {
	heard := r.inboxHeard()
	switch {
	case core.HubHeardConnectedForTest(&heard):
		return "the catch-up a connected listener is owed"
	case *core.HubHeardChangesForTest(&heard):
		return "a catch-up of the change log"
	case core.HubHeardErrorFreeRowForTest(&heard):
		return "a freshness row without an error"
	case core.HubHeardFreshnessRowForTest(&heard):
		return "a read of the freshness row"
	case *core.HubHeardEventsForTest(&heard):
		return "a read of the event log"
	case r.Count(0, NoteIs("events seeded")) == 0:
		return "its start"
	case len(api.ServerAccessWakeForTest(api.DeliveryHubServerForTest(r.Hub))) > 0, r.Count(0, NoteIs("access check begin")) > r.Count(0, NoteIs("access checked")):
		return "the check of the Legion views' subscribers that an access change woke"
	}
	return ""
}

func (r *HubRig) eventsThrough() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var highest int64
	for _, note := range r.notes {
		if core.DeliveryHubNoteWhatForTest(&note) == "events seeded" || core.DeliveryHubNoteWhatForTest(&note) == "event" {
			highest = max(highest, core.DeliveryHubNoteEventIDForTest(&note))
		}
	}
	return highest
}

func (r *HubRig) EventsApplied(since int) []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var applied []int64
	for _, note := range r.notes[since:] {
		if core.DeliveryHubNoteWhatForTest(&note) == "event" {
			applied = append(applied, core.DeliveryHubNoteEventIDForTest(&note))
		}
	}
	return applied
}

func (r *HubRig) Cursors() (changeSeq, eventCursor int64) {
	return r.ChangeCursor(), r.eventsThrough()
}

func (r *HubRig) WaitForEventCursor(t *testing.T, want int64, what string) {
	t.Helper()
	horizontest.PollInProcess(t, fmt.Sprintf("the hub's event log through %d (%s)", want, what), r.Database, func() bool {
		return r.eventsThrough() >= want
	})
}

func (r *HubRig) IsP0(key string) bool {
	core.DeliveryHubMuForTest(r.Hub).Lock()
	defer core.DeliveryHubMuForTest(r.Hub).Unlock()
	_, p0 := core.HubGenerationP0ForTest(core.DeliveryHubGenerationForTest(r.Hub))[key]
	return p0
}

func (r *HubRig) Mark() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.notes)
}

func (r *HubRig) Count(since int, match func(core.DeliveryHubNoteForTest) bool) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, note := range r.notes[since:] {
		if match(note) {
			n++
		}
	}
	return n
}

func (r *HubRig) WaitFor(t *testing.T, since int, what string, match func(core.DeliveryHubNoteForTest) bool) {
	t.Helper()
	testwait.UntilChanged(t, what+" (a note of the hub's)", func() (string, bool, <-chan struct{}) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.noted == nil {
			r.noted = make(chan struct{})
		}
		for _, note := range r.notes[since:] {
			if match(note) {
				return "", true, r.noted
			}
		}
		return notesSince(r.notes[since:]), false, r.noted
	})
}

func notesSince(notes []core.DeliveryHubNoteForTest) string {
	const shown = 12
	from := max(0, len(notes)-shown)
	described := make([]string, 0, len(notes)-from)
	for _, note := range notes[from:] {
		described = append(described, fmt.Sprintf("%q view=%q cause=%q", core.DeliveryHubNoteWhatForTest(&note), core.DeliveryHubNoteViewForTest(&note), core.DeliveryHubNoteCauseForTest(&note)))
	}
	return fmt.Sprintf("%d notes since the mark, none matching; the last %d: %s", len(notes), len(described), strings.Join(described, "; "))
}

func (r *HubRig) WaitForEvent(t *testing.T, since int, what string, match func(core.DeliveryHubNoteForTest) bool) {
	t.Helper()
	horizontest.PollInProcess(t, what, r.Database, func() bool { return r.Count(since, match) > 0 })
}

// LoseNextAccessCheck closes the connection of the next read of what a reader sees, as it starts, and
// closes lost then.
func LoseNextAccessCheck(gate *storetest.StatementGate) (lost chan struct{}) {
	lost = make(chan struct{})
	gate.Arm(func(query pgx.TraceQueryStartData) bool { return query.SQL == access.VisibleProjectsSQL }, func(ctx context.Context, conn *pgx.Conn) {
		_ = conn.Close(ctx)
		close(lost)
	})
	return lost
}

func RecomputeBegin(cause string) func(core.DeliveryHubNoteForTest) bool {
	return func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && (cause == "" || core.DeliveryHubNoteCauseForTest(&note) == cause)
	}
}

type FakeLiveConn struct {
	Frames chan apitest.SentFrame
	full   atomic.Bool
}

func NewFakeLiveConn() *FakeLiveConn { return &FakeLiveConn{Frames: make(chan apitest.SentFrame, 256)} }

func (c *FakeLiveConn) Send(frame any) bool {
	if c.full.Load() {
		return false
	}
	select {
	case c.Frames <- apitest.SentFrame{Frame: frame, At: time.Now()}:
		return true
	default:
		return false
	}
}

func (c *FakeLiveConn) Next(t *testing.T, what string) any {
	t.Helper()
	return testwait.Receive(t, what, c.Frames).Frame
}

func (c *FakeLiveConn) EventNext(t *testing.T, database *store.Store, what string) any {
	t.Helper()
	return horizontest.WaitInProcess(t, what, c.Frames, database).Frame
}

func (c *FakeLiveConn) Empty(t *testing.T, after string) {
	t.Helper()
	select {
	case sent := <-c.Frames:
		raw, _ := json.Marshal(sent.Frame)
		t.Fatalf("after %s, a frame nobody should be sent: %s", after, raw)
	default:
	}
}

func (c *FakeLiveConn) Snapshot(t *testing.T, sub string) core.DeliveryLiveSnapshot {
	t.Helper()
	frame := c.Next(t, "the snapshot of "+sub)
	snapshot, ok := frame.(core.DeliveryLiveSnapshot)
	if !ok || snapshot.Sub != sub {
		raw, _ := json.Marshal(frame)
		t.Fatalf("frame = %s, want the snapshot of %s", raw, sub)
	}
	return snapshot
}

func (c *FakeLiveConn) Delta(t *testing.T, sub string) core.DeliveryLiveDelta {
	t.Helper()
	delta, _ := c.DeltaSent(t, sub)
	return delta
}

func (c *FakeLiveConn) DeltaSent(t *testing.T, sub string) (core.DeliveryLiveDelta, time.Time) {
	t.Helper()
	sent := testwait.Receive(t, "a delta of "+sub, c.Frames)
	delta, ok := sent.Frame.(core.DeliveryLiveDelta)
	if !ok || delta.Sub != sub {
		raw, _ := json.Marshal(sent.Frame)
		t.Fatalf("frame = %s, want a delta of %s", raw, sub)
	}
	return delta, sent.At
}

func (c *FakeLiveConn) EventDelta(t *testing.T, database *store.Store, sub string) core.DeliveryLiveDelta {
	t.Helper()
	frame := c.EventNext(t, database, "a delta of "+sub)
	delta, ok := frame.(core.DeliveryLiveDelta)
	if !ok || delta.Sub != sub {
		raw, _ := json.Marshal(frame)
		t.Fatalf("frame = %s, want a delta of %s", raw, sub)
	}
	return delta
}

func (c *FakeLiveConn) Refusal(t *testing.T, sub, code string) dispatchwire.LiveError {
	t.Helper()
	frame := c.Next(t, code+" for "+sub)
	refusal, ok := frame.(dispatchwire.LiveError)
	if !ok || refusal.Sub != sub || refusal.Code != code {
		raw, _ := json.Marshal(frame)
		t.Fatalf("frame = %s, want %s for %s", raw, code, sub)
	}
	return refusal
}

func (c *FakeLiveConn) FirstSnapshots(t *testing.T, subs ...string) map[string]core.DeliveryLiveSnapshot {
	t.Helper()
	snapshots := map[string]core.DeliveryLiveSnapshot{}
	for len(snapshots) < len(subs) {
		frame := c.Next(t, "each view's snapshot")
		snapshot, ok := frame.(core.DeliveryLiveSnapshot)
		if _, twice := snapshots[snapshot.Sub]; !ok || twice || !slices.Contains(subs, snapshot.Sub) {
			raw, _ := json.Marshal(frame)
			t.Fatalf("frame = %s, want the first snapshot of one of %v", raw, subs)
		}
		snapshots[snapshot.Sub] = snapshot
		if len(snapshots) > 1 {
			c.Freshness(t, "the verdict after the snapshot of "+snapshot.Sub)
		}
	}
	return snapshots
}

func TimelineRange(from, to time.Time, query string) core.DeliveryLiveView {
	f, tt := from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano)
	return core.DeliveryLiveView{Kind: core.DeliveryLiveTimelineForTest, Window: &core.DeliveryLiveWindow{From: &f, To: &tt}, Query: &query}
}

func MeasuresRange(from, to time.Time, query string) core.DeliveryLiveView {
	view := TimelineRange(from, to, query)
	view.Kind = core.DeliveryLiveMeasuresForTest
	return view
}

func PresetView(kind string, days int, query string) core.DeliveryLiveView {
	return core.DeliveryLiveView{Kind: kind, Window: &core.DeliveryLiveWindow{Preset: &days}, Query: &query}
}

func LivePipelineView(at *time.Time) core.DeliveryLiveView {
	if at == nil {
		return core.DeliveryLiveView{Kind: core.DeliveryLivePipelineForTest}
	}
	s := at.Format(time.RFC3339Nano)
	return core.DeliveryLiveView{Kind: core.DeliveryLivePipelineForTest, At: &s}
}

func SubscribeFrame(sub string, view core.DeliveryLiveView) core.DeliverySubscriptionForTest {
	frame := core.DeliverySubscriptionForTest{Sub: sub, View: view}
	switch {
	case view.Kind == core.LegionBoardViewForTest && view.Project != nil:
		frame.Visible, frame.Caller = []string{*view.Project}, model.BrowserActor("alice")
	case view.Kind == core.LegionIssueViewForTest:
		frame.Caller = model.BrowserActor("alice")
	}
	return frame
}

func FreshViewBody(t *testing.T, handler http.Handler, database *store.Store, kind string, body json.RawMessage, query string) json.RawMessage {
	t.Helper()
	switch kind {
	case core.LegionBoardViewForTest:
		if query != "" {
			t.Fatalf("the board's route reads its path alone, so query %q would be read by nothing", query)
		}
		return apitest.GetBody(t, handler, "/api/v1/projects/"+apitest.LegionBodyProject(t, body)+"/legion/board")
	case core.LegionIssueViewForTest:
		if query != "" {
			t.Fatalf("one issue's Legion route reads its path alone, so query %q would be read by nothing", query)
		}
		var shape struct {
			Issue string `json:"issue"`
		}
		if err := json.Unmarshal(body, &shape); err != nil {
			t.Fatalf("read the legion_issue body's issue: %v", err)
		}
		return apitest.GetBody(t, handler, "/api/v1/issues/"+shape.Issue+"/legion")
	case core.DeliveryLivePipelineForTest:
		if values, err := url.ParseQuery(query); err != nil || len(values) != 1 || values.Get("at") == "" {
			t.Fatalf("a pipeline body names no at, so query must be the view's at=, not %q", query)
		}
		return ReadDeliveryBody(t, database, kind, query)
	}
	var shape struct {
		Window delivery.DeliveryWindowView `json:"window"`
	}
	if err := json.Unmarshal(body, &shape); err != nil {
		t.Fatalf("read the body's window: %v", err)
	}
	window := "from=" + shape.Window.From.Format(time.RFC3339Nano) + "&to=" + shape.Window.To.Format(time.RFC3339Nano)
	if query != "" {
		window += "&" + query
	}
	return ReadDeliveryBody(t, database, kind, window)
}

func RequireLandsOnRead(t *testing.T, handler http.Handler, database *store.Store, kind string, held json.RawMessage, delta core.DeliveryLiveDelta, query string) json.RawMessage {
	t.Helper()
	applied := ApplyLiveDelta(t, kind, held, delta)
	want := MustEncodeLive(t, kind, FreshViewBody(t, handler, database, kind, applied, query))
	if got, wantBody := LiveComparable(t, MustEncodeLive(t, kind, applied)), LiveComparable(t, want); !reflect.DeepEqual(got, wantBody) {
		t.Fatalf("the delta does not land on a fresh read's body:\napplied: %v\nfresh:   %v", got, wantBody)
	}
	return applied
}

func ApplyLiveDelta(t *testing.T, kind string, held json.RawMessage, delta core.DeliveryLiveDelta) json.RawMessage {
	t.Helper()
	applied := LiveApply(t, MustEncodeLive(t, kind, held), delta)
	raw, err := json.Marshal(applied.Body)
	if err != nil {
		t.Fatalf("encode the applied body: %v", err)
	}
	return raw
}

func CreateHubIssue(t *testing.T, handler http.Handler, fields map[string]any) string {
	t.Helper()
	apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "HUB", "name": "Hub"}, "alice")
	body := map[string]any{"project": "HUB"}
	for name, value := range fields {
		body[name] = value
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %v: status = %d, body = %s", fields, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
}

func AppendHubEvent(t *testing.T, rig *HubRig, event model.Event) model.Event {
	t.Helper()
	return AppendHubEvents(t, rig, 1, event)
}

func AppendHubEvents(t *testing.T, rig *HubRig, count int, event model.Event) model.Event {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	var appended model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for range count {
			if err := rig.Deps.Events.QueueAppend(b, event, func(written model.Event) { appended = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append %d %s events: %v", count, event.Type, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %d %s events: %v", count, event.Type, err)
	}
	return appended
}

func (c *FakeLiveConn) Freshness(t *testing.T, what string) core.DeliveryLiveFreshness {
	t.Helper()
	frame := c.Next(t, what)
	fresh, ok := frame.(core.DeliveryLiveFreshness)
	if !ok {
		raw, _ := json.Marshal(frame)
		t.Fatalf("frame = %s, want %s", raw, what)
	}
	return fresh
}

func LegionView(project string) core.DeliveryLiveView {
	return core.DeliveryLiveView{Kind: core.LegionBoardViewForTest, Project: &project}
}
