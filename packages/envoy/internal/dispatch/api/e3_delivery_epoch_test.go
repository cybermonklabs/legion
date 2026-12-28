package api

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// upsertReadPR stores pr with its words read and naming no issue, since a pull request whose words are unread is hidden
// from a reader who does not see every project.
func upsertReadPR(t *testing.T, database *store.Store, pr delivery.DeliveryPullRequest) {
	t.Helper()
	upsertPR(t, database, pr)
	var updated time.Time
	if err := database.Pool.QueryRow(t.Context(), `select updated_at from delivery_pull_requests where repo = $1 and number = $2`, pr.Repo, pr.Number).Scan(&updated); err != nil {
		t.Fatal(err)
	}
	if err := delivery.StoreAttributionInputs(t.Context(), database.Pool, pr.Repo, pr.Number, updated, delivery.AttributionInputs{
		TitleOnlyKeys: []string{}, TitleKeys: []string{}, CitedIssues: []string{}, BranchKeys: []string{},
		CommitKeys: []string{}, BodyTrailerKeys: []string{}, CommitTrailerKeys: []string{}, HeadRepo: new(pr.Repo),
	}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestScopedDeliveryRecomputeRenewsSocketViewerAfterAnAccessNotice(t *testing.T) {
	t.Parallel()
	const bob = "bob@example.com"
	const sub = "timeline"
	database := storetest.Open(t)
	seedPeople(t, database, bob)
	gate := storetest.NewStatementGate()
	database = tracePublicSocketStore(t, database, gate)
	notices := newNoticeHub(database)
	now := time.Now().UTC()
	clock := clocktest.New(now)
	rig := newLiveSocketRig(t, testServerOptions{store: database, notices: notices.hub, clock: clock}, nil)
	hub := rig.hubOnClock(clock)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	createPlainIssue(t, rig.handler, "VAULT")
	makeMessageProjectPrivate(t, rig.served.deps)
	seedHubSettings(t, database)
	first := hubPR(1, now.Add(-3*time.Hour))
	first.IssueKey = &issue
	upsertReadPR(t, database, first)
	notices.run(t)

	watchTimeline := func() <-chan model.Actor {
		seen := make(chan model.Actor, 8)
		gate.Arm(func(query pgx.TraceQueryStartData) bool {
			return strings.Contains(query.SQL, "pr.merged_at < $2 and (ship.ship_at is null or ship.ship_at >= $2)")
		}, func(ctx context.Context, _ *pgx.Conn) {
			reader, _ := model.SocketReader(ctx)
			select {
			case seen <- reader:
			default:
			}
		})
		return seen
	}
	assertViewer := func(phase string, viewer *model.Viewer, canSeeVault bool) {
		t.Helper()
		if viewer == nil || viewer.Person != bob || !viewer.AnyPrivate ||
			!slices.Contains(viewer.Sees, "OPEN") || slices.Contains(viewer.Sees, "VAULT") != canSeeVault {
			t.Fatalf("%s viewer = %+v; want Bob with OPEN, a private project in the deployment, and VAULT access = %t", phase, viewer, canSeeVault)
		}
	}
	assertRead := func(phase string, seen <-chan model.Actor, canSeeVault bool) {
		t.Helper()
		select {
		case reader := <-seen:
			if reader.Kind != "user" || reader.ID != bob {
				t.Fatalf("%s timeline SQL reader = %q %q; want user %q", phase, reader.Kind, reader.ID, bob)
			}
			assertViewer(phase, reader.Viewer, canSeeVault)
		default:
			t.Fatalf("%s timeline frame arrived without an observed waiting-list query", phase)
		}
		// The gate keeps one ended rollback, and the next read's rollback waits until that one is taken.
		if err := testwait.Receive(t, "the "+phase+" timeline read's transaction to end", gate.RolledBack()); err != nil {
			t.Fatalf("end the %s timeline read's transaction: %v", phase, err)
		}
	}

	client := rig.dialBuild(t, "dev", asUser(bob))
	initial := watchTimeline()
	client.send(t, deliverySubscribe(sub, timelineRange(now.Add(-48*time.Hour), now, "")))
	snapshot := client.snapshot(t, sub)
	if _, ok := snapshot.Revs.Items["prs"]["acme/widgets#1"]; !ok {
		t.Fatalf("initial timeline snapshot revisions %v omit acme/widgets#1", snapshot.Revs.Items)
	}
	assertRead("initial", initial, false)
	hub.settle(t)

	epoch := rig.served.socketAccess.Epoch()
	accessWrite(t, database, "grant Bob access to VAULT", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.served.deps.Events, "VAULT", access.PrincipalPerson, bob, model.BrowserActor("alice"))
		return err
	})
	testwait.Receive(t, "the access notice to invalidate the socket epoch", epoch)
	viewer, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor(bob))
	if err != nil {
		t.Fatalf("resolve Bob's grants after the access write: %v", err)
	}
	assertViewer("committed grant", &viewer, true)

	updated := watchTimeline()
	second := hubPR(2, now.Add(-2*time.Hour))
	second.IssueKey = &issue
	upsertReadPR(t, database, second)
	hub.passQuiet(t)
	for {
		frame := client.next(t, "the timeline delta after the access notice")
		if _, ok := frame.(DeliveryLiveFreshness); ok {
			continue
		}
		delta, ok := frame.(DeliveryLiveDelta)
		if !ok || delta.Sub != sub {
			t.Fatalf("frame = %+v; want a delta of %s", frame, sub)
		}
		if got := liveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#2"}) {
			t.Fatalf("timeline delta upserts %v; want acme/widgets#2", got)
		}
		break
	}
	assertRead("post-notice recompute", updated, true)
}

func nextTimelineDelta(t *testing.T, client *socketClient, sub string) DeliveryLiveDelta {
	t.Helper()
	for {
		frame := client.next(t, "a delta of "+sub)
		if _, ok := frame.(DeliveryLiveFreshness); ok {
			continue
		}
		delta, ok := frame.(DeliveryLiveDelta)
		if !ok || delta.Sub != sub {
			t.Fatalf("frame = %+v, want a delta of %s", frame, sub)
		}
		return delta
	}
}

// TestADeliveryViewHidesTheTitleOfAHiddenIssue: a full member outside a private project is sent a timeline without the
// title of its issue, and a member on its access list is sent it. Control: take readerContext out of deliveryHub.read, so
// the server's own work reads the view, and the outsider is sent the title.
func TestADeliveryViewHidesTheTitleOfAHiddenIssue(t *testing.T) {
	t.Parallel()
	const bob, carol = "bob@example.com", "carol@example.com"
	const publicTitle, hiddenTitle = "The roadmap everybody reads", "The merger nobody has announced"
	database := storetest.Open(t)
	seedPeople(t, database, "alice", bob)
	rig := newLiveSocketRig(t, testServerOptions{store: database}, nil)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	patchHubIssue(t, rig.handler, public, map[string]any{"title": publicTitle})
	patchHubIssue(t, rig.handler, hidden, map[string]any{"title": hiddenTitle})
	seedMember(t, database, rig.served.deps, carol, "full", "VAULT")
	makeMessageProjectPrivate(t, rig.served.deps)
	// VAULT's pull request names the repository, which closes it to bob unless a project he sees opens it.
	seedExec(t, database, "let OPEN open the repository", `update projects set default_repo = 'acme/widgets' where key = 'OPEN'`)
	seedHubSettings(t, database)
	now := time.Now().UTC()
	for n, issue := range []string{public, hidden} {
		pr := hubPR(n+1, now.Add(-time.Duration(n+1)*time.Hour))
		pr.IssueKey = &issue
		upsertReadPR(t, database, pr)
	}

	for _, reader := range []struct {
		login      string
		readsVault bool
	}{{bob, false}, {carol, true}} {
		client := rig.dialBuild(t, "dev", asUser(reader.login))
		client.send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
		body := string(client.snapshot(t, "timeline").Body)
		if !strings.Contains(body, publicTitle) {
			t.Errorf("%s's timeline lacks the public issue's title, so it can show nothing of a hidden one: %s", reader.login, body)
		}
		if got := strings.Contains(body, hiddenTitle); got != reader.readsVault {
			t.Errorf("%s's timeline holds the title of VAULT's issue = %t, want %t: %s", reader.login, got, reader.readsVault, body)
		}
	}
}

// TestASharedDeliveryViewSplitsWhenAProjectTurnsPrivate: two people share one view while every project is public. Once a
// project turns private under one of them, the other's page loses the title of its issue. Control: take
// refreshSocketReaders out of the hub's worker, and that page is never sent the title's removal.
func TestASharedDeliveryViewSplitsWhenAProjectTurnsPrivate(t *testing.T) {
	t.Parallel()
	const alice, bob = "alice", "bob@example.com"
	const title, renamed = "The merger nobody has announced", "The merger under its second name"
	database := storetest.Open(t)
	seedPeople(t, database, alice, bob)
	notices := newNoticeHub(database)
	now := time.Now().UTC()
	clock := clocktest.New(now)
	rig := newLiveSocketRig(t, testServerOptions{store: database, notices: notices.hub, clock: clock}, nil)
	hub := rig.hubOnClock(clock)
	issue := createPlainIssue(t, rig.handler, "VAULT")
	patchHubIssue(t, rig.handler, issue, map[string]any{"title": title})
	seedHubSettings(t, database)
	pr := hubPR(1, now.Add(-time.Hour))
	pr.IssueKey = &issue
	upsertPR(t, database, pr)
	notices.run(t)

	clients, opened := map[string]*socketClient{}, map[string]DeliveryLiveSnapshot{}
	for _, login := range []string{alice, bob} {
		clients[login] = rig.dialBuild(t, "dev", asUser(login))
		clients[login].send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
		opened[login] = clients[login].snapshot(t, "timeline")
		if !strings.Contains(string(opened[login].Body), title) {
			t.Fatalf("%s's timeline lacks the title while VAULT is public: %s", login, opened[login].Body)
		}
		hub.settlePastQuiet(t)
	}

	epoch := rig.served.socketAccess.Epoch()
	makeMessageProjectPrivate(t, rig.served.deps)
	testwait.Receive(t, "the notice that VAULT turned private", epoch)
	held := applyLiveDelta(t, deliveryLiveTimeline, opened[bob].Body, nextTimelineDelta(t, clients[bob], "timeline"))
	if strings.Contains(string(held), title) {
		t.Fatalf("Bob's page holds the title of VAULT's issue after VAULT turned private: %s", held)
	}

	patchHubIssue(t, rig.handler, issue, map[string]any{"title": renamed})
	hub.passQuiet(t)
	for held = opened[alice].Body; !strings.Contains(string(held), renamed); {
		held = applyLiveDelta(t, deliveryLiveTimeline, held, nextTimelineDelta(t, clients[alice], "timeline"))
	}
}

// TestAPublicPageGetsTheReadThatAnAccessChangeOvertook: while a view is read for a page, an access change ends the page's
// epoch and a change marks the view again. The page is sent that read at once. Control: let writeDeliveryFrame discard
// each frame of an ended epoch, and the page gets no snapshot.
func TestAPublicPageGetsTheReadThatAnAccessChangeOvertook(t *testing.T) {
	t.Parallel()
	const alice = "alice"
	database := storetest.Open(t)
	seedPeople(t, database, alice)
	gate := storetest.NewStatementGate()
	database = tracePublicSocketStore(t, database, gate)
	now := time.Now().UTC()
	clock := clocktest.New(now)
	rig := newLiveSocketRig(t, testServerOptions{store: database, clock: clock}, nil)
	hub := rig.hubOnClock(clock).hub
	createPlainIssue(t, rig.handler, "OPEN")
	seedHubSettings(t, database)
	upsertPR(t, database, hubPR(1, now.Add(-time.Hour)))

	overtaken := make(chan struct{})
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "pr.merged_at < $2 and (ship.ship_at is null or ship.ship_at >= $2)")
	}, func(context.Context, *pgx.Conn) {
		rig.served.socketAccess.Invalidate()
		hub.mu.Lock()
		hub.dirtyAllLocked(hub.generation, now, deliveryMarkFeed)
		hub.mu.Unlock()
		close(overtaken)
	})
	client := rig.dialBuild(t, "dev", asUser(alice))
	client.send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
	client.snapshot(t, "timeline")
	select {
	case <-overtaken:
	default:
		t.Fatal("the page was sent its snapshot before the access change, so this proves nothing")
	}
}

