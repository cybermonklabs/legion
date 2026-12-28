package api

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"reflect"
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
	hideSocketProject(t, rig)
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
			// The gate keeps one ended rollback, and the next read's rollback waits until that one is taken.
			if err := testwait.Receive(t, "the "+phase+" timeline read's transaction to end", gate.RolledBack()); err != nil {
				t.Fatalf("end the %s timeline read's transaction: %v", phase, err)
			}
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

// TestADeliveryViewIsReadForOneCredentialAlone: a person's browser and a token of theirs that lists no project see the
// same while the person is not let into VAULT. The person is let in, and no notice comes. The next reads show VAULT to
// the browser and not to the token. Control: take access.CallerKey out of liveReaderKey. The two then share a view, and
// the token is sent what was read for the browser.
func TestADeliveryViewIsReadForOneCredentialAlone(t *testing.T) {
	t.Parallel()
	const hiddenTitle = "The merger nobody has announced"
	person := "bob@example.com"
	rig := newStillHubRig(t, nil)
	seedPeople(t, rig.database, "alice", person)
	createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	patchHubIssue(t, rig.handler, hidden, map[string]any{"title": hiddenTitle})
	makeMessageProjectPrivate(t, rig.deps)
	// VAULT's pull request names the repository, which closes it to the token unless a project that it sees opens it.
	seedExec(t, rig.database, "let OPEN open the repository", `update projects set default_repo = 'acme/widgets' where key = 'OPEN'`)
	seedHubSettings(t, rig.database)
	noon := rig.clock.Now()
	upsertReadPR(t, rig.database, prNaming(1, noon.Add(-time.Hour), hidden))

	pages := map[string]*fakeLiveConn{}
	for _, page := range []struct {
		name   string
		caller model.Actor
	}{
		{"browser", model.BrowserActor(person)},
		{"token", model.Actor{Kind: "session", Owner: &person, Credential: &model.Credential{TokenID: "lists-no-project"}}},
	} {
		viewer, err := rig.hub.server.viewerOf(t.Context(), page.caller)
		if err != nil {
			t.Fatalf("read the projects the %s sees: %v", page.name, err)
		}
		page.caller.Viewer = &viewer
		frame := subscribeFrame("timeline", timelineRange(noon.Add(-48*time.Hour), noon, ""))
		frame.Caller, frame.readerEpoch = page.caller, rig.hub.server.socketAccess.Epoch()
		pages[page.name] = newFakeLiveConn()
		rig.hub.Subscribe(pages[page.name], frame)
		if body := string(pages[page.name].snapshot(t, "timeline").Body); strings.Contains(body, hiddenTitle) {
			t.Fatalf("the %s is sent the title of VAULT's issue before the grant: %s", page.name, body)
		}
		rig.settleConnected(t)
		rig.settlePastQuiet(t)
	}

	epoch := rig.hub.server.socketAccess.Epoch()
	seedMember(t, rig.database, rig.deps, person, "full", "VAULT")
	if epochEnded(epoch) {
		t.Fatal("a notice told of the grant, so the reads do not show what happens without one")
	}
	// The hub reads a view for any one of its pages, so one read could be the token's in a shared view too.
	for number := 2; number <= 6; number++ {
		upsertReadPR(t, rig.database, hubPR(number, noon.Add(-time.Duration(number)*time.Hour)))
		rig.settlePastQuiet(t)
	}
	if sent := sentTo(pages["browser"]); !strings.Contains(sent, hiddenTitle) {
		t.Errorf("the browser is sent %s, want the title of VAULT's issue since the grant", sent)
	}
	sent := sentTo(pages["token"])
	if strings.Contains(sent, hiddenTitle) {
		t.Errorf("the token, which does not see VAULT, is sent the title of its issue: %s", sent)
	}
	if last := hubPR(6, noon).URL; !strings.Contains(sent, last) {
		t.Errorf("the token is sent %s, which lacks %s, a change that it sees", sent, last)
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

// TestASharedDeliveryViewIsNotSentPastAnAccessChangeThatNoNoticeTold: two people share a view while every project is
// public. VAULT turns private under Alice, no notice comes, and the next read of the view is made for her. Bob's page
// shows nothing but what he may see, and hers shows VAULT's pull request. Control: let missedAccessChange answer false,
// and Bob is sent what was read for Alice.
func TestASharedDeliveryViewIsNotSentPastAnAccessChangeThatNoNoticeTold(t *testing.T) {
	t.Parallel()
	noon := noonToday()
	for _, item := range deploymentDeliveryViews(noon) {
		t.Run(item.sub, func(t *testing.T) {
			t.Parallel()
			sharedViewPastASilentChange(t, noon, item)
		})
	}
}

func sharedViewPastASilentChange(t *testing.T, noon time.Time, item namedLiveView) {
	const alice, bob = "alice", "bob@example.com"
	database := storetest.Open(t)
	seedPeople(t, database, alice, bob)
	clock := clocktest.New(noon)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(clock)
	pause := pauseNotes(hub.hub)
	open, vault := createPlainIssue(t, rig.handler, "OPEN"), createPlainIssue(t, rig.handler, "VAULT")
	// VAULT's pull request names the repository, which closes it to Bob unless a project that he sees opens it.
	seedExec(t, database, "let OPEN open the repository", `update projects set default_repo = 'acme/widgets' where key = 'OPEN'`)
	seedHubSettings(t, database)
	merge := func(number int, issue string) {
		t.Helper()
		pr := hubPR(number, noon.Add(-time.Duration(number)*time.Hour))
		pr.IssueKey = &issue
		upsertReadPR(t, database, pr)
	}
	merge(2, open)

	clients, held := map[string]*socketClient{}, map[string]json.RawMessage{}
	subscribe := func(login string) (*socketClient, json.RawMessage) {
		t.Helper()
		client := rig.dialBuild(t, "dev", asUser(login))
		client.send(t, deliverySubscribe(item.sub, item.view))
		return client, client.snapshot(t, item.sub).Body
	}
	for _, login := range []string{alice, bob} {
		clients[login], held[login] = subscribe(login)
		hub.settleConnected(t)
		hub.settlePastQuiet(t)
	}
	// shown answers each body that login's page has shown since it was last asked.
	shown := func(login string) []json.RawMessage {
		t.Helper()
		clients[login].send(t, LiveUnsubscribe{Type: "unsubscribe"})
		var bodies []json.RawMessage
		for {
			switch frame := clients[login].next(t, login+"'s frames before the marker").(type) {
			case LiveError:
				if frame.Sub != "" {
					t.Fatalf("%s's page was refused: %+v", login, frame)
				}
				return bodies
			case DeliveryLiveFreshness:
				continue
			case DeliveryLiveSnapshot:
				held[login] = frame.Body
			case DeliveryLiveDelta:
				held[login] = applyLiveDelta(t, item.view.Kind, held[login], frame)
			default:
				t.Fatalf("%s got %+v", login, frame)
			}
			bodies = append(bodies, held[login])
		}
	}

	// The hub reads a shared view for any of its pages, so public changes go on until a read is Alice's.
	var point *pausePoint
	for number := 3; ; number++ {
		point = pause.at(recomputeBegin(deliveryCauseChange))
		testcleanup.Add(t, point.proceed)
		merge(number, open)
		hub.passQuiet(t)
		point.wait(t, "that the shared view's read begins")
		hub.hub.mu.Lock()
		views, reader := len(hub.hub.generation.views), ""
		for _, view := range hub.hub.generation.views {
			reader = view.spec.reader.ID
		}
		hub.hub.mu.Unlock()
		if views != 1 {
			t.Fatalf("the two pages hold %d views, want one that they share", views)
		}
		if reader == alice {
			break
		}
		point.proceed()
		hub.settle(t)
	}
	shown(alice)
	shown(bob)
	epoch := rig.served.socketAccess.Epoch()
	makeMessageProjectPrivate(t, rig.served.deps)
	merge(1, vault)
	if epochEnded(epoch) {
		t.Fatal("a notice told that VAULT turned private, so the read does not show what happens without one")
	}
	point.proceed()
	hub.settlePastQuiet(t)

	compared := func(body json.RawMessage) map[string]any {
		t.Helper()
		return liveComparable(t, mustEncodeLive(t, item.view.Kind, body))
	}
	bobs, alices := shown(bob), shown(alice)
	rig.served.socketAccess.Invalidate()
	_, fresh := subscribe(bob)
	mayShow := compared(fresh)
	for _, body := range bobs {
		if got := compared(body); !reflect.DeepEqual(got, mayShow) {
			t.Errorf("Bob's page showed %v, want what he may see: %v", got, mayShow)
		}
	}
	if len(alices) == 0 || reflect.DeepEqual(compared(alices[len(alices)-1]), mayShow) {
		t.Errorf("Alice's page was sent %d bodies, want the last to show VAULT's pull request, which Bob may not see", len(alices))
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
	// VAULT's pull request names the repository, which closes it to bob without VAULT unless a project he sees opens it.
	seedExec(t, database, "let OPEN open the repository", `update projects set default_repo = 'acme/widgets' where key = 'OPEN'`)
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

// endBobsSubs ends subs of bob's page, and returns once the hub holds the left others alone.
func (rig *deliveryEpochRig) endBobsSubs(t *testing.T, left int, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		rig.clients["bob"].send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: sub})
	}
	waitUntil(t, "bob's page to leave its views "+strings.Join(subs, " and "), func() bool {
		rig.hub.hub.mu.Lock()
		defer rig.hub.hub.mu.Unlock()
		held := 0
		for key, view := range rig.hub.hub.generation.views {
			if strings.Contains(key, epochBobView) {
				held += len(view.subs)
			}
		}
		return held == left
	})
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
	rig.endBobsSubs(t, 1, "near")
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
	// The hub reads the views that are due at once in any order. A delivery view that it read after CELLAR was gone
	// would be owed another read until the second change is noticed, so bob's page keeps its board alone.
	rig.endBobsSubs(t, 1, "near", "far")
	rig.takeBobOff(t, "VAULT")
	reached, release := rig.holdAt(t, func(note deliveryHubNote) bool {
		return note.what == "recompute begin" && strings.HasPrefix(note.view, legionBoardView+"|")
	})
	changed := rig.hub.mark()
	rig.changeAccess()
	testwait.Receive(t, "the board under way for the first change", reached)
	rig.takeBobOff(t, "CELLAR")
	release()
	rig.awaitNothingOwed(t, changed, 2, "")
	rig.held.release()
	rig.settleAtMost(t, changed, 2, "")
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
