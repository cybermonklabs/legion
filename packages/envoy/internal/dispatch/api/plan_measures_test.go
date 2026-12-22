package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	goalMeasuresPath      = "/api/v2/goal-measures"
	measuresHolder        = "item-holder"
	measuresNextHolder    = "new-holder"
	measuresOriginalActor = `{"kind":"session","id":"item-holder","proven":true}`
	measuresForeignActor  = `{"kind":"session","id":"new-holder","proven":true}`
	measuresPersonActor   = `{"kind":"user","id":"alice","proven":true}`
	measuresRequest       = `{"person":"alice","link":"https://example.com/request"}`
	measuresDecision      = `{"person":"alice","link":"https://example.com/other-author","confirmed":false}`
)

var measuresStart = time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)

func TestGoalMeasuresCountsSixHistoricalFactsAndNothingInADisjointWindow(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createPlainIssue(t, handler, "MEAS")
	read := func(from, to time.Time) map[string][]measurementEvidence {
		t.Helper()
		return readGoalMeasureEvidence(t, dispatchRequest(t, handler, http.MethodGet,
			goalMeasuresURL(from, to, url.Values{"issue": {issue}}), nil, "alice"))
	}
	from, to := measuresStart, measuresStart.Add(6*time.Hour)
	empty := map[string][]measurementEvidence{
		"removals": {}, "late_waits": {}, "unconfirmed_drops": {},
		"hand_offs": {}, "early_local_ends": {}, "open_at_end": {},
	}
	if got := read(from, to); !reflect.DeepEqual(got, empty) {
		t.Fatalf("same window without source facts = %+v, want six empty arrays", got)
	}
	want := seedGoalMeasures(t, database, issue)
	if got := read(from, to); !reflect.DeepEqual(got, want) {
		t.Fatalf("historical report = %+v, want %+v", got, want)
	}
	if got := read(from.Add(-24*time.Hour), from); !reflect.DeepEqual(got, empty) {
		t.Fatalf("disjoint window = %+v, want six empty arrays", got)
	}
	startBetweenRows := from.Add(time.Nanosecond)
	between := read(startBetweenRows, from.Add(time.Hour+time.Nanosecond))
	if len(between["early_local_ends"]) != 0 || !reflect.DeepEqual(between["late_waits"], want["late_waits"]) {
		t.Fatalf("sub-microsecond bounds included the local end or excluded the wake: %+v", between)
	}
}

func TestGoalMeasuresUsesTheCallersVisibilityOnAllSixLists(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	public := rig.issue(t, brokerTestProject, "Public measures", nil)
	private := rig.issue(t, privateTestProject, "Private measures", nil)
	rig.makePrivate(t)
	seedPeople(t, rig.database, "bob")
	wantPublic := seedGoalMeasures(t, rig.database, public)
	wantPrivate := seedGoalMeasures(t, rig.database, private)
	path := func(query url.Values) string {
		return goalMeasuresURL(measuresStart, measuresStart.Add(6*time.Hour), query)
	}
	read := func(response *httptest.ResponseRecorder, expected string, want map[string][]measurementEvidence) {
		t.Helper()
		if got := readGoalMeasureEvidence(t, response); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s = %+v, want %+v", expected, got, want)
		}
	}
	read(rig.asPerson(t, http.MethodGet, path(url.Values{"issue": {private}, "project": {privateTestProject}}), nil), "owner's explicit read", wantPrivate)
	read(rig.send(t, namingToken, http.MethodGet, path(url.Values{"project": {privateTestProject}}), nil), "credential that lists the private project", wantPrivate)
	read(dispatchRequest(t, rig.handler, http.MethodGet, path(nil), nil, "bob"), "non-member's wide read", wantPublic)
	read(rig.send(t, scopedToken, http.MethodGet, path(nil), nil), "owner's token that does not list the private project", wantPublic)
	both := path(url.Values{"project": {brokerTestProject, privateTestProject}})
	combined := readGoalMeasureEvidence(t, rig.asPerson(t, http.MethodGet, both, nil))
	for name, rows := range combined {
		if len(rows) != 2 || rows[0].Issue == rows[1].Issue ||
			(rows[0].Issue != public && rows[0].Issue != private) ||
			(rows[1].Issue != public && rows[1].Issue != private) {
			t.Fatalf("%s for both projects = %+v, want one row per project", name, rows)
		}
	}
	assertRankRouteRefusal(t, dispatchRequest(t, rig.handler, http.MethodGet, both, nil, "bob"), http.StatusNotFound, "PROJECT_NOT_FOUND")
	assertRankRouteRefusal(t, rig.send(t, scopedToken, http.MethodGet, both, nil), http.StatusNotFound, "PROJECT_NOT_FOUND")
	for _, tc := range []struct {
		key, hidden, missing, code string
	}{
		{"issue", private, "NOPE-404", "ISSUE_NOT_FOUND"},
		{"project", privateTestProject, "NOPE", "PROJECT_NOT_FOUND"},
	} {
		for _, target := range []string{tc.hidden, tc.missing} {
			address := path(url.Values{tc.key: {target}})
			assertRankRouteRefusal(t, dispatchRequest(t, rig.handler, http.MethodGet, address, nil, "bob"), http.StatusNotFound, tc.code)
			assertRankRouteRefusal(t, rig.send(t, scopedToken, http.MethodGet, address, nil), http.StatusNotFound, tc.code)
		}
	}
}

