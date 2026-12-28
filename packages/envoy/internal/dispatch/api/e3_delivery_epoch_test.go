package api

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	upsertPR(t, database, first)
	var firstUpdated time.Time
	if err := database.Pool.QueryRow(t.Context(), `select updated_at from delivery_pull_requests where repo = $1 and number = $2`, first.Repo, first.Number).Scan(&firstUpdated); err != nil {
		t.Fatal(err)
	}
	if err := delivery.StoreAttributionInputs(t.Context(), database.Pool, first.Repo, first.Number, firstUpdated, delivery.AttributionInputs{
		TitleOnlyKeys: []string{}, TitleKeys: []string{}, CitedIssues: []string{}, BranchKeys: []string{},
		CommitKeys: []string{}, BodyTrailerKeys: []string{}, CommitTrailerKeys: []string{}, HeadRepo: new(first.Repo),
	}, nil); err != nil {
		t.Fatal(err)
	}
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
	upsertPR(t, database, second)
	var secondUpdated time.Time
	if err := database.Pool.QueryRow(t.Context(), `select updated_at from delivery_pull_requests where repo = $1 and number = $2`, second.Repo, second.Number).Scan(&secondUpdated); err != nil {
		t.Fatal(err)
	}
	if err := delivery.StoreAttributionInputs(t.Context(), database.Pool, second.Repo, second.Number, secondUpdated, delivery.AttributionInputs{
		TitleOnlyKeys: []string{}, TitleKeys: []string{}, CitedIssues: []string{}, BranchKeys: []string{},
		CommitKeys: []string{}, BodyTrailerKeys: []string{}, CommitTrailerKeys: []string{}, HeadRepo: new(second.Repo),
	}, nil); err != nil {
		t.Fatal(err)
	}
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