// TestAPublicPageThatWaitsForAFreshReadIsSentNoOlderOne: a page opens a view that a change has marked, and an access change
// comes before the view is read again. The page's first answer is the fresh read. Control: take `!view.dirty` out of
// answers, and its first answer holds the old title.
func TestAPublicPageThatWaitsForAFreshReadIsSentNoOlderOne(t *testing.T) {
	t.Parallel()
	const alice, bob = "alice", "bob@example.com"
	const title, renamed = "The first name of the issue", "The issue under its second name"
	database := storetest.Open(t)
	seedPeople(t, database, alice, bob)
	now := time.Now().UTC()
	clock := clocktest.New(now)
	rig := newLiveSocketRig(t, testServerOptions{store: database, clock: clock}, nil)
	hub := rig.hubOnClock(clock)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	patchHubIssue(t, rig.handler, issue, map[string]any{"title": title})
	seedHubSettings(t, database)
	upsertPR(t, database, prNaming(1, now.Add(-time.Hour), issue))
	open := func(login string) *socketClient {
		t.Helper()
		client := rig.dialBuild(t, "dev", asUser(login))
		client.send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
		return client
	}
	awaitBothCurrent := func(when string) {
		t.Helper()
		testwait.Until(t, "two pages of one view, each with a current reader, "+when+" (how many there are)", func() (int, bool) {
			hub.hub.mu.Lock()
			defer hub.hub.mu.Unlock()
			current := 0
			for _, view := range hub.hub.generation.views {
				for sub := range view.subs {
					if !epochEnded(sub.readerEpoch) {
						current++
					}
				}
			}
			return current, current == 2 && len(hub.hub.generation.views) == 1
		})
	}

	if body := string(open(alice).snapshot(t, "timeline").Body); !strings.Contains(body, title) {
		t.Fatalf("the first page lacks the issue's title: %s", body)
	}
	hub.settlePastQuiet(t)
	patchHubIssue(t, rig.handler, issue, map[string]any{"title": renamed})
	hub.settle(t)
	waiting := open(bob)
	awaitBothCurrent("once the second page subscribed")
	rig.served.socketAccess.Invalidate()
	awaitBothCurrent("after the access change")
	hub.passQuiet(t)
	if body := string(waiting.snapshot(t, "timeline").Body); !strings.Contains(body, renamed) {
		t.Fatalf("the first answer of a page that waited for a fresh read is an older one: %s", body)
	}
}

// TestAnOpenDeliveryViewNamesAnIssueOfALaterProject: creating a project ends no access epoch, and an
// open page still names the new public project's issues. Control: read the view with the viewer of
// its subscription (readerContext) and the title is missing.
func TestAnOpenDeliveryViewNamesAnIssueOfALaterProject(t *testing.T) {
	t.Parallel()
	const bob, title = "bob@example.com", "The first issue of a new project"
	database := storetest.Open(t)
	seedPeople(t, database, "alice", bob)
	now := time.Now().UTC()
	clock := clocktest.New(now)
	rig := newLiveSocketRig(t, testServerOptions{store: database, clock: clock}, nil)
	hub := rig.hubOnClock(clock)
	createPlainIssue(t, rig.handler, "OPEN")
	seedHubSettings(t, database)
	client := rig.dialBuild(t, "dev", asUser(bob))
	client.send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
	opened := client.snapshot(t, "timeline")
	hub.settle(t)

	issue := createPlainIssue(t, rig.handler, "LATER")
	patchHubIssue(t, rig.handler, issue, map[string]any{"title": title})
	pr := hubPR(1, now.Add(-time.Hour))
	pr.IssueKey = &issue
	upsertPR(t, database, pr)
	hub.passQuiet(t)
	held := applyLiveDelta(t, deliveryLiveTimeline, opened.Body, nextTimelineDelta(t, client, "timeline"))
	if !strings.Contains(string(held), title) {
		t.Fatalf("the open timeline does not name the new project's issue: %s", held)
	}
}

const (
	epochBob       = "bob@example.com"
	epochAliceView = `"Person":"alice"`
	epochBobView   = `"Person":"` + epochBob + `"`
)

// deliveryEpochRig holds three scoped views of two readers: alice's "near", and bob's "near" and "far". Each shows
// pull request 1 of OPEN and pull request 2 of the private VAULT, which bob sees until he loses it.
type deliveryEpochRig struct {
	*liveSocketRig
	hub       *hubRig
	open      string
	noon      time.Time
	clients   map[string]*socketClient
	shown     map[string]map[string]bool
	last      map[string]DeliveryLiveSnapshot
	snapshots map[string]int
	atNote    atomic.Pointer[func(deliveryHubNote)]
	access    atomic.Pointer[<-chan struct{}]
}

func newDeliveryEpochRig(t *testing.T, tracer pgx.QueryTracer, listen func(net.Listener) net.Listener) *deliveryEpochRig {
	t.Helper()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", epochBob)
	if tracer != nil {
		database = tracePublicSocketStore(t, database, tracer)
	}
	noon := noonToday()
	clock := clocktest.New(noon)
	served := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, listen)
	rig := &deliveryEpochRig{
		liveSocketRig: served, hub: served.hubOnClock(clock), noon: noon,
		clients: map[string]*socketClient{}, shown: map[string]map[string]bool{},
		last: map[string]DeliveryLiveSnapshot{}, snapshots: map[string]int{},
	}
	record := rig.hub.hub.observe
	rig.hub.hub.observe = func(note deliveryHubNote) {
		record(note)
		if at := rig.atNote.Load(); at != nil {
			(*at)(note)
		}
	}
	rig.open = createPlainIssue(t, rig.handler, "OPEN")
	vault := createPlainIssue(t, rig.handler, "VAULT")
	makeMessageProjectPrivate(t, rig.served.deps)
	seedMember(t, database, rig.served.deps, epochBob, "full", "VAULT")
	seedHubSettings(t, database)
	rig.merge(t, 1, rig.open)
	rig.merge(t, 2, vault)
	rig.subscribe(t, "alice", "near")
	rig.hub.settleConnected(t)
	rig.subscribe(t, "bob", "near", "far")
	rig.settleAtMost(t, 0, 100, "")
	rig.hub.settlePastQuiet(t)
	rig.settleAtMost(t, 0, 100, "")
	rig.requireShown(t, "at first", map[string][]int{"alice near": {1, 2}, "bob near": {1, 2}, "bob far": {1, 2}})
	return rig
}

func (rig *deliveryEpochRig) subscribe(t *testing.T, person string, subs ...string) {
	t.Helper()
	login := "alice"
	if person == "bob" {
		login = epochBob
	}
	client := rig.dialBuild(t, "dev", asUser(login))
	rig.clients[person] = client
	for _, sub := range subs {
		client.send(t, deliverySubscribe(sub, rig.view(sub)))
	}
}

func (rig *deliveryEpochRig) view(sub string) DeliveryLiveView {
	days := 2
	if sub == "far" {
		days = 3
	}
	return timelineRange(rig.noon.Add(-time.Duration(days)*24*time.Hour), rig.noon, "")
}

func (rig *deliveryEpochRig) merge(t *testing.T, number int, issue string) {
	t.Helper()
	pr := hubPR(number, rig.noon.Add(-time.Duration(number)*time.Hour))
	pr.IssueKey = &issue
	upsertReadPR(t, rig.database, pr)
}

func (rig *deliveryEpochRig) setBobsAccess(project string, sees bool) error {
	ctx := context.Background()
	return pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		write := access.RemovePrincipal
		if sees {
			write = access.AddPrincipal
		}
		_, _, err := write(ctx, tx, rig.served.deps.Events, project, access.PrincipalPerson, epochBob, model.BrowserActor("alice"))
		return err
	})
}

func (rig *deliveryEpochRig) takeBobOff(t *testing.T, project string) {
	t.Helper()
	if err := rig.setBobsAccess(project, false); err != nil {
		t.Fatalf("take bob off %s: %v", project, err)
	}
}

// holdAt holds the hub's worker at its first note that matches, until the returned func is called.
func (rig *deliveryEpochRig) holdAt(t *testing.T, matches func(deliveryHubNote) bool) (<-chan struct{}, func()) {
	t.Helper()
	reached, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, release)
	var first sync.Once
	at := func(note deliveryHubNote) {
		if matches(note) {
			first.Do(func() {
				close(reached)
				<-resume
			})
		}
	}
	rig.atNote.Store(&at)
	return reached, release
}

func (rig *deliveryEpochRig) recomputes(since int, view string) int {
	return rig.hub.count(since, func(note deliveryHubNote) bool {
		return note.what == "recompute begin" && strings.Contains(note.view, view)
	})
}

func (rig *deliveryEpochRig) owing(without string) []string {
	now := rig.hub.clock.Now()
	rig.hub.hub.mu.Lock()
	defer rig.hub.hub.mu.Unlock()
	var owing []string
	for key, view := range rig.hub.hub.generation.views {
		if without != "" && strings.Contains(key, without) {
			continue
		}
		if what := viewOwes(view, now, true); what != "" {
			owing = append(owing, key+": "+what)
		} else if !view.dirty && !view.answers() {
			owing = append(owing, key+": made for another access")
		}
		for sub := range view.subs {
			if epochEnded(sub.readerEpoch) && sub.rereadAt.IsZero() {
				owing = append(owing, key+": a reader of an access that has ended")
			}
		}
	}
	return owing
}

func (rig *deliveryEpochRig) changeAccess() {
	rig.served.socketAccess.Invalidate()
	rig.access.Store(new(rig.served.socketAccess.Epoch()))
}

func (rig *deliveryEpochRig) awaitNothingOwed(t *testing.T, since, limit int, without string) int {
	t.Helper()
	n := testwait.Until(t, "each view made for the present access, or more recomputes than it may cost", func() (int, bool) {
		owing := len(rig.owing(without))
		n := rig.recomputes(since, "")
		return n, n > limit || owing == 0
	})
	if changed := rig.access.Load(); changed != nil && epochEnded(*changed) {
		t.Fatalf("access changed once more than the test changed it, after %d recomputes", n)
	}
	if n > limit {
		t.Fatalf("%d recomputes, want at most %d; the views still owed: %q", n, limit, rig.owing(without))
	}
	return n
}

// settleAtMost takes two empty turns of the sockets in a row, since a frame that a socket discards in the first can be
// answered behind that turn's marker.
func (rig *deliveryEpochRig) settleAtMost(t *testing.T, since, limit int, without string) int {
	t.Helper()
	for empty := 0; ; {
		n := rig.awaitNothingOwed(t, since, limit, without)
		frames := rig.drain(t)
		if frames > 0 || rig.recomputes(since, "") != n || len(rig.owing(without)) > 0 {
			empty = 0
			continue
		}
		if empty++; empty == 2 {
			return n
		}
	}
}

// drain reads each socket up to the refusal of a subscription without a name, and answers how many frames it read.
func (rig *deliveryEpochRig) drain(t *testing.T) int {
	t.Helper()
	frames := 0
	for person, client := range rig.clients {
		client.send(t, deliverySubscribe("", rig.view("near")))
		for marked := false; !marked; {
			switch frame := client.next(t, person+"'s frames before the marker").(type) {
			case LiveError:
				if frame.Sub != "" {
					t.Fatalf("%s was refused: %+v", person, frame)
				}
				marked = true
			case DeliveryLiveFreshness:
			case DeliveryLiveSnapshot:
				frames++
				shown := map[string]bool{}
				for pr := range frame.Revs.Items["prs"] {
					shown[pr] = true
				}
				page := person + " " + frame.Sub
				rig.shown[page], rig.last[page] = shown, frame
				rig.snapshots[page]++
			case DeliveryLiveDelta:
				frames++
				shown := rig.shown[person+" "+frame.Sub]
				if shown == nil {
					t.Fatalf("%s's %s got a delta before any snapshot: %+v", person, frame.Sub, frame)
				}
				for _, pr := range liveUpsertIDs(t, frame, "prs") {
					shown[pr] = true
				}
				for _, pr := range frame.Items["prs"].Remove {
					delete(shown, pr)
				}
			default:
				t.Fatalf("%s got %+v", person, frame)
			}
		}
	}
	return frames
}