func TestGoalMeasuresJudgesTheDecisionAgainstTheFirstRequester(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createPlainIssue(t, handler, "MEAS")
	before := measuresStart.Add(-time.Hour)
	dropped := measuresStart.Add(time.Minute)
	bobRequest := `{"person":"bob","link":"https://example.com/bob-request"}`
	bobDecision := `{"person":"bob","link":"https://example.com/bob-decision","confirmed":true}`
	switched := seedMeasureItem(t, database, issue, "switched", "open", measuresHolder, before)
	seedMeasureRevision(t, database, switched, "open", measuresHolder, measuresPersonActor, before.Add(time.Minute), nil, measuresRequest, nil)
	seedMeasureRevision(t, database, switched, "open", measuresHolder, measuresPersonActor, before.Add(2*time.Minute), nil, bobRequest, nil)
	seedMeasureRevision(t, database, switched, "dropped", measuresHolder, measuresOriginalActor, dropped, nil, bobRequest, bobDecision)
	confirmed := seedMeasureItem(t, database, issue, "confirmed", "open", measuresHolder, before)
	seedMeasureRevision(t, database, confirmed, "dropped", measuresHolder, measuresOriginalActor, dropped, nil, bobRequest, bobDecision)
	notRequested := seedMeasureItem(t, database, issue, "not-yet-requested", "open", measuresHolder, before)
	seedMeasureRevision(t, database, notRequested, "dropped", measuresHolder, measuresOriginalActor, dropped, nil, nil, measuresDecision)
	seedMeasureRevision(t, database, notRequested, "open", measuresHolder, measuresPersonActor, dropped.Add(time.Hour), nil, measuresRequest, nil)

	address := goalMeasuresURL(measuresStart, dropped.Add(time.Minute), url.Values{"issue": {issue}})
	got := readGoalMeasureEvidence(t, dispatchRequest(t, handler, http.MethodGet, address, nil, "alice"))["unconfirmed_drops"]
	want := []measurementEvidence{{
		Issue: issue, ItemID: switched, BlockID: "switched", Revision: 4, Holder: measuresHolder, ChangedAt: &dropped,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unconfirmed drops after a requester change = %+v, want %+v", got, want)
	}
}

func TestGoalMeasuresReadsConfirmationAfterRequesterChanges(t *testing.T) {
	t.Parallel()
	from := time.Now().UTC().Truncate(time.Microsecond)
	fake := clocktest.New(from)
	handler, _, _ := newTestServer(t, testServerOptions{clock: fake})
	issue := createPlainIssue(t, handler, "MEAS")
	createIssueDocument(t, handler, issue, "plan.md", `
:::plan_task{#first}
Drop with the original requester's decision.
:::

:::plan_task{#second}
Drop without the original requester's decision.
:::
`)
	decision := createIssueDocument(t, handler, issue, "decision.md", "Alice decided to cancel the work.\n")
	link := "dispatch://" + issue + "/artifact/" + decision.Slug + "@v1"
	root := "/api/v2/issues/" + issue
	update := func(key string, fields func(block string) map[string]any) {
		t.Helper()
		fake.Advance(time.Minute)
		read := dispatchRequest(t, handler, http.MethodGet, root+"/items", nil, "alice")
		requireTaken(t, "read owner items", read, http.StatusOK)
		items := decodeBody[struct {
			Items []checkedPlanItem `json:"items"`
		}](t, read).Items
		if len(items) != 2 {
			t.Fatalf("read %d owner items, want two", len(items))
		}
		changes := make([]map[string]any, 0, len(items))
		for _, item := range items {
			change := fields(item.Block)
			change["item_id"], change["revision"] = item.ID, item.Version
			changes = append(changes, change)
		}
		reply := keyedRequest(t, handler, http.MethodPost, root+"/plan-updates",
			map[string]any{"note": key, "changes": changes}, "alice", key)
		requireTaken(t, key, reply, http.StatusOK)
	}
	for _, person := range []string{"alice", "bob"} {
		update("request-"+person, func(string) map[string]any {
			return map[string]any{"requested_by": map[string]string{
				"person": person, "link": "https://example.com/request-" + person,
			}}
		})
	}
	update("drop-with-decisions", func(block string) map[string]any {
		decider := "alice"
		if block == "second" {
			decider = "bob"
		}
		return map[string]any{"state": "dropped", "reason": "Do not run it",
			"decided_by": map[string]string{"person": decider, "link": link}}
	})
	address := goalMeasuresURL(from, fake.Now().Add(time.Minute), url.Values{"issue": {issue}})
	got := readGoalMeasureEvidence(t, dispatchRequest(t, handler, http.MethodGet, address, nil, "alice"))["unconfirmed_drops"]
	if len(got) != 1 || got[0].BlockID != "second" {
		t.Fatalf("unconfirmed drops = %+v, want only the drop Alice did not decide", got)
	}
}

func TestGoalMeasuresLateWaitGraceUsesRecordedWakeTimeAndProvenHolder(t *testing.T) {
	t.Parallel()
	woke := measuresStart.Add(time.Hour)
	now := woke.Add(time.Hour - time.Microsecond)
	fake := clocktest.New(now)
	handler, database, _ := newTestServer(t, testServerOptions{clock: fake})
	issue := createPlainIssue(t, handler, "GRACE")
	goal := seedMeasureGoal(t, database, issue, measuresStart)
	seeds := []struct {
		block, actor, reason string
		offset               time.Duration
	}{
		{"no-write", "", "check_due", 0},
		{"foreign", measuresForeignActor, "check_repeat", time.Minute},
		{"forged", `{"kind":"user","id":"alice","proven":true,"act":{"session":"item-holder"}}`, "check_due", time.Minute},
		{"timely", measuresOriginalActor, "check_due", time.Hour - time.Microsecond},
		{"at-deadline", measuresOriginalActor, "check_repeat", time.Hour},
		{"too-late", measuresOriginalActor, "check_due", time.Hour + time.Microsecond},
		{"acts-for-person", `{"kind":"user","id":"alice","proven":true,"act":{"session":"item-holder","session_proven":true}}`, "check_repeat", time.Minute},
		{"before-wake", measuresOriginalActor, "check_repeat", -time.Microsecond},
		{"target-ended", "", "ask_resolved", 0},
	}
	want := []measurementEvidence{}
	for _, seed := range seeds {
		id := seedMeasureItem(t, database, issue, seed.block, "waiting", measuresHolder, measuresStart)
		if seed.actor != "" && seed.offset < 0 {
			seedMeasureRevision(t, database, id, "waiting", measuresHolder, seed.actor, woke.Add(seed.offset), nil, nil, nil)
		}
		revision := int64(1)
		if seed.offset < 0 {
			revision = 2
		}
		wakeID, eventID := seedMeasureWake(t, database, issue, goal, id, seed.reason, revision, woke)
		if seed.actor != "" && seed.offset > 0 {
			seedMeasureRevision(t, database, id, "waiting", measuresHolder, seed.actor, woke.Add(seed.offset), nil, nil, nil)
		}
		switch seed.block {
		case "no-write", "foreign", "forged", "too-late", "before-wake":
			want = append(want, measurementEvidence{Issue: issue, ItemID: id, GoalID: goal,
				WakeID: wakeID, EventID: eventID, Revision: revision, Reason: seed.reason,
				Holder: measuresHolder, WokeAt: &woke})
		}
	}
	// The wake is in the report; its entire grace interval is not. Judge the write against the wake.
	address := goalMeasuresURL(woke, woke.Add(time.Second), nil)
	read := func() []measurementEvidence {
		t.Helper()
		return readGoalMeasureEvidence(t, dispatchRequest(t, handler, http.MethodGet, address, nil, "alice"))["late_waits"]
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("wakes were called late before the grace elapsed: %+v", got)
	}
	fake.Advance(time.Second)
	if got := read(); !reflect.DeepEqual(got, want) {
		t.Fatalf("late waits = %+v, want %+v", got, want)
	}
}

func TestGoalMeasuresRefusesInvalidWindowsAndUnauthenticatedReads(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	start := "2026-01-02T00:00:00Z"
	end := "2026-01-02T01:00:00Z"
	for _, tc := range []struct{ from, to string }{
		{"", end}, {start, ""}, {end, start}, {start, start}, {"2026-01-02", end},
		{"2026-01-02T0:00:00Z", end}, {"2026-01-02T00:00:00,5Z", end},
		{"2026-01-02T00:00:00-01:00", end}, {start, "2026-02-30T00:00:00Z"},
	} {
		query := url.Values{}
		if tc.from != "" {
			query.Set("from", tc.from)
		}
		if tc.to != "" {
			query.Set("to", tc.to)
		}
		assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, goalMeasuresPath+"?"+query.Encode(), nil, "alice"), http.StatusBadRequest, "INVALID_QUERY")
	}
	address := goalMeasuresPath + "?" + url.Values{"from": {"2026-01-02T00:00:00+00:00"}, "to": {end}}.Encode()
	if got := dispatchRequest(t, handler, http.MethodGet, address, nil, "alice"); got.Code != http.StatusOK {
		t.Fatalf("a numeric UTC offset: %d %s", got.Code, got.Body)
	}
	assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, address+"&extra=one", nil, "alice"), http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
	assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, address, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
}

