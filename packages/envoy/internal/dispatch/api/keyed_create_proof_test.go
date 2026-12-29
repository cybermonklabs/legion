//go:build testhooks

package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

type createProofRow struct {
	Table    string         `json:"table"`
	Identity string         `json:"identity"`
	Key      map[string]any `json:"key"`
	Body     map[string]any `json:"-"`
}

func (row createProofRow) String() string {
	return row.Table + "/" + row.Identity
}

type createProofEvent struct {
	ID        int64           `json:"id"`
	Owner     string          `json:"owner"`
	Sequence  int             `json:"sequence"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"-"`
	Published bool            `json:"published"`
	Pending   bool            `json:"pending"`
}

type createProofOpenedEvent struct {
	AskID string `json:"ask_id"`
	ID    int64  `json:"id"`
}

type createProofAck struct {
	Status          int                      `json:"status"`
	Digest          string                   `json:"digest"`
	Identities      []string                 `json:"-"`
	BoundIdentities []string                 `json:"identities"`
	EventIDs        []int64                  `json:"event_ids"`
	OpenedEvents    []createProofOpenedEvent `json:"opened_events,omitempty"`
}

type createProofEvidence struct {
	Scenario          string             `json:"scenario"`
	Acknowledgements  []createProofAck   `json:"acknowledgements"`
	Creations         []createProofRow   `json:"creations"`
	CommittedEvents   []createProofEvent `json:"committed_events"`
	ConsumedEventIDs  []int64            `json:"consumed_event_ids"`
	Acknowledged      int                `json:"acknowledged"`
	Lost              int                `json:"lost"`
	Doubled           int                `json:"doubled"`
	EventDoubled      int                `json:"event_doubled"`
	Replay            string             `json:"replay"`
	ChangedBodyStatus int                `json:"changed_body_status"`
	EventAbsence      string             `json:"event_absence,omitempty"`
	EventProblems     []string           `json:"event_problems,omitempty"`
}

func everyKeyedCreateReplaysWithoutAnotherCreation(t *testing.T, registry []apiRoute) {
	fixtures := createProofFixtures(registry)
	if len(fixtures) == 0 {
		t.Fatal("the full route registry supplied no create fixtures")
	}
	createProofCensus(t, registry, fixtures)
	for bucket := range 4 {
		t.Run(fmt.Sprintf("partition-%d", bucket), func(t *testing.T) {
			t.Parallel()
			tour := newRouteTour(t)
			for index, fixture := range fixtures {
				if index%4 != bucket {
					continue
				}
				t.Run(fixture.Route+"/"+fixture.Variant, func(t *testing.T) {
					var fixtureTour *routeTour
					var request tourRequest
					var external func(*testing.T) []createProofRow
					if fixture.SetupExternal != nil {
						fixtureTour, request, external = fixture.SetupExternal(t, tour)
					} else {
						fixtureTour, request = fixture.Setup(t, tour)
					}
					route := createProofRoute(t, fixtureTour, fixture.Route)
					createProofScenario(t, fixtureTour, route, fixture, request, external)
				})
			}
		})
	}
}

func createProofRoute(t *testing.T, tour *routeTour, name string) apiRoute {
	t.Helper()
	served := tour.served
	if served == nil {
		for _, quiet := range quietServersOn(tour.database.Pool.Config().ConnConfig.Database) {
			served = quiet.served
		}
	}
	if served == nil {
		t.Fatalf("%s: no registered server supplies the actual mounted route", name)
	}
	for _, route := range served.routes() {
		if route.Method+" "+route.Pattern == name {
			if !keyedMethod(route) {
				t.Fatalf("fixture %s is not keyed", name)
			}
			return route
		}
	}
	t.Fatalf("fixture %s has no route in server.routes()", name)
	return apiRoute{}
}