func (rig *deliveryEpochRig) requireShown(t *testing.T, when string, want map[string][]int) {
	t.Helper()
	for page, numbers := range want {
		wanted := map[string]bool{}
		for _, number := range numbers {
			wanted["acme/widgets#"+strconv.Itoa(number)] = true
		}
		if held := rig.shown[page]; !maps.Equal(held, wanted) {
			t.Errorf("%s, %s shows %v, want pull requests %v", when, page, held, numbers)
		}
	}
}

func (rig *deliveryEpochRig) requireSnapshots(t *testing.T, want map[string]int) {
	t.Helper()
	for page, n := range want {
		if got := rig.snapshots[page]; got != n {
			t.Errorf("%s got %d snapshots, want %d", page, got, n)
		}
	}
}

// TestAnAccessChangeCostsEachDeliveryViewOneRecompute takes bob off VAULT, or puts him back, while the hub makes a view.
// Control: take presentReader out of dueAt and runDue, and bob's two views are made for the ended access in turn, and
// refused, for as long as the test waits.
func TestAnAccessChangeCostsEachDeliveryViewOneRecompute(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, at string
		changes  int64
	}{
		{name: "one change between the readers' refresh and a view's read", at: "recompute begin", changes: 1},
		{name: "one change in a view's read", at: "recompute position", changes: 1},
		{name: "a change in each of eleven reads", at: "recompute position", changes: 11},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newDeliveryEpochRig(t, nil, nil)
			rig.merge(t, 3, rig.open)
			var changes atomic.Int64
			change := func(note deliveryHubNote) {
				if note.what != tc.at || changes.Load() == tc.changes {
					return
				}
				if err := rig.setBobsAccess("VAULT", changes.Add(1)%2 == 0); err != nil {
					t.Errorf("change bob's access to VAULT: %v", err)
				}
				rig.changeAccess()
			}
			rig.hub.settle(t)
			due := rig.hub.mark()
			rig.atNote.Store(&change)
			rig.hub.clock.Advance(viewQuiet)

			// Each change falls in one recompute, and each of the three views is made once after the last.
			total := rig.settleAtMost(t, due, int(tc.changes)+3, "")
			if n := changes.Load(); n != tc.changes {
				t.Fatalf("access changed %d times, want %d", n, tc.changes)
			}
			if n := rig.recomputes(due, epochAliceView); n > 2 {
				t.Errorf("alice's view was made %d times for one change of its rows, want at most 2: her access did not change", n)
			}
			t.Logf("%d changes of access, three views: %d recomputes", tc.changes, total)
			rig.requireShown(t, "after the change", map[string][]int{"alice near": {1, 2, 3}, "bob near": {1, 3}, "bob far": {1, 3}})
		})
	}
}

// TestAnEndedEpochMakesNoDeliveryViewAgainForAnUnchangedReader: the epoch ends every five seconds while a project is
// private. Control: the change of bob's access after it, which his two views alone are made again for.
func TestAnEndedEpochMakesNoDeliveryViewAgainForAnUnchangedReader(t *testing.T) {
	t.Parallel()
	rig := newDeliveryEpochRig(t, nil, nil)
	ended := rig.hub.mark()
	for range 3 {
		rig.changeAccess()
		rig.settleAtMost(t, ended, 0, "")
	}
	rig.takeBobOff(t, "VAULT")
	rig.changeAccess()
	if n := rig.settleAtMost(t, ended, 2, ""); n != 2 || rig.recomputes(ended, epochAliceView) != 0 {
		t.Errorf("bob's loss of VAULT cost %d recomputes, %d of them alice's; want his two views alone", n, rig.recomputes(ended, epochAliceView))
	}
	rig.requireShown(t, "after bob's loss", map[string][]int{"alice near": {1, 2}, "bob near": {1}, "bob far": {1}})
}

// TestADeliveryViewReadWhileItsReaderLosesAndRegainsAProjectIsMadeAgain: the view's body lacks the project's rows, and
// its reader has at the end the access that the view was first made for. Control: take bodyReader out of answers and out
// of refreshSocketReaders, and bob's page stays without pull request 2.
func TestADeliveryViewReadWhileItsReaderLosesAndRegainsAProjectIsMadeAgain(t *testing.T) {
	t.Parallel()
	rig := newDeliveryEpochRig(t, nil, nil)
	rig.merge(t, 3, rig.open)
	lose := func(note deliveryHubNote) {
		if !strings.Contains(note.view, epochBobView) {
			return
		}
		switch note.what {
		case "recompute position", "recompute read":
			if err := rig.setBobsAccess("VAULT", note.what == "recompute read"); err != nil {
				t.Errorf("change bob's access to VAULT: %v", err)
			}
		}
	}
	rig.hub.settle(t)
	rig.atNote.Store(&lose)
	due := rig.hub.mark()
	rig.hub.clock.Advance(viewQuiet)
	waitUntil(t, "both of bob's views read while he was off VAULT", func() bool {
		return rig.hub.count(due, func(note deliveryHubNote) bool {
			return note.what == "recompute end" && strings.Contains(note.view, epochBobView)
		}) >= 2
	})
	rig.hub.settle(t)
	rig.atNote.Store(nil)
	rig.changeAccess()
	rig.settleAtMost(t, due, 5, "")
	rig.requireShown(t, "once bob has VAULT again", map[string][]int{"alice near": {1, 2, 3}, "bob near": {1, 2, 3}, "bob far": {1, 2, 3}})
}

func TestADeliveryFrameDiscardedAfterItsViewWasMadeAgainCostsNoRecompute(t *testing.T) {
	t.Parallel()
	held := &heldWrites{}
	rig := newDeliveryEpochRig(t, nil, held.listen)
	clear(rig.snapshots)
	held.hold(t)
	for _, number := range []int{3, 4, 5} {
		rig.merge(t, number, rig.open)
		rig.hub.settlePastQuiet(t)
	}
	waitUntil(t, "a write of each socket held", func() bool { return held.waiting.Load() == 2 })
	for _, socket := range rig.sockets(t, 2) {
		if len(socket.queue) < 2 {
			t.Fatalf("%d frames wait behind %s's held write, want at least two", len(socket.queue), socket.caller.ID)
		}
	}
	rig.takeBobOff(t, "VAULT")
	changed := rig.hub.mark()
	rig.changeAccess()
	if n := rig.awaitNothingOwed(t, changed, 2, ""); n != 2 {
		t.Fatalf("%d recomputes behind the held writes, want one for each of bob's two views", n)
	}
	held.release()
	rig.settleAtMost(t, changed, 2, "")
	rig.requireShown(t, "after the change", map[string][]int{"alice near": {1, 2, 3, 4, 5}, "bob near": {1, 3, 4, 5}, "bob far": {1, 3, 4, 5}})
	rig.requireSnapshots(t, map[string]int{"alice near": 0, "bob near": 1, "bob far": 1})
}

func TestADeliverySubscriberWhoseAccessEndsAsItJoinsIsAnsweredFromTheViewAlreadyMade(t *testing.T) {
	t.Parallel()
	rig := newDeliveryEpochRig(t, nil, nil)
	sockets := rig.sockets(t, 2)
	bob := sockets[slices.IndexFunc(sockets, func(socket *liveSocket) bool { return socket.caller.ID == epochBob })]
	reader, epoch, err := rig.served.liveSocketReader(t.Context(), bob)
	if err != nil {
		t.Fatal(err)
	}
	rig.takeBobOff(t, "VAULT")
	changed := rig.hub.mark()
	rig.changeAccess()
	rig.settleAtMost(t, changed, 2, "")
	if !rig.hub.hub.Subscribe(bob, deliverySubscription{Sub: "late", View: rig.view("near"), Caller: reader, readerEpoch: epoch}) {
		t.Fatal("the late subscription was refused")
	}
	rig.settleAtMost(t, changed, 2, "")
	rig.requireShown(t, "after the change", map[string][]int{"bob near": {1}, "bob late": {1}})
}

func TestADeliverySubscriptionResumedAfterItsFrameWasDiscardedIsAnswered(t *testing.T) {
	t.Parallel()
	held := &heldWrites{}
	rig := newDeliveryEpochRig(t, nil, held.listen)
	page := rig.last["bob near"]
	held.hold(t)
	for _, number := range []int{3, 4} {
		rig.merge(t, number, rig.open)
		rig.hub.settlePastQuiet(t)
	}
	waitUntil(t, "a write of each socket held", func() bool { return held.waiting.Load() == 2 })
	rig.clients["bob"].send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "near"})
	waitUntil(t, "bob's page to leave its near view", func() bool {
		rig.hub.hub.mu.Lock()
		defer rig.hub.hub.mu.Unlock()
		pages := 0
		for key, view := range rig.hub.hub.generation.views {
			if strings.Contains(key, epochBobView) {
				pages += len(view.subs)
			}
		}
		return pages == 1
	})
	rig.takeBobOff(t, "VAULT")
	changed := rig.hub.mark()
	rig.changeAccess()
	held.release()
	rig.settleAtMost(t, changed, 1, "")

	resume, err := json.Marshal(DeliveryLiveResume{Seq: page.Seq, Revs: page.Revs})
	if err != nil {
		t.Fatal(err)
	}
	rig.clients["bob"].send(t, LiveSubscribe{
		Type: "subscribe", Sub: "near", View: LiveView{DeliveryLiveView: rig.view("near")}, Resume: resume,
	})
	rig.settleAtMost(t, changed, 2, "")
	rig.requireShown(t, "once it resumed", map[string][]int{"bob near": {1, 3, 4}})
}

// epochBoardRig adds bob's board of OPEN, which shows an issue of OPEN and one of the private CELLAR. Each socket's
// writes are held, with the board's move to "implementing" in the held write and its move to "testing" behind it.
type epochBoardRig struct {
	*deliveryEpochRig
	held   *heldWrites
	cellar string
}

func newEpochBoardRig(t *testing.T) *epochBoardRig {
	t.Helper()
	held := &heldWrites{}
	rig := &epochBoardRig{deliveryEpochRig: newDeliveryEpochRig(t, nil, held.listen), held: held}
	rig.cellar = createPlainIssue(t, rig.handler, "CELLAR")
	seedExec(t, rig.database, "make CELLAR private", `update projects set visibility = 'private', owner = 'alice' where key = 'CELLAR'`)
	seedMember(t, rig.database, rig.served.deps, epochBob, "full", "CELLAR")
	nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.example:13370")
	seedLegionRead(t, rig.database, "OPEN", rig.noon.Add(-time.Minute), "")
	rig.enter(t, "admitted", 3*time.Hour)
	rig.changeAccess()
	rig.clients["bob"].send(t, deliverySubscribe("board", legionView("OPEN")))
	rig.settleAtMost(t, 0, 100, "")
	rig.requireBoard(t, "at first", "admitted", true)
	clear(rig.snapshots)

	held.hold(t)
	rig.enter(t, "implementing", 2*time.Hour)
	rig.enter(t, "testing", time.Hour)
	waitUntil(t, "a frame of the board queued behind the held write of another", func() bool {
		queued := 0
		for _, socket := range rig.served.liveSockets.all() {
			queued += len(socket.queue)
		}
		return held.waiting.Load() == 1 && queued > 0
	})
	return rig
}

func (rig *epochBoardRig) enter(t *testing.T, phase string, ago time.Duration) {
	t.Helper()
	for _, issue := range []string{rig.open, rig.cellar} {
		seedLegionObservation(t, rig.database, "OPEN", issue, legion.FieldPhase, `"`+phase+`"`, rig.noon.Add(-ago))
	}
	heard := rig.hub.mark()
	notifyChannel(t, rig.database, legion.StateChannel, "OPEN")
	rig.hub.waitFor(t, heard, "the notice that the issues entered "+phase, notified(legion.StateChannel, "OPEN"))
	rig.hub.settlePastQuiet(t)
}