// The evidence reader is independent of the handler's response types and rejects null lists.
type measurementEvidence struct {
	Issue         string     `json:"issue"`
	ItemID        string     `json:"item_id"`
	GoalID        string     `json:"goal_id"`
	WakeID        string     `json:"wake_id"`
	EventID       int64      `json:"event_id"`
	BlockID       string     `json:"block_id"`
	Revision      int64      `json:"revision"`
	State         string     `json:"state"`
	Holder        string     `json:"holder_session"`
	RemovedAt     *time.Time `json:"removed_at"`
	Disposition   string     `json:"disposition"`
	DispositionAt *time.Time `json:"disposition_at"`
	WokeAt        *time.Time `json:"woke_at"`
	ChangedAt     *time.Time `json:"changed_at"`
	FromHolder    string     `json:"from_holder_session"`
	ToHolder      string     `json:"to_holder_session"`
	Reason        string     `json:"reason"`
	SessionID     string     `json:"session_id"`
	Kind          string     `json:"kind"`
	HostGoalID    string     `json:"host_goal_id"`
	RecordedAt    *time.Time `json:"recorded_at"`
	EndedAt       *time.Time `json:"ended_at"`
	EndReason     string     `json:"end_reason"`
}

func readGoalMeasureEvidence(t *testing.T, response *httptest.ResponseRecorder) map[string][]measurementEvidence {
	t.Helper()
	var got map[string][]measurementEvidence
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != http.StatusOK {
		t.Fatalf("goal measures: %d %s (%v)", response.Code, response.Body, err)
	}
	if len(got) != 6 {
		t.Fatalf("want exactly six arrays, got %s", response.Body)
	}
	for _, name := range []string{"removals", "late_waits", "unconfirmed_drops", "hand_offs", "early_local_ends", "open_at_end"} {
		if got[name] == nil {
			t.Fatalf("%s is missing or null in %s", name, response.Body)
		}
		for _, entry := range got[name] {
			for _, at := range []*time.Time{entry.RemovedAt, entry.DispositionAt, entry.WokeAt, entry.ChangedAt, entry.RecordedAt, entry.EndedAt} {
				if at != nil {
					*at = at.UTC()
				}
			}
		}
	}
	return got
}

