package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/roundtrip"

	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type earlierRelease struct {
	board  *scratchDispatch
	signed http.RoundTripper
	client *dispatch.HTTPClient
}

func newEarlierRelease(t *testing.T) *earlierRelease {
	t.Helper()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	createScratchDispatchIssue(t, board.base)
	signed := signedScratchDaemonTransport(t, "LEGION", nil)
	return &earlierRelease{board: board, signed: signed, client: dispatch.New(board.base, api.DaemonAPIVersion(), signed)}
}

func (r *earlierRelease) issue(t *testing.T, title, status string) dispatch.Issue {
	t.Helper()
	var created scratchIssue
	dispatchCallAs(t, r.board.base, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": "LEGION", "title": title, "labels": []string{"legion"}, "priority": 1, "spec": personHandoverSpec, "force": true}, &created, asPerson)
	dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v2/issues/"+created.Key, map[string]any{"status": status}, nil, asPerson)
	return r.row(t, created.Key)
}

func (r *earlierRelease) approve(t *testing.T, issue dispatch.Issue) int64 {
	t.Helper()
	dispatchCallAs(t, r.board.base, http.MethodPost, documentReviewsPath(issue.PrimaryArtifactID), map[string]any{"state": "approved"}, nil, asPerson)
	for _, event := range loggedEventsAfter(t, r.client, issue.Key, issue.LastSeq) {
		if fact, ok := event.fact.(intake.DispatchArtifact); ok && fact.PersonApproval() {
			return event.seq
		}
	}
	t.Fatalf("Dispatch kept no approval of %s after %d", issue.Key, issue.LastSeq)
	return 0
}

func (r *earlierRelease) row(t *testing.T, key string) dispatch.Issue {
	t.Helper()
	issue, err := r.client.IssueRow(t.Context(), key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return issue
}

func (r *earlierRelease) send(t *testing.T, method, path, key string, body map[string]any) (int, string) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), method, r.board.base+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-Test-Call", "1")
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response, err := r.signed.RoundTrip(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	return response.StatusCode, string(answer)
}

func (r *earlierRelease) landed(t *testing.T, method, path, key string, body map[string]any) (answeredSeq int64) {
	t.Helper()
	status, answer := r.send(t, method, path, key, body)
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("the earlier release's %s %s = %d: %s", method, path, status, answer)
	}
	var saved struct {
		LastSeq int64 `json:"last_seq"`
	}
	if err := json.Unmarshal([]byte(answer), &saved); err != nil {
		t.Fatalf("the earlier release's %s %s answered %s: %v", method, path, answer, err)
	}
	if key != "" {
		r.keepKeyOnItsV1Route(t, path, key)
	}
	return saved.LastSeq
}

func (r *earlierRelease) keepKeyOnItsV1Route(t *testing.T, path, key string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), r.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	kept, err := conn.Exec(t.Context(), `
		update request_keys set path = replace(path, '/api/v2/', '/api/v1/'),
			request_digest = encode(sha256(convert_to('/api/v1/' || request_digest, 'UTF8')), 'hex')
		where path = $1 and idempotency_key = $2 and committed_at is not null`, path, key)
	if err != nil || kept.RowsAffected() != 1 {
		t.Fatalf("keep the key %s of the earlier release's write with its route = %v, %v; want one row", key, kept, err)
	}
}

func (r *earlierRelease) statusMoves(t *testing.T, before dispatch.Issue) []intake.DispatchIssue {
	t.Helper()
	var moves []intake.DispatchIssue
	for _, fact := range issueFactsOf(loggedEventsAfter(t, r.client, before.Key, before.LastSeq)) {
		if fact.StatusChanged {
			moves = append(moves, fact)
		}
	}
	return moves
}