func (rig *epochBoardRig) requireBoard(t *testing.T, when, phase string, showsCellar bool) {
	t.Helper()
	var board legionBoardResponse
	if err := json.Unmarshal(rig.last["bob board"].Body, &board); err != nil {
		t.Fatal(err)
	}
	if card, held := legionCardHeld(board, rig.open); !held || card.Phase != phase {
		t.Errorf("%s, bob's board shows %s as %+v (held %t), want it in %s", when, rig.open, card, held, phase)
	}
	if card, held := legionCardHeld(board, rig.cellar); held != showsCellar {
		t.Errorf("%s, bob's board shows %s as %+v (held %t), want held %t", when, rig.cellar, card, held, showsCellar)
	}
}

func (rig *epochBoardRig) requireBoardCost(t *testing.T, since, recomputes int) {
	t.Helper()
	if n := rig.recomputes(since, legionBoardView+"|OPEN|"); n != recomputes {
		t.Errorf("the changes of access cost the board %d recomputes, want %d", n, recomputes)
	}
	rig.requireSnapshots(t, map[string]int{"bob board": 1})
}

func TestALegionBoardIsMadeOnceForEachOfTwoAccessChangesUnderOneNotice(t *testing.T) {
	t.Parallel()
	rig := newEpochBoardRig(t)
	rig.takeBobOff(t, "VAULT")
	reached, release := rig.holdAt(t, func(note deliveryHubNote) bool {
		return note.what == "recompute begin" && strings.HasPrefix(note.view, legionBoardView+"|")
	})
	changed := rig.hub.mark()
	rig.changeAccess()
	testwait.Receive(t, "the board under way for the first change", reached)
	rig.takeBobOff(t, "CELLAR")
	release()
	rig.awaitNothingOwed(t, changed, 4, "")
	rig.held.release()
	rig.settleAtMost(t, changed, 4, "")
	rig.requireBoardCost(t, changed, 2)
	rig.requireBoard(t, "after both changes", "testing", false)
}

func TestALegionBoardIsAnsweredWhereItsReaderRegainsAProjectBeforeTheHubReadsThem(t *testing.T) {
	t.Parallel()
	rig := newEpochBoardRig(t)
	rig.merge(t, 3, rig.open)
	rig.hub.settle(t)
	reached, release := rig.holdAt(t, recomputeBegin(""))
	rig.hub.clock.Advance(viewQuiet)
	testwait.Receive(t, "the hub held in a recompute", reached)
	changed := rig.hub.mark()
	rig.takeBobOff(t, "VAULT")
	rig.changeAccess()
	rig.held.release()
	rig.drain(t)
	if err := rig.setBobsAccess("VAULT", true); err != nil {
		t.Fatal(err)
	}
	rig.changeAccess()
	release()
	rig.settleAtMost(t, changed, 6, "")
	rig.requireBoardCost(t, changed, 0)
	rig.requireBoard(t, "after both changes", "testing", true)
}

type failedViewerReads struct {
	person string
	armed  atomic.Bool
	reads  atomic.Int32
}

func (f *failedViewerReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if !f.armed.Load() || query.SQL != access.VisibleProjectsSQL {
		return ctx
	}
	if person, ok := query.Args[0].(*string); !ok || person == nil || *person != f.person {
		return ctx
	}
	f.reads.Add(1)
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (*failedViewerReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAReaderWhoseAccessCannotBeReadHoldsUpNoOtherDeliveryView(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (rig *deliveryEpochRig, reads *failedViewerReads, changed int, retry time.Time) {
		t.Helper()
		reads = &failedViewerReads{person: "alice"}
		rig = newDeliveryEpochRig(t, reads, nil)
		rig.takeBobOff(t, "VAULT")
		reads.armed.Store(true)
		changed, retry = rig.hub.mark(), rig.hub.clock.Now().Add(deliveryLiveRetry)
		rig.changeAccess()

		rig.settleAtMost(t, changed, 2, epochAliceView)
		rig.requireShown(t, "with alice's access unread", map[string][]int{"alice near": {1, 2}, "bob near": {1}, "bob far": {1}})
		for _, number := range []int{3, 4} {
			rig.merge(t, number, rig.open)
			rig.hub.passQuiet(t)
			rig.settleAtMost(t, changed, 2*(number-1), epochAliceView)
		}
		rig.requireShown(t, "with alice's access unread", map[string][]int{"alice near": {1, 2}, "bob near": {1, 3, 4}, "bob far": {1, 3, 4}})
		if n := reads.reads.Load(); n != 1 {
			t.Errorf("alice's access was read %d times before its retry, want once", n)
		}
		if n := rig.recomputes(changed, epochAliceView); n != 0 {
			t.Errorf("alice's view was made %d times while her access could not be read, want never", n)
		}
		return rig, reads, changed, retry
	}
	t.Run("until its retry reads it", func(t *testing.T) {
		t.Parallel()
		rig, reads, changed, retry := open(t)
		rig.hub.clock.AwaitArmedAt(t, "the retry of alice's access", retry)
		// From here the clock also passes the timed refresh, which ends the epoch by itself.
		rig.access.Store(nil)
		rig.hub.clock.Set(retry)
		testwait.Eventually(t, "alice's access read again at its retry", func() bool { return reads.reads.Load() == 2 })
		again := retry.Add(deliveryLiveRetry)
		rig.hub.clock.AwaitArmedAt(t, "the second retry of alice's access", again)
		if n := rig.recomputes(changed, epochAliceView); n != 0 {
			t.Errorf("alice's view was made %d times before her access was read, want never", n)
		}
		reads.armed.Store(false)
		rig.hub.clock.Set(again)
		rig.settleAtMost(t, changed, 100, "")
		rig.requireShown(t, "once alice's access was read", map[string][]int{"alice near": {1, 2, 3, 4}, "bob near": {1, 3, 4}, "bob far": {1, 3, 4}})
		if n := reads.reads.Load(); n != 2 {
			t.Errorf("alice's access failed %d times, want at the change and at the first retry", n)
		}
	})
	t.Run("until another page of the reader's opens", func(t *testing.T) {
		t.Parallel()
		rig, reads, changed, _ := open(t)
		reads.armed.Store(false)
		rig.subscribe(t, "alice again", "near")
		rig.settleAtMost(t, changed, 7, "")
		rig.requireShown(t, "once another page was open", map[string][]int{"alice near": {1, 2, 3, 4}, "alice again near": {1, 2, 3, 4}})
	})
}
<<<<<<< OURS

func TestAPageWhoseAccessIsReadLateGetsTheBodyOfItsNewDeliveryView(t *testing.T) {
	t.Parallel()
	reads := &failedViewerReads{person: epochCarol, once: true}
	rig := newDeliveryEpochRig(t, reads, nil)
	seedMember(t, rig.database, rig.served.deps, epochCarol, "full", "VAULT")
	rig.subscribe(t, "carol", "near")
	rig.subscribe(t, "carol again", "near")
	rig.hub.settlePastQuiet(t)
	rig.settleAtMost(t, 0, 100, "")
	rig.requireShown(t, "while carol is on VAULT", map[string][]int{"carol near": {1, 2}, "carol again near": {1, 2}})

	rig.takeOff(t, epochCarol, "VAULT")
	reads.armed.Store(true)
	since := rig.hub.mark()
	rig.refresh(t)
	testwait.Eventually(t, "a new view for one of carol's pages", func() bool { return rig.recomputes(since, epochCarol) == 1 })
	rig.settleAtMost(t, since, 1, `"Sees":["OPEN","VAULT"]`)
	if near, again := len(rig.shown["carol near"]), len(rig.shown["carol again near"]); near+again != 3 {
		t.Fatalf("carol's pages show %d and %d pull requests, want one page moved and one whose access was not read", near, again)
	}

	// The epoch ends while the worker is held, so that it reads the late page's access after the body's epoch has ended.
	reached, release := rig.holdAt(t, recomputeBegin(""), func() {})
	rig.subscribe(t, "alice again", "far")
	testwait.Receive(t, "the view of alice's new page under way", reached)
	rig.refresh(t)
	release()
	rig.settleAtMost(t, since, 2, "")
	rig.requireShown(t, "once each access was read", map[string][]int{"carol near": {1}, "carol again near": {1}, "alice again far": {1, 2}})
}

// deliveryInputReads counts the reads of the inputs and fails the next one where a test asks for it. Between has a test
// act where the later of two reads of one body begins, whichever that is.
type deliveryInputReads struct {
	reads    atomic.Int32
	failNext atomic.Bool
	between  atomic.Pointer[betweenReads]
}

// betweenReads leaves out, with ofHeads, a read of the inputs that asks for no pull request.
type betweenReads struct {
	other   string
	ofHeads bool
	act     func()
	mu      sync.Mutex
	first   string
}

func (b *betweenReads) begins(sql string, args []any) {
	if b == nil {
		return
	}
	read := "inputs"
	if sql != deliveryInputsSQL {
		if !strings.Contains(sql, b.other) {
			return
		}
		read = "other"
	} else if heads, _ := args[1].([]string); b.ofHeads && len(heads) == 0 {
		return
	}
	b.mu.Lock()
	act := b.act
	switch b.first {
	case "":
		b.first, act = read, nil
	case read:
		act = nil
	default:
		b.act = nil
	}
	b.mu.Unlock()
	if act != nil {
		act()
	}
}

func (r *deliveryInputReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	r.between.Load().begins(query.SQL, query.Args)
	if query.SQL != deliveryInputsSQL {
		return ctx
	}
	r.reads.Add(1)
	if !r.failNext.CompareAndSwap(true, false) {
		return ctx
	}
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (*deliveryInputReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *deliveryInputReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		r.between.Load().begins(queued.SQL, queued.Arguments)
	}
	return ctx
}

func (*deliveryInputReads) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*deliveryInputReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

const (
	nightSession = "session-of-the-night"
	nightCrew    = "Night crew"
	nightTitle   = "Night shift"
	nightCheck   = "night-check"
)

// titleNightSession returns once the hub has heard the event: heard after a body that hides the title, it would have
// that body made again.
func (rig *deliveryEpochRig) titleNightSession(t *testing.T, project string) {
	t.Helper()
	since := rig.hub.mark()
	titled := appendHubEvent(t, rig.hub, projectOwner("OPEN").event("user_state.updated", model.Actor{
		Kind: "session", ID: nightSession, Project: &project, Origin: &model.ActorOrigin{SessionTitle: nightTitle},
	}, map[string]any{}))
	rig.hub.waitForEvent(t, since, "the titled event on the hub's feed", func(note deliveryHubNote) bool {
		return note.what == "event" && note.eventID == titled.ID
	})
}

// failNightCheck stores a failed check run of a pull request.
func (rig *deliveryEpochRig) failNightCheck(t *testing.T, number int) {
	t.Helper()
	started, done := rig.noon.Add(-2*time.Hour), rig.noon.Add(-time.Hour)
	seedPipelineRun(t, rig.database.Pool, delivery.DeliveryRun{
		RunID: int64(number), Kind: delivery.DeliveryRunKindPRChecks, PRNumber: &number, Event: new("pull_request"),
		StartedAt: started, CompletedAt: &done, Conclusion: new(delivery.DeliveryRunConclusionFailure),
	}, []pipelineFixtureJob{{name: nightCheck, conclusion: "failure", start: started, end: done}})
}

// mergeUnattributed stores a pull request of no issue that was open for 300 minutes.
func (rig *deliveryEpochRig) mergeUnattributed(t *testing.T, number int, merged time.Time) delivery.DeliveryPullRequest {
	t.Helper()
	pr := hubPR(number, merged)
	pr.CreatedAt = new(merged.Add(-300 * time.Minute))
	upsertPR(t, rig.database, pr)
	return pr
}

// mergeUnfetchable stores one that was merged before the window of every view.
func (rig *deliveryEpochRig) mergeUnfetchable(t *testing.T, number int) {
	t.Helper()
	pr := rig.mergeUnattributed(t, number, rig.noon.Add(-10*24*time.Hour))
	if err := delivery.MarkPullRequestUnfetchable(t.Context(), rig.database.Pool, pr.Repo, pr.Number, "gone"); err != nil {
		t.Fatal(err)
	}
}

func (rig *deliveryEpochRig) attribute(t *testing.T, number int, state, issue string) {
	t.Helper()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, rig.served.deps.Events, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: "head-" + strconv.Itoa(number), HeadRef: "work", BaseRef: "main", State: state,
		IssueKey: &issue, AttributionSource: "title", AttributionReason: "the title", AttributionComplete: true,
		URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(number),
	}); err != nil {
		t.Errorf("attribute pull request %d to %s: %v", number, issue, err)
	}
}

