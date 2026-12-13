package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requireFixtureItem[Receipt any](t *testing.T, handler http.Handler, path string, input any) Receipt {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("import fixture at %s: status=%d body=%s, want 201", path, response.Code, response.Body.String())
	}
	return decodeBody[Receipt](t, response)
}

// fixtureState counts the union of tables any fixture hook can change. Refusal controls inspect
// all of them, including delivery state and document projections rather than just the new row.
func fixtureState(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	state := issueCreateRowCounts(t, database)
	for _, table := range []string{
		"comments", "comment_mentions", "comment_deliveries", "comment_blocks", "comment_block_state",
		"comment_block_refs", "comment_block_texts", "post_body_history", "artifact_versions", "doc_updates",
		"comment_fallback_copies",
		"asks", "ask_followers", "ask_blocks", "ask_block_state", "ask_block_texts", "ask_block_refs",
		"artifact_reviews", "refs", "user_threads", "request_keys",
		"messages", "message_deliveries", "message_blocks", "message_block_state", "message_block_refs",
		"message_send_request_keys", "check_results", "check_result_retractions",
	} {
		var count int64
		if err := database.Pool.QueryRow(t.Context(), "select count(*) from "+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		state[table] = count
	}
	return state
}

func requireFixtureRefusal(t *testing.T, handler http.Handler, database *store.Store, path string, input any, status int, code apicode.Code) {
	t.Helper()
	before := fixtureState(t, database)
	response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
	requireRefused(t, response, status, code.Name())
	if after := fixtureState(t, database); !reflect.DeepEqual(after, before) {
		t.Fatalf("refusal changed facts from %v to %v", before, after)
	}
}

// requireFixtureEventsPublished checks event counts and the real outbox admission condition.
// Control: remove historical batch handling; imported events then remain unpublished.
func requireFixtureEventsPublished(t *testing.T, database *store.Store, id string, want int) {
	t.Helper()
	var total, published int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where published_at is not null)
		from events where payload->>'id' = $1 or payload->>'ask_id' = $1 or payload->>'result_id' = $1
	`, id).Scan(&total, &published); err != nil {
		t.Fatalf("read imported item %s's event publication: %v", id, err)
	}
	if total != want || published != total {
		t.Fatalf("imported item %s has %d events, %d already published; want all %d excluded from the outbox", id, total, published, want)
	}
}

func fixtureAnswerOf(answer *model.AskAnswer) *fixtureAskAnswer {
	if answer == nil {
		return nil
	}
	var digest *string
	if answer.Text != nil {
		digest = new(fixtureDigest([]byte(*answer.Text)))
	}
	return &fixtureAskAnswer{User: answer.User, Selected: answer.Selected, SourceText: answer.Text, SourceSHA256: digest, At: answer.At, Act: answer.Act}
}

func fixtureResolutionOf(resolution *model.AskResolution) *fixtureAskResolution {
	if resolution == nil {
		return nil
	}
	var digest *string
	if resolution.Reason != "" {
		digest = new(fixtureDigest([]byte(resolution.Reason)))
	}
	return &fixtureAskResolution{Kind: resolution.Kind, SourceReason: resolution.Reason, SourceSHA256: digest, DispatchWords: resolution.DispatchWords, Actor: resolution.Actor, At: resolution.At}
}

// Controls: date block creation or decisions now, or drop the answer's Act while choosing the
// decider. Both import paths must state the same facts.
func TestFixtureBlockAndStandaloneAskDecisionsKeepSourceActorsAndTimes(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureBlockDocument(t, handler, issue.Key, asks.StateAnswered)
	author := model.Actor{Kind: "session", ID: "ses_fixture_source_author"}
	input.BlockAsks[0].Author = author
	act := &model.ActorAct{Session: "ses_fixture_source_answer", SessionProven: true}
	input.BlockAsks[0].Answer.Act = act
	standalone := fixtureAskBody(issue.Key, "Which transport?")
	standalone.Ask.Author, standalone.Ask.CreatedAt = author, input.BlockAsks[0].CreatedAt
	standalone.Ask.Options = []model.AskOption{{Label: "REST", Description: "Plain HTTP"}, {Label: "gRPC", Description: "Streaming"}}
	standalone.Ask.State, standalone.Ask.Answer = asks.StateAnswered, input.BlockAsks[0].Answer
	requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], standalone)
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	for _, id := range []string{standalone.Ask.ID, input.BlockAsks[0].ID} {
		node, found, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, graphstore.KindAsk, id)
		if err != nil || !found || !node.MadeAt.Equal(input.BlockAsks[0].CreatedAt) || !node.MadeBy.SameAs(author) {
			t.Fatalf("ask creation = %+v, found=%t err=%v, want source actor/time", node, found, err)
		}
		state, held, err := graphstore.CurrentValue(t.Context(), database.Pool, graphstore.KindAsk, id, graphstore.TupleAnswerState)
		if err != nil || !held || state != asks.StateAnswered {
			t.Fatalf("ask answer_state = %q, held=%t err=%v, want answered", state, held, err)
		}
		// CurrentOut reads relations, not value tuples such as answer_state. The deciding
		// person is recorded by the same decision with its source actor and timestamp.
		facts, err := graphstore.CurrentOut(t.Context(), database.Pool, graphstore.KindAsk, id, []string{graphstore.TupleDecidedBy})
		if err != nil || len(facts) != 1 || facts[0].ToKind != graphstore.KindPerson || facts[0].ToID != "alice" {
			t.Fatalf("ask decision facts = %+v (%v), want one deciding person alice", facts, err)
		}
		if !facts[0].At.Equal(input.BlockAsks[0].Answer.At) || facts[0].Who.ID != "alice" || !reflect.DeepEqual(facts[0].Who.Act, act) {
			t.Fatalf("ask decision actor/time = %+v, want source answer attribution including Act", facts[0])
		}
		var since time.Time
		if err := database.Pool.QueryRow(t.Context(), `select since from ask_followers where ask_id = $1::uuid and session_id = $2`, id, author.ID).Scan(&since); err != nil || !since.Equal(input.BlockAsks[0].CreatedAt) {
			t.Fatalf("ask author follow = %s (%v), want source creation time", since, err)
		}
	}
}

// Controls: accept an unsupported actor kind or a sub-microsecond source time in any hook.
func TestFixtureHooksShareStrictActorAndMicrosecondValidation(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	document := fixtureVerification(t, handler, issue.Key)
	for _, row := range []struct {
		name, path, record, actor string
		input                     any
	}{
		{"artifact", fixtureImportPath, "artifact", "created_by", fixtureArtifact(issue.Key, "doc", "strict.md", "strict-md", selectedText(1, "# Strict\n", importTime(2, 0), fixtureAlice))},
		{"issue", "/api/v1/issues/_test/create", "primary", "created_by", fixtureIssueInput{Project: "TEST", Title: "Strict fixture", Primary: fixtureIssuePrimary{ID: uuid.NewString(), CreatedBy: fixtureAlice, CreatedAt: importTime(1, 0)}}},
		{"ask", fixtureAskPaths[0], "ask", "author", fixtureAskBody(issue.Key, "Strict ask?")},
		{"comment", fixtureCommentPaths[0], "comment", "author", fixtureCommentBody(issue.Key, "Strict comment.")},
		{"message", fixtureMessagePaths[0], "message", "author", fixtureMessageBody(issue.Key, "Strict message.")},
		{"result", fixtureResultPaths[0], "", "actor", fixtureResultBody(t, database, issue.Key, document.Artifact.ID, "c2")},
	} {
		for _, invalid := range []string{"actor", "time"} {
			t.Run(row.name+"/"+invalid, func(t *testing.T) {
				wire, err := json.Marshal(row.input)
				if err != nil {
					t.Fatal(err)
				}
				var body map[string]any
				if err := json.Unmarshal(wire, &body); err != nil {
					t.Fatal(err)
				}
				record := body
				if row.record != "" {
					record = body[row.record].(map[string]any)
				}
				if invalid == "actor" {
					record[row.actor] = map[string]any{"kind": "unsupported", "id": "alice"}
				} else {
					record["created_at"] = importTime(1, 0).Add(time.Nanosecond).Format(time.RFC3339Nano)
				}
				before := fixtureState(t, database)
				response := dispatchRequest(t, handler, http.MethodPost, row.path, body, "alice")
				requireRefused(t, response, http.StatusBadRequest, apicode.ArtifactInput.Name())
				member := row.actor + ".kind"
				if invalid == "time" {
					member = "created_at"
				}
				if row.record != "" {
					member = row.record + "." + member
				}
				refusal := decodeBody[refusedAnswer](t, response)
				if !strings.Contains(refusal.Error, member) {
					t.Errorf("refusal %q does not name JSON member %s", refusal.Error, member)
				}
				if after := fixtureState(t, database); !reflect.DeepEqual(before, after) {
					t.Fatalf("refusal changed facts from %v to %v", before, after)
				}
			})
		}
	}
}

// Controls: remove the fixture comment's resolution bypass, enqueue an attempt or recovery,
// or omit the historical batch policy on any nested event. Check imported ids, not setup events;
// a separate ordinary comment is the positive delivery/outbox control.
func TestFixtureImportIsolationSurvivesCompletionAndDrain(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	var listenerCalls atomic.Int64
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listenerCalls.Add(1)
		listener.Config.Handler.ServeHTTP(w, r)
	}))
	defer gate.Close()
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: gate.URL, testHooks: true, documentTestHooks: true, settle: time.Hour, lifetime: lifetime,
	})
	documents := deps.Docs.(*docs.Service)
	issue := createInteractionIssue(t, handler, "COPY", "Historical import isolation", "Selected source words.\n")
	var before int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	setupCalls := listenerCalls.Load()
	artifact := fixtureBlockDocument(t, handler, issue.Key, asks.StateAnswered)
	artifact.IDs = []fixtureImportIdentity{{Kind: "ask", Source: uuid.NewString(), Target: artifact.BlockAsks[0].ID}}
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, artifact)
	verification := fixtureVerification(t, handler, issue.Key)
	approval := fixtureAskBody(issue.Key, "Approve the imported verification?")
	approval.Ask.Kind, approval.Ask.State = "approval", asks.StateAnswered
	approval.Ask.Approval = &fixtureAskApproval{Documents: []model.AskApprovalDocument{{
		ArtifactID: verification.Artifact.ID, Name: verification.Artifact.Name,
		Version: 3, RequestedVersion: 3,
	}}}
	approval.Ask.Answer = &fixtureAskAnswer{User: "alice", Selected: []string{docs.ApprovalOptionApprove}, At: importTime(5, 0)}
	requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], approval)
	comment := fixtureCommentBody(issue.Key, "[@Planner](dispatch://agent/s1) and [@HistoricalRole](dispatch://role/fixture-missing), read the source record.")
	comment.Comment.Anchor = &model.AnchorInput{Artifact: issue.PrimaryArtifactID, Quote: new("Selected source words.")}
	comment.Comment.Resolved, comment.Comment.ResolvedBy, comment.Comment.ResolvedAt = true, &fixtureAlice, new(importTime(5, 0))
	// Cancel the import's request once its real HTTP response commits. Subsequent recovery uses
	// fresh contexts, so the no-send policy cannot depend on a still-live request context.
	requestCtx, cancelImport := context.WithCancel(t.Context())
	defer cancelImport()
	wire, err := json.Marshal(comment)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, fixtureCommentPaths[0], strings.NewReader(string(wire))).WithContext(requestCtx)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set("Idempotency-Key", uuid.NewString())
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("resolved historical import: %d %s", response.Code, response.Body.String())
	}
	created := decodeBody[fixtureCommentReceipt](t, response)
	cancelImport()
	requireFixtureCommentResolution(t, created.Comment, comment.Comment)
	if len(created.Comment.Mentions) != 2 || len(created.Comment.Deliveries) != 0 {
		t.Fatalf("historical comment lost target facts or invented deliveries: %+v", created.Comment)
	}
	for _, mention := range created.Comment.Mentions {
		if mention.Delivery != "steer" || mention.SessionID != nil {
			t.Fatalf("historical target was resolved against today's runtime: %+v", mention)
		}
	}
	nullable := fixtureCommentBody(issue.Key, "[@Planner](dispatch://agent/s1), a resolved source without resolver or time.")
	nullable.Comment.Resolved = true
	requireFixtureItem[fixtureCommentReceipt](t, handler, fixtureCommentPaths[1], nullable)
	commentIDs := []string{comment.Comment.ID, nullable.Comment.ID}
	message := fixtureMessageBody(issue.Key, "[@Planner](dispatch://agent/s1), this is a historical message.")
	message.Message.Target = new("session:s1")
	requireFixtureItem[fixtureMessageReceipt](t, handler, fixtureMessagePaths[0], message)
	result := fixtureResultBody(t, database, issue.Key, verification.Artifact.ID, "c2")
	reason := "The source retracted its result."
	result.Retraction = &fixtureResultRetraction{SourceReason: &reason, SourceSHA256: fixtureDigest([]byte(reason)), Actor: fixtureBob, CreatedAt: importTime(5, 0)}
	requireFixtureItem[fixtureResultReceipt](t, handler, fixtureResultPaths[0], result)
	ids := slices.Concat(artifact.IDs, approval.IDs, comment.IDs, nullable.IDs, message.IDs, result.IDs)
	for _, path := range fixtureCompletePaths {
		response := dispatchRequest(t, handler, http.MethodPost, path, fixtureCompleteInput{IDs: ids}, "alice")
		if response.Code != http.StatusOK || !decodeBody[fixtureCompleteReceipt](t, response).Complete {
			t.Fatalf("complete historical fixture at %s: %d %s", path, response.Code, response.Body.String())
		}
	}
	// Exercise the normal subsequent reconciliation paths too, not just the import response.
	forceFixtureSettlement(t, database, documents, issue.Key, artifact.Artifact.ID)
	forceFixtureSettlement(t, database, documents, issue.Key, verification.Artifact.ID)
	forceFixtureSettlement(t, database, documents, issue.Key, issue.PrimaryArtifactID)
	if err := documents.ResumeOwedSettlementsForTest(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := documents.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil); err != nil {
			t.Fatal(err)
		}
		if _, _, err := documents.ReconcileReferenceExcerpts(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if listenerCalls.Load() != setupCalls || len(sends()) != 0 {
		t.Fatalf("historical imports resolved or sent to today's listener: calls %d -> %d, sends %v", setupCalls, listenerCalls.Load(), sends())
	}
	// Local event/Inbox derivation and ordinary reads remain intact.
	read := readThreadComment(t, handler, comment.Comment.ID)
	requireFixtureCommentResolution(t, read, comment.Comment)
	if read.Body != *comment.Comment.SourceBody || len(read.Mentions) != 2 || len(read.Deliveries) != 0 {
		t.Fatalf("historical local comment read = %+v", read)
	}
	var inboxRows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from user_threads where thread_id = $1::uuid and login = 'bob'`, comment.Comment.ID).Scan(&inboxRows); err != nil || inboxRows == 0 {
		t.Fatalf("historical comment lost local thread derivation: rows=%d (%v)", inboxRows, err)
	}
	imported := []string{issue.PrimaryArtifactID, artifact.Artifact.ID, verification.Artifact.ID}
	for _, identity := range ids {
		imported = append(imported, identity.Target)
	}
	assertIsolated := func(phase string) {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `
			select type, published_at is not null, published_destinations, attempt_count
			from events where id > $1 and (
				payload->>'id' = any($2::text[]) or payload->>'ask_id' = any($2::text[])
				or payload->>'result_id' = any($2::text[]) or payload->>'comment_id' = any($2::text[])
				or payload->>'artifact_id' = any($2::text[]) or payload->'artifact'->>'id' = any($2::text[])
				or artifact_id::text = any($2::text[]))
		`, before, imported)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		seen := map[string]int{}
		for rows.Next() {
			var kind string
			var published bool
			var destinations []string
			var attempts int
			if err := rows.Scan(&kind, &published, &destinations, &attempts); err != nil {
				t.Fatal(err)
			}
			seen[kind]++
			if !published || len(destinations) != 0 || attempts != 0 {
				t.Errorf("%s: imported %s is dispatchable or was sent: published=%t destinations=%v attempts=%d", phase, kind, published, destinations, attempts)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"artifact.created", "ask.opened", "ask.answered", "artifact.approved", "comment.created", "result.recorded", "result.retracted"} {
			if seen[kind] == 0 {
				t.Errorf("%s: isolation proof did not exercise %s: %v", phase, kind, seen)
			}
		}
		var deliveries, fallbacks, recoveries, messageDeliveries int
		if err := database.Pool.QueryRow(t.Context(), `
			select (select count(*) from comment_deliveries where comment_id::text = any($1::text[])),
			       (select count(*) from comment_fallback_copies where comment_id::text = any($1::text[])),
			       (select count(*) from request_keys where recovery->>'comment_id' = any($1::text[])),
			       (select count(*) from message_deliveries where message_id = $2::uuid)
		`, commentIDs, message.Message.ID).Scan(&deliveries, &fallbacks, &recoveries, &messageDeliveries); err != nil ||
			deliveries != 0 || fallbacks != 0 || recoveries != 0 || messageDeliveries != 0 {
			t.Fatalf("%s: historical obligations: comment deliveries=%d fallbacks=%d recoveries=%d message deliveries=%d (%v)", phase, deliveries, fallbacks, recoveries, messageDeliveries, err)
		}
		requireFixtureCommentResolution(t, readThreadComment(t, handler, comment.Comment.ID), comment.Comment)
		requireFixtureCommentResolution(t, readThreadComment(t, handler, nullable.Comment.ID), nullable.Comment)
	}
	assertIsolated("after import, completion and document/index reconciliation")
	ordinary := createThreadComment(t, handler, issue.Key, map[string]any{"body": "[@Planner](dispatch://agent/s1), this ordinary comment must deliver."}, "alice")
	ordinaryAttempts := settledCommentDeliveries(t, database, ordinary.ID)
	if len(ordinaryAttempts) != 1 || ordinaryAttempts[0].State != "sent" || len(sends()) != 1 {
		t.Fatalf("ordinary delivery control = %+v, sends %v", ordinaryAttempts, sends())
	}
	var ordinaryPending bool
	if err := database.Pool.QueryRow(t.Context(), `select published_at is null from events where type = 'comment.created' and payload->>'id' = $1`, ordinary.ID).Scan(&ordinaryPending); err != nil || !ordinaryPending {
		t.Fatalf("historical policy leaked to ordinary comment: pending=%t (%v)", ordinaryPending, err)
	}
	publisher := &recordingOutboxPublisher{}
	runOutboxUntilSettled(t, deps, publisher, issue.Key, comment.Comment.ID)
	for _, id := range commentIDs {
		if topics := publisher.topicsAbout(t, id); len(topics) != 0 {
			t.Fatalf("outbox sent historical comment %s to %v", id, topics)
		}
	}
	if topics := publisher.topicsAbout(t, ordinary.ID); len(topics) == 0 {
		t.Fatal("ordinary outbox control published nothing")
	}
	if err := served.resumeOwedDeliveries(t.Context()); err != nil {
		t.Fatal(err)
	}
	stopMentionSender(t, stop, served.mentions)
	assertIsolated("after request cancellation, settlement recovery, outbox, mention sweep and sender drain")
	if len(sends()) != 1 {
		t.Fatalf("completion/drain sent historical work: %v", sends())
	}
}