func createProofScenario(t *testing.T, tour *routeTour, route apiRoute, fixture createProofFixture, request tourRequest, external func(*testing.T) []createProofRow) {
	t.Helper()
	createProofQuiet(t, tour)
	request.Header = request.Header.Clone()
	if request.Header == nil {
		request.Header = make(http.Header)
	}
	request.Header.Set("Prefer", RecipientPreference)
	tables := slices.Clone(fixture.Primary)
	if strings.HasSuffix(fixture.Route, "/legion-outages") {
		tables = []string{"issues", "comments", "core_outage_items", "core_outage_effects"}
	}
	before := createProofRows(t, tour.database, tables)
	if external != nil {
		before = append(before, external(t)...)
	}
	var beforeEventArtifacts []createProofRow
	if strings.HasSuffix(fixture.Route, "/legion-outages") {
		beforeEventArtifacts = createProofRows(t, tour.database, []string{"artifacts"})
	}
	firstEvent := lastEventID(t, tour.database)
	consumed, finishConsumer := createProofConsumer(t, tour)
	var checkCreated func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent)
	if fixture.Before != nil {
		checkCreated = fixture.Before(t, tour, request)
	}
	var buildEvents createProofEventBuilder
	if fixture.ExpectEvents != nil {
		buildEvents = fixture.ExpectEvents(t, tour, request)
		if buildEvents == nil {
			t.Fatal("event capture returned no expected-event builder")
		}
	}
	key := uuid.NewString()
	first := tour.send(t, route, request, key)
	if first.Code != fixture.Status || first.Code < 200 || first.Code >= 300 {
		t.Fatalf("valid create %s: %d %s, want %d", fixture.Source, first.Code, first.Body.String(), fixture.Status)
	}
	ack := createProofAcknowledgement(t, first)
	if fixture.Acknowledgement != nil {
		fixture.Acknowledgement(t, first)
	}
	createProofQuiet(t, tour)
	after := createProofRows(t, tour.database, tables)
	if external != nil {
		after = append(after, external(t)...)
	}
	created := createProofNewRows(before, after)
	for _, table := range append(slices.Clone(fixture.Primary), fixture.ExternalPrimary...) {
		if !slices.ContainsFunc(created, func(row createProofRow) bool { return row.Table == table }) {
			t.Fatalf("successful create added no primary identity to %s: before=%v after=%v", table, before, after)
		}
	}
	committed := createProofEvents(t, tour.database, firstEvent)
	if strings.HasSuffix(fixture.Route, "/legion-outages") {
		createProofOutage(t, fixture, request, first, created)
	}
	if checkCreated != nil {
		checkCreated(t, first, created, committed)
	}
	var expectedEvents []createProofExpectedEvent
	if buildEvents != nil {
		eventRows := created
		if strings.HasSuffix(fixture.Route, "/legion-outages") {
			eventRows = append(slices.Clone(created), createProofNewRows(beforeEventArtifacts, createProofRows(t, tour.database, []string{"artifacts"}))...)
		}
		expectedEvents = buildEvents(t, first, eventRows)
	}
	baseline := databaseFingerprint(t, tour.database)
	again := tour.send(t, route, request, key)
	if route.AnswerHoldsSecret && route.Replay == nil {
		if code, _ := refusalOf(t, again); again.Code != http.StatusConflict || code != "KEY_COMMITTED" {
			t.Fatalf("secret replay: %d %s, want 409 KEY_COMMITTED", again.Code, again.Body.String())
		}
		var answer map[string]any
		if err := json.Unmarshal(first.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		token, ok := answer["token"].(string)
		if !ok || token == "" || strings.Contains(again.Body.String(), token) {
			t.Fatal("secret-bearing create did not keep the secret out of its replay")
		}
		var retained int
		if err := tour.database.Pool.QueryRow(t.Context(), `
			select count(*) from request_keys
			where position(convert_to($1, 'UTF8') in coalesce(response, ''::bytea)) > 0
			   or position($1 in coalesce(recovery::text, '')) > 0`, token).Scan(&retained); err != nil {
			t.Fatal(err)
		}
		if retained != 0 {
			t.Fatal("request_keys retained the minted plaintext secret")
		}
	} else {
		same := first.Body.String() == again.Body.String()
		if route.Replay != nil || route.Reread != nil {
			same = jsonEqual(t, withoutMembers(t, again.Body.Bytes(), fixture.ReplayMoves), string(withoutMembers(t, first.Body.Bytes(), fixture.ReplayMoves)))
		}
		if again.Code != first.Code || !replayed(again) || !same {
			t.Fatalf("replay: %d %s replayed=%v, want original %d %s under declared replay comparison", again.Code, again.Body.String(), replayed(again), first.Code, first.Body.String())
		}
	}
	if fixture.Replay != nil {
		fixture.Replay(t, tour.database, first, again)
	}
	createProofQuiet(t, tour)
	createProofUnchanged(t, "identical-body replay", baseline, databaseFingerprint(t, tour.database))
	replayedRows := createProofRows(t, tour.database, tables)
	if external != nil {
		replayedRows = append(replayedRows, external(t)...)
	}
	if rows := replayedRows; !reflect.DeepEqual(rows, after) {
		t.Fatalf("replay changed primary identities: before=%v after=%v", after, rows)
	}
	if events := createProofEvents(t, tour.database, firstEvent); !reflect.DeepEqual(events, committed) {
		t.Fatalf("replay added or changed committed events: before=%v after=%v", committed, events)
	}
	changed := createProofChangedRequest(t, request)
	if fixture.Change != nil {
		changed = fixture.Change(t, request)
	}
	sending := tour.request(t, route, changed, key)
	if strings.HasSuffix(fixture.Route, "/rewrites") {
		sending.Body = io.NopCloser(strings.NewReader(" \n"))
		sending.ContentLength = 2
	}
	proof, carried := dpopProofOf(t, sending)
	proofsBefore, ownersBefore := dpopProofRows(t, tour.database), sessionOwnerRows(t, tour.database)
	baseline = databaseFingerprint(t, tour.database)
	refused := tour.serve(sending)
	wantStatus, wantCode := http.StatusUnprocessableEntity, "KEY_REUSED"
	if fixture.Route == "PUT /api/v2/going-runs/{id}/reversal" {
		wantStatus, wantCode = http.StatusBadRequest, "GOING_PLAN_REVIEW_INPUT"
	}
	if code, _ := refusalOf(t, refused); refused.Code != wantStatus || code != wantCode {
		t.Errorf("changed body: %d %s, want %d %s; this route remains covered and supplies no passing evidence", refused.Code, refused.Body.String(), wantStatus, wantCode)
	}
	createProofQuiet(t, tour)
	wantTie := ""
	if tour.brokerTokens != nil {
		wantTie = tour.expectedTie(request.As.Token)
	}
	for _, problem := range refusedWriteProblems(baseline, databaseFingerprint(t, tour.database), proofsBefore, dpopProofRows(t, tour.database), ownersBefore, sessionOwnerRows(t, tour.database), proof, carried, wantTie) {
		t.Error("changed-body " + wantCode + " " + problem)
	}
	if strings.HasSuffix(fixture.Route, "/reversal") {
		postRefusal := tour.send(t, route, request, key)
		if postRefusal.Code != first.Code || !replayed(postRefusal) || postRefusal.Body.String() != first.Body.String() {
			t.Errorf("absent-body replay after supplied-body refusal: %d %s replayed=%v, want original %d %s",
				postRefusal.Code, postRefusal.Body.String(), replayed(postRefusal), first.Code, first.Body.String())
		}
		createProofQuiet(t, tour)
		createProofUnchanged(t, "absent-body replay after supplied-body refusal", baseline, databaseFingerprint(t, tour.database))
		if events := createProofEvents(t, tour.database, firstEvent); !reflect.DeepEqual(events, committed) {
			t.Errorf("absent-body replay after supplied-body refusal changed committed events: before=%v after=%v", committed, events)
		}
	}
	createProofAwaitConsumed(t, committed, consumed)
	finishConsumer()
	observed := consumed()
	evidence := createProofReconcile(t, tour.database, fixture, ack, created, committed, observed, request)
	eventProblems, lostEvents := createProofCompareEvents(expectedEvents, committed, observed)
	if fixture.EventAbsence != "" && len(committed) != 0 {
		eventProblems = append(eventProblems, "event absence contradicted: "+fixture.EventAbsence)
	}
	evidence.EventProblems = eventProblems
	evidence.Lost += lostEvents
	for _, problem := range eventProblems {
		t.Error(problem)
	}
	evidence.Replay = "original-success"
	if route.AnswerHoldsSecret {
		evidence.Replay = "409 KEY_COMMITTED; secret not retained"
	}
	evidence.ChangedBodyStatus = refused.Code
	evidence.EventAbsence = fixture.EventAbsence
	finalRows := createProofRows(t, tour.database, tables)
	if external != nil {
		finalRows = append(finalRows, external(t)...)
	}
	extra := createProofNewRows(after, finalRows)
	missing := createProofNewRows(finalRows, after)
	evidence.Doubled += len(extra)
	if len(missing) > 0 {
		evidence.Lost++
	}
	if len(extra) > 0 || len(missing) > 0 {
		t.Errorf("final reconciliation: missing=%v extra=%v", missing, extra)
	}
	encoded, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("keyed-create-evidence %s", encoded)
}

