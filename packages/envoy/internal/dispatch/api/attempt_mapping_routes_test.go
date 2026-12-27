package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedAttemptMappingPost(t *testing.T, database *store.Store, issue *string, owner *string, targetA, targetB, sessionA, sessionB string) string {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	seed := func(statement string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("seed stable attempt addresses: %v", err)
		}
	}
	post := uuid.NewString()
	seed(`select set_config('dispatch.mirroring', 'on', true)`)
	seed(`insert into comments (id, issue_key, direct_session_id, author, body, send_key_form)
		values ($1, $2, $3, '{"kind":"user","id":"alice"}', 'The same stored payload.', 'message')`, post, issue, owner)
	seed(`insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, $2, 'steer', $3)`, post, targetA, sessionA)
	if err := storetest.AttemptHistoryIn(t.Context(), tx, func(pgx.Tx) error {
		seed(`insert into comment_deliveries
			(comment_id, target, attempt, post_attempt, delivery, session_id, state, requested_by) values
			($1, $2, 1, 1, 'steer', $4, 'sent', '{"kind":"user","id":"alice"}'),
			($1, $3, 1, 2, 'steer', $5, 'sent', '{"kind":"user","id":"alice"}'),
			($1, $2, 2, 3, 'steer', $4, 'sent', '{"kind":"user","id":"alice"}')`, post, targetA, targetB, sessionA, sessionB)
		return nil
	}); err != nil {
		t.Fatalf("seed stable attempt addresses: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return post
}

func attemptMappingEffects(t *testing.T, database *store.Store, post string) string {
	t.Helper()
	var state string
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
		'attempts', (select jsonb_agg(to_jsonb(d) order by target, attempt) from comment_deliveries d where comment_id = $1),
		'intents', (select jsonb_agg(to_jsonb(i) order by id) from delivery_intents i where post_id = $1),
		'replies', (select jsonb_agg(to_jsonb(c) order by id) from comments c where answers = $1),
		'events', (select jsonb_agg(jsonb_build_object('id', id, 'type', type, 'actor', actor, 'payload', payload) order by id) from events e
			where payload->>'comment_id' = $1::text or payload->>'id' = $1::text),
		'acceptance', (select count(*) from comment_acceptances where comment_id = $1)
	)::text`, post).Scan(&state); err != nil {
		t.Fatalf("read stable-address effects: %v", err)
	}
	return state
}

func TestAttemptMappingMessageReadsKeepLegacyNumbers(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := seedAttemptMappingPost(t, rig.database, &rig.issue, nil,
		"session:s-alpha", "role:r-alpha", directSession, directSession)
	for _, path := range []string{
		"/api/v1/issues/" + rig.issue + "/messages/" + post,
		"/api/v2/messages/" + post,
	} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("message read %s: %d %s", path, response.Code, response.Body.String())
		}
		var answer map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		message := any(answer)
		if nested := member(answer, "message"); nested != nil {
			message = nested
		}
		rows, ok := member(message, "deliveries").([]any)
		if !ok {
			t.Fatalf("message has no deliveries: %s", response.Body.String())
		}
		var numbers []int
		for _, row := range rows {
			number, _ := member(row, "attempt").(float64)
			numbers = append(numbers, int(number))
		}
		if !reflect.DeepEqual(numbers, []int{1, 2, 3}) {
			t.Errorf("message %s delivery addresses = %v, want legacy aliases [1 2 3]", path, numbers)
		}
	}
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/comments/"+post, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("comment read: %d %s", response.Code, response.Body.String())
	}
	var read struct {
		Comment struct {
			Deliveries []map[string]json.RawMessage `json:"deliveries"`
		} `json:"comment"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatal(err)
	}
	var addresses []string
	for _, row := range read.Comment.Deliveries {
		if _, exposed := row["post_attempt"]; exposed {
			t.Errorf("comment response exposes a legacy alias: %s", response.Body.String())
		}
		var target string
		var number int
		_ = json.Unmarshal(row["target"], &target)
		_ = json.Unmarshal(row["attempt"], &number)
		addresses = append(addresses, fmt.Sprintf("%s/%d", target, number))
	}
	if want := []string{"role:r-alpha/1", "session:s-alpha/1", "session:s-alpha/2"}; !reflect.DeepEqual(addresses, want) {
		t.Errorf("comment addresses = %v, want %v", addresses, want)
	}
	comment, _, err := rig.served.readCommentThreadRows(t.Context(), rig.database.Pool, model.Actor{Kind: "user", ID: "alice"}, post)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := json.Marshal(directPostPayloadOf(comment))
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(frame, &payload); err != nil {
		t.Fatal(err)
	}
	for _, row := range payload["deliveries"].([]any) {
		if _, exposed := row.(map[string]any)["post_attempt"]; exposed {
			t.Errorf("comment frame exposes a legacy alias: %s", frame)
		}
	}
}