func goalMeasuresURL(from, to time.Time, filters url.Values) string {
	query := url.Values{"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}}
	maps.Copy(query, filters)
	return goalMeasuresPath + "?" + query.Encode()
}

func seedGoalMeasures(t *testing.T, database *store.Store, issue string) map[string][]measurementEvidence {
	t.Helper()
	local := measuresStart
	ended := local.Add(15 * time.Minute)
	before := local.Add(-48 * time.Hour)
	open := seedMeasureItem(t, database, issue, "open-at-end", "waiting", measuresHolder, before)
	stoppedGoal := seedMeasureGoal(t, database, issue, before)
	seedExec(t, database, "the local goal completion", `insert into dispatch_goal_local_ends (goal_id, session_id, host_goal_id, kind, recorded_at)
		values ($1, 'goal-holder', 'host-goal', 'complete', $2)`, stoppedGoal, local)
	seedExec(t, database, "the stopped goal", `update dispatch_goals set ended_at = $2, end_reason = 'stopped',
		open_item_ids = array[$3::text] where goal_id = $1`, stoppedGoal, ended, open)

	start := local.Add(30 * time.Minute)
	removal := start.Add(15 * time.Minute)
	woke, moved, dropped, later := local.Add(time.Hour), local.Add(2*time.Hour), local.Add(3*time.Hour), local.Add(25*time.Hour)
	removed := seedMeasureItem(t, database, issue, "removed", "open", measuresHolder, start)
	seedMeasureRevision(t, database, removed, "open", measuresHolder, measuresPersonActor, removal, &removal, nil, nil)
	restored := start.Add(2 * time.Hour)
	seedMeasureRevision(t, database, removed, "open", measuresHolder, measuresPersonActor, restored, nil, nil, nil)
	removedAgain := start.Add(3 * time.Hour)
	seedMeasureRevision(t, database, removed, "open", measuresHolder, measuresPersonActor, removedAgain, &removedAgain, nil, nil)
	seedMeasureRevision(t, database, removed, "done", measuresHolder, measuresOriginalActor, later, &removedAgain, nil, nil)
	late := seedMeasureItem(t, database, issue, "late", "waiting", measuresHolder, start)
	goal := seedMeasureGoal(t, database, issue, start)
	wakeID, eventID := seedMeasureWake(t, database, issue, goal, late, "check_due", 1, woke)
	unconfirmed := seedMeasureItem(t, database, issue, "unconfirmed", "open", measuresHolder, start)
	seedMeasureRevision(t, database, unconfirmed, "dropped", measuresHolder, measuresOriginalActor, dropped, nil, measuresRequest, measuresDecision)
	seedMeasureRevision(t, database, unconfirmed, "dropped", measuresHolder, measuresOriginalActor, dropped.Add(time.Hour), nil, measuresRequest, measuresDecision)
	confirmed := seedMeasureItem(t, database, issue, "confirmed", "open", measuresHolder, start)
	seedMeasureRevision(t, database, confirmed, "dropped", measuresHolder, measuresOriginalActor, dropped, nil, measuresRequest,
		`{"person":"alice","link":"https://example.com/decision","confirmed":true}`)
	handoff := seedMeasureItem(t, database, issue, "hand-off", "open", measuresHolder, start)
	seedMeasureRevision(t, database, handoff, "open", measuresNextHolder, measuresOriginalActor, moved, nil, nil, nil)
	seedMeasureRevision(t, database, handoff, "open", "third-holder", measuresForeignActor, later, nil, nil, nil)
	seedMeasureRevision(t, database, open, "done", measuresNextHolder, measuresPersonActor, later, nil, nil, nil)
	seedExec(t, database, "a later goal stop outside the report", `update dispatch_goals set ended_at = $2, end_reason = 'stopped',
		open_item_ids = array[$3::text, $4::text] where goal_id = $1`, goal, later.Add(time.Hour), late, handoff)
	return map[string][]measurementEvidence{
		"removals": {{Issue: issue, ItemID: removed, BlockID: "removed", Holder: measuresHolder, Revision: 2,
			State: "open", RemovedAt: &removal, Disposition: "done", DispositionAt: &later}},
		"late_waits": {{Issue: issue, ItemID: late, GoalID: goal, WakeID: wakeID, EventID: eventID, Holder: measuresHolder,
			Revision: 1, Reason: "check_due", WokeAt: &woke}},
		"unconfirmed_drops": {{Issue: issue, ItemID: unconfirmed, BlockID: "unconfirmed", Holder: measuresHolder, Revision: 2, ChangedAt: &dropped}},
		"hand_offs": {{Issue: issue, ItemID: handoff, BlockID: "hand-off", Revision: 2, ChangedAt: &moved,
			FromHolder: measuresHolder, ToHolder: measuresNextHolder}},
		"early_local_ends": {{Issue: issue, GoalID: stoppedGoal, SessionID: "goal-holder", HostGoalID: "host-goal", Kind: "complete", RecordedAt: &local}},
		"open_at_end": {{Issue: issue, GoalID: stoppedGoal, ItemID: open, BlockID: "open-at-end", Holder: measuresHolder, Revision: 1,
			State: "waiting", EndedAt: &ended, EndReason: "stopped"}},
	}
}

func seedMeasureItem(t *testing.T, database *store.Store, issue, block, state, holder string, at time.Time) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), `with changed as (
		insert into plan_owner_items (issue_key, block_id, title, state, holder_session, waits_on, check_at, updated_at, updated_by)
		values ($1, $2, $2, $3, $4, case when $3 = 'waiting' then '{"kind":"time"}'::jsonb end,
			case when $3 = 'waiting' then $5::timestamptz end, $5, $6) returning *
	), history as (
		insert into plan_owner_item_history (item_id, revision, changed_at, actor, item)
		select item_id, revision, updated_at, updated_by, to_jsonb(changed) from changed
	)
	select item_id::text from changed`, issue, block, state, holder, at, measuresPersonActor).Scan(&id); err != nil {
		t.Fatalf("seed item %s: %v", block, err)
	}
	return id
}