func createProofQuiet(t *testing.T, tour *routeTour) {
	t.Helper()
	for _, quiet := range quietServersOn(tour.database.Pool.Config().ConnConfig.Database) {
		if quiet.documents == nil {
			continue
		}
		rows, err := tour.database.Pool.Query(t.Context(), `select artifact_id::text from doc_settlements_pending`)
		if err != nil {
			t.Fatal(err)
		}
		documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, document := range documents {
			quiet.documents.SettleNow(document)
		}
	}
	awaitSettledDocuments(t, tour.database)
	awaitRelayAndOutboxIdle(t, tour.database)
	awaitSettledDocuments(t, tour.database)
}

func createProofUnchanged(t *testing.T, action string, before, after map[string]string) {
	t.Helper()
	before, after = maps.Clone(before), maps.Clone(after)
	delete(before, "dpop_proofs")
	delete(after, "dpop_proofs")
	assertUnchanged(t, action, before, after)
}

func createProofChangedRequest(t *testing.T, request tourRequest) tourRequest {
	t.Helper()
	switch body := request.Body.(type) {
	case tourUpload:
		body.Content = append(slices.Clone(body.Content), []byte("\nA different keyed body.\n")...)
		request.Body = body
	default:
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		var object map[string]json.RawMessage
		if string(encoded) == "null" {
			object = map[string]json.RawMessage{}
		} else if err := json.Unmarshal(encoded, &object); err != nil {
			t.Fatalf("create body is not an object: %s: %v", encoded, err)
		}
		for _, field := range createProofFreeTextFields {
			var text string
			if raw, present := object[field]; present && json.Unmarshal(raw, &text) == nil && text != "" {
				changed, err := json.Marshal(text + " A different keyed body.")
				if err != nil {
					t.Fatal(err)
				}
				object[field] = changed
				request.Body = object
				return request
			}
		}
		object["keyed_create_changed_body"] = json.RawMessage(`true`)
		request.Body = object
	}
	return request
}

