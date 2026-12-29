package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	checkStateRepo       = "acme/widgets"
	checkStateSealedRepo = "acme/sealed"

	checkStateOwnPull           = 8101
	checkStateLinkedPull        = 8102
	checkStateHiddenLinkedPull  = 8103
	checkStateHiddenClaimedPull = 8104
	checkStateSealedPull        = 8105
)

var checkStateLists = []struct {
	repo  string
	pulls []int
}{
	{checkStateRepo, []int{checkStateOwnPull, checkStateLinkedPull, checkStateHiddenLinkedPull, checkStateHiddenClaimedPull}},
	{checkStateRepo, []int{checkStateHiddenLinkedPull, checkStateHiddenClaimedPull}},
	{"Acme/Widgets", []int{checkStateOwnPull, checkStateHiddenLinkedPull}},
	{checkStateSealedRepo, []int{checkStateSealedPull}},
}

var (
	checkStatePullsOfAll      = [][]int{checkStateLists[0].pulls, checkStateLists[1].pulls, checkStateLists[2].pulls, checkStateLists[3].pulls}
	checkStatePullsOfOutsider = [][]int{{checkStateOwnPull, checkStateLinkedPull}, {}, {checkStateOwnPull}, {}}
	checkStatePullsOfLimited  = [][]int{{checkStateOwnPull}, {}, {checkStateOwnPull}, {}}
)

type pullRequestAdmissionReads struct{ count atomic.Int64 }

func (reads *pullRequestAdmissionReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pull_request_items_admission") {
		reads.count.Add(1)
	}
	return ctx
}