func TestATimedRefreshAtWhichNothingChangedMakesNoDeliveryBodyAgain(t *testing.T) {
	t.Parallel()
	reads := &deliveryInputReads{}
	rig := newDeliveryEpochRig(t, reads, nil)
	rig.use(t, store.SessionUse{Session: nightSession, Project: "VAULT", Broker: true, AtEdge: true})
	rig.titleNightSession(t, "OPEN")
	createSessionGroup(t, rig.database, nightCrew, nightSession)
	rig.merge(t, 3, rig.open, nightSession)
	rig.failNightCheck(t, 9)
	rig.attribute(t, 9, "open", rig.vault)
	rig.mergeUnfetchable(t, 4)
	rig.subscribe(t, "carol", "near", "measures", "pipeline")
	rig.follow(t, "alice", "measures", "pipeline")
	rig.follow(t, "bob", "measures", "pipeline")
	rig.hub.settlePastQuiet(t)
	rig.settleAtMost(t, 0, 100, "")

	since, before := rig.hub.mark(), reads.reads.Load()
	for refreshes := range int32(3) {
		rig.titleNightSession(t, "OPEN")
		rig.use(t, store.SessionUse{Session: nightSession, Projects: []string{"USED" + strconv.Itoa(int(refreshes))}, Broker: true, AtEdge: true})
		rig.refresh(t)
		rig.settleAtMost(t, since, 0, "")
		if n := reads.reads.Load() - before; n != refreshes+1 {
			t.Fatalf("%d reads of the inputs of ten views at %d refreshes, want one for each refresh", n, refreshes+1)
		}
	}
	rig.requireShown(t, "after the refreshes", map[string][]int{"alice near": {1, 2, 3}, "bob near": {1, 2, 3}, "carol near": {1, 3}})
}

func TestAHiddenChangeTellsAnOutsiderNothingAtTheTimedRefresh(t *testing.T) {
	t.Parallel()
	rig := newDeliveryEpochRig(t, nil, nil)
	seedExec(t, rig.database, "the private BUNKER", `insert into projects (key, name, default_assignee, visibility) values ('BUNKER', 'Bunker', 'alice', 'private')`)
	rig.use(t, store.SessionUse{Session: nightSession, Project: "VAULT", Broker: true, AtEdge: true})
	rig.merge(t, 3, rig.open, nightSession)
	rig.subscribe(t, "carol", "near", "measures", "pipeline")
	rig.hub.settlePastQuiet(t)
	rig.settleAtMost(t, 0, 100, "")
	rig.subscribe(t, "carol before", "near", "measures", "pipeline")
	rig.settleAtMost(t, 0, 100, "")
	clear(rig.sent)

	since := rig.hub.mark()
	rig.use(t, store.SessionUse{Session: nightSession, Project: "BUNKER", Broker: true})
	rig.refresh(t)
	if n := rig.settleAtMost(t, since, 6, ""); n != 6 {
		t.Fatalf("the refresh after a hidden session moved cost %d recomputes, want one for each of six views", n)
	}
	for page, sent := range rig.sent {
		if strings.HasPrefix(page, "carol") {
			t.Errorf("%s got %q for a change that carol cannot see, want nothing", page, sent)
		}
	}
	rig.subscribe(t, "carol after", "near", "measures", "pipeline")
	rig.settleAtMost(t, since, 6, "")
	for _, sub := range []string{"near", "measures", "pipeline"} {
		before, after := rig.last["carol before "+sub], rig.last["carol after "+sub]
		if len(before.Body) == 0 || !reflect.DeepEqual(before, after) {
			t.Errorf("a new page of %s got\n%s of change %s, want what a page got before the hidden change:\n%s of change %s",
				sub, after.Body, after.Seq, before.Body, before.Seq)
		}
	}
}

func TestADeliveryBodyFollowsEachOfItsInputsAtTheTimedRefresh(t *testing.T) {
	t.Parallel()
	reportedOfVault := store.SessionUse{Session: nightSession, Project: "VAULT", Broker: true, AtEdge: true}
	provenOfOpen := store.SessionUse{Session: nightSession, Person: "alice", Project: "OPEN", Broker: true}
	hideMerged := func(t *testing.T, rig *deliveryEpochRig) {
		rig.attribute(t, 3, "merged", rig.vault)
		rig.hub.settlePastQuiet(t)
	}
	for _, tc := range []struct {
		name, person, sub, text string
		// frames names the frames that show the text on the open page, where the view's own do not.
		frames         string
		shown          bool
		before, change func(*testing.T, *deliveryEpochRig)
		recomputes     int
	}{
		{
			name: "a session of a pull request, left out until it moves", person: "carol", text: nightSession, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.use(t, reportedOfVault)
				rig.merge(t, 3, rig.open, nightSession)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.use(t, provenOfOpen) },
		},
		{
			name: "a group, left out until its hidden member moves", person: "carol", text: nightCrew, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.use(t, reportedOfVault)
				createSessionGroup(t, rig.database, nightCrew, nightSession)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.use(t, provenOfOpen) },
		},
		{
			name: "a group that a hidden session joins, though nothing logs the change", person: "carol", text: nightCrew, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.use(t, reportedOfVault)
				createSessionGroup(t, rig.database, nightCrew, "session-of-the-day")
			},
			change: func(t *testing.T, rig *deliveryEpochRig) {
				seedExec(t, rig.database, "no log of a group's members", `alter table delivery_session_group_members disable trigger delivery_session_group_members_changed`)
				seedExec(t, rig.database, "the hidden member", `insert into delivery_session_group_members (session_id, group_id)
					select $1, id from delivery_session_groups where name = $2`, nightSession, nightCrew)
			},
		},
		{
			name: "a session's title that a credential of a hidden project gives anew", person: "carol", text: nightTitle, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.use(t, provenOfOpen)
				rig.titleNightSession(t, "OPEN")
				rig.merge(t, 3, rig.open, nightSession)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.titleNightSession(t, "VAULT") },
		},
		{
			name: "a hidden project whose key a title already names", person: "carol", text: "NIGHT-7", shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				pr := hubPR(3, rig.noon.Add(-3*time.Hour))
				pr.IssueKey, pr.Title = &rig.open, "feat: ready for NIGHT-7"
				upsertPR(t, rig.database, pr)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) {
				seedExec(t, rig.database, "the private NIGHT", `insert into projects (key, name, default_assignee, visibility) values ('NIGHT', 'Night', 'alice', 'private')`)
			},
		},
		{
			name: "the reader loses a project", person: "bob", text: "feat: change 2", shown: true, recomputes: 2,
			before: func(*testing.T, *deliveryEpochRig) {},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.takeBobOff(t, "VAULT") },
		},
		{
			name: "the reader gets a project", person: "carol", text: "feat: change 2", recomputes: 1,
			before: func(*testing.T, *deliveryEpochRig) {},
			change: func(t *testing.T, rig *deliveryEpochRig) {
				seedMember(t, rig.database, rig.served.deps, epochCarol, "full", "VAULT")
			},
		},
		{
			name: "a check run whose pull request arrives with a hidden issue", person: "carol", sub: "pipeline", text: nightCheck, shown: true, recomputes: 1,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.failNightCheck(t, 9) },
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.attribute(t, 9, "open", rig.vault) },
		},
		{
			name: "a check run, left out until its pull request leaves the hidden issue", person: "carol", sub: "pipeline", text: nightCheck, recomputes: 1,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.failNightCheck(t, 9)
				rig.attribute(t, 9, "open", rig.vault)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.attribute(t, 9, "open", rig.open) },
		},
		{
			name: "a pull request of a timeline that gets a hidden issue", person: "carol", text: "feat: change 3", shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnattributed(t, 3, rig.noon.Add(-3*time.Hour)) },
			change: hideMerged,
		},
		{
			name: "a pull request of a view of measures that gets a hidden issue", person: "carol", sub: "measures", text: `"max_minutes":300`, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnattributed(t, 3, rig.noon.Add(-3*time.Hour)) },
			change: hideMerged,
		},
		{
			name: "a pull request of a pipeline that gets a hidden issue", person: "carol", sub: "pipeline", text: `"max_minutes":300`, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnattributed(t, 3, rig.noon.Add(-3*time.Hour)) },
			change: hideMerged,
		},
		{
			name: "an unfetchable pull request from before the window that gets a hidden issue", person: "carol", sub: "pipeline", frames: "freshness",
			text: `"unfetchable_count":1`, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnfetchable(t, 3) },
			change: hideMerged,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newDeliveryEpochRig(t, nil, nil)
			tc.before(t, rig)
			sub := cmp.Or(tc.sub, "near")
			rig.subscribe(t, "carol", sub)
			rig.hub.settlePastQuiet(t)
			rig.settleAtMost(t, 0, 100, "")
			open, late := tc.person+" "+cmp.Or(tc.frames, sub), tc.person+" again "+sub
			if shown := strings.Contains(rig.sent[open], tc.text); shown != tc.shown {
				t.Fatalf("before the change %s shows %q: %t, want %t; it got %s", open, tc.text, shown, tc.shown, rig.sent[open])
			}
			clear(rig.sent)

			since := rig.hub.mark()
			tc.change(t, rig)
			rig.refresh(t)
			if n := rig.settleAtMost(t, since, tc.recomputes, ""); n != tc.recomputes {
				t.Errorf("the refresh after the change cost %d recomputes, want %d", n, tc.recomputes)
			}
			rig.subscribe(t, tc.person+" again", sub)
			rig.settleAtMost(t, since, tc.recomputes, "")
			for _, page := range []string{open, late} {
				if sent := rig.sent[page]; sent == "" || strings.Contains(sent, tc.text) == tc.shown {
					t.Errorf("one refresh after the change %s got %q, want a frame that shows %q: %t", page, sent, tc.text, !tc.shown)
				}
			}
		})
	}
}

