package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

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

func patchHeldIssue(t *testing.T, rig *brokerTokenRig, key string, fields map[string]any) {
	t.Helper()
	wantStatus(t, "change "+key, rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, fields), http.StatusOK)
}

func fileHeldIssue(t *testing.T, rig *brokerTokenRig, project, title, status string, blockers ...string) string {
	t.Helper()
	key := createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "labels": []string{"legion"}, "blocked_by": blockers, "force": true,
	})).Key
	patchHeldIssue(t, rig, key, map[string]any{"status": status})
	return key
}

func newHiddenBlockers(t *testing.T) hiddenBlockers {
	t.Helper()
	var held hiddenBlockers
	held.sightFixture = sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true}), func(f *sightFixture) {
		file := func(project, title, status string, blockers ...string) string {
			return fileHeldIssue(t, f.rig, project, title, status, blockers...)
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
	for _, counted := range []bool{false, true} {
		t.Run(fmt.Sprintf("planned merges counted %t", counted), func(t *testing.T) {
			t.Parallel()
			readHiddenBlockersAtACut(t, counted)
		})
	}
}

func readHiddenBlockersAtACut(t *testing.T, counted bool) {
	t.Helper()
	held := newHiddenBlockers(t)
	if counted {
		enablePlannedBlockerDelivery(t, held.rig.database)
	}
	type change struct {
		name, then, now        string
		addedLater             bool
		blocker, waiting       string
		eligibleThen, eligible bool
	}
	changes := []change{
		{name: "open at the cut and done now", then: "todo", now: "done", eligible: true},
		{name: "done at the cut and open now", then: "done", now: "todo", eligibleThen: true},
		{name: "done at both", then: "done", now: "done", eligibleThen: true, eligible: true},
		{name: "open at both", then: "todo", now: "todo"},
		{name: "open, and linked after the cut", then: "todo", now: "todo", addedLater: true, eligibleThen: true},
	}
	for index := range changes {
		made := &changes[index]
		made.blocker = fileHeldIssue(t, held.rig, sightHidden, "Blocks: "+made.name, made.then)
		var blockers []string
		if !made.addedLater {
			blockers = []string{made.blocker}
		}
		if made.then == "done" {
			recordCloseDisposition(t, held.rig.database, made.blocker, model.IssueCloseVerified)
		}
		made.waiting = fileHeldIssue(t, held.rig, sightSeen, "Waits for a blocker "+made.name, "todo", blockers...)
	}
	cut := databaseCut(t, held.rig.database)
	awaitDatabasePast(t, held.rig.database, cut.Time())
	for _, made := range changes {
		if made.now != made.then {
			patchHeldIssue(t, held.rig, made.blocker, map[string]any{"status": made.now})
			if made.now == "done" {
				recordCloseDisposition(t, held.rig.database, made.blocker, model.IssueCloseVerified)
			}
		}
		if made.addedLater {
			patchHeldIssue(t, held.rig, made.waiting, map[string]any{"blocked_by": []string{made.blocker}})
		}
	}
	for login, everything := range hiddenBlockerReaders {
		for _, made := range changes {
			for _, read := range eligibilityReadsAtACut(made.waiting) {
				for _, past := range []bool{false, true} {
					eligible := made.eligible
					if past {
						read.target, eligible = withAsOf(t, read.target, cut), made.eligibleThen
					}
					response := held.send(t, read, login)
					if got := read.eligibility(t, response, made.waiting); got.Eligible == nil || *got.Eligible != eligible {
						t.Errorf("GET %s as %s, with a hidden blocker %s: %s, want eligible %t", read.target, login, made.name, jsonOf(got), eligible)
					}
					if !everything && strings.Contains(response.Body.String(), sightHidden+"-") {
						t.Errorf("GET %s as %s names an issue of %s: %s", read.target, login, sightHidden, cutBody(response.Body.String()))
					}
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
		create or replace function public.dispatch_issue_has_unmet_blocker(dependent text, at timestamptz) returns boolean
		language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
		as $$ begin raise exception 'asked about %', dependent; end $$`)
	for _, waiting := range held.waiting {
		for _, read := range eligibilityReads(waiting.key) {
			held.send(t, read, sightControl)
		}
		asked := http.StatusInternalServerError
		if len(waiting.seen) > 0 {
			asked = http.StatusOK
		}
		issue := "/api/v1/issues/" + waiting.key
		for _, target := range []string{issue, withAsOf(t, issue, cut)} {
			wantStatus(t, "GET "+target+" as "+sightControl, dispatchRequest(t, held.rig.handler, http.MethodGet, target, nil, sightControl), http.StatusOK)
			wantStatus(t, "GET "+target+" as "+sightOutsider+", with "+waiting.holds, dispatchRequest(t, held.rig.handler, http.MethodGet, target, nil, sightOutsider), asked)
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

func TestAnIssueEventIsJudgedInADeclaredOwnerOperationAlone(t *testing.T) {
	t.Parallel()
	held := newHiddenBlockers(t)
	waiting := held.waiting[0]
	request := storetest.Request(t, held.rig.database).Pool
	appendIn := func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		return events.NewBroker().Append(ctx, tx, model.Event{
			IssueKey: &waiting.key, Type: model.IssueEligibilityChangedEventType, Actor: model.Actor{Kind: "user", ID: sightOutsider},
			Payload: model.IssueEligibilityChangedEventPayload{Key: waiting.key},
		})
	}
	for _, inside := range []bool{true, false} {
		t.Run(fmt.Sprintf("inside an owner operation %t", inside), func(t *testing.T) {
			var refusals atomic.Int64
			ctx := context.WithValue(t.Context(), expectsUndeclaredRules{}, &refusals)
			ctx = store.WithOwnerRules(ctx, "POST /pull-request-heads", []store.OwnerRule{store.OwnerStoresPullRequestHeads})
			ctx = store.WithViewer(ctx, store.Viewer{Person: sightOutsider, Sees: []string{sightSeen}})
			tx, err := request.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var hidden bool
			if err := tx.QueryRow(ctx, `select not exists (select from issues where key = $1)`, held.open).Scan(&hidden); err != nil || !hidden {
				t.Fatalf("the writer sees %s (%v), want it hidden", held.open, err)
			}
			var event model.Event
			if !inside {
				if _, err := appendIn(ctx, tx); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
					t.Errorf("an issue event outside an owner operation: %v, want %v", err, store.ErrOwnerRuleNotDeclared)
				}
				return
			}
			if err := store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) error {
				var err error
				event, err = appendIn(ctx, tx)
				return err
			}); err != nil {
				t.Fatalf("append an issue event inside an owner operation: %v", err)
			}
			stored := event.Payload.(model.IssueEligibilityChangedEventPayload)
			if stored.Eligible == nil || *stored.Eligible || !slices.Equal(stored.UnmetBlockers, waiting.hidden) {
				t.Errorf("the event of %s stores %+v, want it held by %v", waiting.key, stored.IssueEligibility, waiting.hidden)
			}
		})
	}
	stored := func(t *testing.T) string {
		t.Helper()
		var state string
		if err := held.rig.database.Pool.QueryRow(t.Context(), `
			select jsonb_build_object(
				'owner_seq', (select last_seq from issues where key = $1),
				'issue_rank_revision', `+store.IssueRankRevisionOf("$1")+`,
				'project_rank_revision', `+store.ProjectRankRevisionOf("(select project_key from issues where key = $1)")+`,
				'event_ids', (select coalesce(jsonb_agg(e.id order by e.id), '[]'::jsonb) from events e where issue_key = $1),
				'latest', (select last_event_id from issue_last_event where key = $1)
			)::text`, waiting.key).Scan(&state); err != nil {
			t.Fatalf("read the issue's stored event state: %v", err)
		}
		return state
	}
	appendInside := func(ctx context.Context, tx pgx.Tx, rule store.OwnerRule, queue bool) (model.Event, error) {
		var event model.Event
		if !queue {
			err := store.AsOwner(ctx, tx, rule, func(tx pgx.Tx) error {
				var err error
				event, err = appendIn(ctx, tx)
				return err
			})
			return event, err
		}
		batch := store.NewWriteBatch(ctx)
		var queued error
		store.QueueAsOwner(&batch, rule, func(batch *store.WriteBatch) {
			queued = events.NewBroker().QueueAppend(batch, model.Event{
				IssueKey: &waiting.key, Type: model.IssueEligibilityChangedEventType, Actor: model.Actor{Kind: "user", ID: sightOutsider},
				Payload: model.IssueEligibilityChangedEventPayload{Key: waiting.key},
			}, func(written model.Event) { event = written })
		})
		if queued != nil {
			return event, queued
		}
		err := batch.Send(ctx, tx)
		return event, err
	}
	for _, inactiveAllowed := range []bool{false, true} {
		for _, queue := range []bool{true, false} {
			t.Run(fmt.Sprintf("unrelated operation queued %t, allowed operation only declared %t", queue, inactiveAllowed), func(t *testing.T) {
				before := stored(t)
				var refusals atomic.Int64
				ctx := context.WithValue(t.Context(), expectsUndeclaredRules{}, &refusals)
				rules := []store.OwnerRule{store.OwnerFiltersIssueKeys}
				if inactiveAllowed {
					rules = append(rules, store.OwnerDerivesIssueEvents, store.OwnerRepairsIssueTree, store.OwnerStoresPullRequestHeads)
				}
				ctx = store.WithOwnerRules(ctx, "POST /unrelated-owner-operation", rules)
				ctx = store.WithViewer(ctx, store.Viewer{Person: sightOutsider, Sees: []string{sightSeen}})
				tx, err := request.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				var hidden bool
				if err := tx.QueryRow(ctx, `select not exists (select from issues where key = $1)`, held.open).Scan(&hidden); err != nil || !hidden {
					t.Fatalf("the writer sees %s (%v), want it hidden", held.open, err)
				}
				if _, err := appendInside(ctx, tx, store.OwnerFiltersIssueKeys, queue); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
					t.Errorf("an eligibility event inside the key-filtering operation: %v, want %v", err, store.ErrOwnerRuleNotDeclared)
				}
				if err := tx.Commit(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) && !errors.Is(err, pgx.ErrTxCommitRollback) {
					t.Fatalf("finish the refused transaction: %v", err)
				}
				if after := stored(t); after != before {
					t.Errorf("the refused event changed its owner, revision or stored events\nbefore: %s\nafter: %s", before, after)
				}
			})
		}
	}
	for _, queue := range []bool{true, false} {
		t.Run(fmt.Sprintf("primary event authority inside an unrelated operation queued %t", queue), func(t *testing.T) {
			ctx := store.WithOwnerRules(t.Context(), "POST /primary-owner-operation", []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerRecordsIssueWrites})
			ctx = store.WithViewer(ctx, store.Viewer{Person: sightOutsider, Sees: []string{sightSeen}})
			tx, err := request.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			event, err := appendInside(ctx, tx, store.OwnerFiltersIssueKeys, queue)
			if err != nil {
				t.Fatalf("append through the broker's declared primary operation: %v", err)
			}
			payload := event.Payload.(model.IssueEligibilityChangedEventPayload)
			if payload.Eligible == nil || *payload.Eligible || !slices.Equal(payload.UnmetBlockers, waiting.hidden) {
				t.Errorf("the primary event of %s stores %+v, want it held by %v", waiting.key, payload.IssueEligibility, waiting.hidden)
			}
		})
	}
	for _, rule := range []store.OwnerRule{store.OwnerDerivesIssueEvents, store.OwnerRepairsIssueTree, store.OwnerStoresPullRequestHeads} {
		for _, queue := range []bool{true, false} {
			t.Run(fmt.Sprintf("event in %s queued %t", rule, queue), func(t *testing.T) {
				ctx := store.WithOwnerRules(t.Context(), "POST /authorized-owner-operation", []store.OwnerRule{rule})
				ctx = store.WithViewer(ctx, store.Viewer{Person: sightOutsider, Sees: []string{sightSeen}})
				tx, err := request.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				event, err := appendInside(ctx, tx, rule, queue)
				if err != nil {
					t.Fatalf("append the event in %s: %v", rule, err)
				}
				payload := event.Payload.(model.IssueEligibilityChangedEventPayload)
				if payload.Eligible == nil || *payload.Eligible || !slices.Equal(payload.UnmetBlockers, waiting.hidden) {
					t.Errorf("the event of %s stores %+v, want it held by %v", waiting.key, payload.IssueEligibility, waiting.hidden)
				}
			})
		}
	}
	for _, callbackFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("transaction authority ends after callback failure %t", callbackFails), func(t *testing.T) {
			var refusals atomic.Int64
			ctx := context.WithValue(t.Context(), expectsUndeclaredRules{}, &refusals)
			ctx = store.WithOwnerRules(ctx, "POST /authorized-owner-operation", []store.OwnerRule{store.OwnerStoresPullRequestHeads})
			ctx = store.WithViewer(ctx, store.Viewer{Person: sightOutsider, Sees: []string{sightSeen}})
			tx, err := request.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var callbackErr error
			if callbackFails {
				callbackErr = errors.New("the enclosing operation failed after its append")
			}
			err = store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) error {
				if _, err := appendIn(ctx, tx); err != nil {
					return fmt.Errorf("append inside the authorized operation: %w", err)
				}
				return callbackErr
			})
			if !errors.Is(err, callbackErr) {
				t.Fatalf("the owner callback returned %v, want %v", err, callbackErr)
			}
			if _, err := appendIn(ctx, tx); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
				t.Errorf("an event after its authorizing operation ended: %v, want %v", err, store.ErrOwnerRuleNotDeclared)
			}
		})
	}
	for _, nested := range []struct {
		name         string
		outer, inner store.OwnerRule
		innerStores  bool
		innerErr     error
	}{
		{"an unrelated operation inside an allowed one", store.OwnerStoresPullRequestHeads, store.OwnerFiltersIssueKeys, false, nil},
		{"an unrelated operation that fails inside an allowed one", store.OwnerStoresPullRequestHeads, store.OwnerFiltersIssueKeys, false, errors.New("the inner operation failed")},
		{"an allowed operation inside an unrelated one", store.OwnerFiltersIssueKeys, store.OwnerStoresPullRequestHeads, true, nil},
		{"an allowed operation that fails inside an unrelated one", store.OwnerFiltersIssueKeys, store.OwnerStoresPullRequestHeads, true, errors.New("the inner operation failed")},
	} {
		t.Run(nested.name, func(t *testing.T) {
			var refusals atomic.Int64
			ctx := context.WithValue(t.Context(), expectsUndeclaredRules{}, &refusals)
			ctx = store.WithOwnerRules(ctx, "POST /nested-owner-operations", []store.OwnerRule{nested.outer, nested.inner})
			ctx = store.WithViewer(ctx, store.Viewer{Person: sightOutsider, Sees: []string{sightSeen}})
			tx, err := request.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			appended := func(what string, stores bool, err error) {
				t.Helper()
				if stores && err != nil || !stores && !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
					t.Errorf("an event %s: %v; want it stored: %t, refused as undeclared: %t", what, err, stores, !stores)
				}
			}
			if err := store.AsOwner(ctx, tx, nested.outer, func(tx pgx.Tx) error {
				if err := store.AsOwner(ctx, tx, nested.inner, func(tx pgx.Tx) error {
					_, err := appendIn(ctx, tx)
					appended("in the inner operation", nested.innerStores, err)
					return nested.innerErr
				}); !errors.Is(err, nested.innerErr) {
					return fmt.Errorf("the inner operation returned %w, want %w", err, nested.innerErr)
				}
				_, err := appendIn(ctx, tx)
				appended("in the outer operation, after the inner one", !nested.innerStores, err)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("queue authority ends with its callback", func(t *testing.T) {
		before := stored(t)
		var refusals atomic.Int64
		ctx := context.WithValue(t.Context(), expectsUndeclaredRules{}, &refusals)
		ctx = store.WithOwnerRules(ctx, "POST /authorized-owner-operation", []store.OwnerRule{store.OwnerDerivesIssueEvents})
		ctx = store.WithViewer(ctx, store.Viewer{Person: sightOutsider, Sees: []string{sightSeen}})
		tx, err := request.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		batch := store.NewWriteBatch(ctx)
		event := model.Event{
			IssueKey: &waiting.key, Type: model.IssueEligibilityChangedEventType, Actor: model.Actor{Kind: "user", ID: sightOutsider},
			Payload: model.IssueEligibilityChangedEventPayload{Key: waiting.key},
		}
		var queued error
		store.QueueAsOwner(&batch, store.OwnerDerivesIssueEvents, func(batch *store.WriteBatch) {
			queued = events.NewBroker().QueueAppend(batch, event, func(model.Event) {})
		})
		if queued != nil {
			t.Fatal(queued)
		}
		if err := events.NewBroker().QueueAppend(&batch, event, func(model.Event) {}); err != nil {
			t.Fatal(err)
		}
		if err := batch.Send(ctx, tx); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Errorf("an event queued after its authorizing operation ended: %v, want %v", err, store.ErrOwnerRuleNotDeclared)
		}
		if err := tx.Commit(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) && !errors.Is(err, pgx.ErrTxCommitRollback) {
			t.Fatalf("finish the refused transaction: %v", err)
		}
		if after := stored(t); after != before {
			t.Errorf("the refused batch changed its owner, revision or stored events\nbefore: %s\nafter: %s", before, after)
		}
	})
}

func TestTheEventOfANewIssueCountsAHiddenBlocker(t *testing.T) {
	t.Parallel()
	held := newHiddenBlockers(t)
	ctx := store.WithOwnerRules(t.Context(), "POST /issues", []store.OwnerRule{store.OwnerRecordsIssueWrites})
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