func (*pullRequestAdmissionReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type checkStateFixture struct {
	accessFixture
	visible, hidden string
}

type appendedEvent struct {
	id      int64
	payload json.RawMessage
}

func newCheckStateFixture(t *testing.T, tracer pgx.QueryTracer) checkStateFixture {
	t.Helper()
	f := checkStateFixture{accessFixture: newAccessFixture(t, testServerOptions{lifetime: t.Context(), tracer: tracer})}
	f.visible, f.hidden = f.project(t, "CHKOPEN"), f.project(t, "CHKHIDE")
	seedExec(t, f.database, "name each project's repository", `update projects
		set default_repo = case key when 'CHKOPEN' then $1::text else $2::text end where key in ('CHKOPEN', 'CHKHIDE')`,
		checkStateRepo, checkStateSealedRepo)
	wantStatus(t, "list the limited member on the visible project", f.send(t, http.MethodPut,
		"/api/v2/projects/CHKOPEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, pull := range []struct {
		repo    string
		number  int
		claimed string
	}{
		{checkStateRepo, checkStateOwnPull, f.visible},
		{checkStateRepo, checkStateLinkedPull, ""},
		{checkStateRepo, checkStateHiddenLinkedPull, f.visible},
		{checkStateRepo, checkStateHiddenClaimedPull, f.hidden},
		{checkStateSealedRepo, checkStateSealedPull, ""},
	} {
		issue, branch, source, keys := pull.claimed, "legion/"+pull.claimed, "branch", []string{pull.claimed}
		if pull.claimed == "" {
			issue, branch, source, keys = f.visible, "work", "external_link", nil
		}
		url := fmt.Sprintf("https://github.com/%s/pull/%d", pull.repo, pull.number)
		if err := delivery.UpsertPullRequest(t.Context(), f.database.Pool, delivery.DeliveryPullRequest{
			Repo: pull.repo, Number: pull.number, Title: "Work", URL: url, Author: "octocat", IssueKey: &issue,
			Attribution: &delivery.AttributionInputs{BranchKeys: keys, HeadRepo: &pull.repo},
		}); err != nil {
			t.Fatal(err)
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, delivery.PullRequestHead{
			Repo: pull.repo, Number: pull.number, HeadSHA: fmt.Sprintf("%040d", pull.number), HeadRef: branch, BaseRef: "main",
			State: "open", IssueKey: &issue, AttributionSource: source, AttributionComplete: true, Title: "Work", URL: url, EventAt: &at,
		}); err != nil {
			t.Fatal(err)
		}
		if pull.claimed == "" {
			f.link(t, f.visible, url)
		}
	}
	f.link(t, f.hidden, fmt.Sprintf("https://github.com/%s/pull/%d/files", checkStateRepo, checkStateHiddenLinkedPull))
	return f
}

func (f checkStateFixture) link(t *testing.T, issue, url string) {
	t.Helper()
	seedExec(t, f.database, issue+" links "+url, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url)
	f.settleClaims(t)
}

func (f checkStateFixture) unlink(t *testing.T, issue, url string) {
	t.Helper()
	seedExec(t, f.database, issue+" links "+url+" no longer", `delete from issue_external_links where issue_key = $1 and url = $2`, issue, url)
	f.settleClaims(t)
}

func (f checkStateFixture) appendCheckStates(t *testing.T) []appendedEvent {
	t.Helper()
	var payloads []any
	for index, list := range checkStateLists {
		payloads = append(payloads, model.CheckStateChangedEventPayload{
			Issue: f.visible, CheckArtifactID: new("0a3f6c1e-5b2d-4e8a-9c7f-1d2e3f4a5b6c"), Repo: list.repo, Head: strings.Repeat("a", 40),
			PullRequests: list.pulls, Checks: []string{"unit", "lint"}, Check: new("unit"), CheckVersion: new(2), State: new("no"),
			Reason: "fail", Roles: []string{"ci"}, CICase: "failure", FailedCIRunIDs: []int64{4242}, Serial: int64(index + 1),
		})
	}
	return f.appendOnVisible(t, model.CheckStateChangedEventType, model.CheckStatesActor, payloads...)
}

// appendOnVisible appends to the visible issue one event of kind for each payload.
func (f checkStateFixture) appendOnVisible(t *testing.T, kind string, actor model.Actor, payloads ...any) []appendedEvent {
	t.Helper()
	tx, err := f.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	var appended []appendedEvent
	for _, payload := range payloads {
		event, err := f.deps.Events.Append(t.Context(), tx, issueOwner(f.visible).event(kind, actor, payload))
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		appended = append(appended, appendedEvent{id: event.ID, payload: encoded})
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return appended
}

func eventPageItems(t *testing.T, path string, response *httptest.ResponseRecorder) []feedEvent {
	t.Helper()
	requireTaken(t, path, response, http.StatusOK)
	if strings.HasPrefix(path, "/api/v2/") {
		return decodeBody[struct{ Items []feedEvent }](t, response).Items
	}
	return decodeBody[[]feedEvent](t, response)
}

func requireCheckStates(t *testing.T, where string, got []feedEvent, appended []appendedEvent, pulls [][]int) {
	t.Helper()
	for index, state := range appended {
		at := slices.IndexFunc(got, func(event feedEvent) bool { return event.ID == state.id })
		if at < 0 {
			t.Errorf("%s leaves out check state %d", where, state.id)
			continue
		}
		var served, want map[string]any
		if err := json.Unmarshal(got[at].Payload, &served); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(state.payload, &want); err != nil {
			t.Fatal(err)
		}
		want["pull_requests"] = pulls[index]
		servedJSON, servedErr := json.Marshal(served)
		wantJSON, wantErr := json.Marshal(want)
		if servedErr != nil || wantErr != nil {
			t.Fatal(servedErr, wantErr)
		}
		if string(servedJSON) != string(wantJSON) {
			t.Errorf("%s serves check state %d of %s as\n\t%s\nwant\n\t%s", where, state.id, checkStateLists[index].repo, servedJSON, wantJSON)
		}
	}
}

func (f checkStateFixture) dialEvents(t *testing.T, server *httptest.Server, login string, since *int64) *socketClient {
	t.Helper()
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=check-state-test", asUser(login)).
		servedBy(f.database).read()
	if start := subscribeEventsStart(t, client, "events", since); since != nil && !start.ReplayComplete {
		t.Fatalf("the replay skips events: %+v", start)
	}
	return client
}

func socketEventsThrough(t *testing.T, client *socketClient, last int64) []feedEvent {
	t.Helper()
	var got []feedEvent
	for {
		_, event := nextEvent(t, client, "events")
		got = append(got, event)
		if event.ID >= last {
			return got
		}
	}
}

// servedEvents is what login gets from each surface that serves events, by its name or path. live was open before appended
// were, and login gets the last of them.
func (f checkStateFixture) servedEvents(t *testing.T, server *httptest.Server, login string, live *socketClient, appended []appendedEvent) map[string][]feedEvent {
	t.Helper()
	since, last := appended[0].id-1, appended[len(appended)-1].id
	served := map[string][]feedEvent{
		"the live feed": socketEventsThrough(t, live, last),
		"the replay":    socketEventsThrough(t, f.dialEvents(t, server, login, &since), last),
	}
	for _, path := range []string{
		"/api/v1/issues/" + f.visible + "/events",
		"/api/v2/issues/" + f.visible + "/events",
		fmt.Sprintf("/api/v1/events/log?after=%d", since),
		fmt.Sprintf("/api/v2/events?after=%d", since),
	} {
		served[path] = awaitHorizonRead(t, f.database, path, func() []feedEvent {
			return eventPageItems(t, path, f.send(t, http.MethodGet, path, nil, login))
		}, func(got []feedEvent) bool {
			return slices.ContainsFunc(got, func(event feedEvent) bool { return event.ID == last })
		}, func(got []feedEvent) string { return fmt.Sprintf("%d events", len(got)) })
	}
	return served
}

func TestAnAttributionEventNamesNoIssueThatItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newCheckStateFixture(t, nil)
	server := httptest.NewServer(f.handler)
	testcleanup.Add(t, server.Close)
	move := func(from, to *string, source, reason string) delivery.IssuePullRequestAttributionEventPayload {
		return delivery.IssuePullRequestAttributionEventPayload{
			Repo: checkStateRepo, Number: checkStateOwnPull, URL: fmt.Sprintf("https://github.com/%s/pull/%d", checkStateRepo, checkStateOwnPull),
			From: from, To: to, Source: source, Reason: reason,
		}
	}
	const unshown = "the source of this change is not shown"
	// The stored reasons are the words that the releases before this cut wrote, so they are spelled out here.
	moves := []struct {
		stored, outside delivery.IssuePullRequestAttributionEventPayload
	}{
		{
			move(&f.visible, &f.hidden, "title_body", f.hidden+" mentioned in the title"),
			move(&f.visible, nil, "title_body", unshown),
		},
		{
			move(&f.hidden, &f.visible, "title_body", f.visible+" mentioned in the title"),
			move(nil, &f.visible, "title_body", f.visible+" mentioned in the title"),
		},
		{
			move(&f.visible, nil, "none", f.hidden+" mentioned in the title, but "+f.hidden+" is not an issue of "+checkStateRepo),
			move(&f.visible, nil, "none", unshown),
		},
		{
			move(nil, &f.visible, "branch", "the head branch legion/"+f.visible),
			move(nil, &f.visible, "branch", "the head branch legion/"+f.visible),
		},
	}
	var stored []any
	for _, moved := range moves {
		stored = append(stored, moved.stored)
	}
	check := func(name, login string, seesBoth bool) {
		t.Run(name, func(t *testing.T) {
			live := f.dialEvents(t, server, login, nil)
			appended := f.appendOnVisible(t, delivery.AttributionEventType, delivery.AttributionEventActor, stored...)
			for where, got := range f.servedEvents(t, server, login, live, appended) {
				for index, event := range appended {
					want := moves[index].outside
					if seesBoth {
						want = moves[index].stored
					}
					at := slices.IndexFunc(got, func(served feedEvent) bool { return served.ID == event.id })
					if at < 0 {
						t.Errorf("%s leaves out the move %s", where, event.payload)
						continue
					}
					var served delivery.IssuePullRequestAttributionEventPayload
					if err := json.Unmarshal(got[at].Payload, &served); err != nil {
						t.Fatal(err)
					}
					wanted, err := json.Marshal(want)
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(served, want) || !seesBoth && strings.Contains(string(got[at].Payload), "CHKHIDE") {
						t.Errorf("%s serves the move %s as\n\t%s\nwant\n\t%s", where, event.payload, got[at].Payload, wanted)
					}
				}
			}
			pages := "/api/v2/events/pages?events_limit=200&issue=" + f.visible
			response := f.send(t, http.MethodGet, pages, nil, login)
			requireTaken(t, pages, response, http.StatusOK)
			if body := response.Body.String(); !strings.Contains(body, delivery.AttributionEventType) || !seesBoth && strings.Contains(body, "CHKHIDE") {
				t.Errorf("%s lists no move, or names CHKHIDE to a reader who does not see it: %s", pages, body)
			}
		})
	}

	check("full member, every project public", accessFull, true)
	check("limited member, every project public", accessRestricted, false)
	f.makePrivate(t, "CHKHIDE")
	check("reader of both projects", accessOwner, true)
	check("full member outside the private project", accessFull, false)
	check("limited member", accessRestricted, false)
}

func TestCheckStatesNameOnlyThePullRequestsTheirReaderSees(t *testing.T) {
	t.Parallel()
	reads := &pullRequestAdmissionReads{}
	f := newCheckStateFixture(t, reads)
	server := httptest.NewServer(f.handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, login string, since *int64) *socketClient {
		t.Helper()
		return f.dialEvents(t, server, login, since)
	}
	check := func(t *testing.T, login string, live *socketClient, appended []appendedEvent, pulls [][]int) {
		t.Helper()
		for where, got := range f.servedEvents(t, server, login, live, appended) {
			requireCheckStates(t, where, got, appended, pulls)
		}
	}

	t.Run("full member, every project public", func(t *testing.T) {
		reads.count.Store(0)
		live := dial(t, accessFull, nil)
		appended := f.appendCheckStates(t)
		check(t, accessFull, live, appended, checkStatePullsOfAll)
		if count := reads.count.Load(); count != 0 {
			t.Errorf("a full member's reads ask %d times which pull requests they see while every project is public, want never", count)
		}
	})
	t.Run("limited member, every project public", func(t *testing.T) {
		live := dial(t, accessRestricted, nil)
		check(t, accessRestricted, live, f.appendCheckStates(t), checkStatePullsOfLimited)
	})
	f.makePrivate(t, "CHKHIDE")
	for _, reader := range []struct {
		name, login string
		pulls       [][]int
	}{
		{"reader of both projects", accessOwner, checkStatePullsOfAll},
		{"full member outside the private project", accessFull, checkStatePullsOfOutsider},
		{"limited member", accessRestricted, checkStatePullsOfLimited},
	} {
		t.Run(reader.name, func(t *testing.T) {
			live := dial(t, reader.login, nil)
			check(t, reader.login, live, f.appendCheckStates(t), reader.pulls)
		})
	}
}

func TestAnEventAboutAHiddenPullRequestKeepsItsPlaceAndLosesItsPayload(t *testing.T) {
	t.Parallel()
	f := newCheckStateFixture(t, nil)
	f.makePrivate(t, "CHKHIDE")
	server := httptest.NewServer(f.handler)
	testcleanup.Add(t, server.Close)
	pulls := []int{checkStateOwnPull, checkStateHiddenClaimedPull}
	members := map[string][]string{
		"pull_request.finalized":                 {"repository", "number", "head", "merge", "state", "base", "protected"},
		"workflow.task.github_readiness.changed": {"repository", "number", "head"},
	}
	for _, kind := range pullRequestEvents {
		var payloads []any
		for _, number := range pulls {
			whole := map[string]any{
				"repository": checkStateRepo, "number": number, "head": fmt.Sprintf("%040d", number), "merge": strings.Repeat("b", 40),
				"state": "merged", "base": "main", "protected": true,
			}
			payload := map[string]any{}
			for _, member := range members[kind] {
				payload[member] = whole[member]
			}
			payloads = append(payloads, payload)
		}
		for _, reader := range []struct {
			name, login string
			hides       bool
		}{
			{"reader of both projects", accessOwner, false},
			{"full member outside the private project", accessFull, true},
			{"limited member", accessRestricted, true},
		} {
			t.Run(kind+", "+reader.name, func(t *testing.T) {
				live := f.dialEvents(t, server, reader.login, nil)
				appended := f.appendOnVisible(t, kind, model.CheckStatesActor, payloads...)
				for where, got := range f.servedEvents(t, server, reader.login, live, appended) {
					for index, event := range appended {
						at := slices.IndexFunc(got, func(served feedEvent) bool { return served.ID == event.id })
						if at < 0 || got[at].Type != kind || deref(got[at].IssueKey) != f.visible {
							t.Errorf("%s leaves out the event about pull request %d, its type or its issue", where, pulls[index])
							continue
						}
						want := event.payload
						if reader.hides && pulls[index] == checkStateHiddenClaimedPull {
							want = json.RawMessage(`{}`)
						}
						var servedPayload, wantPayload map[string]any
						if err := errors.Join(json.Unmarshal(got[at].Payload, &servedPayload), json.Unmarshal(want, &wantPayload)); err != nil {
							t.Fatal(err)
						}
						if !reflect.DeepEqual(servedPayload, wantPayload) {
							t.Errorf("%s serves the event about pull request %d with %s, want %s", where, pulls[index], got[at].Payload, want)
						}
					}
				}
			})
		}
	}
}

func TestAPageOfCheckStatesAsksOnceWhichPullRequestsItsReaderSees(t *testing.T) {
	t.Parallel()
	reads := &pullRequestAdmissionReads{}
	f := newCheckStateFixture(t, reads)
	f.makePrivate(t, "CHKHIDE")
	appended := f.appendCheckStates(t)
	path := "/api/v2/issues/" + f.visible + "/events"
	for _, page := range []struct {
		path   string
		states bool
		want   int64
	}{{path, true, 1}, {path + "?limit=1", false, 0}} {
		reads.count.Store(0)
		got := eventPageItems(t, page.path, f.send(t, http.MethodGet, page.path, nil, accessFull))
		if count := reads.count.Load(); count != page.want {
			t.Errorf("%s asks %d times which pull requests its reader sees, want %d", page.path, count, page.want)
		}
		if held := slices.ContainsFunc(got, func(event feedEvent) bool { return event.ID == appended[0].id }); held != page.states {
			t.Fatalf("%s holds a check state: %t, want %t", page.path, held, page.states)
		}
	}
}

func TestAnEventIsProjectedForAReceiverWhoIsNotItsCaller(t *testing.T) {
	t.Parallel()
	f := newCheckStateFixture(t, nil)
	f.makePrivate(t, "CHKHIDE")
	viewer := func(login string) model.Viewer {
		t.Helper()
		resolved, err := access.Resolve(t.Context(), f.database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatal(err)
		}
		return resolved
	}
	caller, outsider := viewer(accessOwner), viewer(accessFull)
	deps := f.deps
	deps.Store = storetest.Request(t, f.database)
	served := directServer(deps)
	ctx := store.WithViewer(t.Context(), storeViewerOf(caller))
	stored := json.RawMessage(fmt.Sprintf(`{"repo":%q,"pull_requests":[%d,%d]}`, checkStateRepo, checkStateOwnPull, checkStateHiddenClaimedPull))
	event := model.Event{ID: 7, Type: model.CheckStateChangedEventType, Actor: model.CheckStatesActor, IssueKey: &f.visible, Project: "CHKOPEN", Payload: stored}

	pulls := func(payload json.RawMessage) (numbers []int) {
		t.Helper()
		var state model.CheckStateChangedEventPayload
		if err := json.Unmarshal(payload, &state); err != nil {
			t.Fatal(err)
		}
		return state.PullRequests
	}
	payload, changed, err := served.eventPayloadFor(ctx, outsider, event)
	if err != nil || !changed || !slices.Equal(pulls(payload), []int{checkStateOwnPull}) {
		t.Errorf("for a receiver outside the hidden project the payload is %s, changed=%t (%v), want pull request %d alone", payload, changed, err, checkStateOwnPull)
	}
	payload, changed, err = served.eventPayloadFor(ctx, caller, event)
	if err != nil || changed || string(payload) != string(stored) {
		t.Errorf("for a receiver of both projects the payload is %s, changed=%t (%v), want the stored one", payload, changed, err)
	}
	if string(event.Payload.(json.RawMessage)) != string(stored) {
		t.Errorf("the projection writes %s into the event that it was given", event.Payload)
	}

	hidden := delivery.PullRequestKey{Repo: checkStateRepo, Number: checkStateHiddenClaimedPull}
	read, err := served.visiblePullRequests(ctx, map[delivery.PullRequestKey]bool{hidden: true})
	if err != nil || !read[hidden] {
		t.Errorf("a read under the caller's viewer answers %v (%v), so it does not tell the caller from the receiver", read, err)
	}

	event.Payload = json.RawMessage(`[]`)
	if payload, changed, err := served.eventPayloadFor(ctx, outsider, event); err != nil || changed || string(payload) != `[]` {
		t.Errorf("a payload that is no object, so names nothing, answers %s, changed=%t (%v), want it unchanged", payload, changed, err)
	}
	for name, broken := range map[string]any{"no JSON": model.CheckStateChangedEventPayload{}, "no whole object": json.RawMessage(`{"repo":`)} {
		event.Payload = broken
		if payload, changed, err := served.eventPayloadFor(ctx, outsider, event); err == nil || payload != nil || changed {
			t.Errorf("a payload that is %s answers %s, changed=%t (%v), want an error alone", name, payload, changed, err)
		}
	}
}

func TestAnEventPageIsReadAgainWhenAHiddenIssueLinksItsPullRequest(t *testing.T) {
	t.Parallel()
	f := newCheckStateFixture(t, nil)
	f.makePrivate(t, "CHKHIDE")
	appended := f.appendCheckStates(t)
	lastSeq := func(t *testing.T) (seq int) {
		t.Helper()
		if err := f.database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, f.visible).Scan(&seq); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	url := fmt.Sprintf("https://github.com/%s/pull/%d/files", checkStateRepo, checkStateLinkedPull)
	before := lastSeq(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/issues/" + f.visible + "/events"
			read := func(what, etag string, pulls [][]int) string {
				t.Helper()
				response := listRead(t, f.handler, path, listReadOptions{login: accessFull, etag: etag})
				tag := listETagOf(t, response, what)
				requireCheckStates(t, what, eventPageItems(t, path, response), appended, pulls)
				return tag
			}
			first := read("the first read", "", checkStatePullsOfOutsider)
			requireNotModified(t, listRead(t, f.handler, path, listReadOptions{login: accessFull, etag: first}), first, "an unchanged second read")

			f.link(t, f.hidden, url)
			linked := read("the read with the old tag after the hidden link", first, checkStatePullsOfLimited)
			if linked == first {
				t.Errorf("the filtered page keeps the old tag %s after the hidden link", linked)
			}
			read("the read with no tag after the hidden link", "", checkStatePullsOfLimited)

			f.unlink(t, f.hidden, url)
			if restored := read("the read with the linked tag after the link goes", linked, checkStatePullsOfOutsider); restored != first {
				t.Errorf("the page has tag %s once the link is gone, want the %s of the same bytes", restored, first)
			}
		})
	}
	if after := lastSeq(t); after != before {
		t.Fatalf("the visible issue's log moved from %d to %d, so its own events could have ended the reuse", before, after)
	}
}

func TestALiveCheckStateIsReadForItsReader(t *testing.T) {
	t.Parallel()
	event := model.Event{
		Type: model.CheckStateChangedEventType, Actor: model.CheckStatesActor, Project: "CHKOPEN",
		Payload: json.RawMessage(`{"repo":"acme/widgets","pull_requests":[8103]}`),
	}
	if !liveEventNeedsProjection(event) {
		t.Error("a live check state goes out without a read of its reader")
	}
	seeded := event
	seeded.Type = "seeded"
	if liveEventNeedsProjection(seeded) {
		t.Error("the payload or the actor alone has this event read for its reader, so the type is not what the test holds")
	}
}