func TestAChangeBetweenTheReadsOfOneDeliveryBodyIsFoundAtTheTimedRefresh(t *testing.T) {
	t.Parallel()
	seenSession := func(t *testing.T, rig *deliveryEpochRig) {
		rig.use(t, store.SessionUse{Session: nightSession, Person: epochBob, Broker: true})
		createSessionGroup(t, rig.database, nightCrew, nightSession)
		rig.merge(t, 3, rig.open, nightSession)
	}
	hideSession := func(t *testing.T, rig *deliveryEpochRig) {
		rig.use(t, store.SessionUse{Session: nightSession, Person: "alice", Project: "VAULT", Projects: []string{"VAULT"}, Broker: true})
	}
	for _, tc := range []struct {
		name, sub, other, text string
		ofHeads                bool
		before, act            func(*testing.T, *deliveryEpochRig)
	}{
		{name: "the sessions that the reader sees", other: access.RosterSessionsSQL, text: nightSession, before: seenSession, act: hideSession},
		{name: "the groups that the reader sees", other: "from delivery_session_groups g", text: nightCrew, before: seenSession, act: hideSession},
		{
			name: "the pull requests of the check runs", sub: "pipeline", other: "select number, issue_key from pull_request_heads", text: nightCheck, ofHeads: true,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.failNightCheck(t, 9) },
			act:    func(t *testing.T, rig *deliveryEpochRig) { rig.attribute(t, 9, "open", rig.vault) },
		},
		{
			name: "the unfetchable pull requests", sub: "pipeline", other: "select issue_key from delivery_pull_requests where unfetchable_at", text: `"unfetchable_count":1`,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnfetchable(t, 3) },
			act:    func(t *testing.T, rig *deliveryEpochRig) { rig.attribute(t, 3, "merged", rig.vault) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := &deliveryInputReads{}
			rig := newDeliveryEpochRig(t, reads, nil)
			tc.before(t, rig)
			sub := cmp.Or(tc.sub, "near")
			rig.subscribe(t, "carol", sub)
			rig.hub.settlePastQuiet(t)
			rig.settleAtMost(t, 0, 100, "")
			if !strings.Contains(rig.sent["carol "+sub], tc.text) {
				t.Fatalf("before the change carol's page does not show %q: %s", tc.text, rig.sent["carol "+sub])
			}

			var acted atomic.Bool
			between := &betweenReads{other: tc.other, ofHeads: tc.ofHeads, act: func() {
				tc.act(t, rig)
				acted.Store(true)
			}}
			at := func(note deliveryHubNote) {
				if !strings.Contains(note.view, epochCarol) {
					return
				}
				switch note.what {
				case "recompute begin":
					reads.between.Store(between)
				case "recompute read":
					reads.between.Store(nil)
				}
			}
			rig.atNote.Store(&at)
			rig.merge(t, 4, rig.open)
			rig.hub.settlePastQuiet(t)
			rig.settleAtMost(t, 0, 100, "")
			if !acted.Load() {
				t.Fatal("nothing changed between the two reads of carol's body")
			}
			rig.refresh(t)
			rig.settleAtMost(t, 0, 100, "")
			rig.subscribe(t, "carol again", sub)
			rig.settleAtMost(t, 0, 100, "")
			if body := rig.sent["carol again "+sub]; body == "" || strings.Contains(body, tc.text) {
				t.Errorf("one refresh after the change a new page of carol's got %q, want a body without %q", body, tc.text)
			}
		})
	}
}

func TestADeliveryBodyWhoseInputsCannotBeReadHoldsUpNoOtherView(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (rig *deliveryEpochRig, since int) {
		t.Helper()
		reads, held := &deliveryInputReads{}, &heldWrites{}
		rig = newDeliveryEpochRig(t, reads, held.listen)
		rig.queueDeliveryFrames(t, held)
		rig.takeBobOff(t, "VAULT")
		since = rig.hub.mark()
		reads.failNext.Store(true)
		rig.refresh(t)
		testwait.Eventually(t, "a read of the inputs that fails", func() bool { return !reads.failNext.Load() })
		held.release()
		rig.settleAtMost(t, since, 2, epochAliceView)
		rig.requireShown(t, "while the inputs of alice's body are unread",
			map[string][]int{"alice near": {1, 2, 3}, "bob near": {1, 3, 4, 5}, "bob far": {1, 3, 4, 5}})
		if n := rig.snapshots["alice near"]; n != 0 {
			t.Errorf("alice's page got %d snapshots of a body whose inputs are unread, want none", n)
		}
		return rig, since
	}
	t.Run("until its retry reads them", func(t *testing.T) {
		t.Parallel()
		rig, since := open(t)
		awaitArmedCountAt(t, rig.hub.clock.fake, "the hub's retry beside the next timed refresh", rig.refreshed.Add(deliveryLiveRetry), 2)
		rig.refresh(t)
		rig.settleAtMost(t, since, 2, "")
		rig.requireShown(t, "once the inputs were read", map[string][]int{"alice near": {1, 2, 3, 4, 5}})
		if n := rig.recomputes(since, epochAliceView); n != 0 {
			t.Errorf("alice's unchanged view was made %d times, want never", n)
		}
	})
	t.Run("until another page of the reader's opens", func(t *testing.T) {
		t.Parallel()
		rig, since := open(t)
		rig.subscribe(t, "alice again", "near")
		rig.settleAtMost(t, since, 3, "")
		rig.requireShown(t, "once another page was open", map[string][]int{"alice near": {1, 2, 3, 4, 5}, "alice again near": {1, 2, 3, 4, 5}})
	})
}

func nextTimelineDelta(t *testing.T, client *socketClient, sub string) DeliveryLiveDelta {
	t.Helper()
	for {
		frame := client.next(t, "a delta of "+sub)
		if _, ok := frame.(DeliveryLiveFreshness); ok {
			continue
		}
		delta, ok := frame.(DeliveryLiveDelta)
		if !ok || delta.Sub != sub {
			t.Fatalf("frame = %+v, want a delta of %s", frame, sub)
		}
		return delta
	}
}

// TestADeliveryViewHidesTheTitleOfAHiddenIssue: a full member outside a private project is sent a timeline without the
// title of its issue, and a member on its access list is sent it. Control: take readerContext out of deliveryHub.read, so
// the server's own work reads the view, and the outsider is sent the title.
func TestADeliveryViewHidesTheTitleOfAHiddenIssue(t *testing.T) {
	t.Parallel()
	const bob, carol = "bob@example.com", "carol@example.com"
	const publicTitle, hiddenTitle = "The roadmap everybody reads", "The merger nobody has announced"
	database := storetest.Open(t)
	seedPeople(t, database, "alice", bob)
	rig := newLiveSocketRig(t, testServerOptions{store: database}, nil)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	patchHubIssue(t, rig.handler, public, map[string]any{"title": publicTitle})
	patchHubIssue(t, rig.handler, hidden, map[string]any{"title": hiddenTitle})
	seedMember(t, database, rig.served.deps, carol, "full", "VAULT")
	makeMessageProjectPrivate(t, rig.served.deps)
	seedHubSettings(t, database)
	now := time.Now().UTC()
	for n, issue := range []string{public, hidden} {
		pr := hubPR(n+1, now.Add(-time.Duration(n+1)*time.Hour))
		pr.IssueKey = &issue
		upsertPR(t, database, pr)
	}

	for _, reader := range []struct {
		login      string
		readsVault bool
	}{{bob, false}, {carol, true}} {
		client := rig.dialBuild(t, "dev", asUser(reader.login))
		client.send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
		body := string(client.snapshot(t, "timeline").Body)
		if !strings.Contains(body, publicTitle) {
			t.Errorf("%s's timeline lacks the public issue's title, so it can show nothing of a hidden one: %s", reader.login, body)
		}
		if got := strings.Contains(body, hiddenTitle); got != reader.readsVault {
			t.Errorf("%s's timeline holds the title of VAULT's issue = %t, want %t: %s", reader.login, got, reader.readsVault, body)
		}
	}
}

// TestASharedDeliveryViewSplitsWhenAProjectTurnsPrivate: two people share one view while every project is public. Once a
// project turns private under one of them, the other's page loses the title of its issue. Control: take
// refreshSocketReaders out of the hub's worker, and that page is never sent the title's removal.
func TestASharedDeliveryViewSplitsWhenAProjectTurnsPrivate(t *testing.T) {
	t.Parallel()
	const alice, bob = "alice", "bob@example.com"
	const title, renamed = "The merger nobody has announced", "The merger under its second name"
	database := storetest.Open(t)
	seedPeople(t, database, alice, bob)
	notices := newNoticeHub(database)
	now := time.Now().UTC()
	clock := clocktest.New(now)
	rig := newLiveSocketRig(t, testServerOptions{store: database, notices: notices.hub, clock: clock}, nil)
	hub := rig.hubOnClock(clock)
	issue := createPlainIssue(t, rig.handler, "VAULT")
	patchHubIssue(t, rig.handler, issue, map[string]any{"title": title})
	seedHubSettings(t, database)
	pr := hubPR(1, now.Add(-time.Hour))
	pr.IssueKey = &issue
	upsertPR(t, database, pr)
	notices.run(t)

	clients, opened := map[string]*socketClient{}, map[string]DeliveryLiveSnapshot{}
	for _, login := range []string{alice, bob} {
		clients[login] = rig.dialBuild(t, "dev", asUser(login))
		clients[login].send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
		opened[login] = clients[login].snapshot(t, "timeline")
		if !strings.Contains(string(opened[login].Body), title) {
			t.Fatalf("%s's timeline lacks the title while VAULT is public: %s", login, opened[login].Body)
		}
		hub.settlePastQuiet(t)
	}

	epoch := rig.served.socketAccess.Epoch()
	makeMessageProjectPrivate(t, rig.served.deps)
	testwait.Receive(t, "the notice that VAULT turned private", epoch)
	pageAfter := func(login string, held json.RawMessage) json.RawMessage {
		t.Helper()
		switch frame := clients[login].next(t, login+"'s changed timeline").(type) {
		case DeliveryLiveSnapshot:
			return frame.Body
		case DeliveryLiveDelta:
			return applyLiveDelta(t, deliveryLiveTimeline, held, frame)
		}
		return held
	}
	for held := opened[bob].Body; strings.Contains(string(held), title); {
		held = pageAfter(bob, held)
	}

	patchHubIssue(t, rig.handler, issue, map[string]any{"title": renamed})
	hub.passQuiet(t)
	for held := opened[alice].Body; !strings.Contains(string(held), renamed); {
		held = pageAfter(alice, held)
	}
}

// TestAPublicPageGetsTheReadThatAnAccessChangeOvertook: while a view is read for a page, an access change ends the page's
// epoch and a change marks the view again. The page is sent that read at once. Control: let renewReaderLocked answer from
// an unmarked view alone, and the page gets no snapshot.
func TestAPublicPageGetsTheReadThatAnAccessChangeOvertook(t *testing.T) {
	t.Parallel()
	const alice = "alice"
	database := storetest.Open(t)
	seedPeople(t, database, alice)
	gate := storetest.NewStatementGate()
	database = tracePublicSocketStore(t, database, gate)
	now := time.Now().UTC()
	clock := clocktest.New(now)
	rig := newLiveSocketRig(t, testServerOptions{store: database, clock: clock}, nil)
	hub := rig.hubOnClock(clock).hub
	createPlainIssue(t, rig.handler, "OPEN")
	seedHubSettings(t, database)
	upsertPR(t, database, hubPR(1, now.Add(-time.Hour)))

	overtaken := make(chan struct{})
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "pr.merged_at < $2 and (ship.ship_at is null or ship.ship_at >= $2)")
	}, func(context.Context, *pgx.Conn) {
		rig.served.socketAccess.Invalidate()
		hub.mu.Lock()
		hub.dirtyAllLocked(hub.generation, now, deliveryMarkFeed)
		hub.mu.Unlock()
		close(overtaken)
	})
	client := rig.dialBuild(t, "dev", asUser(alice))
	client.send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
	client.snapshot(t, "timeline")
	select {
	case <-overtaken:
	default:
		t.Fatal("the page was sent its snapshot before the access change, so this proves nothing")
	}
}

// TestAPublicPageThatWaitsForAFreshReadIsSentNoOlderOne: a page opens a view that a change has marked, and an access change
// comes before the view is read again. The page's first answer is the fresh read. Control: let renewReaderLocked answer
// a page from which nothing was withheld, and its first answer holds the old title.
func TestAPublicPageThatWaitsForAFreshReadIsSentNoOlderOne(t *testing.T) {
	t.Parallel()
	const alice, bob = "alice", "bob@example.com"
	const title, renamed = "The first name of the issue", "The issue under its second name"
	database := storetest.Open(t)
	seedPeople(t, database, alice, bob)
	now := time.Now().UTC()
	clock := clocktest.New(now)
	rig := newLiveSocketRig(t, testServerOptions{store: database, clock: clock}, nil)
	hub := rig.hubOnClock(clock)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	patchHubIssue(t, rig.handler, issue, map[string]any{"title": title})
	seedHubSettings(t, database)
	upsertPR(t, database, prNaming(1, now.Add(-time.Hour), issue))
	open := func(login string) *socketClient {
		t.Helper()
		client := rig.dialBuild(t, "dev", asUser(login))
		client.send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
		return client
	}
	awaitBothCurrent := func(when string) {
		t.Helper()
		testwait.Until(t, "two pages of one view, each with a current reader, "+when+" (how many there are)", func() (int, bool) {
			hub.hub.mu.Lock()
			defer hub.hub.mu.Unlock()
			current := 0
			for _, view := range hub.hub.generation.views {
				for sub := range view.subs {
					if !epochEnded(sub.readerEpoch) {
						current++
					}
				}
			}
			return current, current == 2 && len(hub.hub.generation.views) == 1
		})
	}

	if body := string(open(alice).snapshot(t, "timeline").Body); !strings.Contains(body, title) {
		t.Fatalf("the first page lacks the issue's title: %s", body)
	}
	hub.settlePastQuiet(t)
	patchHubIssue(t, rig.handler, issue, map[string]any{"title": renamed})
	hub.settle(t)
	waiting := open(bob)
	awaitBothCurrent("once the second page subscribed")
	rig.served.socketAccess.Invalidate()
	awaitBothCurrent("after the access change")
	hub.passQuiet(t)
	if body := string(waiting.snapshot(t, "timeline").Body); !strings.Contains(body, renamed) {
		t.Fatalf("the first answer of a page that waited for a fresh read is an older one: %s", body)
	}
}