func TestAnAdmissionThatTheEarlierReleaseLandedIsTakenOnceAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r := newEarlierRelease(t)
	pool := isolatedOutboxPool(t)
	w := &workflowRuntime{pool: pool, records: record.NewStore(), dispatch: r.client}
	reserve := func(issue dispatch.Issue) (record.SlotReservation, string) {
		reservation := record.SlotReservation{Slot: record.Slot{Issue: issue.Key}, ID: uuid.NewString(), Project: "LEGION",
			Revision: issue.LastSeq, LocalRevision: issue.LastSeq, MoveToActive: true}
		key := "legion:admission:" + reservation.ID
		recordOwnWriteIn(t, pool, record.OwnWriteAsker{Issue: issue.Key, ReadingSeq: issue.LastSeq, Status: "in_progress", Operation: key})
		return reservation, key
	}
	admission := func(issue dispatch.Issue) map[string]any {
		return map[string]any{"expected_sequence": issue.LastSeq, "check_admission": true, "status": "in_progress",
			"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(issue.Key)}}
	}

	landed := r.issue(t, "Chart the northern tides", "todo")
	reservation, key := reserve(landed)
	answered := r.landed(t, http.MethodPatch, "/api/v2/issues/"+landed.Key, key, admission(landed))
	if status, answer := r.send(t, http.MethodPatch, "/api/v2/issues/"+landed.Key, key, admission(landed)); status != http.StatusUnprocessableEntity ||
		!strings.Contains(answer, `"`+dispatch.IdempotencyKeyReused+`"`) {
		t.Fatalf("the earlier release's key at the new address = %d %s, want %s: the premise of a key of its own", status, answer, dispatch.IdempotencyKeyReused)
	}
	granted := func(after string, reservation record.SlotReservation) {
		t.Helper()
		if revision, err := w.taskGrantRevision(t.Context(), r.client, reservation); err != nil || revision != answered {
			t.Fatalf("the admission that the earlier release landed, %s = %d, %v; want the revision %d of its saved answer", after, revision, err, answered)
		}
	}
	granted("asked for the first time", reservation)
	granted("asked again", reservation)
	mirrored := reservation
	mirrored.LocalRevision = answered
	granted("after intake took its move", mirrored)

	blocker := r.issue(t, "Buy the chart paper", "todo")
	dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v2/issues/"+landed.Key, map[string]any{"blocked_by": []string{blocker.Key}}, nil, asPerson)
	granted("after a blocker came to its issue", reservation)
	for _, status := range []string{"todo", "in_progress"} {
		dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v2/issues/"+landed.Key, map[string]any{"status": status}, nil, asPerson)
	}
	granted("after a person moved its issue away and back", reservation)
	if moves := r.statusMoves(t, landed); len(moves) != 3 || moves[0].Seq != answered || !moves[0].DaemonActor || moves[1].DaemonActor || moves[2].DaemonActor {
		t.Fatalf("the moves of %s = %+v, want the one that the earlier release landed and the person's two", landed.Key, moves)
	}
	if rows := ownWriteRowsIn(t, pool, landed.Key); len(rows) != 1 {
		t.Fatalf("the own-write rows of %s = %q, want the one that waits for the move's event", landed.Key, rows)
	}

	lost := r.issue(t, "Mend the harbour lights", "todo")
	reservation, _ = reserve(lost)
	revision, err := w.taskGrantRevision(t.Context(), r.client, reservation)
	if after := r.row(t, lost.Key); err != nil || revision != after.LastSeq || after.Status != "in_progress" || len(r.statusMoves(t, lost)) != 1 {
		t.Fatalf("an admission that never reached Dispatch = %d, %v on %+v; want it made now, once", revision, err, after)
	}

	moved := r.issue(t, "Weigh the summer catch", "todo")
	reservation, _ = reserve(moved)
	dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v2/issues/"+moved.Key, map[string]any{"status": "in_progress"}, nil, asPerson)
	if revision, err := w.taskGrantRevision(t.Context(), r.client, reservation); err != nil || revision != 0 {
		t.Fatalf("the admission of an issue that a person moved = %d, %v; want it refused", revision, err)
	}
	if rows := ownWriteRowsIn(t, pool, moved.Key); len(rows) != 0 {
		t.Fatalf("the own-write rows of %s = %q, want none after the refusal", moved.Key, rows)
	}
}