var createProofFreeTextFields = []string{
	"reason", "instructions", "rating_reason", "summary", "title", "body", "question", "name", "words",
	"content", "markdown", "text", "last_error", "heading", "reference", "value",
}

func createProofAcknowledgement(t *testing.T, answer *httptest.ResponseRecorder) createProofAck {
	t.Helper()
	if answer.Code < 200 || answer.Code >= 300 {
		t.Fatalf("%d is not a successful client acknowledgement", answer.Code)
	}
	digest := sha256.Sum256(answer.Body.Bytes())
	var body any
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	var identities []string
	var eventIDs []int64
	var openedEvents []createProofOpenedEvent
	var walk func(any, string)
	walk = func(value any, name string) {
		switch item := value.(type) {
		case map[string]any:
			if raw, held := item["opened_event_id"]; held {
				id, idOK := raw.(float64)
				ask, askOK := item["id"].(string)
				if !idOK || !askOK || ask == "" || id <= 0 || id != float64(int64(id)) {
					t.Fatalf("opening event has no exact acknowledged ask identity: %+v", item)
				}
				openedEvents = append(openedEvents, createProofOpenedEvent{AskID: ask, ID: int64(id)})
			}
			for _, key := range slices.Sorted(maps.Keys(item)) {
				walk(item[key], key)
			}
		case []any:
			for _, child := range item {
				walk(child, name)
			}
		case string:
			if item != "" && (name == "id" || name == "key" || name == "issue" || name == "project" || name == "repo" ||
				name == "parent" || name == "run" || name == "commit" || name == "last_commit" || name == "address" || name == "ref" ||
				name == "target" || name == "supersedes" || strings.HasSuffix(name, "_id") || strings.HasSuffix(name, "_key")) {
				identities = append(identities, item)
			}
		case float64:
			identities = append(identities, strconv.FormatFloat(item, 'f', -1, 64))
			if name == "event_ids" || name == "event_id" {
				eventIDs = append(eventIDs, int64(item))
			}
		}
	}
	walk(body, "")
	if object, ok := body.(map[string]any); ok {
		if approval, ok := object["approval"].(map[string]any); ok {
			if id, ok := approval["ask_id"].(string); ok && id != "" {
				ask, hasAsk := object["ask"].(map[string]any)
				if hasAsk && ask["id"] != id {
					t.Errorf("approval ask_id %s does not match its ask readback: %+v", id, ask)
				}
			}
		}
	}
	if strings.Contains(t.Name(), "/attestations/") || strings.Contains(t.Name(), "/pull-request-attestations/") {
		var record model.AttestationRecord
		if err := json.Unmarshal(answer.Body.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		var pull *workflowstore.StepPullRequest
		if record.Repo != nil && record.PullRequest != nil {
			pull = &workflowstore.StepPullRequest{Repo: *record.Repo, Number: *record.PullRequest}
		}
		id := workflowstore.AttestationID(record.Issue, record.Generation, record.Task, record.Attester, record.Place, record.TaskBlockID, record.AttesterBlockID, pull)
		identities = append(identities, id, fmt.Sprintf("%s/%d/%d", id, record.Attempt, record.Entry))
	}
	slices.Sort(identities)
	return createProofAck{Status: answer.Code, Digest: hex.EncodeToString(digest[:]), Identities: slices.Compact(identities), EventIDs: eventIDs, OpenedEvents: openedEvents}
}

func createProofRows(t *testing.T, database *store.Store, tables []string) []createProofRow {
	t.Helper()
	var result []createProofRow
	for _, table := range tables {
		var columns []string
		if err := database.Pool.QueryRow(t.Context(), `
			select array_agg(a.attname order by k.ordinality)
			from pg_index i cross join lateral unnest(i.indkey) with ordinality k(attnum, ordinality)
			join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
			where i.indrelid = $1::regclass and i.indisprimary`, table).Scan(&columns); err != nil {
			t.Fatalf("read %s primary key: %v", table, err)
		}
		if len(columns) == 0 {
			t.Fatalf("%s has no primary key for creation accounting", table)
		}
		var keys []string
		for _, column := range columns {
			keys = append(keys, "'"+column+"', to_jsonb(t."+pgx.Identifier{column}.Sanitize()+")")
		}
		rows, err := database.Pool.Query(t.Context(), "select jsonb_build_object("+strings.Join(keys, ",")+")::text, to_jsonb(t) from "+pgx.Identifier{table}.Sanitize()+" t order by 1")
		if err != nil {
			t.Fatalf("snapshot %s identities: %v", table, err)
		}
		for rows.Next() {
			row := createProofRow{Table: table}
			var body []byte
			if err := rows.Scan(&row.Identity, &body); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(row.Identity), &row.Key); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			if err := json.Unmarshal(body, &row.Body); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			if table == "push_subscriptions" {
				digest := sha256.Sum256([]byte(createProofText(row.Key["endpoint"])))
				row.Identity = "endpoint-sha256:" + hex.EncodeToString(digest[:])
				row.Key = map[string]any{"endpoint_sha256": hex.EncodeToString(digest[:])}
			}
			result = append(result, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		rows.Close()
	}
	return result
}

func createProofNewRows(before, after []createProofRow) []createProofRow {
	held := map[string]bool{}
	for _, row := range before {
		held[row.Table+"/"+row.Identity] = true
	}
	var created []createProofRow
	for _, row := range after {
		if !held[row.Table+"/"+row.Identity] {
			created = append(created, row)
		}
	}
	return created
}

func createProofEvents(t *testing.T, database *store.Store, after int64) []createProofEvent {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id, coalesce('issue:' || issue_key, 'artifact:' || artifact_id::text, 'project:' || project_key,
		 case when type = 'priority.updated' then 'priority:' || (payload->>'id')
		      when type = 'access_group.changed' then 'access_group:' || (payload->>'name')
		      when type = 'references.published' then 'references:' || (payload->>'artifact_id')
		      when type in ('step.recorded', 'plan.recorded') then 'record:' || (payload->>'issue')
		      else 'agent:' || coalesce(case when payload->>'target' like 'session:%' then substr(payload->>'target', 9) end, payload->>'session_id') end),
		 seq, type, payload, published_at is not null, coalesce(payload->>'pending', '') = 'true'
		from events where id > $1 order by id`, after)
	if err != nil {
		t.Fatal(err)
	}
	var events []createProofEvent
	for rows.Next() {
		var event createProofEvent
		if err := rows.Scan(&event.ID, &event.Owner, &event.Sequence, &event.Type, &event.Payload, &event.Published, &event.Pending); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatal(err)
	}
	rows.Close()
	return events
}

func createProofText(value any) string {
	if number, ok := value.(float64); ok {
		return strconv.FormatFloat(number, 'f', -1, 64)
	}
	return fmt.Sprint(value)
}

func createProofConsumer(t *testing.T, tour *routeTour) (func() []model.Event, func()) {
	t.Helper()
	stream, unsubscribe := createProofEventServer(t, tour).deps.Events.Subscribe()
	var mu sync.Mutex
	var received []model.Event
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		appendEvent := func(event model.Event) {
			mu.Lock()
			received = append(received, event)
			mu.Unlock()
		}
		for {
			select {
			case event, ok := <-stream:
				if !ok {
					return
				}
				appendEvent(event)
			case <-stop:
				for {
					select {
					case event, ok := <-stream:
						if !ok {
							return
						}
						appendEvent(event)
					default:
						return
					}
				}
			}
		}
	}()
	var once sync.Once
	finish := func() { once.Do(func() { close(stop); <-done; unsubscribe() }) }
	t.Cleanup(finish)
	return func() []model.Event { mu.Lock(); defer mu.Unlock(); return slices.Clone(received) }, finish
}

func createProofAwaitConsumed(t *testing.T, committed []createProofEvent, consumed func() []model.Event) {
	t.Helper()
	pending := make(map[int64]bool, len(committed))
	for _, event := range committed {
		pending[event.ID] = true
	}
	if !testwait.Holds(testwait.Bounded(t, time.Minute, testwait.Margin()), testwait.Poll, func() bool {
		for _, event := range consumed() {
			delete(pending, event.ID)
		}
		return len(pending) == 0
	}) {
		t.Errorf("subscribed consumer did not receive committed event IDs %v before the wait ended", slices.Sorted(maps.Keys(pending)))
	}
}

func createProofReconcile(t *testing.T, database *store.Store, fixture createProofFixture, ack createProofAck, created []createProofRow, committed []createProofEvent, consumed []model.Event, request tourRequest) createProofEvidence {
	t.Helper()
	evidence := createProofEvidence{Scenario: fixture.Route + "/" + fixture.Variant, Acknowledgements: []createProofAck{ack}, Creations: created, CommittedEvents: committed, Acknowledged: 1}
	bound := false
	var unbound []createProofRow
	addressed := map[[2]string]bool{}
	for _, address := range ack.Identities {
		if ref, ok := text.ParseRef(address, text.Origins{}); ok {
			addressed[[2]string{ref.Kind, text.TargetID(ref)}] = true
		}
	}
	for _, row := range created {
		if row.Table == "graph_nodes" {
			if createProofGraphBound(t, row, created, addressed) {
				bound = true
			} else {
				unbound = append(unbound, row)
			}
			continue
		}
		rowBound := false
		fields := fixture.AckRowFields
		if len(fields) == 0 {
			fields = createProofRowAckFields(row.Table)
		}
		matched, present := 0, 0
		for _, field := range fields {
			value, held := row.Body[field]
			if !held || value == nil {
				continue
			}
			present++
			text := createProofText(value)
			if slices.ContainsFunc(ack.Identities, func(id string) bool { return id == text || strings.HasSuffix(id, "/"+text) }) {
				matched++
			}
		}
		strict := strings.HasPrefix(row.Table, "broker.") || strings.HasSuffix(fixture.Route, "/deliveries")
		if matched > 0 && (!strict || matched == present && present == len(fields)) {
			rowBound = true
		}
		if row.Table == "artifact_versions" && slices.Contains(ack.Identities, createProofText(row.Body["number"])) {
			artifact := createProofText(row.Body["artifact_id"])
			if artifact == request.Path["id"] || slices.Contains(ack.Identities, artifact) {
				rowBound = true
			} else if request.Path["slug"] != "" {
				var linked bool
				if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from artifacts where id::text = $1 and slug = $2 and (issue_key = $3 or project_key = $3))`,
					artifact, request.Path["slug"], request.Path["key"]).Scan(&linked); err != nil {
					t.Fatal(err)
				}
				if linked {
					rowBound = true
				}
			}
		}
		if (row.Table == "doc_updates" || row.Table == "artifact_versions") && strings.Contains(fixture.Route, "/asks/{id}") {
			var linked bool
			if err := database.Pool.QueryRow(t.Context(), `
				select exists (select 1 from asks where id::text = any($1) and block_artifact_id::text = $2)`,
				ack.Identities, createProofText(row.Body["artifact_id"])).Scan(&linked); err != nil {
				t.Fatal(err)
			}
			if linked {
				rowBound = true
			}
		}
		if row.Table == "asks" && request.Path["slug"] != "" && strings.HasSuffix(fixture.Route, "/edits") &&
			createProofText(row.Body["block_id"]) == postCalls[fixture.Route].askBlock {
			var linked bool
			if err := database.Pool.QueryRow(t.Context(), `
				select exists (select 1 from artifacts where id::text = $1 and slug = $2
				 and (issue_key = $3 or (issue_key is null and project_key = $3)))`,
				createProofText(row.Body["block_artifact_id"]), request.Path["slug"], request.Path["key"]).Scan(&linked); err != nil {
				t.Fatal(err)
			}
			rowBound = linked
		}
		if row.Table == "doc_updates" && strings.Contains(fixture.Route, "/rebuild") &&
			fmt.Sprint(row.Body["artifact_id"]) == request.Path["id"] &&
			slices.Contains(ack.Identities, createProofText(row.Body["version"])) {
			rowBound = true
		}
		if row.Table == "push_subscriptions" {
			endpoint, _ := row.Body["endpoint"].(string)
			digest := sha256.Sum256([]byte(endpoint))
			if slices.Contains(ack.Identities, base64.RawURLEncoding.EncodeToString(digest[:])) {
				rowBound = true
			}
		}
		if row.Table == "doc_updates" && strings.HasSuffix(fixture.Route, "/reversal") {
			var linked bool
			if err := database.Pool.QueryRow(t.Context(), `
				select exists (select 1 from going_plan_landings
				 where run_id::text = any($1) and effect->>'artifact' = $2 and reversal is not null)`,
				ack.Identities, fmt.Sprint(row.Body["artifact_id"])).Scan(&linked); err != nil {
				t.Fatal(err)
			}
			if linked {
				rowBound = true
			}
		}
		if !rowBound {
			rowBound = createProofCompanionBound(t, database, row, created, committed, ack)
		}
		if rowBound {
			bound = true
		} else {
			unbound = append(unbound, row)
		}
	}
	evidence.Acknowledgements[0].BoundIdentities = slices.Clone(ack.Identities)
	if !bound {
		evidence.Lost++
		t.Error("successful client ACK names no independently stored primary creation identity")
	}
	if len(unbound) > 0 {
		evidence.Doubled += len(unbound)
		t.Errorf("created identities have no client-ACK or acknowledged-event binding: %v", unbound)
	}
	byID := map[int64]createProofEvent{}
	last := map[string]int{}
	for _, event := range committed {
		if event.Owner == "" {
			t.Errorf("event %d names no owner", event.ID)
		}
		if event.Sequence > 0 && event.Sequence <= last[event.Owner] {
			t.Errorf("owner %s events are not in increasing sequence: %d after %d", event.Owner, event.Sequence, last[event.Owner])
		}
		last[event.Owner] = event.Sequence
		byID[event.ID] = event
	}
	for _, id := range ack.EventIDs {
		if _, exists := byID[id]; !exists {
			evidence.Lost++
			t.Errorf("ACK event %d has no independent committed event row", id)
		}
	}
	for _, opened := range ack.OpenedEvents {
		if strings.Contains(fixture.Route, "/asks/{id}") && opened.AskID != request.Path["id"] {
			t.Errorf("opening event names ask %s instead of requested ask %s", opened.AskID, request.Path["id"])
		}
		var createdAsks []string
		for _, row := range created {
			if row.Table == "asks" {
				createdAsks = append(createdAsks, createProofText(row.Body["id"]))
			}
		}
		if len(createdAsks) > 0 && !slices.Contains(createdAsks, opened.AskID) {
			t.Errorf("opening event names ask %s outside the created asks %v", opened.AskID, createdAsks)
		}
		var stored bool
		if err := database.Pool.QueryRow(t.Context(), `
			select exists (select 1 from events e
			 where e.id = $1 and e.payload->>'id' = $2
			   and e.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')
			   and e.id = (select min(first.id) from events first
			       where first.payload->>'id' = e.payload->>'id'
			         and first.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')))`,
			opened.ID, opened.AskID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !stored {
			evidence.Lost++
			t.Errorf("ACK opening event %d is not the independently stored first event of its same-object ask %s", opened.ID, opened.AskID)
		}
	}
	seen := map[int64]int{}
	for _, event := range consumed {
		_, exists := byID[event.ID]
		if !exists {
			t.Errorf("consumer received event %d without a committed row in this scenario", event.ID)
			continue
		}
		seen[event.ID]++
		if seen[event.ID] > 1 {
			evidence.EventDoubled++
			t.Errorf("consumer received event %d more than once", event.ID)
		}
		evidence.ConsumedEventIDs = append(evidence.ConsumedEventIDs, event.ID)
	}
	if len(created) == 0 || evidence.Acknowledged == 0 {
		t.Error("scenario has no primary creation or successful client ACK")
	}
	return evidence
}