func seedMeasureRevision(t *testing.T, database *store.Store, id, state, holder, actor string, at time.Time, removed *time.Time, request, decision any) {
	t.Helper()
	seedExec(t, database, "the stored owner-item revision", `with changed as (
		update plan_owner_items set state = $2, holder_session = $3, updated_by = $4, updated_at = $5, removed_at = $6, requested_by = $7,
			decided_by = $8, revision = revision + 1, evidence_url = case when $2 = 'done' then 'https://example.com/done' else '' end,
			reason = case when $2 = 'dropped' then 'Decided elsewhere' else '' end where item_id = $1 returning *
	)
	insert into plan_owner_item_history (item_id, revision, changed_at, actor, item)
	select item_id, revision, updated_at, updated_by, to_jsonb(changed) from changed`, id, state, holder, actor, at, removed, request, decision)
}

func seedMeasureGoal(t *testing.T, database *store.Store, issue string, at time.Time) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), `insert into dispatch_goals (issue_key, holder_kind, holder_session, started_at, started_by)
		values ($1, 'session', 'goal-holder', $2, $3) returning goal_id::text`, issue, at, measuresPersonActor).Scan(&id); err != nil {
		t.Fatalf("seed goal: %v", err)
	}
	return id
}

func seedMeasureWake(t *testing.T, database *store.Store, issue, goal, item, reason string, revision int64, at time.Time) (string, int64) {
	t.Helper()
	var wakeID string
	var eventID int64
	if err := database.Pool.QueryRow(t.Context(), `with wake as (select gen_random_uuid() as id), event as (
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1), 'goal.wake',
			'{"kind":"system","id":"dispatch"}', jsonb_build_object('wake_id', wake.id, 'goal_id', $2::uuid,
			'issue', $1::text, 'item_id', $3::uuid, 'revision', $4::bigint)
			|| case when $5::text in ('check_due', 'check_repeat') then jsonb_build_object('reason', $5::text)
				else '{}'::jsonb end, false, $6
		from wake returning id
	)
	insert into plan_goal_wakes (wake_id, goal_id, issue_key, item_id, revision, reason, terminal, due_at, event_id, holder_session, wait_started_at)
	select wake.id, $2, $1, $3, $4, $5, $5 not in ('check_due', 'check_repeat'), $6::timestamptz - interval '15 minutes',
		event.id, $7, case when $5 not in ('check_due', 'check_repeat') then $6::timestamptz end from wake, event
	returning wake_id::text, event_id`, issue, goal, item, revision, reason, at, measuresHolder).Scan(&wakeID, &eventID); err != nil {
		t.Fatalf("seed %s wake: %v", reason, err)
	}
	return wakeID, eventID
}

