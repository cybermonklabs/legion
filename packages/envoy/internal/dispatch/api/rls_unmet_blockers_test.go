package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type waitingIssue struct {
	holds        string
	key          string
	seen, hidden []string
}

func (w waitingIssue) unmetFor(everything bool) []string {
	if !everything {
		return w.seen
	}
	return slices.Sorted(slices.Values(slices.Concat(w.seen, w.hidden)))
}

type hiddenBlockers struct {
	*sightFixture
	open, done string
	waiting    []waitingIssue
}

func newHiddenBlockers(t *testing.T) hiddenBlockers {
	t.Helper()
	var held hiddenBlockers
	held.sightFixture = sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true}), func(f *sightFixture) {
		move := func(key, status string) {
			wantStatus(t, "move "+key+" to "+status, f.rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}), http.StatusOK)
		}
		file := func(project, title, status string, blockers ...string) string {
			key := createdIssue(t, "file "+title, f.rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": project, "title": title, "labels": []string{"legion"}, "blocked_by": blockers, "force": true,
			})).Key
			move(key, status)
			return key
		}
		held.open = file(sightHidden, "Open and unseen", "todo")
		held.done = file(sightHidden, "Done and unseen", "done")
		visible := file(sightSeen, "Open and seen", "todo")
		held.waiting = []waitingIssue{
			{holds: "a hidden open blocker", key: file(sightSeen, "Waits on one", "todo", held.open), hidden: []string{held.open}},
			{holds: "a hidden done blocker", key: file(sightSeen, "Waits on none", "todo", held.done)},
			{holds: "a visible and a hidden open blocker", key: file(sightSeen, "Waits on two", "todo", visible, held.open), seen: []string{visible}, hidden: []string{held.open}},
		}
	})
	return held
}

type eligibilityRead struct {
	method, target string
	body           any
	eligibility    func(t *testing.T, response *httptest.ResponseRecorder, key string) model.IssueEligibility
}

func eligibilityOfTheIssue(t *testing.T, response *httptest.ResponseRecorder, _ string) model.IssueEligibility {
	t.Helper()
	return decodeBody[model.IssueEligibility](t, response)
}

func eligibilityOfTheAdmission(t *testing.T, response *httptest.ResponseRecorder, key string) model.IssueEligibility {
	t.Helper()
	admission := decodeBody[rule7Snapshot](t, response).Admission
	if admission == nil {
		t.Fatalf("the workflow of %s holds no admission: %s", key, response.Body)
	}
	return model.IssueEligibility{Eligible: &admission.Eligible, UnmetBlockers: admission.BlockedBy}
}

func eligibilityListedIn(member string) func(*testing.T, *httptest.ResponseRecorder, string) model.IssueEligibility {
	return func(t *testing.T, response *httptest.ResponseRecorder, key string) model.IssueEligibility {
		t.Helper()
		rows := json.RawMessage(response.Body.Bytes())
		if member != "" {
			rows = decodeBody[map[string]json.RawMessage](t, response)[member]
		}
		var issues []struct {
			Key string `json:"key"`
			model.IssueEligibility
		}
		if err := json.Unmarshal(rows, &issues); err != nil {
			t.Fatalf("read the listed issues: %v: %s", err, response.Body)
		}
		for _, issue := range issues {
			if issue.Key == key {
				return issue.IssueEligibility
			}
		}
		t.Fatalf("the list holds no %s: %s", key, response.Body)
		return model.IssueEligibility{}
	}
}

func eligibilityReadsAtACut(key string) []eligibilityRead {
	return []eligibilityRead{
		{method: http.MethodGet, target: "/api/v1/issues/" + key, eligibility: eligibilityOfTheIssue},
		{method: http.MethodGet, target: "/api/v1/issues?project=" + sightSeen, eligibility: eligibilityListedIn("")},
		{method: http.MethodGet, target: "/api/v1/issues?limit=50&project=" + sightSeen, eligibility: eligibilityListedIn("issues")},
	}
}

func eligibilityReads(key string) []eligibilityRead {
	return append(eligibilityReadsAtACut(key),
		eligibilityRead{method: http.MethodGet, target: "/api/v2/issues/" + key, eligibility: eligibilityOfTheIssue},
		eligibilityRead{method: http.MethodGet, target: "/api/v2/projects/" + sightSeen + "/issues?limit=50", eligibility: eligibilityListedIn("items")},
		eligibilityRead{method: http.MethodGet, target: "/api/v2/issues/" + key + "/workflow", eligibility: eligibilityOfTheAdmission},
		eligibilityRead{method: http.MethodPatch, target: "/api/v1/issues/" + key, body: map[string]any{"title": "Waits still"}, eligibility: eligibilityOfTheIssue})
}