func TestAStatusWriteThatTheEarlierReleaseLandedHappensOnceAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r := newEarlierRelease(t)
	for index, tc := range []struct {
		name, title      string
		approved, during bool
	}{
		{name: "a write that landed before the update", title: "Dredge the inner channel"},
		{name: "a write that lands while the new release sends it", title: "Paint the pilot station", during: true},
		{name: "a person's approval that landed before the update", title: "Survey the wreck buoys", approved: true},
		{name: "a person's approval that lands while the new release sends it", title: "Tar the ferry pier", approved: true, during: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			if _, err := pool.Exec(t.Context(), "select setval('outbox_id_seq', $1)", index+1); err != nil {
				t.Fatal(err)
			}
			records := record.NewStore()
			before := r.issue(t, tc.title, "backlog")
			payload := record.PersonHandoverStatusWrite("todo", "backlog")
			held := record.OwnWriteAsker{Issue: before.Key, Status: "todo"}
			if tc.approved {
				payload.ApprovalSeq = r.approve(t, before)
				before = r.row(t, before.Key)
				held.Requester, held.Person = record.RequesterPerson, "smoke"
			}
			now := time.Now().UTC()
			enqueueOutbox(t, pool, records, mustOutboxRow(t, before.Key, payload, now))
			held.ReadingSeq, held.Operation = before.LastSeq, fmt.Sprintf("legion:outbox:%d", newestRowID(t, pool))
			recordOwnWriteIn(t, pool, held)
			requestKey := ""
			if tc.approved {
				requestKey = held.Operation
			}
			earlier := func() {
				r.landed(t, http.MethodPatch, "/api/v2/issues/"+before.Key, requestKey, map[string]any{"status": "todo",
					"expected_sequence": before.LastSeq, "actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(before.Key)}})
			}
			if !tc.during {
				earlier()
			}
			var writes []string
			client := dispatch.New(r.board.base, api.DaemonAPIVersion(), roundtrip.Func(func(request *http.Request) (*http.Response, error) {
				if request.Method != http.MethodPatch {
					return r.signed.RoundTrip(request)
				}
				if len(writes) == 0 && tc.during {
					earlier()
				}
				response, err := r.signed.RoundTrip(request)
				if err != nil {
					return nil, err
				}
				writes = append(writes, fmt.Sprintf("%s under %q: %s", request.URL.Path, request.Header.Get("Idempotency-Key"), response.Status))
				return response, nil
			}))
			runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, now: func() time.Time { return now },
				log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			wantWrites := 0
			if tc.during {
				wantWrites++
			}
			if tc.approved {
				wantWrites++
			}
			if left := outboxRows(t, pool); left != 0 || len(writes) != wantWrites {
				t.Fatalf("the row after one attempt = %d left, and it sent %q; want it finished with %d refused writes", left, writes, wantWrites)
			}
			events := loggedEventsAfter(t, r.client, before.Key, before.LastSeq)
			moves := issueFactsOf(events)
			if len(events) != 1 || len(moves) != 1 || !moves[0].DaemonActor || moves[0].Status != "todo" {
				t.Fatalf("the events of %s = %+v, want the one move that the earlier release landed", before.Key, events)
			}
			seen := &factCollector{}
			applyOwnWriteFact(t, pool, "landed-"+before.Key, events[0].fact, seen)
			if move, ok := seen.facts[0].(intake.DispatchIssue); !ok || move.Requester != held.Requester || move.PersonActor != held.Person {
				t.Fatalf("the move that intake took = %+v, want the asker %q, %q that the earlier release recorded", seen.facts, held.Requester, held.Person)
			}
			if rows := ownWriteRowsIn(t, pool, before.Key); len(rows) != 0 {
				t.Fatalf("the own-write rows of %s after the move's event = %q, want none", before.Key, rows)
			}
		})
	}
}