func TestAttemptMappingCallbacksKeepRemovedMentionAddress(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	for _, route := range []struct {
		path   string
		legacy bool
	}{
		{path: "/api/v1/messages/%s/reply", legacy: true},
		{path: "/api/v2/messages/%s/replies", legacy: true},
		{path: "/api/v1/comments/%s/reply"},
		{path: "/api/v2/comments/%s/replies"},
	} {
		t.Run(route.path, func(t *testing.T) {
			post := seedAttemptMappingPost(t, rig.database, &rig.issue, nil,
				"session:s-alpha", "role:r-alpha", directSession, directSession)
			body := map[string]any{"actor": sessionActorOf(outsideSession), "attempt": 1, "target": "role:r-alpha", "error": "A refused delivery."}
			if route.legacy {
				body["attempt"] = 2
				delete(body, "target")
			}
			before := attemptMappingEffects(t, rig.database, post)
			path := fmt.Sprintf(route.path, post)
			denied := bearerRequest(t, rig.handler, http.MethodPost, path, body)
			if denied.Code != http.StatusForbidden {
				t.Errorf("wrong session/role holder: %d %s, want 403", denied.Code, denied.Body.String())
			}
			if after := attemptMappingEffects(t, rig.database, post); after != before {
				t.Fatal("refused callback changed an attempt, alias, receipt, reply or intent")
			}
			body["actor"] = sessionActorOf(directSession)
			response := bearerRequest(t, rig.handler, http.MethodPost, path, body)
			if response.Code != http.StatusOK {
				t.Fatalf("stored B1 callback: %d %s, want 200", response.Code, response.Body.String())
			}
			var answer struct {
				Attempt int `json:"attempt"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			want := 1
			if route.legacy {
				want = 2
			}
			if answer.Attempt != want {
				t.Errorf("callback returns attempt %d, want %d", answer.Attempt, want)
			}
			var rows []string
			if err := rig.database.Pool.QueryRow(t.Context(), `select array_agg(target || '/' || attempt || '=' || state || ':' || post_attempt order by post_attempt)
				from comment_deliveries where comment_id = $1`, post).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if want := []string{"session:s-alpha/1=sent:1", "role:r-alpha/1=failed:2", "session:s-alpha/2=sent:3"}; !reflect.DeepEqual(rows, want) {
				t.Errorf("callback changed addresses %v, want %v", rows, want)
			}
			var receipt string
			if err := rig.database.Pool.QueryRow(t.Context(), `select payload->>'target' || '/' || (payload->>'attempt')
				from events where type = 'comment.delivery' and payload->>'comment_id' = $1 order by id desc limit 1`, post).Scan(&receipt); err != nil {
				t.Fatal(err)
			}
			if receipt != "role:r-alpha/1" {
				t.Errorf("comment receipt address = %s, want role:r-alpha/1", receipt)
			}
		})
	}
}

func TestAttemptMappingLegacyTakeUsesAliasAndLocalReceipt(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := seedAttemptMappingPost(t, rig.database, nil, new(directSession),
		"session:s-alpha", "role:r-alpha", directSession, directSession)
	response := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+post+"/deliveries/3/accept",
		map[string]any{"actor": sessionActorOf(directSession)})
	if response.Code != http.StatusOK {
		t.Fatalf("take legacy alias 3: %d %s, want 200", response.Code, response.Body.String())
	}
	var answer struct {
		Attempt int `json:"attempt"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Attempt != 3 {
		t.Errorf("take response attempt = %d, want legacy alias 3", answer.Attempt)
	}
	var address string
	if err := rig.database.Pool.QueryRow(t.Context(), `select target || '/' || attempt || ':' || post_attempt
		from comment_deliveries where comment_id = $1 and accepted_at is not null`, post).Scan(&address); err != nil {
		t.Fatal(err)
	}
	if address != "session:s-alpha/2:3" {
		t.Errorf("accepted address = %s, want session:s-alpha/2:3", address)
	}
	var receipt string
	if err := rig.database.Pool.QueryRow(t.Context(), `select payload->>'target' || '/' || (payload->>'attempt')
		from events where type = 'comment.accepted' and payload->>'comment_id' = $1`, post).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	if receipt != "session:s-alpha/2" {
		t.Errorf("accepted comment receipt = %s, want session:s-alpha/2", receipt)
	}
	before := attemptMappingEffects(t, rig.database, post)
	second := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+post+"/deliveries/2/accept",
		map[string]any{"actor": sessionActorOf(directSession)})
	if second.Code != http.StatusConflict || refusalCode(second.Body.Bytes()) != "ACCEPT_ALREADY_ACCEPTED" {
		t.Errorf("second target take = %d %s, want 409 ACCEPT_ALREADY_ACCEPTED", second.Code, second.Body.String())
	}
	if after := attemptMappingEffects(t, rig.database, post); after != before {
		t.Fatal("second target take changed the post-wide acceptance")
	}
}

func TestAttemptMappingLateTakeReadsTheReceiptOfItsFrame(t *testing.T) {
	t.Parallel()
	const token, envelope = "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "env-late-take"
	var mu sync.Mutex
	receipts := map[string]struct {
		attempt int
		key     string
	}{}
	rig := newDirectPostRigOn(t, testServerOptions{agentPublisher: acceptReceiptSeam{
		AgentPublisher: NewAgentPublishRecorder(),
		read: func(_ context.Context, session, post string, attempt int, key, gotToken string) (time.Time, string, error) {
			mu.Lock()
			defer mu.Unlock()
			receipt, exists := receipts[post]
			if !exists || session != directSession || attempt != receipt.attempt || key != receipt.key || gotToken != token {
				return time.Time{}, "", nil
			}
			return time.Now().Add(-time.Second), envelope, nil
		},
	}})
	for _, route := range []struct {
		method, path string
		number       int
	}{
		{http.MethodPost, "/api/v1/messages/%s/deliveries/%d/accept", 3},
		{http.MethodPut, "/api/v2/messages/%s/deliveries/%d/state", 3},
		{http.MethodPut, "/api/v2/comments/%s/deliveries/%d/state", 2},
	} {
		t.Run(route.path, func(t *testing.T) {
			post := seedAttemptMappingPost(t, rig.database, nil, new(directSession),
				"session:s-alpha", "role:r-alpha", directSession, directSession)
			seedExec(t, rig.database, "age the attempts past the take's minute", `
				update comment_deliveries set created_at = now() - interval '61 seconds', envelope_id = $2
				where comment_id = $1`, post, envelope)
			body := map[string]any{"actor": sessionActorOf(directSession), "first_handling": token}
			if route.method == http.MethodPut {
				body["state"] = "accepted"
			}
			key := uuid.NewString()
			mu.Lock()
			receipts[post] = struct {
				attempt int
				key     string
			}{route.number, key}
			mu.Unlock()
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(route.method, fmt.Sprintf(route.path, post, route.number), bytes.NewReader(raw))
			request.Header.Set("Authorization", "Bearer agent-token")
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			answer := httptest.NewRecorder()
			rig.handler.ServeHTTP(answer, request)
			if answer.Code != http.StatusOK {
				t.Fatalf("late take: %d %s, want 200", answer.Code, answer.Body.String())
			}
			var address string
			if err := rig.database.Pool.QueryRow(t.Context(), `select string_agg(target || '/' || attempt || ':' || post_attempt, ' ')
				from comment_deliveries where comment_id = $1 and accepted_at is not null`, post).Scan(&address); err != nil {
				t.Fatal(err)
			}
			if address != "session:s-alpha/2:3" {
				t.Errorf("accepted address = %s, want session:s-alpha/2:3", address)
			}
		})
	}
}

func TestAttemptMappingDelegatedPrecheckResolvesLegacyAlias(t *testing.T) {
	t.Parallel()
	rig := newDelegationAPIRig(t)
	for _, path := range []string{"/api/v1/messages/%s/reply", "/api/v2/messages/%s/replies"} {
		post := seedAttemptMappingPost(t, rig.database, nil, &rig.subject,
			"session:other-subject", "session:"+rig.subject, "other-subject", rig.subject)
		before := attemptMappingEffects(t, rig.database, post)
		wrong := rig.send(t, http.MethodPost, fmt.Sprintf(path, post), map[string]any{"attempt": 3, "body": "Not this subject's delivery."}, "")
		if wrong.Code != http.StatusForbidden || refusalCode(wrong.Body.Bytes()) != delegationOnlyCode {
			t.Errorf("other target's alias: %d %s, want 403 %s", wrong.Code, wrong.Body.String(), delegationOnlyCode)
		}
		if after := attemptMappingEffects(t, rig.database, post); after != before {
			t.Fatal("delegated refusal changed an attempt, alias, receipt, reply or intent")
		}
		response := rig.send(t, http.MethodPost, fmt.Sprintf(path, post), map[string]any{"attempt": 2, "body": "The subject's historical answer."}, "")
		if response.Code != http.StatusCreated {
			t.Fatalf("delegated alias 2 callback: %d %s, want 201", response.Code, response.Body.String())
		}
		var address string
		if err := rig.database.Pool.QueryRow(t.Context(), `select target || '/' || attempt || ':' || post_attempt
			from comment_deliveries where comment_id = $1 and reply_id is not null`, post).Scan(&address); err != nil {
			t.Fatal(err)
		}
		if want := "session:" + rig.subject + "/1:2"; address != want {
			t.Errorf("delegated answer address = %s, want %s", address, want)
		}
	}
}

func TestAttemptMappingMissingAliasNeverUsesLocalNumber(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := seedAttemptMappingPost(t, rig.database, &rig.issue, nil,
		"session:s-alpha", "role:r-alpha", directSession, directSession)
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `
			update comment_deliveries set post_attempt = null
			where comment_id = $1 and target = 'role:r-alpha' and attempt = 1
		`, post)
		return err
	}); err != nil {
		t.Fatalf("remove a legacy alias past the attempt's check: %v", err)
	}
	message := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/messages/"+post, nil, "alice")
	if message.Code != http.StatusInternalServerError {
		t.Errorf("message read with missing alias: %d %s, want 500", message.Code, message.Body.String())
	}
	comment := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/comments/"+post, nil, "alice")
	if comment.Code != http.StatusOK {
		t.Errorf("comment read without a legacy alias: %d %s, want 200", comment.Code, comment.Body.String())
	}
	before := attemptMappingEffects(t, rig.database, post)
	callback := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+post+"/reply",
		map[string]any{"actor": sessionActorOf(directSession), "attempt": 2, "error": "No alias names this attempt."})
	if callback.Code != http.StatusNotFound {
		t.Errorf("missing legacy alias callback: %d %s, want 404", callback.Code, callback.Body.String())
	}
	if after := attemptMappingEffects(t, rig.database, post); after != before {
		t.Fatal("missing alias callback changed an equal-numbered local attempt")
	}
}

