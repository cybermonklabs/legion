//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const answersCursorOldBuild = "d00d0711341df8d9c0551ca3261a506646c8ac75"

type answersCursorBuildPage struct {
	SessionID string            `json:"session_id"`
	Cursor    string            `json:"cursor"`
	Total     int               `json:"total"`
	Items     []json.RawMessage `json:"items"`
}

type answersCursorBuildCache struct {
	cursor string
	items  map[model.SessionAnswerRef]json.RawMessage
}

type answersCursorBuildSnapshot struct {
	Cursor string                   `json:"cursor"`
	Items  []model.SessionAnswerRef `json:"items"`
}

type answersCursorBuildObservation struct {
	Step         string                     `json:"step"`
	Build        string                     `json:"build"`
	Status       int                        `json:"status"`
	Code         string                     `json:"code,omitempty"`
	Before       answersCursorBuildSnapshot `json:"before"`
	After        answersCursorBuildSnapshot `json:"after"`
	FullResponse *answersCursorBuildPage    `json:"full_response,omitempty"`
}

type answersCursorBuildItem struct {
	ID      string    `json:"id"`
	EventID int64     `json:"event_id"`
	At      time.Time `json:"at"`
}

type answersCursorBuildFixture struct {
	Session   string                 `json:"session"`
	Preserved answersCursorBuildItem `json:"preserved_comment"`
	Pending   answersCursorBuildItem `json:"pending_only"`
	ReceiptID int64                  `json:"failed_receipt_id,omitempty"`
}