func TestAPostThatTheEarlierReleaseLandedIsNotPostedAgainAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r := newEarlierRelease(t)
	issue := r.issue(t, "Oil the lock gates", "in_progress")
	now := time.Now().UTC()

	t.Run("a comment", func(t *testing.T) {
		t.Parallel()
		row := record.OutboxRow{ID: 41, Issue: issue.Key, CreatedAt: now}
		payload := record.MessagePost{Body: "The architect waits for the lock gates."}
		postAs(t, r.board, issue.Key, "comments", payload.RawPost(row.ID), messageKey("LEGION", row.ID))
		requests := &requestLog{base: r.signed}
		runner := &outbox{dispatchProject: "LEGION", dispatch: dispatch.New(r.board.base, api.DaemonAPIVersion(), requests), log: quietLogger()}
		if err := runner.message(t.Context(), row, payload); err != nil {
			t.Fatal(err)
		}
		if posts := sentPosts(t, requests); len(posts) != 0 {
			t.Fatalf("the new release posted %q beside the comment that the earlier one landed", posts)
		}
		other := record.OutboxRow{ID: 42, Issue: issue.Key, CreatedAt: now}
		for range 2 {
			if err := runner.message(t.Context(), other, payload); err != nil {
				t.Fatal(err)
			}
		}
		if posts := sentPosts(t, requests); len(posts) != 1 {
			t.Fatalf("a comment that no release had posted went out as %q, want one post", posts)
		}
	})

	const token = claim.Token("legion-legion-legion-1-tester")
	var ask struct {
		ID string `json:"id"`
	}
	dispatchCallAs(t, r.board.base, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{"question": "Which gate opens first?"}, &ask, asSession)
	comment := func(t *testing.T, identity scratchIdentity, body map[string]any) string {
		t.Helper()
		var posted struct {
			ID string `json:"id"`
		}
		dispatchCallAs(t, r.board.base, http.MethodPost, issueCommentsPath(issue.Key), body, &posted, identity)
		return posted.ID
	}
	root := comment(t, asSession, map[string]any{"body": "Tested the lower gate."})
	for _, tc := range []struct {
		name          string
		kind          answerloop.Kind
		on            map[string]any
		answersOf     func(*dispatch.HTTPClient) ([]dispatch.Comment, error)
		question, own string
	}{
		{name: "an answer on an ask", kind: answerloop.KindAskReply, on: map[string]any{"ask_id": ask.ID}, question: "Why the first?", own: "Because it leaks.",
			answersOf: func(client *dispatch.HTTPClient) ([]dispatch.Comment, error) {
				thread, err := client.AskThread(t.Context(), ask.ID)
				return thread.Replies, err
			}},
		{name: "an answer in a comment thread", kind: answerloop.KindThreadReply, on: map[string]any{"reply_to": root}, question: "Why the lower?", own: "Because it is older.",
			answersOf: func(client *dispatch.HTTPClient) ([]dispatch.Comment, error) {
				thread, err := client.Thread(t.Context(), root)
				return thread.Replies, err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			questions := testpg.CloneStore(t, "legion_earlier_release")
			appended := func(text string) store.AnswerQuestion {
				asked := maps.Clone(tc.on)
				asked["body"] = text
				id := comment(t, asPerson, asked)
				payload := maps.Clone(tc.on)
				payload["id"], payload["issue_key"], payload["body"] = id, issue.Key, text
				event, err := json.Marshal(map[string]any{"type": "comment.created", "actor": map[string]string{"kind": "user", "id": "smoke"},
					"issue_key": issue.Key, "project": "LEGION", "payload": payload})
				if err != nil {
					t.Fatal(err)
				}
				topic := "notifications.agent." + scratchSession
				handoff, err := json.Marshal(intake.Handoff{OriginalTopic: topic, TargetSession: scratchSession, RoleToken: string(token), Project: "LEGION",
					Envelope: intake.HandoffEnvelope{EventID: "dispatch-" + id, Source: "dispatch", SourceEventID: id, Topic: topic,
						DedupeKey: "dispatch-" + id, PayloadSummary: issue.Key, Payload: string(event), TraceID: "t"}})
				if err != nil {
					t.Fatal(err)
				}
				question, _, err := questions.ReceiveQuestion(t.Context(), store.AnswerQuestion{ID: answerloop.QuestionID("LEGION", "dispatch:"+id, string(token)),
					Project: "LEGION", Identity: "dispatch:" + id, Session: scratchSession, Token: token, Issue: issue.Key, Role: claim.RoleTester,
					Kind: string(tc.kind), Handoff: handoff, ReceivedAt: now, LastSeenAt: now, UpdatedAt: now})
				if err != nil {
					t.Fatal(err)
				}
				question.State, question.ReplyText = store.QuestionAppended, tc.own
				if err := questions.UpdateQuestion(t.Context(), question, store.QuestionReceived); err != nil {
					t.Fatal(err)
				}
				return question
			}
			landed, lost := appended(tc.question), appended(tc.question+" And the second?")
			body := maps.Clone(tc.on)
			body["body"], body["actor"] = tc.own+"\n\n"+intake.AnswerMarker+landed.ID+" -->", map[string]string{"kind": "session", "id": scratchSession}
			dispatchCallAs(t, r.board.base, http.MethodPost, issueCommentsPath(issue.Key), body, nil, asSession)

			client := dispatch.New(r.board.base, api.DaemonAPIVersion(), dispatch.BearerTransport(r.board.token, nil))
			loop, err := answerloop.New(answerloop.Config{Project: "LEGION", Store: questions, Dispatch: client, Now: time.Now, Log: quietLogger(),
				Answers: config.Answers{Bounds: config.AnswerBounds{Concurrent: 1}}})
			if err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(t.Context())
			stopped := make(chan struct{})
			go func() { defer close(stopped); loop.Run(ctx) }()
			testwait.Eventually(t, "the new release to settle both answers", func() bool {
				open, err := questions.OpenQuestions(t.Context(), "LEGION")
				return err == nil && len(open) == 0
			})
			stop()
			<-stopped
			replies, err := tc.answersOf(client)
			if err != nil {
				t.Fatal(err)
			}
			for _, question := range []store.AnswerQuestion{landed, lost} {
				if held := slices.DeleteFunc(slices.Clone(replies), func(reply dispatch.Comment) bool { return !strings.Contains(reply.Body, question.ID) }); len(held) != 1 {
					t.Fatalf("the thread holds %d answers to %s, want one: %+v", len(held), question.ID, replies)
				}
			}
		})
	}
}