func (held hiddenBlockers) send(t *testing.T, read eligibilityRead, login string) *httptest.ResponseRecorder {
	t.Helper()
	return wantStatus(t, read.method+" "+read.target+" as "+login, dispatchRequest(t, held.rig.handler, read.method, read.target, read.body, login), http.StatusOK)
}

var hiddenBlockerReaders = map[string]bool{sightControl: true, sightOutsider: false}

func TestEveryReadCountsTheBlockersItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	held := newHiddenBlockers(t)
	for login, everything := range hiddenBlockerReaders {
		for _, waiting := range held.waiting {
			for _, read := range eligibilityReads(waiting.key) {
				response := held.send(t, read, login)
				got, eligible, unmet := read.eligibility(t, response, waiting.key), len(waiting.unmetFor(true)) == 0, waiting.unmetFor(everything)
				if got.Eligible == nil || *got.Eligible != eligible || !slices.Equal(got.UnmetBlockers, unmet) {
					t.Errorf("%s %s as %s, with %s: %s, want eligible %t and the unmet blockers %v", read.method, read.target, login, waiting.holds, jsonOf(got), eligible, unmet)
				}
				if !everything && strings.Contains(response.Body.String(), sightHidden+"-") {
					t.Errorf("%s %s as %s, with %s, names an issue of %s: %s", read.method, read.target, login, waiting.holds, sightHidden, cutBody(response.Body.String()))
				}
			}
		}
	}
}

func TestAReadAtACutTakesNoPresentStateOfAHiddenBlocker(t *testing.T) {
	t.Parallel()
	held := newHiddenBlockers(t)
	waiting := held.waiting[0]
	cut := databaseCut(t, held.rig.database)
	awaitDatabasePast(t, held.rig.database, cut.Time())
	wantStatus(t, "close "+held.open, held.rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+held.open, map[string]any{"status": "done"}), http.StatusOK)
	for login := range hiddenBlockerReaders {
		for _, read := range eligibilityReadsAtACut(waiting.key) {
			for _, past := range []bool{false, true} {
				if past {
					read.target = withAsOf(t, read.target, cut)
				}
				if got := read.eligibility(t, held.send(t, read, login), waiting.key); got.Eligible == nil || *got.Eligible == past {
					t.Errorf("GET %s as %s: %s, want eligible %t: %s was open at the cut and is done now", read.target, login, jsonOf(got), !past, held.open)
				}
			}
		}
	}
}

func TestOnlyAReaderWhoMissesABlockerAsksForItsFact(t *testing.T) {
	t.Parallel()
	held := newHiddenBlockers(t)
	cut := databaseCut(t, held.rig.database)
	awaitDatabasePast(t, held.rig.database, cut.Time())
	seedExec(t, held.rig.database, "refuse each question for an unseen blocker", `
		create or replace function public.dispatch_unseen_blocker_unmet(blocker text, dependent text) returns boolean
		language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
		as $$ begin raise exception 'asked about %', blocker; end $$`)
	for _, waiting := range held.waiting {
		for _, read := range eligibilityReads(waiting.key) {
			held.send(t, read, sightControl)
		}
		for _, read := range eligibilityReadsAtACut(waiting.key) {
			read.target = withAsOf(t, read.target, cut)
			held.send(t, read, sightOutsider)
		}
		if response := dispatchRequest(t, held.rig.handler, http.MethodGet, "/api/v1/issues/"+waiting.key, nil, sightOutsider); response.Code != http.StatusInternalServerError {
			t.Errorf("GET %s as %s answers %d without the decision on its hidden blocker: %s", waiting.key, sightOutsider, response.Code, cutBody(response.Body.String()))
		}
	}
}