func TestSessionAnswersCursorRecoveryAcrossNamedBuilds(t *testing.T) {
	t.Parallel()
	if baseline := strings.TrimSpace(os.Getenv(baselineBuild.variable)); baseline != answersCursorOldBuild {
		couldNotRun(t, fmt.Sprintf("%s=%q: this cursor comparison requires the actual old decoder at %s", baselineBuild.variable, baseline, answersCursorOldBuild))
	}
	if strings.TrimSpace(os.Getenv(evidenceVariable)) == "" {
		couldNotRun(t, "EVIDENCE_DIR is unset: name a directory outside the checkout for the HTTP responses and consumer cache observations")
	}
	builds := prepareNamedBuilds(t)
	var fixtures []*answersCursorBuildFixture
	var observations []answersCursorBuildObservation
	t.Cleanup(func() {
		body, err := json.MarshalIndent(struct {
			Baseline     string                          `json:"baseline_sha"`
			Head         string                          `json:"head_sha"`
			Fixtures     []*answersCursorBuildFixture    `json:"fixtures"`
			Observations []answersCursorBuildObservation `json:"observations"`
		}{builds.build(t, baselineBuild).Commit, builds.build(t, headBuild).Commit, fixtures, observations}, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(builds.evidence, "cursor-recovery.json"), append(body, '\n'), 0o644)
		}
		if err != nil {
			t.Errorf("keep cursor recovery observations: %v", err)
		}
	})
	dispatchSlots.reserve(t, 2)
	databaseURL := storetest.Empty(t)
	builds.start(t, baselineBuild, databaseURL, dispatchOptions{})
	head := builds.start(t, headBuild, databaseURL, dispatchOptions{})
	head.createProject(t, "CUR", "Cursor recovery")
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the builds' shared fixture database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	for _, direction := range []string{"new_to_old_to_new", "old_to_new"} {
		t.Run(direction, func(t *testing.T) {
			fixture := seedAnswersCursorBuildFixture(t, ctx, head, conn, "session-cursor-"+direction)
			fixtures = append(fixtures, fixture)
			preserved := model.SessionAnswerRef{Kind: "comment", ID: fixture.Preserved.ID}
			pending := model.SessionAnswerRef{Kind: "message", ID: fixture.Pending.ID}
			path := "/api/v1/agents/" + fixture.Session + "/answers"
			cache := &answersCursorBuildCache{items: map[model.SessionAnswerRef]json.RawMessage{}}
			full := func(step string, role buildRole, want ...model.SessionAnswerRef) {
				t.Helper()
				before := cache.snapshot()
				answer := builds.get(t, role, path)
				if answer.status != http.StatusOK {
					t.Fatalf("%s: %s", step, answer)
				}
				var page answersCursorBuildPage
				if err := json.Unmarshal(answer.body, &page); err != nil {
					t.Fatalf("%s: decode the full response: %v: %s", step, err, answer)
				}
				if page.SessionID != fixture.Session || page.Cursor == "" || page.Total != len(want) || page.Items == nil {
					t.Fatalf("%s: full response=%s, want session %s, a cursor and exactly %v", step, answer, fixture.Session, want)
				}
				items := answersCursorBuildItems(t, page.Items)
				requireAnswersCursorBuildMembers(t, step+" full response", items, want)
				cache.cursor, cache.items = page.Cursor, items
				requireAnswersCursorBuildMembers(t, step+" consumer replacement", cache.items, want)
				observations = append(observations, answersCursorBuildObservation{
					Step: step, Build: role.name, Status: answer.status, Before: before, After: cache.snapshot(), FullResponse: &page,
				})
				t.Logf("%s: %s=%s HTTP %d; full membership %v; replaced consumer cache %+v", step, role.name, builds.build(t, role).Commit, answer.status, want, cache.snapshot())
			}
			refused := func(step string, role buildRole, status int, code string) {
				t.Helper()
				before := cache.snapshot()
				answer := builds.get(t, role, path+"?after="+url.QueryEscape(cache.cursor))
				cache.applyDelta(t, answer)
				after := cache.snapshot()
				observations = append(observations, answersCursorBuildObservation{
					Step: step, Build: role.name, Status: answer.status, Code: answer.code(), Before: before, After: after,
				})
				t.Logf("%s: %s=%s HTTP %d %s; consumer before=%+v after=%+v; response=%s", step, role.name, builds.build(t, role).Commit, answer.status, answer.code(), before, after, answer.body)
				if answer.status != status || answer.code() != code {
					t.Errorf("%s: %s, want HTTP %d %s", step, answer, status, code)
				}
				var body map[string]json.RawMessage
				if err := json.Unmarshal(answer.body, &body); err != nil {
					t.Fatalf("%s: decode refusal: %v: %s", step, err, answer)
				}
				for _, field := range []string{"cursor", "changed", "removed", "items"} {
					if _, present := body[field]; present {
						t.Errorf("%s: refusal carries successful-read field %s: %s", step, field, answer)
					}
				}
				if !reflect.DeepEqual(before, after) {
					t.Errorf("%s: consumer changed on refusal: before=%+v after=%+v", step, before, after)
				}
				if status == http.StatusConflict {
					var refusal struct {
						Error string `json:"error"`
					}
					if err := json.Unmarshal(answer.body, &refusal); err != nil || !strings.Contains(refusal.Error, "read the whole list again, with no after") {
						t.Errorf("%s: refusal gives no whole-list recovery instruction: %v: %s", step, err, answer)
					}
				}
			}

			if direction == "old_to_new" {
				full("old full before transfer", baselineBuild, preserved)
				refused("old cursor sent to new", headBuild, http.StatusConflict, "ANSWERS_CURSOR_STALE")
				full("new full replaces old membership", headBuild, preserved, pending)
				return
			}
			full("new full with pending-only message", headBuild, preserved, pending)
			fixture.ReceiptID = failAnswersCursorBuildDelivery(t, ctx, conn, fixture)
			refused("new cursor sent to old after failed delivery", baselineBuild, http.StatusBadRequest, "INVALID_QUERY")
			full("old full removes failed cached message", baselineBuild, preserved)
			refused("replacement old cursor sent to new", headBuild, http.StatusConflict, "ANSWERS_CURSOR_STALE")
			full("new full replaces old cache again", headBuild, preserved)
		})
	}
}

func answersCursorBuildItems(t *testing.T, rows []json.RawMessage) map[model.SessionAnswerRef]json.RawMessage {
	t.Helper()
	items := make(map[model.SessionAnswerRef]json.RawMessage, len(rows))
	for _, row := range rows {
		var ref model.SessionAnswerRef
		if err := json.Unmarshal(row, &ref); err != nil || ref.Kind == "" || ref.ID == "" {
			t.Fatalf("read the item's kind and ID: %v: %s", err, row)
		}
		if _, repeated := items[ref]; repeated {
			t.Fatalf("the answers response repeats %+v", ref)
		}
		items[ref] = row
	}
	return items
}