// TestAnOpenDeliveryViewNamesAnIssueOfALaterProject: creating a project ends no access epoch, and an
// open page still names the new public project's issues. Control: read the view with the viewer of
// its subscription (readerContext) and the title is missing.
func TestAnOpenDeliveryViewNamesAnIssueOfALaterProject(t *testing.T) {
	t.Parallel()
	const bob, title = "bob@example.com", "The first issue of a new project"
	database := storetest.Open(t)
	seedPeople(t, database, "alice", bob)
	now := time.Now().UTC()
	clock := clocktest.New(now)
	rig := newLiveSocketRig(t, testServerOptions{store: database, clock: clock}, nil)
	hub := rig.hubOnClock(clock)
	createPlainIssue(t, rig.handler, "OPEN")
	seedHubSettings(t, database)
	client := rig.dialBuild(t, "dev", asUser(bob))
	client.send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
	opened := client.snapshot(t, "timeline")
	hub.settle(t)

	issue := createPlainIssue(t, rig.handler, "LATER")
	patchHubIssue(t, rig.handler, issue, map[string]any{"title": title})
	pr := hubPR(1, now.Add(-time.Hour))
	pr.IssueKey = &issue
	upsertPR(t, database, pr)
	hub.passQuiet(t)
	held := applyLiveDelta(t, deliveryLiveTimeline, opened.Body, nextTimelineDelta(t, client, "timeline"))
	if !strings.Contains(string(held), title) {
		t.Fatalf("the open timeline does not name the new project's issue: %s", held)
	}
}
||||||| BASE

func TestAPageWhoseAccessIsReadLateGetsTheBodyOfItsNewDeliveryView(t *testing.T) {
	t.Parallel()
	reads := &failedViewerReads{person: epochCarol, once: true}
	rig := newDeliveryEpochRig(t, reads, nil)
	seedMember(t, rig.database, rig.served.deps, epochCarol, "full", "VAULT")
	rig.subscribe(t, "carol", "near")
	rig.subscribe(t, "carol again", "near")
	rig.hub.settlePastQuiet(t)
	rig.settleAtMost(t, 0, 100, "")
	rig.requireShown(t, "while carol is on VAULT", map[string][]int{"carol near": {1, 2}, "carol again near": {1, 2}})

	rig.takeOff(t, epochCarol, "VAULT")
	reads.armed.Store(true)
	since := rig.hub.mark()
	rig.refresh(t)
	testwait.Eventually(t, "a new view for one of carol's pages", func() bool { return rig.recomputes(since, epochCarol) == 1 })
	rig.settleAtMost(t, since, 1, `"Sees":["OPEN","VAULT"]`)
	if near, again := len(rig.shown["carol near"]), len(rig.shown["carol again near"]); near+again != 3 {
		t.Fatalf("carol's pages show %d and %d pull requests, want one page moved and one whose access was not read", near, again)
	}

	// The epoch ends while the worker is held, so that it reads the late page's access after the body's epoch has ended.
	reached, release := rig.holdAt(t, recomputeBegin(""), func() {})
	rig.subscribe(t, "alice again", "far")
	testwait.Receive(t, "the view of alice's new page under way", reached)
	rig.refresh(t)
	release()
	rig.settleAtMost(t, since, 2, "")
	rig.requireShown(t, "once each access was read", map[string][]int{"carol near": {1}, "carol again near": {1}, "alice again far": {1, 2}})
}

// deliveryInputReads counts the reads of the inputs and fails the next one where a test asks for it. Between has a test
// act where the later of two reads of one body begins, whichever that is.
type deliveryInputReads struct {
	reads    atomic.Int32
	failNext atomic.Bool
	between  atomic.Pointer[betweenReads]
}

// betweenReads leaves out, with ofHeads, a read of the inputs that asks for no pull request.
type betweenReads struct {
	other   string
	ofHeads bool
	act     func()
	mu      sync.Mutex
	first   string
}

func (b *betweenReads) begins(sql string, args []any) {
	if b == nil {
		return
	}
	read := "inputs"
	if sql != deliveryInputsSQL {
		if !strings.Contains(sql, b.other) {
			return
		}
		read = "other"
	} else if heads, _ := args[1].([]string); b.ofHeads && len(heads) == 0 {
		return
	}
	b.mu.Lock()
	act := b.act
	switch b.first {
	case "":
		b.first, act = read, nil
	case read:
		act = nil
	default:
		b.act = nil
	}
	b.mu.Unlock()
	if act != nil {
		act()
	}
}

func (r *deliveryInputReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	r.between.Load().begins(query.SQL, query.Args)
	if query.SQL != deliveryInputsSQL {
		return ctx
	}
	r.reads.Add(1)
	if !r.failNext.CompareAndSwap(true, false) {
		return ctx
	}
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (*deliveryInputReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *deliveryInputReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		r.between.Load().begins(queued.SQL, queued.Arguments)
	}
	return ctx
}

func (*deliveryInputReads) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*deliveryInputReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

const (
	nightSession = "session-of-the-night"
	nightCrew    = "Night crew"
	nightTitle   = "Night shift"
	nightCheck   = "night-check"
)

// titleNightSession returns once the hub has heard the event: heard after a body that hides the title, it would have
// that body made again.
func (rig *deliveryEpochRig) titleNightSession(t *testing.T, project string) {
	t.Helper()
	since := rig.hub.mark()
	titled := appendHubEvent(t, rig.hub, projectOwner("OPEN").event("user_state.updated", model.Actor{
		Kind: "session", ID: nightSession, Project: &project, Origin: &model.ActorOrigin{SessionTitle: nightTitle},
	}, map[string]any{}))
	rig.hub.waitForEvent(t, since, "the titled event on the hub's feed", func(note deliveryHubNote) bool {
		return note.what == "event" && note.eventID == titled.ID
	})
}

// failNightCheck stores a failed check run of a pull request.
func (rig *deliveryEpochRig) failNightCheck(t *testing.T, number int) {
	t.Helper()
	started, done := rig.noon.Add(-2*time.Hour), rig.noon.Add(-time.Hour)
	seedPipelineRun(t, rig.database.Pool, delivery.DeliveryRun{
		RunID: int64(number), Kind: delivery.DeliveryRunKindPRChecks, PRNumber: &number, Event: new("pull_request"),
		StartedAt: started, CompletedAt: &done, Conclusion: new(delivery.DeliveryRunConclusionFailure),
	}, []pipelineFixtureJob{{name: nightCheck, conclusion: "failure", start: started, end: done}})
}

// mergeUnattributed stores a pull request of no issue that was open for 300 minutes.
func (rig *deliveryEpochRig) mergeUnattributed(t *testing.T, number int, merged time.Time) delivery.DeliveryPullRequest {
	t.Helper()
	pr := hubPR(number, merged)
	pr.CreatedAt = new(merged.Add(-300 * time.Minute))
	upsertPR(t, rig.database, pr)
	return pr
}

// mergeUnfetchable stores one that was merged before the window of every view.
func (rig *deliveryEpochRig) mergeUnfetchable(t *testing.T, number int) {
	t.Helper()
	pr := rig.mergeUnattributed(t, number, rig.noon.Add(-10*24*time.Hour))
	if err := delivery.MarkPullRequestUnfetchable(t.Context(), rig.database.Pool, pr.Repo, pr.Number, "gone"); err != nil {
		t.Fatal(err)
	}
}

func (rig *deliveryEpochRig) attribute(t *testing.T, number int, state, issue string) {
	t.Helper()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, rig.served.deps.Events, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: "head-" + strconv.Itoa(number), HeadRef: "work", BaseRef: "main", State: state,
		IssueKey: &issue, AttributionSource: "title", AttributionReason: "the title", AttributionComplete: true,
		URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(number),
	}); err != nil {
		t.Errorf("attribute pull request %d to %s: %v", number, issue, err)
	}
}

func TestATimedRefreshAtWhichNothingChangedMakesNoDeliveryBodyAgain(t *testing.T) {
	t.Parallel()
	reads := &deliveryInputReads{}
	rig := newDeliveryEpochRig(t, reads, nil)
	rig.use(t, store.SessionUse{Session: nightSession, Project: "VAULT", Broker: true, AtEdge: true})
	rig.titleNightSession(t, "OPEN")
	createSessionGroup(t, rig.database, nightCrew, nightSession)
	rig.merge(t, 3, rig.open, nightSession)
	rig.failNightCheck(t, 9)
	rig.attribute(t, 9, "open", rig.vault)
	rig.mergeUnfetchable(t, 4)
	rig.subscribe(t, "carol", "near", "measures", "pipeline")
	rig.follow(t, "alice", "measures", "pipeline")
	rig.follow(t, "bob", "measures", "pipeline")
	rig.hub.settlePastQuiet(t)
	rig.settleAtMost(t, 0, 100, "")

	since, before := rig.hub.mark(), reads.reads.Load()
	for refreshes := range int32(3) {
		rig.titleNightSession(t, "OPEN")
		rig.use(t, store.SessionUse{Session: nightSession, Projects: []string{"USED" + strconv.Itoa(int(refreshes))}, Broker: true, AtEdge: true})
		rig.refresh(t)
		rig.settleAtMost(t, since, 0, "")
		if n := reads.reads.Load() - before; n != refreshes+1 {
			t.Fatalf("%d reads of the inputs of ten views at %d refreshes, want one for each refresh", n, refreshes+1)
		}
	}
	rig.requireShown(t, "after the refreshes", map[string][]int{"alice near": {1, 2, 3}, "bob near": {1, 2, 3}, "carol near": {1, 3}})
}

func TestAHiddenChangeTellsAnOutsiderNothingAtTheTimedRefresh(t *testing.T) {
	t.Parallel()
	rig := newDeliveryEpochRig(t, nil, nil)
	seedExec(t, rig.database, "the private BUNKER", `insert into projects (key, name, default_assignee, visibility) values ('BUNKER', 'Bunker', 'alice', 'private')`)
	rig.use(t, store.SessionUse{Session: nightSession, Project: "VAULT", Broker: true, AtEdge: true})
	rig.merge(t, 3, rig.open, nightSession)
	rig.subscribe(t, "carol", "near", "measures", "pipeline")
	rig.hub.settlePastQuiet(t)
	rig.settleAtMost(t, 0, 100, "")
	rig.subscribe(t, "carol before", "near", "measures", "pipeline")
	rig.settleAtMost(t, 0, 100, "")
	clear(rig.sent)

	since := rig.hub.mark()
	rig.use(t, store.SessionUse{Session: nightSession, Project: "BUNKER", Broker: true})
	rig.refresh(t)
	if n := rig.settleAtMost(t, since, 6, ""); n != 6 {
		t.Fatalf("the refresh after a hidden session moved cost %d recomputes, want one for each of six views", n)
	}
	for page, sent := range rig.sent {
		if strings.HasPrefix(page, "carol") {
			t.Errorf("%s got %q for a change that carol cannot see, want nothing", page, sent)
		}
	}
	rig.subscribe(t, "carol after", "near", "measures", "pipeline")
	rig.settleAtMost(t, since, 6, "")
	for _, sub := range []string{"near", "measures", "pipeline"} {
		before, after := rig.last["carol before "+sub], rig.last["carol after "+sub]
		if len(before.Body) == 0 || !reflect.DeepEqual(before, after) {
			t.Errorf("a new page of %s got\n%s of change %s, want what a page got before the hidden change:\n%s of change %s",
				sub, after.Body, after.Seq, before.Body, before.Seq)
		}
	}
}