func TestACheckedAdmissionCountsTheBlockersItsDaemonDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	createTestProject(t, rig.handler, sightHidden)
	key := rig.issue.Key
	blocker := createdIssue(t, "file the blocker", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightHidden, "title": "Work of another project", "force": true}, "alice")).Key
	writeRule7Issue(t, rig, key, map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": []string{blocker}})
	for _, private := range []bool{false, true} {
		sees := http.StatusOK
		if private {
			makeProjectPrivateTo(t, rig.database, rig.served.deps.Events, sightHidden, "alice")
			sees = http.StatusNotFound
		}
		wantStatus(t, "read "+blocker+" as the daemon", rig.serve(rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/issues/" + blocker}},
			tourRequest{As: rig.daemon}, "")), sees)
		for _, blocking := range []struct {
			status string
			want   int
		}{{"todo", http.StatusConflict}, {"done", http.StatusOK}} {
			writeRule7Issue(t, rig, blocker, map[string]any{"status": blocking.status})
			checked := rig.call(t, http.MethodPatch, "", rig.daemon, map[string]any{"expected_sequence": issueLastSeq(t, rig.database, key), "check_admission": true})
			if checked.Code != blocking.want || blocking.want == http.StatusConflict && !strings.Contains(checked.Body.String(), "no longer qualifies for admission") {
				t.Errorf("the check with a blocker in %s, of a project that is private: %t, answers %d %s, want %d", blocking.status, private, checked.Code, checked.Body, blocking.want)
			}
			if named := strings.Contains(checked.Body.String(), blocker); named != (!private && blocking.want == http.StatusOK) {
				t.Errorf("the check with a blocker in %s, of a project that is private: %t, names it: %t: %s", blocking.status, private, named, checked.Body)
			}
		}
	}
}

func TestAnIssueEventCountsAHiddenBlockerOnARouteThatStatesNoOwnerRule(t *testing.T) {
	t.Parallel()
	held := newHiddenBlockers(t)
	waiting := held.waiting[0]
	ctx := store.WithOwnerRules(t.Context(), "POST /no-owner-rule", nil)
	ctx = store.WithViewer(ctx, store.Viewer{Person: sightOutsider, Sees: []string{sightSeen}})
	tx, err := storetest.Request(t, held.rig.database).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var hidden bool
	if err := tx.QueryRow(ctx, `select not exists (select from issues where key = $1)`, waiting.hidden[0]).Scan(&hidden); err != nil || !hidden {
		t.Fatalf("the writer sees %s (%v), want it hidden", waiting.hidden[0], err)
	}
	event, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: &waiting.key, Type: model.IssueEligibilityChangedEventType, Actor: model.Actor{Kind: "user", ID: sightOutsider},
		Payload: model.IssueEligibilityChangedEventPayload{Key: waiting.key},
	})
	if err != nil {
		t.Fatalf("append an issue event without an owner rule: %v", err)
	}
	stored := event.Payload.(model.IssueEligibilityChangedEventPayload)
	if stored.Eligible == nil || *stored.Eligible || !slices.Equal(stored.UnmetBlockers, waiting.hidden) {
		t.Errorf("the event of %s stores %+v, want it held by %v", waiting.key, stored.IssueEligibility, waiting.hidden)
	}
}

func TestTheEventOfANewIssueCountsAHiddenBlocker(t *testing.T) {
	t.Parallel()
	held := newHiddenBlockers(t)
	ctx := store.WithOwnerRules(t.Context(), "POST /no-owner-rule", nil)
	ctx = store.WithViewer(ctx, store.Viewer{Person: sightOutsider, Sees: []string{sightSeen}})
	request := storetest.Request(t, held.rig.database).Pool
	for number, want := range map[int]struct {
		blocker string
		unmet   []string
	}{9001: {held.open, []string{held.open}}, 9002: {held.done, []string{}}} {
		tx, err := request.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		issue := model.Issue{Key: fmt.Sprintf("%s-%d", sightSeen, number), Project: sightSeen, Number: number, Title: "New work", Status: "triage", Rank: "V"}
		if _, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank) values ($1, $2, $3, $4, $5, '{"kind":"user","id":"outsider"}', $6)`,
			issue.Key, issue.Project, issue.Number, issue.Title, issue.Status, issue.Rank); err != nil {
			t.Fatalf("file %s: %v", issue.Key, err)
		}
		if _, err := tx.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, issue.Key, want.blocker); err != nil {
			t.Fatalf("have %s block %s: %v", want.blocker, issue.Key, err)
		}
		event, err := events.NewBroker().Append(ctx, tx, model.Event{
			IssueKey: &issue.Key, Type: "issue.created", Actor: model.Actor{Kind: "user", ID: sightOutsider}, Payload: model.NewIssueEventPayload(issue, model.ReferenceChanges{}),
		})
		if err != nil {
			t.Fatalf("append the event of %s: %v", issue.Key, err)
		}
		stored := event.Payload.(model.IssueEventPayload)
		if stored.Eligible == nil || *stored.Eligible != (len(want.unmet) == 0) || !slices.Equal(stored.UnmetBlockers, want.unmet) {
			t.Errorf("the event of %s, which waits for %s, stores %+v, want it held by %v", issue.Key, want.blocker, stored.IssueEligibility, want.unmet)
		}
	}
}