func requireAnswersCursorBuildMembers(t *testing.T, step string, items map[model.SessionAnswerRef]json.RawMessage, want []model.SessionAnswerRef) {
	t.Helper()
	if len(items) != len(want) {
		t.Errorf("%s: membership=%v, want exactly %v", step, (&answersCursorBuildCache{items: items}).snapshot().Items, want)
	}
	for _, ref := range want {
		if _, present := items[ref]; !present {
			t.Errorf("%s: missing %s %s", step, ref.Kind, ref.ID)
		}
	}
}

func (cache *answersCursorBuildCache) snapshot() answersCursorBuildSnapshot {
	refs := make([]model.SessionAnswerRef, 0, len(cache.items))
	for ref := range cache.items {
		refs = append(refs, ref)
	}
	slices.SortFunc(refs, func(a, b model.SessionAnswerRef) int {
		if order := strings.Compare(a.Kind, b.Kind); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return answersCursorBuildSnapshot{Cursor: cache.cursor, Items: refs}
}

// This consumer is explicit test code, not the agent host, which requests full lists with maxChars.
func (cache *answersCursorBuildCache) applyDelta(t *testing.T, answer httpAnswer) {
	t.Helper()
	if answer.status != http.StatusOK {
		return
	}
	var delta struct {
		Cursor  string                   `json:"cursor"`
		Changed []json.RawMessage        `json:"changed"`
		Removed []model.SessionAnswerRef `json:"removed"`
	}
	if err := json.Unmarshal(answer.body, &delta); err != nil || delta.Cursor == "" || delta.Changed == nil || delta.Removed == nil {
		t.Fatalf("decode a successful after response: %v: %s", err, answer)
	}
	for _, ref := range delta.Removed {
		delete(cache.items, ref)
	}
	for ref, item := range answersCursorBuildItems(t, delta.Changed) {
		cache.items[ref] = item
	}
	cache.cursor = delta.Cursor
}

func seedAnswersCursorBuildFixture(t *testing.T, ctx context.Context, head *dispatchProcess, conn *pgx.Conn, session string) *answersCursorBuildFixture {
	t.Helper()
	fixture := &answersCursorBuildFixture{Session: session}
	actor := model.Actor{Kind: "user", ID: dispatchTestLogin}
	target := "session:" + session
	issue, _ := createCensusIssue(t, head, "CUR", session, "The issue's spec.")
	head.call(t, http.MethodPatch, "/api/v1/issues/"+issue, encodeJSON(t, map[string]string{"route": target}), http.StatusOK)
	body := head.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", `{"body":"Keep the pool's connection limit."}`, http.StatusCreated)
	if err := json.Unmarshal(body, &fixture.Preserved); err != nil || fixture.Preserved.ID == "" {
		t.Fatalf("create the preserved comment: %v: %s", err, body)
	}
	// With no NATS publisher, record the route copy as the outbox does so the old list sees the preserved comment.
	if err := conn.QueryRow(ctx, `
		update events set published_at = clock_timestamp(), published_destinations = array[$2::text]
		where type = 'comment.created' and payload->>'id' = $1
		returning id, created_at
	`, fixture.Preserved.ID, contracts.LegacyAgentSubject(session)).Scan(&fixture.Preserved.EventID, &fixture.Preserved.At); err != nil {
		t.Fatalf("record the preserved comment's publication: %v", err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin direct-message fixture: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tx.QueryRow(ctx, `
		insert into messages (author, body, target, created_at)
		values ($1, $2, $3, clock_timestamp() - interval '1 minute')
		returning id::text, created_at
	`, encodeJSON(t, actor), "Read the shard change before the next deploy.", target).Scan(&fixture.Pending.ID, &fixture.Pending.At); err != nil {
		t.Fatalf("seed the pending direct message: %v", err)
	}
	message := model.Message{
		ID: fixture.Pending.ID, Author: actor, Body: "Read the shard change before the next deploy.", Target: &target,
		CreatedAt: fixture.Pending.At, Deliveries: []model.MessageDelivery{},
	}
	if err := tx.QueryRow(ctx, `
		insert into events (seq, type, actor, payload, notify, created_at, published_at, published_destinations)
		values (0, 'message.created', $1, $2, true, $3, $3, '{}') returning id
	`, encodeJSON(t, actor), encodeJSON(t, model.MessageEventPayload{Message: message}), fixture.Pending.At).Scan(&fixture.Pending.EventID); err != nil {
		t.Fatalf("seed the pending message.created: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into event_recipients_written (event_id) values ($1)`, fixture.Pending.EventID); err != nil {
		t.Fatalf("mark the pending message.created: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by, created_at)
		values ($1, 1, 'btw', $2, 'pending', $3, $4)
	`, fixture.Pending.ID, session, encodeJSON(t, actor), fixture.Pending.At); err != nil {
		t.Fatalf("seed the pending delivery attempt: %v", err)
	}
	// The relay runs even with NATS disabled. A deferred attempt must stay pending until this test settles it.
	if _, err := tx.Exec(ctx, `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
		                              addressee, reason, delivery, dedupe_id, state, created_at, next_attempt_at)
		values ('message', $1, $2, 1, $3, 'agent:' || $4, 0, $4, 'direct', 'btw', $5, 'pending', $6,
		        clock_timestamp() + interval '1 day')
	`, fixture.Pending.ID, target, fixture.Pending.EventID, session, fixture.Pending.ID+":btw", fixture.Pending.At); err != nil {
		t.Fatalf("seed the pending delivery intent: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit direct-message fixture: %v", err)
	}
	var onlyPending bool
	if err := conn.QueryRow(ctx, `
		select exists (select 1 from delivery_intents where post_id = $1 and target = $2 and state = 'pending' and settled_at is null)
		   and exists (select 1 from message_deliveries where message_id = $1 and session_id = $3 and state = 'pending')
		   and not exists (select 1 from message_deliveries where message_id = $1 and state in ('sent', 'queued'))
		   and not exists (select 1 from event_recipients where event_id = $4)
		   and exists (select 1 from events where id = $4 and published_destinations = '{}')
	`, fixture.Pending.ID, target, session, fixture.Pending.EventID).Scan(&onlyPending); err != nil || !onlyPending {
		t.Fatalf("pending-only fixture has another membership source or lacks its pending intent: pending_only=%t error=%v", onlyPending, err)
	}
	t.Logf("pending-only fixture: session=%s preserved=comment %s pending=message %s event=%d; no static recipient, no published destination and no taken attempt", session, fixture.Preserved.ID, fixture.Pending.ID, fixture.Pending.EventID)
	return fixture
}

func failAnswersCursorBuildDelivery(t *testing.T, ctx context.Context, conn *pgx.Conn, fixture *answersCursorBuildFixture) int64 {
	t.Helper()
	const failure = "the session refused the send"
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin failed delivery settlement: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if tag, err := tx.Exec(ctx, `
		update message_deliveries set state = 'failed', error = $2, claimed_at = null
		where message_id = $1 and attempt = 1 and state = 'pending'
	`, fixture.Pending.ID, failure); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("settle the pending delivery failed: %v %v", tag, err)
	}
	actor := model.Actor{Kind: "user", ID: dispatchTestLogin}
	payload := model.MessageDeliveryEventPayload{
		MessageID: fixture.Pending.ID, Attempt: 1, Delivery: "btw", SessionID: fixture.Session,
		Target: "session:" + fixture.Session, State: "failed", Error: failure,
	}
	var receipt int64
	if err := tx.QueryRow(ctx, `
		insert into events (seq, type, actor, payload, notify, published_at)
		values (0, 'message.delivery', $1, $2, true, now()) returning id
	`, encodeJSON(t, actor), encodeJSON(t, payload)).Scan(&receipt); err != nil {
		t.Fatalf("append the failed message.delivery receipt: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into event_recipients_written (event_id) values ($1)`, receipt); err != nil {
		t.Fatalf("mark the failed receipt: %v", err)
	}
	if tag, err := tx.Exec(ctx, `
		update delivery_intents set state = 'failed', last_error = $2, settled_at = now(), next_attempt_at = null, receipt_event_id = $3
		where post_kind = 'message' and post_id = $1 and attempt = 1 and state = 'pending'
	`, fixture.Pending.ID, failure, receipt); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("settle the pending delivery intent failed: %v %v", tag, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the failed delivery settlement: %v", err)
	}
	t.Logf("settled message %s failed with receipt event %d", fixture.Pending.ID, receipt)
	return receipt
}