func TestADeliveryBodyFollowsEachOfItsInputsAtTheTimedRefresh(t *testing.T) {
	t.Parallel()
	reportedOfVault := store.SessionUse{Session: nightSession, Project: "VAULT", Broker: true, AtEdge: true}
	provenOfOpen := store.SessionUse{Session: nightSession, Person: "alice", Project: "OPEN", Broker: true}
	hideMerged := func(t *testing.T, rig *deliveryEpochRig) {
		rig.attribute(t, 3, "merged", rig.vault)
		rig.hub.settlePastQuiet(t)
	}
	for _, tc := range []struct {
		name, person, sub, text string
		// frames names the frames that show the text on the open page, where the view's own do not.
		frames         string
		shown          bool
		before, change func(*testing.T, *deliveryEpochRig)
		recomputes     int
	}{
		{
			name: "a session of a pull request, left out until it moves", person: "carol", text: nightSession, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.use(t, reportedOfVault)
				rig.merge(t, 3, rig.open, nightSession)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.use(t, provenOfOpen) },
		},
		{
			name: "a group, left out until its hidden member moves", person: "carol", text: nightCrew, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.use(t, reportedOfVault)
				createSessionGroup(t, rig.database, nightCrew, nightSession)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.use(t, provenOfOpen) },
		},
		{
			name: "a group that a hidden session joins, though nothing logs the change", person: "carol", text: nightCrew, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.use(t, reportedOfVault)
				createSessionGroup(t, rig.database, nightCrew, "session-of-the-day")
			},
			change: func(t *testing.T, rig *deliveryEpochRig) {
				seedExec(t, rig.database, "no log of a group's members", `alter table delivery_session_group_members disable trigger delivery_session_group_members_changed`)
				seedExec(t, rig.database, "the hidden member", `insert into delivery_session_group_members (session_id, group_id)
					select $1, id from delivery_session_groups where name = $2`, nightSession, nightCrew)
			},
		},
		{
			name: "a session's title that a credential of a hidden project gives anew", person: "carol", text: nightTitle, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.use(t, provenOfOpen)
				rig.titleNightSession(t, "OPEN")
				rig.merge(t, 3, rig.open, nightSession)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.titleNightSession(t, "VAULT") },
		},
		{
			name: "a hidden project whose key a title already names", person: "carol", text: "NIGHT-7", shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				pr := hubPR(3, rig.noon.Add(-3*time.Hour))
				pr.IssueKey, pr.Title = &rig.open, "feat: ready for NIGHT-7"
				upsertPR(t, rig.database, pr)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) {
				seedExec(t, rig.database, "the private NIGHT", `insert into projects (key, name, default_assignee, visibility) values ('NIGHT', 'Night', 'alice', 'private')`)
			},
		},
		{
			name: "the reader loses a project", person: "bob", text: "feat: change 2", shown: true, recomputes: 2,
			before: func(*testing.T, *deliveryEpochRig) {},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.takeBobOff(t, "VAULT") },
		},
		{
			name: "the reader gets a project", person: "carol", text: "feat: change 2", recomputes: 1,
			before: func(*testing.T, *deliveryEpochRig) {},
			change: func(t *testing.T, rig *deliveryEpochRig) {
				seedMember(t, rig.database, rig.served.deps, epochCarol, "full", "VAULT")
			},
		},
		{
			name: "a check run whose pull request arrives with a hidden issue", person: "carol", sub: "pipeline", text: nightCheck, shown: true, recomputes: 1,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.failNightCheck(t, 9) },
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.attribute(t, 9, "open", rig.vault) },
		},
		{
			name: "a check run, left out until its pull request leaves the hidden issue", person: "carol", sub: "pipeline", text: nightCheck, recomputes: 1,
			before: func(t *testing.T, rig *deliveryEpochRig) {
				rig.failNightCheck(t, 9)
				rig.attribute(t, 9, "open", rig.vault)
			},
			change: func(t *testing.T, rig *deliveryEpochRig) { rig.attribute(t, 9, "open", rig.open) },
		},
		{
			name: "a pull request of a timeline that gets a hidden issue", person: "carol", text: "feat: change 3", shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnattributed(t, 3, rig.noon.Add(-3*time.Hour)) },
			change: hideMerged,
		},
		{
			name: "a pull request of a view of measures that gets a hidden issue", person: "carol", sub: "measures", text: `"max_minutes":300`, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnattributed(t, 3, rig.noon.Add(-3*time.Hour)) },
			change: hideMerged,
		},
		{
			name: "a pull request of a pipeline that gets a hidden issue", person: "carol", sub: "pipeline", text: `"max_minutes":300`, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnattributed(t, 3, rig.noon.Add(-3*time.Hour)) },
			change: hideMerged,
		},
		{
			name: "an unfetchable pull request from before the window that gets a hidden issue", person: "carol", sub: "pipeline", frames: "freshness",
			text: `"unfetchable_count":1`, shown: true, recomputes: 4,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnfetchable(t, 3) },
			change: hideMerged,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newDeliveryEpochRig(t, nil, nil)
			tc.before(t, rig)
			sub := cmp.Or(tc.sub, "near")
			rig.subscribe(t, "carol", sub)
			rig.hub.settlePastQuiet(t)
			rig.settleAtMost(t, 0, 100, "")
			open, late := tc.person+" "+cmp.Or(tc.frames, sub), tc.person+" again "+sub
			if shown := strings.Contains(rig.sent[open], tc.text); shown != tc.shown {
				t.Fatalf("before the change %s shows %q: %t, want %t; it got %s", open, tc.text, shown, tc.shown, rig.sent[open])
			}
			clear(rig.sent)

			since := rig.hub.mark()
			tc.change(t, rig)
			rig.refresh(t)
			if n := rig.settleAtMost(t, since, tc.recomputes, ""); n != tc.recomputes {
				t.Errorf("the refresh after the change cost %d recomputes, want %d", n, tc.recomputes)
			}
			rig.subscribe(t, tc.person+" again", sub)
			rig.settleAtMost(t, since, tc.recomputes, "")
			for _, page := range []string{open, late} {
				if sent := rig.sent[page]; sent == "" || strings.Contains(sent, tc.text) == tc.shown {
					t.Errorf("one refresh after the change %s got %q, want a frame that shows %q: %t", page, sent, tc.text, !tc.shown)
				}
			}
		})
	}
}

func TestAChangeBetweenTheReadsOfOneDeliveryBodyIsFoundAtTheTimedRefresh(t *testing.T) {
	t.Parallel()
	seenSession := func(t *testing.T, rig *deliveryEpochRig) {
		rig.use(t, store.SessionUse{Session: nightSession, Person: epochBob, Broker: true})
		createSessionGroup(t, rig.database, nightCrew, nightSession)
		rig.merge(t, 3, rig.open, nightSession)
	}
	hideSession := func(t *testing.T, rig *deliveryEpochRig) {
		rig.use(t, store.SessionUse{Session: nightSession, Person: "alice", Project: "VAULT", Projects: []string{"VAULT"}, Broker: true})
	}
	for _, tc := range []struct {
		name, sub, other, text string
		ofHeads                bool
		before, act            func(*testing.T, *deliveryEpochRig)
	}{
		{name: "the sessions that the reader sees", other: access.RosterSessionsSQL, text: nightSession, before: seenSession, act: hideSession},
		{name: "the groups that the reader sees", other: "from delivery_session_groups g", text: nightCrew, before: seenSession, act: hideSession},
		{
			name: "the pull requests of the check runs", sub: "pipeline", other: "select number, issue_key from pull_request_heads", text: nightCheck, ofHeads: true,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.failNightCheck(t, 9) },
			act:    func(t *testing.T, rig *deliveryEpochRig) { rig.attribute(t, 9, "open", rig.vault) },
		},
		{
			name: "the unfetchable pull requests", sub: "pipeline", other: "select issue_key from delivery_pull_requests where unfetchable_at", text: `"unfetchable_count":1`,
			before: func(t *testing.T, rig *deliveryEpochRig) { rig.mergeUnfetchable(t, 3) },
			act:    func(t *testing.T, rig *deliveryEpochRig) { rig.attribute(t, 3, "merged", rig.vault) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := &deliveryInputReads{}
			rig := newDeliveryEpochRig(t, reads, nil)
			tc.before(t, rig)
			sub := cmp.Or(tc.sub, "near")
			rig.subscribe(t, "carol", sub)
			rig.hub.settlePastQuiet(t)
			rig.settleAtMost(t, 0, 100, "")
			if !strings.Contains(rig.sent["carol "+sub], tc.text) {
				t.Fatalf("before the change carol's page does not show %q: %s", tc.text, rig.sent["carol "+sub])
			}

			var acted atomic.Bool
			between := &betweenReads{other: tc.other, ofHeads: tc.ofHeads, act: func() {
				tc.act(t, rig)
				acted.Store(true)
			}}
			at := func(note deliveryHubNote) {
				if !strings.Contains(note.view, epochCarol) {
					return
				}
				switch note.what {
				case "recompute begin":
					reads.between.Store(between)
				case "recompute read":
					reads.between.Store(nil)
				}
			}
			rig.atNote.Store(&at)
			rig.merge(t, 4, rig.open)
			rig.hub.settlePastQuiet(t)
			rig.settleAtMost(t, 0, 100, "")
			if !acted.Load() {
				t.Fatal("nothing changed between the two reads of carol's body")
			}
			rig.refresh(t)
			rig.settleAtMost(t, 0, 100, "")
			rig.subscribe(t, "carol again", sub)
			rig.settleAtMost(t, 0, 100, "")
			if body := rig.sent["carol again "+sub]; body == "" || strings.Contains(body, tc.text) {
				t.Errorf("one refresh after the change a new page of carol's got %q, want a body without %q", body, tc.text)
			}
		})
	}
}

func TestADeliveryBodyWhoseInputsCannotBeReadHoldsUpNoOtherView(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (rig *deliveryEpochRig, since int) {
		t.Helper()
		reads, held := &deliveryInputReads{}, &heldWrites{}
		rig = newDeliveryEpochRig(t, reads, held.listen)
		rig.queueDeliveryFrames(t, held)
		rig.takeBobOff(t, "VAULT")
		since = rig.hub.mark()
		reads.failNext.Store(true)
		rig.refresh(t)
		testwait.Eventually(t, "a read of the inputs that fails", func() bool { return !reads.failNext.Load() })
		held.release()
		rig.settleAtMost(t, since, 2, epochAliceView)
		rig.requireShown(t, "while the inputs of alice's body are unread",
			map[string][]int{"alice near": {1, 2, 3}, "bob near": {1, 3, 4, 5}, "bob far": {1, 3, 4, 5}})
		if n := rig.snapshots["alice near"]; n != 0 {
			t.Errorf("alice's page got %d snapshots of a body whose inputs are unread, want none", n)
		}
		return rig, since
	}
	t.Run("until its retry reads them", func(t *testing.T) {
		t.Parallel()
		rig, since := open(t)
		awaitArmedCountAt(t, rig.hub.clock.fake, "the hub's retry beside the next timed refresh", rig.refreshed.Add(deliveryLiveRetry), 2)
		rig.refresh(t)
		rig.settleAtMost(t, since, 2, "")
		rig.requireShown(t, "once the inputs were read", map[string][]int{"alice near": {1, 2, 3, 4, 5}})
		if n := rig.recomputes(since, epochAliceView); n != 0 {
			t.Errorf("alice's unchanged view was made %d times, want never", n)
		}
	})
	t.Run("until another page of the reader's opens", func(t *testing.T) {
		t.Parallel()
		rig, since := open(t)
		rig.subscribe(t, "alice again", "near")
		rig.settleAtMost(t, since, 3, "")
		rig.requireShown(t, "once another page was open", map[string][]int{"alice near": {1, 2, 3, 4, 5}, "alice again near": {1, 2, 3, 4, 5}})
	})
}
=======
>>>>>>> THEIRS