func TestTerminalGoalWakesAreNotInEventLogs(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	path := "/issues/" + issue + "/events"
	read := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		response := rig.asPerson(t, http.MethodGet, path, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: %d %s", path, response.Code, response.Body)
		}
		return response
	}
	before := decodeBody[page[model.Event]](t, read("/api/v2"+path)).Total
	item := seedMeasureItem(t, rig.database, issue, "wake-log", "open", measuresHolder, measuresStart)
	goal := seedMeasureGoal(t, rig.database, issue, measuresStart)
	_, timed := seedMeasureWake(t, rig.database, issue, goal, item, "check_due", 1, measuresStart.Add(time.Hour))
	_, terminal := seedMeasureWake(t, rig.database, issue, goal, item, "ask_answered", 1, measuresStart.Add(2*time.Hour))
	var timedSeq int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		update issues set last_seq = (select seq from events where id = $2) where key = $1
		returning (select seq from events where id = $3)
	`, issue, terminal, timed).Scan(&timedSeq); err != nil {
		t.Fatal(err)
	}
	assertReads := func(surface string, rows []model.Event) {
		t.Helper()
		timedCount := 0
		for _, event := range rows {
			switch event.ID {
			case terminal:
				t.Fatalf("%s disclosed a protected terminal wake", surface)
			case timed:
				timedCount++
			}
		}
		if timedCount != 1 {
			t.Fatalf("%s contains %d ordinary timed wakes, want one", surface, timedCount)
		}
	}
	assertReads("v1 issue log", decodeBody[[]model.Event](t, read("/api/v1"+path)))
	after := decodeBody[page[model.Event]](t, read("/api/v2"+path))
	assertReads("v2 issue log", after.Items)
	if after.Total != before+1 {
		t.Fatalf("log total increased by %d, want only the timed wake", after.Total-before)
	}
	assertReads("v1 global log", decodeBody[[]model.Event](t, read("/api/v1/events/log")))
	assertReads("v2 global log", decodeBody[logPage[model.Event]](t, read("/api/v2/events")).Items)
	batch := decodeBody[eventPagesV2](t, read("/api/v2/events/pages?"+url.Values{
		"issue": {issue}, "events_limit": {"1"},
	}.Encode()))
	if len(batch.Pages) != 1 || len(batch.Pages[0].Events) != 1 ||
		batch.Pages[0].Events[0].Type != "goal.wake" || batch.Pages[0].Events[0].Seq != timedSeq {
		t.Fatalf("v2 batched log = %+v, want only the timed wake at seq %d", batch, timedSeq)
	}
}