func createProofRowAckFields(table string) []string {
	switch table {
	case "artifact_versions":
		return []string{"artifact_id", "number"}
	case "architecture_snapshots":
		return []string{"commit"}
	case "comments":
		return []string{"id"}
	case "core_outage_items":
		return []string{"dispatch_issue"}
	case "check_result_supersessions":
		return []string{"earlier_result_id"}
	case "events", "workflow_task_imports", "workflow_people_waits", "workflow_task_waits":
		return []string{"id", "import_id"}
	case "check_result_retractions":
		return []string{"result_id"}
	default:
		return []string{"id", "key", "ask_id"}
	}
}

func createProofGraphBound(t *testing.T, row createProofRow, created []createProofRow, addressed map[[2]string]bool) bool {
	t.Helper()
	kind, id := createProofText(row.Body["kind"]), createProofText(row.Body["id"])
	acknowledged := func(item createProofRow) bool {
		return addressed[[2]string{createProofText(item.Body["kind"]), createProofText(item.Body["id"])}]
	}
	if kind != graphstore.KindPerson && kind != graphstore.KindSession {
		return acknowledged(row)
	}
	return slices.ContainsFunc(created, func(item createProofRow) bool {
		if item.Table != "graph_nodes" || !acknowledged(item) {
			return false
		}
		var actor model.Actor
		raw, err := json.Marshal(item.Body["made_by"])
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &actor); err != nil {
			t.Fatal(err)
		}
		authorKind, authorID, ok := graphstore.AuthorOf(actor)
		return ok && authorKind == kind && authorID == id
	})
}