func TestAttemptMappingCommentTakeRequiresUniqueStoredAddress(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := seedAttemptMappingPost(t, rig.database, nil, new(directSession),
		"session:s-alpha", "role:r-alpha", directSession, directSession)
	before := attemptMappingEffects(t, rig.database, post)
	ambiguous := bearerRequest(t, rig.handler, http.MethodPut, "/api/v2/comments/"+post+"/deliveries/1/state",
		map[string]any{"actor": sessionActorOf(directSession), "state": "accepted"})
	if ambiguous.Code != http.StatusNotFound {
		t.Errorf("ambiguous local attempt 1: %d %s, want 404", ambiguous.Code, ambiguous.Body.String())
	}
	if after := attemptMappingEffects(t, rig.database, post); after != before {
		t.Fatal("ambiguous comment take selected an actor-preferred target")
	}
	unique := bearerRequest(t, rig.handler, http.MethodPut, "/api/v2/comments/"+post+"/deliveries/2/state",
		map[string]any{"actor": sessionActorOf(directSession), "state": "accepted"})
	if unique.Code != http.StatusOK {
		t.Fatalf("unique local attempt 2: %d %s, want 200", unique.Code, unique.Body.String())
	}
	var answer struct {
		Target  string `json:"target"`
		Attempt int    `json:"attempt"`
	}
	if err := json.Unmarshal(unique.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Target != "session:s-alpha" || answer.Attempt != 2 {
		t.Errorf("comment take address = %s/%d, want session:s-alpha/2", answer.Target, answer.Attempt)
	}
}

func TestAttemptMappingDirectReplyKeepsStoredRoleAfterOwnerResolves(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := seedAttemptMappingPost(t, rig.database, nil, new(directSession),
		"session:s-alpha", "role:r-alpha", directSession, directSession)
	seedExec(t, rig.database, "retain only the carried role's local attempt 1", `
		delete from comment_deliveries
		where comment_id = $1 and target = 'session:s-alpha' and attempt = 1
	`, post)
	response := bearerRequest(t, rig.handler, http.MethodPost, "/api/v2/comments/"+post+"/direct-replies",
		map[string]any{"actor": sessionActorOf(directSession), "attempt": 1, "body": "The stored role's answer."})
	if response.Code != http.StatusCreated {
		t.Fatalf("implicit-target role reply after owner resolves: %d %s, want 201", response.Code, response.Body.String())
	}
	var address string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select target || '/' || attempt || ':' || post_attempt from comment_deliveries
		where comment_id = $1 and reply_id is not null
	`, post).Scan(&address); err != nil {
		t.Fatal(err)
	}
	if address != "role:r-alpha/1:2" {
		t.Errorf("direct reply address = %s, want role:r-alpha/1:2", address)
	}
}

func TestAttemptMappingCommittedIntentDoesNotBorrowAnotherTarget(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := seedAttemptMappingPost(t, rig.database, &rig.issue, nil,
		"session:s-alpha", "role:r-alpha", directSession, directSession)
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `
		update comment_deliveries set state = 'pending', session_id = null where comment_id = $1
	`, post); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"message", "broadcast"} {
		t.Run(kind, func(t *testing.T) {
			if _, err := tx.Exec(t.Context(), `
				insert into delivery_intents
					(post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state)
				values ($1, $2, 'role:r-alpha', 2, $3, 'direct', 'steer', $4, 'sent')
			`, kind, post, directSession, uuid.NewString()); err != nil {
				t.Fatal(err)
			}
			for _, row := range []struct {
				target  string
				attempt int
				session string
				want    bool
			}{
				{target: "role:r-alpha", attempt: 1, session: directSession, want: true},
				{target: "role:r-alpha", attempt: 1, session: outsideSession, want: false},
				{target: "session:s-alpha", attempt: 2, session: directSession, want: false},
			} {
				attempt, err := loadCommentDelivery(t.Context(), tx, post, row.target, row.attempt)
				if err != nil {
					t.Fatal(err)
				}
				named, err := committedIntentNamesSession(t.Context(), tx, attempt, row.session)
				if err != nil || named != row.want {
					t.Errorf("%s intent for %s/%d, addressee %s: named=%v err=%v, want %v",
						kind, row.target, row.attempt, row.session, named, err, row.want)
				}
			}
			if _, err := tx.Exec(t.Context(), `delete from delivery_intents where post_id = $1`, post); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAttemptMappingModeSupersessionSettlesExactCrossKindIntents(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := seedAttemptMappingPost(t, rig.database, &rig.issue, nil,
		"session:s-alpha", "role:r-alpha", directSession, directSession)
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `
		update comment_deliveries set state = 'pending' where comment_id = $1;
	`, post); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `
		insert into delivery_intents
			(post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id) values
			('comment', $1, 'session:s-alpha', 2, $2, 'mention', 'steer', 'comment-A2'),
			('message', $1, 'session:s-alpha', 3, $2, 'direct', 'steer', 'message-A2'),
			('broadcast', $1, 'session:s-alpha', 3, $2, 'broadcast', 'steer', 'broadcast-A2'),
			('message', $1, 'role:r-alpha', 2, $2, 'direct', 'steer', 'message-B1'),
			('message', $1, 'session:s-alpha', 1, $2, 'direct', 'steer', 'message-A1')
	`, post, directSession); err != nil {
		t.Fatal(err)
	}
	comment, err := rig.served.loadComment(t.Context(), tx, post)
	if err != nil {
		t.Fatal(err)
	}
	stranded, err := loadCommentDelivery(t.Context(), tx, post, "session:s-alpha", 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.served.supersedeByModeChange(t.Context(), tx, comment, model.Actor{Kind: "user", ID: "alice"}, stranded); err != nil {
		t.Fatal(err)
	}
	var states []string
	if err := tx.QueryRow(t.Context(), `
		select array_agg(dedupe_id || '=' || state order by dedupe_id) from delivery_intents where post_id = $1
	`, post).Scan(&states); err != nil {
		t.Fatal(err)
	}
	want := []string{"broadcast-A2=failed", "comment-A2=failed", "message-A1=pending", "message-A2=failed", "message-B1=pending"}
	if !reflect.DeepEqual(states, want) {
		t.Errorf("superseded intent addresses = %v, want %v", states, want)
	}
}