func createProofCompanionBound(t *testing.T, database *store.Store, row createProofRow, created []createProofRow, committed []createProofEvent, ack createProofAck) bool {
	t.Helper()
	has := func(value any) bool { return value != nil && slices.Contains(ack.Identities, createProofText(value)) }
	switch row.Table {
	case "artifact_versions":
		return has(row.Body["artifact_id"]) || has(row.Body["accepted_from"]) || createProofRepairBound(t, row, created, committed, has)
	case "comments":
		issue, id := createProofText(row.Body["issue_key"]), createProofText(row.Body["id"])
		outage := false
		for _, item := range created {
			if item.Table != "core_outage_effects" || !has(item.Body["project"]) || !has(item.Body["item"]) {
				continue
			}
			if err := database.Pool.QueryRow(t.Context(), `
				select exists (select 1 from core_outage_items
				 where project = $1 and item = $2 and dispatch_issue = $3)`,
				createProofText(item.Body["project"]), createProofText(item.Body["item"]), issue).Scan(&outage); err != nil {
				t.Fatal(err)
			}
			if outage {
				break
			}
		}
		if outage {
			for _, event := range committed {
				if event.Type != "comment.created" || event.Owner != "issue:"+issue {
					continue
				}
				var payload map[string]any
				if err := json.Unmarshal(event.Payload, &payload); err != nil {
					t.Fatal(err)
				}
				if createProofText(payload["id"]) == id {
					return true
				}
			}
		}
	case "doc_updates":
		for _, version := range created {
			if version.Table == "artifact_versions" && createProofText(version.Body["artifact_id"]) == createProofText(row.Body["artifact_id"]) &&
				(has(version.Body["accepted_from"]) || has(version.Body["artifact_id"]) || has(version.Body["number"])) {
				return true
			}
		}
	case "components":
		for _, snapshot := range created {
			if snapshot.Table == "architecture_snapshots" && createProofText(snapshot.Body["id"]) == createProofText(row.Body["snapshot_id"]) && has(snapshot.Body["commit"]) {
				return true
			}
		}
	case "workflow_nodes":
		id := createProofText(row.Body["id"])
		if slices.ContainsFunc(ack.Identities, func(held string) bool { return strings.HasPrefix(id, held+"/") }) {
			return true
		}
	case "core_outage_effects":
		return has(row.Body["project"]) && has(row.Body["item"])
	case "workflow_task_imports":
		return has(row.Body["import_id"]) && has(row.Body["plan_id"])
	case "workflow_task_attempts":
		if has(row.Body["id"]) {
			return true
		}
		for _, imported := range created {
			if imported.Table != "workflow_task_imports" {
				continue
			}
			contents := createProofObject(t, imported.Body["contents"])
			attempts, _ := contents["attempts"].([]any)
			for _, item := range attempts {
				a, _ := item.(map[string]any)
				if has(imported.Body["import_id"]) && a["id"] == row.Body["id"] {
					return true
				}
			}
		}
	case "workflow_run_launches", "workflow_task_import_continuations":
		return has(row.Body["run_id"])

	}
	var linked bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from events where id = any($1::bigint[]) and (
			payload->>'id' = $2 or payload->>'comment_id' = $2 or payload->>'message_id' = $2 or
			payload->>'artifact_id' = $2 or payload->>'handoff_id' = $2))`,
		ack.EventIDs, createProofText(row.Body["id"])).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	return linked
}

// createProofRepairBound binds a version in which Dispatch repaired a block of the version before it,
// which the answer names. Its block.repaired event names this version.
func createProofRepairBound(t *testing.T, row createProofRow, created []createProofRow, committed []createProofEvent, has func(any) bool) bool {
	t.Helper()
	number, _ := row.Body["number"].(float64)
	acknowledged := slices.ContainsFunc(created, func(previous createProofRow) bool {
		return previous.Table == "artifact_versions" && previous.Body["artifact_id"] == row.Body["artifact_id"] &&
			previous.Body["number"] == number-1 && has(previous.Body["number"])
	})
	if !acknowledged {
		return false
	}
	owner := ""
	for _, event := range committed {
		var payload struct {
			ArtifactID string `json:"artifact_id"`
			Version    json.RawMessage
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if event.Type == "artifact.version" && payload.ArtifactID == createProofText(row.Body["artifact_id"]) {
			owner = event.Owner
		}
		if event.Type == "block.repaired" && event.Owner == owner && string(payload.Version) == createProofText(number) {
			return true
		}
	}
	return false
}
