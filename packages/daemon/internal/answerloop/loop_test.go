package answerloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// The same question handed off twice, and again after a restart, is one question, answered once,
// and the second and third hand-offs are counted on it.
func TestAQuestionHandedOffTwiceAndAcrossARestartIsAnsweredOnce(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
	r.receive(messageHandoff("ses_tester", "m-1", 2, "Why plum?"))
	r.drain()
	r.restart()
	r.receive(messageHandoff("ses_tester", "m-1", 3, "Why plum?"))
	r.drain()
	q := r.only()
	if q.State != store.QuestionPosted || q.Deliveries != 3 || r.answerCount() != 1 {
		t.Fatalf("question = %s with %d deliveries after %d answers; want posted once from three hand-offs", q.State, q.Deliveries, r.answerCount())
	}
	if posts := r.dispatch.posts(); len(posts) != 1 {
		t.Fatalf("Dispatch posts = %s; want one", describe(posts))
	}
}

// One envelope to a role, handed off again after a newer conversation of that role is recorded,
// is one question: its identity is the envelope's dedupe key with the role's token (QuestionID),
// stable across retries and restarts, whichever conversation of the role answers it. The sender
// gets one answer, the model is called once, and the store holds one question.
func TestOneRoleEnvelopeHandedOffAgainAfterANewerSessionIsAnsweredOnce(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_old", testerToken, 0)
	roleTopic := "notifications.role." + string(testerToken)
	h := envoyHandoff(roleTopic, "ses_old", "evt-1", "publish.k1", "Which fruit did you test?")
	r.receive(h)
	r.drain()
	// The role ran again and stopped again; its newer conversation is recorded.
	r.conversation("ses_new", testerToken, 10)
	// JetStream delivers the same envelope again after the daemon comes back.
	r.restart()
	r.receive(h)
	r.drain()
	if sends := r.listener.posts(); len(sends) != 1 {
		t.Fatalf("the sender got %d answers to one envelope; want one\n%s", len(sends), describe(sends))
	}
	if r.answerCount() != 1 {
		t.Fatalf("the model was called %d times for one envelope; want once", r.answerCount())
	}
	if all := r.questions(); len(all) != 1 {
		t.Fatalf("questions = %d for one envelope; want one", len(all))
	}
}

// Receive answers dropped for each hand-off it logs and lets go with nothing recorded, which a
// replay of a given-up hand-off closes as no fact (intake's replayHandoff): one for a session the
// daemon's history does not hold, one that asks nothing and carries no decision, and the loop's
// own answer to an asker the listener refuses to keep it for, since it knows no such session. A
// question it records, and a person's decision it passes on that asks nothing besides, are kept,
// and answer not dropped.
func TestReceiveAnswersDroppedForAHandoffItRecordsNothingOf(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.conversation("ses_asker", testerToken, 1)
	r.unknown = map[string]bool{"ses_asker": true}
	for _, tc := range []struct {
		name    string
		handoff intake.Handoff
		dropped bool
	}{
		{"a hand-off for a session the history does not hold", messageHandoff("ses_stranger", "m-1", 1, "Who are you?"), true},
		{"an edit, which asks nothing", dispatchHandoff("ses_tester", bare("comment.edited", person, new("LEGION-9"),
			map[string]any{"id": "c-6", "issue_key": "LEGION-9", "body": "edited"})), true},
		{"the loop's own answer to an asker the listener knows nothing of", answerHandoff("ses_asker", "ses_tester", "evt-9", "agent.ses_asker.k9",
			"Plum.\n\n"+intake.AnswerMarker+"k9 -->"), true},
		{"a question", messageHandoff("ses_tester", "m-2", 1, "Why plum?"), false},
		{"a decision that asks nothing besides", dispatchHandoff("ses_tester", answeredEvent(35, person, askID, "question", []string{"B"}, nil)), false},
	} {
		raw, err := json.Marshal(tc.handoff)
		if err != nil {
			t.Fatal(err)
		}
		if dropped, err := r.loop.Receive(r.ctx, tc.handoff, raw); err != nil || dropped != tc.dropped {
			t.Errorf("Receive of %s = dropped %t, %v; want dropped %t", tc.name, dropped, err, tc.dropped)
		}
	}
	if q := r.only(); q.Identity != "dispatch:m-2" || len(r.rec.decisions) != 1 {
		t.Fatalf("question %+v, decisions %+v; want the question and the decision kept", q, r.rec.decisions)
	}
}

// A message to a session answers from that session's conversation, an older one a newer session
// of the role replaced included; a message to the role answers from the role's newest.
func TestASessionAnswersFromItsOwnConversationAndARoleFromItsNewest(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_old", testerToken, 0)
	r.conversation("ses_new", testerToken, 10)
	r.receive(envoyHandoff("notifications.agent.ses_old", "ses_old", "evt-1", "agent.ses_old.k1", "What did you test first?"))
	r.receive(envoyHandoff("notifications.role."+string(testerToken), "ses_new", "evt-2", "publish.k2", "What did you test last?"))
	bySession := map[string]string{}
	for _, q := range r.questions() {
		bySession[q.Identity] = q.Session
	}
	if bySession["agent.ses_old.k1"] != "ses_old" || bySession["publish.k2"] != "ses_new" {
		t.Fatalf("conversations chosen = %v; want ses_old for its own session, ses_new for the role", bySession)
	}
}

// Two questions to one conversation are answered one after the other, in the order they were
// received, each on the agent's own session in its files store's session directory, and each is
// posted once.
func TestTwoQuestionsToOneConversationAreAnsweredInOrder(t *testing.T) {
	r := newRig(t)
	path := r.conversation("ses_tester", testerToken, 0)
	r.receive(messageHandoff("ses_tester", "m-1", 1, "First?"))
	r.receive(messageHandoff("ses_tester", "m-2", 1, "Second?"))
	r.drain()
	if r.answerCount() != 2 {
		t.Fatalf("answers = %d; want 2", r.answerCount())
	}
	for i, want := range []string{"First?", "Second?"} {
		req := r.requests[i]
		if req.Question.Text != want || req.Agent.Session != "ses_tester" || req.Store != (answer.Store{SessionDir: r.dir}) {
			t.Fatalf("answer %d asked %q of %s in %+v; want %q of ses_tester in the directory of %s", i, req.Question.Text, req.Agent.Session, req.Store, want, path)
		}
	}
	for _, q := range r.questions() {
		if q.State != store.QuestionPosted {
			t.Fatalf("question %s = %s; want posted", q.Identity, q.State)
		}
	}
	if posts := r.dispatch.posts(); len(posts) != 2 {
		t.Fatalf("Dispatch posts = %s; want one per question", describe(posts))
	}
}

// The questions to one conversation never overlap, and no more conversations are answered at once
// than bounds.concurrent. Bound+1 conversations each hold a question, the first a second one too,
// and every answer is held until the test lets them all go. The test waits for the loop to hold
// bound answers in flight and to leave a conversation waiting for a free worker, which it does
// before any held answer can end: a loop that runs more than the bound starts an answer over it,
// and one that runs fewer never reaches the bound, so either fails rather than passes.
func TestNoMoreConversationsAreAnsweredAtOnceThanTheBound(t *testing.T) {
	for _, bound := range []int{1, 2} {
		answersAtTheBound(t, bound)
	}
}

// answersAtTheBound is that test at one bound.
func answersAtTheBound(t *testing.T, bound int) {
	r := newRig(t)
	questions := 0
	for _, session := range []string{"ses_a", "ses_b", "ses_c"}[:bound+1] {
		r.conversation(session, testerToken, 0)
		r.receive(messageHandoff(session, "m-"+session, 1, "Q?"))
		questions++
	}
	r.receive(messageHandoff("ses_a", "m-a2", 1, "Q2?"))
	questions++
	r.cfg.Answers.Bounds.Concurrent = bound
	r.restart()
	var mu sync.Mutex
	inFlight, left := 0, ""
	bySession := map[string]bool{}
	release := make(chan struct{})
	r.loop.leftForSlot = func(session string) {
		mu.Lock()
		left = session
		mu.Unlock()
	}
	r.answer = func(req answer.Request) (answer.Reply, error) {
		session := req.Agent.Session
		mu.Lock()
		if bySession[session] {
			t.Errorf("two answers of %s at once", session)
		}
		bySession[session] = true
		inFlight++
		if inFlight > bound {
			t.Errorf("bound %d: %d answers in flight at once", bound, inFlight)
		}
		mu.Unlock()
		<-release
		mu.Lock()
		inFlight--
		bySession[session] = false
		mu.Unlock()
		return answered(req, "A."), nil
	}
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() { r.loop.Run(ctx); close(done) }()
	defer func() { cancel(); testwait.Receive(t, "the loop's Run to end", done) }()
	// Past the bound has failed already, at the answer's start; the wait ends there too.
	atTheBound := testwait.Holds(testwait.Bounded(t, 5*time.Second, time.Second), testwait.Poll, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return inFlight > bound || inFlight == bound && left != ""
	})
	mu.Lock()
	seen, waiting := inFlight, "no conversation left waiting for a slot"
	if left != "" {
		waiting = left + " left waiting for a slot"
	}
	mu.Unlock()
	close(release)
	if !atTheBound {
		t.Fatalf("bound %d: %d answers in flight and %s; want %d in flight and a conversation left waiting", bound, seen, waiting, bound)
	}
	testwait.Eventually(t, "every question answered", func() bool { return r.answerCount() == questions })
}

// Two conversations answered at once each reach the store on a hold mark of their own. The store's
// pool refuses a second connection to a caller whose mark says it holds one
// (poolguard.ErrNestedAcquire), so workers sharing the mark of Run's context would refuse each
// other. Run's context is marked as the daemon marks it (pg.Worker), and each stand-in answer
// reaches the store, on the context the loop gives it, inside a transaction of its own while the
// other answer reads the
// store: once both answers run, ses_a's holds its transaction until ses_b's has read, and then
// ses_b's holds its own until ses_a's has read. Every transaction and read succeeds, and both
// questions are posted.
func TestAnswersAtOnceEachReachTheStoreOnAHoldMarkOfTheirOwn(t *testing.T) {
	r := newRig(t)
	first, second := "ses_a", "ses_b"
	for _, session := range []string{first, second} {
		r.conversation(session, testerToken, 0)
		r.receive(messageHandoff(session, "m-"+session, 1, "Q?"))
	}
	// Each session's steps, each closed once: entered as its answer starts, holding once its
	// transaction is open or has failed to open, read once its read of the store has returned.
	type steps struct{ entered, holding, read chan struct{} }
	step := map[string]steps{}
	for _, session := range []string{first, second} {
		step[session] = steps{entered: make(chan struct{}), holding: make(chan struct{}), read: make(chan struct{})}
	}
	hold := func(ctx context.Context, own, other steps, reader string) error {
		opened := false
		err := store.Transact(ctx, r.st.Pool(), func(context.Context, pgx.Tx) error {
			opened = true
			close(own.holding)
			<-other.read
			return nil
		})
		if !opened {
			close(own.holding)
		}
		if err != nil {
			return fmt.Errorf("hold a transaction while %s reads the store: %w", reader, err)
		}
		return nil
	}
	read := func(ctx context.Context, own, other steps, holder, question string) error {
		<-other.holding
		defer close(own.read)
		if _, _, err := r.st.Question(ctx, question); err != nil {
			return fmt.Errorf("read the store while %s holds a transaction: %w", holder, err)
		}
		return nil
	}
	ended := make(chan error, 2)
	r.cfg.Answers.Bounds.Concurrent = 2
	r.cfg.Answer = func(ctx context.Context, req answer.Request) (answer.Reply, error) {
		session, other := req.Agent.Session, first
		if session == first {
			other = second
		}
		own, others := step[session], step[other]
		close(own.entered)
		<-others.entered
		var held, readErr error
		if session == first {
			held = hold(ctx, own, others, other)
			readErr = read(ctx, own, others, other, req.Question.ID)
		} else {
			readErr = read(ctx, own, others, other, req.Question.ID)
			held = hold(ctx, own, others, other)
		}
		err := errors.Join(held, readErr)
		if err != nil {
			err = fmt.Errorf("%s: %w", session, err)
		}
		ended <- err
		return answered(req, "A."), nil
	}
	r.restart()
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() { r.loop.Run(pg.Worker(ctx, pg.ClassSupervise)); close(done) }()
	defer func() { cancel(); testwait.Receive(t, "the loop's Run to end", done) }()
	for range 2 {
		if err := testwait.Receive(t, "an answer's transaction and read of the store", ended); err != nil {
			t.Errorf("%v; want each answer's store calls on a hold mark of its own, none refused", err)
		}
	}
	if t.Failed() {
		return
	}
	testwait.Eventually(t, "both questions posted", func() bool {
		all := r.questions()
		posted := 0
		for _, q := range all {
			if q.State == store.QuestionPosted {
				posted++
			}
		}
		return len(all) == 2 && posted == 2
	})
	if posts := r.dispatch.posts(); len(posts) != 2 {
		t.Fatalf("Dispatch posts = %s; want one per question", describe(posts))
	}
}

// Each kind of question is answered where it was asked, in the agent's name: a message and a
// conversation-page message through their delivery attempt, a mention through its own, an ask
// reply on the ask's thread with the question's marker, a reply in a comment thread in that
// thread, in reply to it, with the question's marker, an Envoy message back to its sender in
// reply to its envelope, carrying no `handoff` field, so an answer to a sender that is stopped
// too is handed to its daemon rather than refused; the loop's own marker, which the body ends
// with, is what keeps that hand-off from being answered.
func TestEachAnswerIsPostedWhereItWasAskedAsTheAgent(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	pageMessage := dispatchHandoff("ses_tester", frame("message.created", person, nil,
		map[string]any{"id": "m-page", "issue_key": nil, "body": "Hi?", "target": "session:ses_tester"}, map[string]any{"attempt": 3, "mode": "btw"}))
	mention := dispatchHandoff("ses_tester", frame("comment.created", person, new("LEGION-9"),
		map[string]any{"id": "c-1", "issue_key": "LEGION-9", "body": "@tester why?"},
		map[string]any{"attempt": 2, "mode": "btw", "comment_id": "c-1", "target": "role:" + string(testerToken)}))
	askReply := dispatchHandoff("ses_tester", bare("comment.created", person, new("LEGION-9"),
		map[string]any{"id": "c-2", "issue_key": "LEGION-9", "body": "Why A?", "ask_id": askID}))
	for _, h := range []intake.Handoff{messageHandoff("ses_tester", "m-1", 1, "Why?"), pageMessage, mention, askReply,
		threadReplyHandoff("ses_tester", "c-3", "Why B?"), envoyHandoff("notifications.agent.ses_tester", "ses_tester", "evt-9", "agent.ses_tester.k9", "Which?")} {
		r.receive(h)
	}
	r.drain()
	ids := map[string]string{}
	for _, q := range r.questions() {
		if q.State != store.QuestionPosted {
			t.Errorf("question %s is %s; want posted", q.Identity, q.State)
		}
		ids[q.Identity] = q.ID
	}
	marker := func(identity string) string { return "\n\n" + intake.AnswerMarker + ids[identity] + " -->" }
	agent := map[string]any{"kind": "session", "id": "ses_tester"}
	want := []request{
		{"POST", "/api/v1/messages/m-1/reply", map[string]any{"actor": agent, "attempt": float64(1), "body": "Plum, from Why?" + marker("dispatch:m-1")}},
		{"POST", "/api/v1/messages/m-page/reply", map[string]any{"actor": agent, "attempt": float64(3), "body": "Plum, from Hi?" + marker("dispatch:m-page")}},
		{"POST", "/api/v1/comments/c-1/reply", map[string]any{"actor": agent, "attempt": float64(2), "target": "role:" + string(testerToken),
			"body": "Plum, from @tester why?" + marker("dispatch:c-1")}},
		{"POST", "/api/v1/issues/LEGION-9/comments", map[string]any{"actor": agent, "ask_id": askID, "body": "Plum, from Why A?" + marker("dispatch:c-2")}},
		{"POST", "/api/v1/issues/LEGION-9/comments", map[string]any{"actor": agent, "reply_to": "c-3", "body": "Plum, from Why B?" + marker("dispatch:c-3")}},
	}
	if got := r.dispatch.posts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Dispatch posts:\n%s\nwant:\n%s", describe(got), describe(want))
	}
	sends := r.listener.posts()
	wantSend := request{"POST", "/v1/messages/send", map[string]any{"target_session": "ses_asker", "source": "agent", "source_session": "ses_tester",
		"message": "Plum, from Which?" + marker("agent.ses_tester.k9"), "in_reply_to": "evt-9", "idempotency_key": ids["agent.ses_tester.k9"]}}
	if len(sends) != 1 || !reflect.DeepEqual(sends[0], wantSend) {
		t.Fatalf("listener posts = %s; want %s", describe(sends), describe([]request{wantSend}))
	}
	if len(r.rec.decisions) != 1 || r.rec.decisions[0].ID != "dispatch:c-2" {
		t.Fatalf("decisions = %+v; want the person's reply on the agent's ask", r.rec.decisions)
	}
	for _, req := range r.requests {
		if req.MayAskNothing != (req.Question.Text == "Why A?" || req.Question.Text == "Why B?" || req.Question.Text == "Which?") {
			t.Errorf("question %q may ask nothing = %t", req.Question.Text, req.MayAskNothing)
		}
		if !strings.Contains(req.ChangeNote, "pull request #7 is merged") {
			t.Errorf("change note = %q; want the pull request's state", req.ChangeNote)
		}
	}
}

// directFrame is the comment.created frame release 1 of Dispatch sends for a post that names no
// issue and no document, delivered through delivery: its event's id and sequence are eventID, 0
// for a carried post, which has no stored event, so Dispatch builds its header from the comment
// row.
func directFrame(eventID int64, actor intake.DispatchActor, payload, delivery map[string]any) string {
	encoded, _ := json.Marshal(map[string]any{
		"event": map[string]any{"id": eventID, "seq": eventID, "type": "comment.created", "actor": actor, "issue_key": nil,
			"artifact_id": nil, "project": "", "notify": false, "payload": payload},
		"delivery": delivery,
	})
	return string(encoded)
}

// directPost is a person's post id with body in the direct conversation of owner, at its delivery
// attempt, handed off for session, as release 1 of Dispatch frames it (directFrame): its payload
// names owner in direct_session_id, beside extra, and its one mention and its one attempt have the
// target session:<owner>. session is owner, or the session that took owner's place, to which the
// listener gave owner's copy. An owner of "" is a carried post to the tester's role that no session
// owns yet: its payload names no session, issue or document, its mention and its attempt have the
// target role:<the tester's token>, and it is handed off on that role's topic. It answers the
// hand-off and the path the loop posts the answer at, the post's direct-reply route.
func directPost(session, owner, id string, eventID int64, attempt int, body string, extra map[string]any) (intake.Handoff, string) {
	target, mentioned := "session:"+owner, any(owner)
	if owner == "" {
		target, mentioned = "role:"+string(testerToken), nil
	}
	payload := map[string]any{"id": id, "issue_key": nil, "artifact_id": nil, "artifact_name": "", "direct_session_id": mentioned,
		"broadcast_id": nil, "author": person, "body": body, "body_truncated": false, "reply_to": nil, "answers": nil, "ask_id": nil,
		"thread_root_id": id, "mentions": []any{map[string]any{"target": target, "delivery": "btw", "session_id": mentioned}},
		"deliveries": []any{map[string]any{"comment_id": id, "target": target, "attempt": attempt, "delivery": "btw", "session_id": mentioned,
			"envelope_id": nil, "state": "queued", "error": nil, "resolve_error": nil, "reply_id": nil, "created_at": "2026-10-26T12:00:00Z"}}}
	for member, value := range extra {
		payload[member] = value
	}
	h := dispatchHandoff(session, directFrame(eventID, person, payload,
		map[string]any{"attempt": attempt, "mode": "btw", "comment_id": id, "target": target}))
	if owner == "" {
		h.OriginalTopic = notify.RoleTopicPrefix + string(testerToken)
		h.Envelope.Topic = h.OriginalTopic
	}
	return h, "/api/v2/comments/" + id + "/direct-replies"
}

// A stopped agent's answer to a post of its direct conversation is stored as the reply of the
// post's delivery attempt at Dispatch's direct-reply route (POST
// /api/v2/comments/{id}/direct-replies), once, as the agent's session, with the delivery's attempt
// and target and no other member: a person's direct post, a broadcast copy, an Ask Rewrite side
// question, a carried direct post, and a carried post to the agent's role that no session owns
// yet, whose payload names no session, issue or document. The two carried frames both have event
// id 0 and sequence 0, and each is a question of its own. The rig's Dispatch serves that route as
// release 1 does (201 with the reply it stored, 200 with that first reply on a repeat) beside the
// comment and message reply routes, and answers the router's 404 to every other path. A mention
// on a document comment, which names its document and no issue or session, is answered at the
// comment reply route, and a message at the message reply route. A Define side question's frame,
// which lists no delivery attempt, is answered nowhere and records no question. A person's direct
// post handed off again at the same attempt, under a new envelope id, is no new question: Dispatch
// gets one post at that attempt and the model runs once for it. The same post at attempt 2, which a
// Retry delivers with the same stored event, is a question of its own, answered as the reply of
// attempt 2. Nothing is passed on.
func TestADirectPostABroadcastCopyAndASideQuestionAreAnsweredAtTheDirectReplyRoute(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	directRoute := regexp.MustCompile(`^/api/v2/comments/([^/]+)/direct-replies$`)
	replyRoute := regexp.MustCompile(`^/api/v1/(comments|messages)/[^/]+/reply$`)
	var mu sync.Mutex
	// stored is the body of each reply the direct-reply route stored, by its post and attempt.
	stored := map[string]string{}
	r.dispatch = newStandIn(t, func(w http.ResponseWriter, req request) {
		w.Header().Set("Content-Type", "application/json")
		direct := directRoute.FindStringSubmatch(req.Path)
		switch {
		case req.Method == http.MethodPost && direct != nil:
			key := fmt.Sprintf("%s attempt %v", direct[1], req.Body["attempt"])
			mu.Lock()
			first, repeat := stored[key]
			if !repeat {
				first = fmt.Sprint(req.Body["body"])
				stored[key] = first
			}
			mu.Unlock()
			status := http.StatusCreated
			if repeat {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "reply-" + direct[1], "body": first, "duplicate": repeat})
		case req.Method == http.MethodPost && replyRoute.MatchString(req.Path):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"reply"}`))
		default:
			code := "NOT_FOUND"
			if strings.HasPrefix(req.Path, "/api/v2/") {
				code = "NO_ROUTE"
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": "no route for " + req.Method + " " + req.Path})
		}
	})
	r.cfg.Dispatch = dispatch.New(r.dispatch.URL, dispatchtest.Contract, dispatch.BearerTransport("dispatch-token", nil))
	r.restart()
	personal, personalRoute := directPost("ses_tester", "ses_tester", "d-1", 501, 1, "Why plum?", nil)
	copied, copiedRoute := directPost("ses_tester", "ses_tester", "d-2", 502, 2, "Which fruit did you test?", map[string]any{"broadcast_id": "b-1"})
	side, sideRoute := directPost("ses_tester", "ses_tester", "d-3", 503, 1, "Rewrite the ask: which run failed?",
		map[string]any{"reply_to": "d-0", "thread_root_id": "d-0"})
	carried, carriedRoute := directPost("ses_tester", "ses_tester", "d-4", 0, 1, "Still plum?", nil)
	toRole, toRoleRoute := directPost("ses_tester", "", "d-5", 0, 1, "Who tests the plums?", nil)
	docMention := dispatchHandoff("ses_tester", frame("comment.created", person, nil,
		map[string]any{"id": "c-doc", "issue_key": nil, "artifact_id": "doc-1", "body": "@tester why this section?", "ask_id": nil,
			"deliveries": []any{map[string]any{"comment_id": "c-doc", "target": "role:" + string(testerToken), "attempt": 1, "delivery": "btw"}}},
		map[string]any{"attempt": 1, "mode": "btw", "comment_id": "c-doc", "target": "role:" + string(testerToken)}))
	reviewer := intake.DispatchActor{Kind: "system", ID: "dispatch-reviewer"}
	define := dispatchHandoff("ses_tester", directFrame(0, reviewer, map[string]any{"id": "def-1", "issue_key": nil, "artifact_id": nil,
		"artifact_name": "", "direct_session_id": "ses_tester", "broadcast_id": nil, "author": reviewer, "body": "What does tested mean here?",
		"ask_id": nil, "mentions": []any{map[string]any{"target": "session:ses_tester", "delivery": "btw", "session_id": "ses_tester"}},
		"deliveries": []any{}}, map[string]any{"attempt": 1, "mode": "btw", "comment_id": "def-1", "target": "session:ses_tester"}))
	for _, h := range []intake.Handoff{personal, copied, side, carried, toRole, docMention, messageHandoff("ses_tester", "m-1", 1, "Why?"), define} {
		r.receive(h)
	}
	r.drain()
	again := personal
	again.Envelope.EventID, again.Envelope.DedupeKey, again.Envelope.SourceEventID = "dispatch-2", "dispatch-2", "2"
	retried, _ := directPost("ses_tester", "ses_tester", "d-1", 501, 2, "Why plum?", nil)
	retried.Envelope.EventID, retried.Envelope.DedupeKey, retried.Envelope.SourceEventID = "dispatch-3", "dispatch-3", "3"
	r.receive(again)
	r.receive(retried)
	r.drain()
	questions := r.questions()
	agent := map[string]any{"kind": "session", "id": "ses_tester"}
	for _, row := range []struct {
		name, route, target string
		attempt             int
	}{
		{"a person's direct post", personalRoute, "session:ses_tester", 1},
		{"a person's direct post at its Retry's attempt 2", personalRoute, "session:ses_tester", 2},
		{"a broadcast copy", copiedRoute, "session:ses_tester", 2},
		{"an Ask Rewrite side question", sideRoute, "session:ses_tester", 1},
		{"a carried direct post", carriedRoute, "session:ses_tester", 1},
		{"a carried post to the agent's role", toRoleRoute, "role:" + string(testerToken), 1},
	} {
		var at []request
		for _, post := range r.dispatch.posts() {
			if post.Path == row.route && post.Body["attempt"] == float64(row.attempt) {
				at = append(at, post)
			}
		}
		if len(at) != 1 {
			t.Errorf("%s: posts = %s; want its answer posted once at %s at attempt %d", row.name, describe(r.dispatch.posts()), row.route, row.attempt)
			continue
		}
		body := at[0].Body
		text, _ := body["body"].(string)
		marked := strings.LastIndex(text, intake.AnswerMarker)
		if len(body) != 4 || !reflect.DeepEqual(body["actor"], agent) || body["target"] != row.target || marked < 0 {
			t.Errorf("%s: the direct reply is %v; want only the actor %v, the attempt, the target %s and the marked body", row.name, body, agent, row.target)
			continue
		}
		q, ok := questions[strings.TrimSuffix(text[marked+len(intake.AnswerMarker):], " -->")]
		mu.Lock()
		kept := stored[fmt.Sprintf("%s attempt %v", directRoute.FindStringSubmatch(row.route)[1], float64(row.attempt))]
		mu.Unlock()
		if !ok || q.State != store.QuestionPosted || kept != text {
			t.Errorf("%s: its question = %+v (found %t), the reply stored for its attempt %q; want the question posted and its answer stored", row.name, q, ok, kept)
		}
	}
	if comment, direct := postsTo(r, "/api/v1/comments/c-doc/reply"), postsTo(r, "/api/v2/comments/c-doc/direct-replies"); comment != 1 || direct != 0 {
		t.Errorf("the document mention's answer went %d times to the comment reply route and %d times to the direct-reply route; want once to the comment reply route", comment, direct)
	}
	if posts := postsTo(r, "/api/v1/messages/m-1/reply"); posts != 1 {
		t.Errorf("the message's answer went %d times to the message reply route; want once", posts)
	}
	r.dispatch.mu.Lock()
	requests := len(r.dispatch.requests)
	r.dispatch.mu.Unlock()
	switch {
	case requests != 8:
		t.Errorf("Dispatch took %d requests: %s; want the eight answers alone, none to the repeated hand-off or the Define side question", requests, describe(r.dispatch.posts()))
	case len(questions) != 8 || r.answerCount() != 8:
		t.Errorf("%d questions, %d answers; want one of each but the repeated hand-off and the Define side question", len(questions), r.answerCount())
	case len(r.rec.passed) != 0 || len(r.rec.wakes) != 0:
		t.Errorf("passed on %+v, wakes %+v; want nothing passed on", r.rec.passed, r.rec.wakes)
	}
	for _, q := range questions {
		if q.State != store.QuestionPosted {
			t.Errorf("question %s is %s; want posted", q.Identity, q.State)
		}
	}
}

// An ask's thread is read before the loop posts there: a reply of the agent's carrying the
// question's marker, one a post the daemon stopped after left, is not posted again.
func TestAnAskThreadHoldingTheAnswerIsNotPostedAgain(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.receive(dispatchHandoff("ses_tester", bare("comment.created", person, new("LEGION-9"),
		map[string]any{"id": "c-2", "issue_key": "LEGION-9", "body": "Why A?", "ask_id": askID})))
	q := r.only()
	q.State, q.ReplyText, q.UpdatedAt = store.QuestionAppended, "Because B.", testNow
	if err := r.st.UpdateQuestion(r.ctx, q, store.QuestionReceived); err != nil {
		t.Fatal(err)
	}
	r.ask["replies"] = []any{map[string]any{"id": "c-3", "author": map[string]any{"kind": "session", "id": "ses_tester"},
		"body": "Because B.\n\n" + intake.AnswerMarker + q.ID + " -->"}}
	r.restart()
	r.drain()
	if posts := r.dispatch.posts(); len(posts) != 0 {
		t.Fatalf("Dispatch posts = %s; want none, the thread holds the answer", describe(posts))
	}
	if got := r.only(); got.State != store.QuestionPosted || r.answerCount() != 0 {
		t.Fatalf("question = %s after %d answers; want posted, never answered again", got.State, r.answerCount())
	}
}

// A comment thread is read before the loop posts a reply there: a reply of the agent's carrying
// the question's marker, one a post the daemon stopped after left, is not posted again.
func TestACommentThreadHoldingTheAnswerIsNotPostedAgain(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.receive(threadReplyHandoff("ses_tester", "c-3", "Why B?"))
	q := r.only()
	q.State, q.ReplyText, q.UpdatedAt = store.QuestionAppended, "Because B.", testNow
	if err := r.st.UpdateQuestion(r.ctx, q, store.QuestionReceived); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.thread["replies"] = append(r.thread["replies"].([]any), map[string]any{"id": "c-4", "author": map[string]any{"kind": "session", "id": "ses_tester"},
		"body": "Because B.\n\n" + intake.AnswerMarker + q.ID + " -->"})
	r.mu.Unlock()
	r.restart()
	r.drain()
	if posts := r.dispatch.posts(); len(posts) != 0 {
		t.Fatalf("Dispatch posts = %s; want none, the thread holds the answer", describe(posts))
	}
	if got := r.only(); got.State != store.QuestionPosted || r.answerCount() != 0 {
		t.Fatalf("question = %s after %d answers; want posted, never answered again", got.State, r.answerCount())
	}
}

// A reply in a comment thread may ask the agent nothing: the model is told it may say so, and a
// reply of kind none posts nothing in the thread (its exchange is in the session, where the
// engine's Oh My Pi wrote it).
func TestAThreadReplyThatAsksNothingPostsNothing(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.answer = func(req answer.Request) (answer.Reply, error) {
		reply := answered(req, "Noted.")
		reply.Kind = answer.None
		return reply, nil
	}
	r.receive(threadReplyHandoff("ses_tester", "c-3", "Thanks, that settles it."))
	r.drain()
	q := r.only()
	switch {
	case q.State != store.QuestionDropped:
		t.Fatalf("question = %s; want dropped", q.State)
	case r.answerCount() != 1 || !r.requests[0].MayAskNothing:
		t.Fatalf("the model was asked %d times, may ask nothing %t; want once, allowed to ask nothing", r.answerCount(), r.answerCount() == 1 && r.requests[0].MayAskNothing)
	case len(r.dispatch.posts()) != 0 || len(r.listener.posts()) != 0:
		t.Fatalf("posts = %s %s; want none", describe(r.dispatch.posts()), describe(r.listener.posts()))
	case len(r.rec.passed) != 0:
		t.Fatalf("passed on = %+v; want nothing", r.rec.passed)
	}
}

// A person's answer to the agent's ask that also asks a question is passed on as a decision with
// the same id at every hand-off (Decisions passes it once by that id), and its question is
// answered once, the model told it may reply the message asks nothing, on the ask's thread in the
// agent's name. An agent's reply on the ask, and the loop's own answer there, are no decision.
func TestAnAnswerThatAlsoAsksIsADecisionAndItsQuestionIsAnswered(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	answer := dispatchHandoff("ses_tester", answeredEvent(34, person, askID, "question", []string{"B"}, new("Use B. Why did you test A?")))
	r.receive(answer)
	r.receive(answer)
	r.drain()
	r.restart()
	r.receive(answer)
	r.drain()
	q := r.only()
	if q.State != store.QuestionPosted || q.Identity != "dispatch:34" || r.answerCount() != 1 {
		t.Fatalf("question %s is %s after %d answers; want dispatch:34 posted after one", q.Identity, q.State, r.answerCount())
	}
	if req := r.requests[0]; !req.MayAskNothing || req.Question.Text != "Selected: B\n\nUse B. Why did you test A?" {
		t.Fatalf("model asked %q, may ask nothing %t; want the answer, allowed to ask nothing", req.Question.Text, req.MayAskNothing)
	}
	agent := map[string]any{"kind": "session", "id": "ses_tester"}
	want := []request{{"POST", "/api/v1/issues/LEGION-9/comments", map[string]any{"actor": agent, "ask_id": askID,
		"body": "Plum, from Selected: B\n\nUse B. Why did you test A?\n\n" + intake.AnswerMarker + q.ID + " -->"}}}
	if got := r.dispatch.posts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Dispatch posts:\n%s\nwant:\n%s", describe(got), describe(want))
	}
	if len(r.rec.decisions) != 3 {
		t.Fatalf("decisions = %+v; want the answer at each of its three hand-offs", r.rec.decisions)
	}
	for _, d := range r.rec.decisions {
		if d.ID != "dispatch:34" || d.Asker != "user:person@example.com" || d.Ref != "dispatch://LEGION-9/ask/"+askID || d.Conversation.Session != "ses_tester" {
			t.Fatalf("decision = %+v; want dispatch:34 by the person on the agent's ask", d)
		}
	}
	r.receive(dispatchHandoff("ses_tester", bare("comment.created", intake.DispatchActor{Kind: "session", ID: "ses_tester"}, new("LEGION-9"),
		map[string]any{"id": "c-own", "issue_key": "LEGION-9", "body": "Plum.\n\n" + intake.AnswerMarker + q.ID + " -->", "ask_id": askID, "ask_waiting_on": "human"})))
	r.receive(dispatchHandoff("ses_tester", bare("comment.created", intake.DispatchActor{Kind: "session", ID: "ses_asker"}, new("LEGION-9"),
		map[string]any{"id": "c-agent", "issue_key": "LEGION-9", "body": "B is green.", "ask_id": askID, "ask_waiting_on": "agent"})))
	if len(r.rec.decisions) != 3 {
		t.Fatalf("decisions = %+v; want no more for the loop's own answer and another agent's reply", r.rec.decisions)
	}
}

// A claim started while the answer runs takes the conversation: the daemon ends the answer before
// it starts the agent (answer.Engine.End), so the engine returns it ended, nothing is posted or
// passed on, and the question goes to the running agent on its role topic, with the gh calls the
// loop already made and their results. A claim that started after the loop read it stopped and
// before the answer could start is refused by the gate (Gate.Write): no answer runs, and the
// question is forwarded the same way.
func TestAStartDuringTheAnswerForwardsTheQuestionAndPostsNothing(t *testing.T) {
	assertForwarded := func(t *testing.T, r *rig, calls int) {
		t.Helper()
		if q := r.only(); q.State != store.QuestionForwarded || !q.ForwardDelivered {
			t.Fatalf("question = %s, delivered %t; want forwarded and delivered", q.State, q.ForwardDelivered)
		}
		if posts := r.dispatch.posts(); len(posts) != 0 || len(r.rec.passed) != 0 {
			t.Fatalf("Dispatch posts = %s, passed on %+v; want none", describe(posts), r.rec.passed)
		}
		publishes := r.listener.posts()
		if len(publishes) != 1 || publishes[0].Path != "/v1/messages/publish" || publishes[0].Body["topic"] != "notifications.role."+string(testerToken) ||
			publishes[0].Body["dedupe_key"] != "legion-answer:"+r.only().ID || publishes[0].Body["handoff"] != false {
			t.Fatalf("listener posts = %s; want one publish to the tester's role topic", describe(publishes))
		}
		var payload forwardPayload
		if err := json.Unmarshal([]byte(publishes[0].Body["payload"].(string)), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Question != "Please comment." || len(payload.Calls) != calls {
			t.Fatalf("forward payload = %+v; want the question and its %d gh call(s)", payload, calls)
		}
		if calls > 0 && (payload.Calls[0].Result == nil || !strings.Contains(*payload.Calls[0].Result, "issuecomment-1") || !strings.Contains(payload.Text, "do not repeat a write")) {
			t.Fatalf("forward payload = %+v; want the gh call with its result", payload)
		}
	}
	t.Run("during the answer", func(t *testing.T) {
		r := newRig(t)
		r.conversation("ses_tester", testerToken, 0)
		r.answer = func(req answer.Request) (answer.Reply, error) {
			exit := 0
			if err := r.st.StartAnswerToolCall(r.ctx, store.AnswerToolCall{Question: req.Question.ID, Seq: 1, Tool: store.ToolGH, Args: []string{"pr", "comment", "7", "--body", "Done."},
				App: "review", Owner: "o", StartedAt: testNow}); err != nil {
				t.Error(err)
			}
			if err := r.st.FinishAnswerToolCall(r.ctx, req.Question.ID, 1, "https://github.com/o/r/pull/7#issuecomment-1", &exit, testNow); err != nil {
				t.Error(err)
			}
			r.gate.set(r.gate.started, "ses_tester", true)
			return answer.Reply{Kind: answer.NotAnswered, Fault: answer.Ended, Detail: "the daemon ended the answer (Engine.End)", Calls: 1, CostUSD: 0.1}, nil
		}
		r.receive(messageHandoff("ses_tester", "m-1", 1, "Please comment."))
		r.drain()
		assertForwarded(t, r, 1)
		if r.answerCount() != 1 {
			t.Fatalf("answers = %d; want the one the start ended", r.answerCount())
		}
	})
	t.Run("before the answer starts", func(t *testing.T) {
		r := newRig(t)
		r.conversation("ses_tester", testerToken, 0)
		// The claim starts as the loop prepares the answer, after it read the claim stopped.
		r.cfg.Issues = issuesFunc(func(string) IssueFacts {
			r.gate.set(r.gate.started, "ses_tester", true)
			return IssueFacts{Recorded: true, DispatchStatus: "done", Phase: "done", Repository: ghrepo.MustParse("acme/widgets")}
		})
		r.restart()
		r.receive(messageHandoff("ses_tester", "m-1", 1, "Please comment."))
		r.drain()
		assertForwarded(t, r, 0)
		if r.answerCount() != 0 {
			t.Fatalf("answers = %d; want none past the gate", r.answerCount())
		}
	})
}

// An answer that posts nothing and is still the question's to answer leaves the question for a
// later pass (keep): one the daemon ended (answer.Ended) and one whose Oh My Pi stopped because
// another process writes the session (answer.Lease). Nothing is recorded, posted or passed to the
// controller, and the pass ends there; the next pass answers it again, asked as one asked again
// (answer.Request.Again), and posts that answer.
func TestAnEndedOrLeasedAnswerPostsNothingAndKeepsTheQuestion(t *testing.T) {
	for _, fault := range []answer.Fault{answer.Ended, answer.Lease} {
		t.Run(string(fault), func(t *testing.T) {
			r := newRig(t)
			r.conversation("ses_tester", testerToken, 0)
			r.answer = func(req answer.Request) (answer.Reply, error) {
				if r.answerCount() == 1 {
					return answer.Reply{Kind: answer.NotAnswered, Fault: fault, Detail: "ended"}, nil
				}
				return answered(req, "Plum, from "+req.Question.Text), nil
			}
			r.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
			r.scheduleOnce()
			q := r.only()
			switch {
			case q.State != store.QuestionGenerating || q.ReplyText != "" || q.PassReason != "":
				t.Fatalf("question = %+v after the %s answer; want it generating with nothing recorded", q, fault)
			case len(r.dispatch.posts()) != 0 || len(r.listener.posts()) != 0 || len(r.rec.passed) != 0:
				t.Fatalf("Dispatch posts %s, listener posts %s, passed on %+v; want none", describe(r.dispatch.posts()), describe(r.listener.posts()), r.rec.passed)
			case r.answerCount() != 1:
				t.Fatalf("answers = %d in the pass; want the pass to end at the kept question", r.answerCount())
			}
			r.drain()
			if q := r.only(); q.State != store.QuestionPosted || r.answerCount() != 2 || !r.requests[1].Again {
				t.Fatalf("question = %s after %d answers, the second asked again %t; want it answered again and posted",
					q.State, r.answerCount(), r.answerCount() == 2 && r.requests[1].Again)
			}
			if posts := r.dispatch.posts(); len(posts) != 1 || !strings.HasPrefix(posts[0].Body["body"].(string), "Plum, from Why plum?") {
				t.Fatalf("Dispatch posts = %s; want the second answer", describe(posts))
			}
		})
	}
}

// A question the daemon stopped while generating is answered again on restart, the model handed the
// gh calls the first run made: a finished one with its result, a comment call of unknown outcome
// with what GitHub shows of it (recorded as its result), and a read of unknown outcome as unknown.
// The engine is asked it as a question asked again (answer.Request.Again), so it reads first what
// the session holds of it.
func TestARestartAnswersAGeneratingQuestionAgainWithItsRecordedCalls(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Comment on the PR."))
	q := r.only()
	q.State, q.UpdatedAt = store.QuestionGenerating, testNow
	if err := r.st.UpdateQuestion(r.ctx, q, store.QuestionReceived); err != nil {
		t.Fatal(err)
	}
	exit := 0
	for seq, args := range map[int][]string{1: {"pr", "view", "7"}, 2: {"pr", "comment", "7", "--body", "Done."}, 3: {"api", "repos/o/r"}} {
		if err := r.st.StartAnswerToolCall(r.ctx, store.AnswerToolCall{Question: q.ID, Seq: seq, Tool: store.ToolGH, Args: args, App: "review", Owner: "o", StartedAt: testNow}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.st.FinishAnswerToolCall(r.ctx, q.ID, 1, "open", &exit, testNow); err != nil {
		t.Fatal(err)
	}
	r.tool.found[2] = ghtool.Found{Exists: true, URL: "https://github.com/o/r/pull/7#issuecomment-5", ID: 5}
	r.tool.err[3] = ghtool.ErrNotAWrite
	r.restart()
	r.drain()
	if r.answerCount() != 1 || !r.requests[0].Again {
		t.Fatalf("answers = %d; want the question answered again once, as one asked again", r.answerCount())
	}
	earlier := r.requests[0].Earlier
	if len(earlier) != 3 || *earlier[0].Result != "open" || earlier[1].Result == nil || !strings.Contains(*earlier[1].Result, "issuecomment-5") || earlier[2].Result != nil {
		t.Fatalf("earlier calls = %+v; want the finished read, the comment found on GitHub, the read of unknown outcome", earlier)
	}
	if call, _, _ := r.st.AnswerToolCall(r.ctx, q.ID, 2); call.Result == nil || !strings.Contains(*call.Result, "issuecomment-5") {
		t.Fatalf("call 2 = %+v; want what the lookup found recorded as its result", call)
	}
	if got := r.only(); got.State != store.QuestionPosted {
		t.Fatalf("question = %s; want posted", got.State)
	}
}

// The gh tool an answer opens runs as the agent with the head its recorded round read: the
// commit the asking conversation's role's phases row records (IssueFacts.HandoffCommits), which a
// review the tool submits names in its footer (ghtool.Agent.Head), and never another role's.
func TestTheGhToolRunsAsTheAgentWithItsRolesRecordedHead(t *testing.T) {
	const tested, reviewed = "8848896da05779c592221b1199ee55ddb11cc3f3", "4c1d0b9a7e52f38610d4c2b7a9e5f0318d6b2c47"
	r := newRig(t)
	opened := r.openedTools()
	r.cfg.Issues = issuesFunc(func(string) IssueFacts {
		return IssueFacts{Recorded: true, DispatchStatus: "in_progress", Phase: "reviewing", Repository: ghrepo.MustParse("acme/widgets"),
			HandoffCommits: map[claim.Role]string{claim.RoleTester: tested, claim.RoleReviewer: reviewed}}
	})
	r.restart()
	r.conversation("ses_tester", testerToken, 0)
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Which head did you test?"))
	r.drain()
	if opened := opened(); len(opened) != 1 || opened[0].Role != claim.RoleTester || opened[0].Session != "ses_tester" || opened[0].Head != tested {
		t.Fatalf("the gh tool was opened as %+v; want the tester ses_tester once, with the head its phases row records, %s", opened, tested)
	}
}

// The answer and the gh tool it opens name the issue's repository and its pull request as the
// daemon's record holds them (IssueFacts), the number 0 where the record holds no pull request:
// what the tool's description and its refusals name (ghtool.Usage), from one read of the record.
func TestTheAnswerAndItsGhToolNameTheRecordsRepositoryAndPullRequest(t *testing.T) {
	repository := ghrepo.MustParse("acme/widgets")
	for _, c := range []struct {
		name string
		pr   *PullRequestFacts
		want int
	}{
		{"with a pull request", &PullRequestFacts{Number: 7, State: "open", Head: "abc123"}, 7},
		{"with none", nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			opened := r.openedTools()
			r.cfg.Issues = issuesFunc(func(string) IssueFacts {
				return IssueFacts{Recorded: true, DispatchStatus: "in_progress", Phase: "testing", Repository: repository, PullRequest: c.pr}
			})
			r.restart()
			r.conversation("ses_tester", testerToken, 0)
			r.receive(messageHandoff("ses_tester", "m-1", 1, "Which pull request did you test?"))
			r.drain()
			if opened := opened(); len(opened) != 1 || opened[0].Repository != repository || opened[0].PullRequest != c.want {
				t.Fatalf("the gh tool was opened as %+v; want it once, on %s with pull request %d", opened, repository, c.want)
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			if len(r.requests) != 1 || r.requests[0].Agent.GHUsage.Repository != repository || r.requests[0].Agent.GHUsage.PullRequest != c.want {
				t.Fatalf("the answers asked %+v; want one, its agent on %s with pull request %d", r.requests, repository, c.want)
			}
		})
	}
}

// A question whose reply was decided before the daemon stopped is posted on restart, as decided,
// and never answered again.
func TestARestartPostsAnAppendedAnswerWithoutAnsweringAgain(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
	q := r.only()
	q.State, q.ReplyText, q.ReplyKind, q.UpdatedAt = store.QuestionAppended, "Because it ripened.", "answered", testNow
	if err := r.st.UpdateQuestion(r.ctx, q, store.QuestionReceived); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.drain()
	posts := r.dispatch.posts()
	if r.answerCount() != 0 || len(posts) != 1 || !strings.HasPrefix(posts[0].Body["body"].(string), "Because it ripened.") {
		t.Fatalf("after %d answers, posts = %s; want the appended answer posted, nothing answered", r.answerCount(), describe(posts))
	}
	if got := r.only(); got.State != store.QuestionPosted {
		t.Fatalf("question = %s; want posted", got.State)
	}
}

// The engine's Oh My Pi writes the exchange into the agent's session as it answers, and generate
// records the reply before it marks the question appended. A kill or a store error between the
// two leaves the question `generating` with its reply recorded, and the next pass posts that reply
// rather than asking the engine again: one model run, one post and one answer's spend for one
// question.
func TestAFailedAppendedMarkDoesNotAnswerTheQuestionTwice(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.cfg.Store = &failMark{Store: r.cfg.Store, state: store.QuestionAppended}
	r.restart()
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
	r.drain()
	r.drain()
	if r.answerCount() != 1 {
		t.Errorf("the model was called %d times; want once", r.answerCount())
	}
	if posts := r.dispatch.posts(); len(posts) != 1 {
		t.Errorf("Dispatch posts = %d; want one", len(posts))
	}
	if spent, err := r.st.AnswerSpend(r.ctx, project, testNow); err != nil || spent != 0.25 {
		t.Errorf("the day's spend = %v, %v; want one answer's 0.25", spent, err)
	}
}

// A question to a running agent goes to it alone. While no session holds its role the forward is
// held and offered again; once the role is held it is delivered, and the write that marks it
// delivered records one notice on the worker lane, naming the holder the listener answered. A
// forward whose claim stops first goes back to the loop, which answers it, and records no notice.
func TestAForwardIsHeldUntilTheRoleIsHeldAndReturnsWhenTheClaimStops(t *testing.T) {
	r := newRig(t)
	var lane struct {
		sync.Mutex
		events []workerevent.Event
	}
	r.st.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
		lane.Lock()
		defer lane.Unlock()
		lane.events = append(lane.events, event)
		return nil
	})
	notices := func() []workerevent.Event {
		lane.Lock()
		defer lane.Unlock()
		return append([]workerevent.Event(nil), lane.events...)
	}
	r.conversation("ses_tester", testerToken, 0)
	r.gate.set(r.gate.running, "ses_tester", true)
	r.held = true
	r.holder = "ses_tester"
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
	r.drain()
	if q := r.only(); q.State != store.QuestionForwarded || q.ForwardDelivered || r.answerCount() != 0 {
		t.Fatalf("question = %s, delivered %t; want a held forward, nothing answered", q.State, q.ForwardDelivered)
	}
	if got := notices(); len(got) != 0 {
		t.Fatalf("worker lane = %+v while the forward is held; want no notice for a message the listener did not take", got)
	}
	r.held = false
	r.drain()
	q := r.only()
	if !q.ForwardDelivered || len(r.dispatch.posts()) != 0 {
		t.Fatalf("question = %s, delivered %t; want delivered to the agent alone", q.State, q.ForwardDelivered)
	}
	publishes := r.listener.posts()
	delivered := publishes[len(publishes)-1]
	want := workerevent.Event{Kind: workerevent.Notice, Issue: q.Issue, Role: string(claim.RoleTester), Session: "ses_tester",
		Notice: "agent-question", Reason: "question forwarded", TextSHA256: workerevent.TextDigest(forwardedText(t, delivered))}
	if got := notices(); len(got) != 1 || got[0] != want {
		t.Fatalf("worker lane = %+v; want the one notice %+v of the delivered forward", got, want)
	}

	r.held = true
	r.receive(messageHandoff("ses_tester", "m-2", 1, "And pear?"))
	r.drain()
	r.gate.set(r.gate.running, "ses_tester", false)
	r.drain()
	for _, q := range r.questions() {
		if q.Identity == "dispatch:m-2" && q.State != store.QuestionPosted {
			t.Fatalf("the held forward of a claim that stopped is %s; want answered by the loop and posted", q.State)
		}
	}
	if got := notices(); len(got) != 1 {
		t.Fatalf("worker lane = %+v; want only the first forward's notice, none for the one the loop answered", got)
	}
}

// forwardedText is the text a forward's publish gives the agent: the payload's text field, which
// holds the question and the tool calls already run for it.
func forwardedText(t *testing.T, publish request) string {
	t.Helper()
	encoded, ok := publish.Body["payload"].(string)
	if !ok {
		t.Fatalf("the forward's publish %v carries no payload document", publish.Body)
	}
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(encoded), &payload); err != nil || payload.Text == "" {
		t.Fatalf("the forward's payload %s holds no text: %v", encoded, err)
	}
	return payload.Text
}

// Two questions forwarded to one agent, from one asker on one issue, that differ only in what they
// ask have one summary, and their notices name one role, holder, kind and reason; each notice's
// digest is of the text the agent was given (the forward's payload text), so the two digests
// differ and a reader tells the two forwards apart.
func TestTwoForwardedQuestionsThatDifferOnlyInWhatTheyAskHaveDifferentDigests(t *testing.T) {
	r := newRig(t)
	var lane struct {
		sync.Mutex
		events []workerevent.Event
	}
	r.st.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
		lane.Lock()
		defer lane.Unlock()
		lane.events = append(lane.events, event)
		return nil
	})
	r.conversation("ses_tester", testerToken, 0)
	r.gate.set(r.gate.running, "ses_tester", true)
	r.holder = "ses_tester"
	for _, m := range []struct{ id, text string }{{"m-1", "Why plum?"}, {"m-2", "Why pear?"}} {
		r.receive(messageHandoff("ses_tester", m.id, 1, m.text))
		r.drain()
	}
	var forwards []request
	for _, post := range r.listener.posts() {
		if post.Path == "/v1/messages/publish" {
			forwards = append(forwards, post)
		}
	}
	if len(forwards) != 2 || forwards[0].Body["message"] != forwards[1].Body["message"] {
		t.Fatalf("UNKNOWN: the forwards %v are not two publishes of one summary, so the digests could differ by the summary", forwards)
	}
	lane.Lock()
	got := append([]workerevent.Event(nil), lane.events...)
	lane.Unlock()
	if len(got) != 2 {
		t.Fatalf("worker lane = %+v; want one notice of each delivered forward", got)
	}
	if got[0].TextSHA256 == got[1].TextSHA256 {
		t.Fatalf("the notices of two different questions carry one digest %s; want each the digest of its own question", got[0].TextSHA256)
	}
	for i, notice := range got {
		if want := workerevent.TextDigest(forwardedText(t, forwards[i])); notice.TextSHA256 != want {
			t.Fatalf("notice %d digest = %s, want %s, the digest of the text the agent was given", i, notice.TextSHA256, want)
		}
	}
}

// Over the day's limit no answer is generated: the daemon replies in the agent's name that it is
// over its limit, and the question is passed on.
func TestOverTheDailyLimitTheDaemonRepliesAndPassesTheQuestionOn(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	if err := r.st.AddAnswerSpend(r.ctx, project, testNow, 50); err != nil {
		t.Fatal(err)
	}
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
	r.drain()
	posts := r.dispatch.posts()
	if r.answerCount() != 0 || len(posts) != 1 || !strings.HasPrefix(posts[0].Body["body"].(string),
		"I am over the project's daily limit of $50 for answers. I passed your question to the Legion controller.") {
		t.Fatalf("after %d answers, posts = %s; want the daemon's over-limit reply", r.answerCount(), describe(posts))
	}
	q := r.only()
	if q.State != store.QuestionPassedOn || len(r.rec.passed) != 1 || r.rec.passed[0] != (passed{q.ID, "over_limit", "user:person@example.com", "dispatch://LEGION-9/message/m-1"}) {
		t.Fatalf("question = %s, passed on %+v; want passed on over_limit with the asker and where", q.State, r.rec.passed)
	}
}

// unreachableURL is a session database URL no server listens at: a connect to it fails at once.
const unreachableURL = "postgres://legion@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"

// cloudSQLDatabase is the database a cloudsql-iam conversation store names
// (Answers.ConversationStore.Database), whose instance no test reaches: the loop reads only that
// the store names one.
var cloudSQLDatabase = ompsessions.Database{
	Instance: "example-project:us-central1:example-instance", Name: "legion_sessions", User: "legion-daemon@example-project.iam",
}

// sessionTable is a session database of the test's own whose session table holds a row at each of
// rows' paths, last written at its time (ompsessions.Import): dsn is its URL, and dsnFile a file
// holding that URL, as the providers Secret's key holds the session database's.
func sessionTable(t *testing.T, prefix string, rows map[string]time.Time) (dsn, dsnFile string) {
	t.Helper()
	dsn, dsnFile = testdb.DSNFile(t, prefix)
	conn, err := ompsessions.ConnectURL(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := ompsessions.CreateTables(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	for path, at := range rows {
		if _, err := ompsessions.Import(context.Background(), conn, path, []byte("{}\n"), at); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	return dsn, dsnFile
}

// postgresRig is a rig whose loop runs on postgres's conversation store: dsnFile and no database,
// and so no URL of the loop's own (New), each lookup of a session's row connecting with what
// dsnFile holds then (sessionStore).
func postgresRig(t *testing.T, dsnFile string) *rig {
	t.Helper()
	r := newRig(t)
	r.cfg.Answers.ConversationStore.DSNFile = dsnFile
	r.restart()
	return r
}

// rowConversation records session's Oh My Pi conversation for the tester's token at location, a
// session table row's path, as the daemon's history records a conversation a database store keeps.
func (r *rig) rowConversation(session, location string) {
	r.t.Helper()
	if _, err := r.st.RegisterConversation(r.ctx, store.AgentConversation{
		Session: session, Project: project, Issue: "LEGION-9", Role: claim.RoleTester, Token: testerToken,
		Harness: runtime.BackendOmp, Location: location, StartedAt: testNow, RecordedAt: testNow,
	}); err != nil {
		r.t.Fatal(err)
	}
}

// Under a database store (answers.conversation_store.dsn_file) the engine is handed the newest row
// the session table holds under the conversation's session id, as the role launcher resumes a
// session named by its id alone (ompsessions.FindByID): a Store naming that row's path beside the
// DSN file (answer.Store.SessionFile), and not the older row the conversation's location records,
// and the answer is posted. A conversation whose session the table holds no row of is no longer
// kept: the engine is never asked, and its question goes to the controller as no_conversation with
// the daemon's reply naming it posted in the agent's name. A session table that cannot be asked
// ends the pass with the engine never asked and nothing posted or passed on, and the question stays
// received for the next sweep. Each runs on postgres's store, a DSN file and no database, whose
// lookup connects with what the DSN file holds (sessionStore).
func TestUnderADatabaseStoreTheEngineResumesTheSessionsNewestRow(t *testing.T) {
	const kept, gone = "01a1f5de-4835-7667-b005-e99e3e17edd3", "01a1f5de-4835-7667-b005-e99e3e17edd4"
	const sessions = "/home/legion/.omp/profiles/legion/agent/sessions"
	older := sessions + "/--legion-workspaces-cybermonklabs-legion-legion-9--/2026-10-26T00-00-00-000Z_" + kept + ".jsonl"
	newest := sessions + "/--state-workspaces-cybermonklabs-legion-legion-9--/2026-10-26T01-00-00-000Z_" + kept + ".jsonl"
	_, dsnFile := sessionTable(t, "legion_answerloop_sessions_test", map[string]time.Time{older: testNow, newest: testNow.Add(time.Hour)})

	t.Run("a session the table holds rows of", func(t *testing.T) {
		r := postgresRig(t, dsnFile)
		r.rowConversation(kept, older)
		r.receive(messageHandoff(kept, "m-1", 1, "Why plum?"))
		r.drain()
		if r.answerCount() != 1 {
			t.Fatalf("the engine was asked %d times; want once", r.answerCount())
		}
		if got, want := r.requests[0].Store, (answer.Store{DSNFile: dsnFile, SessionFile: newest}); got != want {
			t.Fatalf("the engine was handed the store %+v; want %+v, the session's newest row", got, want)
		}
		if q := r.only(); q.State != store.QuestionPosted {
			t.Fatalf("question = %s; want posted", q.State)
		}
	})

	t.Run("a session the table holds no row of", func(t *testing.T) {
		r := postgresRig(t, dsnFile)
		r.rowConversation(gone, sessions+"/--legion-workspaces-cybermonklabs-legion-legion-9--/2026-10-26T00-00-00-000Z_"+gone+".jsonl")
		r.receive(messageHandoff(gone, "m-1", 1, "Why plum?"))
		r.drain()
		if r.answerCount() != 0 {
			t.Fatalf("the engine was asked %d times; want never", r.answerCount())
		}
		q := r.only()
		if want := (passed{q.ID, string(ReasonNoConversation), "user:person@example.com", "dispatch://LEGION-9/message/m-1"}); q.State != store.QuestionPassedOn ||
			len(r.rec.passed) != 1 || r.rec.passed[0] != want {
			t.Fatalf("question = %s, passed on %+v; want it passed to the controller once as %+v", q.State, r.rec.passed, want)
		}
		const reply = "My conversation is no longer kept, so I cannot answer from it. I passed your question to the Legion controller."
		if posts := r.dispatch.posts(); len(posts) != 1 || !strings.HasPrefix(posts[0].Body["body"].(string), reply) {
			t.Fatalf("Dispatch posts = %s; want the daemon's reply that the conversation is no longer kept", describe(posts))
		}
	})

	t.Run("a session table that cannot be asked", func(t *testing.T) {
		unreachable := filepath.Join(t.TempDir(), "session-database-url")
		if err := os.WriteFile(unreachable, []byte(unreachableURL+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := postgresRig(t, unreachable)
		r.rowConversation(kept, older)
		r.receive(messageHandoff(kept, "m-1", 1, "Why plum?"))
		r.drain()
		if r.answerCount() != 0 {
			t.Fatalf("the engine was asked %d times; want never", r.answerCount())
		}
		if q := r.only(); q.State != store.QuestionReceived || len(r.rec.passed) != 0 {
			t.Fatalf("question = %s, passed on %+v; want it received still and passed to nobody", q.State, r.rec.passed)
		}
		if posts := r.dispatch.posts(); len(posts) != 0 {
			t.Fatalf("Dispatch posts = %s; want none", describe(posts))
		}
	})
}

// Under cloudsql-iam, a conversation store that names its database
// (Answers.ConversationStore.Database), the question runner's session lookup connects with the pgx
// URL its configuration gives (SessionTableURL), not with the DSN file's text, which names the
// session proxy's socket only in Bun's spelling (ompsessions.Endpoint.AgentURL), where pgx reads
// TCP to localhost: with a DSN file holding that spelling for a socket that does not exist and the
// lookup URL naming the test database, the lookup finds the agent's row and the engine is handed
// the DSN file unchanged (answer.Store.DSNFile) beside that row's path.
func TestUnderCloudSQLIAMTheSessionLookupOpensSessionTableURLAndHandsTheEngineTheDSNFileUnchanged(t *testing.T) {
	const session = "01a1f5de-4835-7667-b005-e99e3e17edd5"
	row := "/home/legion/.omp/profiles/legion/agent/sessions/--state-workspaces-cybermonklabs-legion-legion-9--/2026-10-26T01-00-00-000Z_" + session + ".jsonl"
	dsn, _ := sessionTable(t, "legion_answerloop_lookup_test", map[string]time.Time{row: testNow})
	// The DSN file as the daemon writes it under cloudsql-iam, for a proxy socket that was never
	// bound: a lookup that reads it reaches no database.
	bunSpelled := filepath.Join(t.TempDir(), ompsessions.DSNFileName)
	agentURL := ompsessions.Endpoint{SocketDir: t.TempDir(), Database: "sessions", User: "legion@example.iam"}.AgentURL()
	if err := os.WriteFile(bunSpelled, []byte(agentURL), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	var logs bytes.Buffer
	r.cfg.Log = slog.New(slog.NewTextHandler(&logs, nil))
	r.cfg.Answers.ConversationStore.DSNFile = bunSpelled
	r.cfg.Answers.ConversationStore.Database = cloudSQLDatabase
	r.cfg.SessionTableURL = dsn
	r.restart()
	r.rowConversation(session, row)
	r.receive(messageHandoff(session, "m-1", 1, "Why plum?"))
	r.drain()
	if r.answerCount() != 1 {
		t.Fatalf("the engine was asked %d times; want once, its session's row found at SessionTableURL; the loop logged: %s", r.answerCount(), logs.String())
	}
	if got, want := r.requests[0].Store, (answer.Store{DSNFile: bunSpelled, SessionFile: row}); got != want {
		t.Fatalf("the engine was handed the store %+v; want %+v, the DSN file unchanged beside the session's row", got, want)
	}
	if q := r.only(); q.State != store.QuestionPosted {
		t.Fatalf("question = %s; want posted", q.State)
	}
}

// Under postgres, a conversation store that names a DSN file and no database, the loop keeps no URL
// of its own: each lookup of a session's row connects with what the DSN file holds then
// (ompsessions.Connect), since that file is a projection something else may replace. A loop built
// while the file names a server that is not there cannot ask the session table, and the question
// stays received; once the file holds the test database's URL in its place, the next lookup finds
// the agent's row there, and the engine is handed the DSN file unchanged beside that row's path. A
// loop that read the file once, at New, would still ask the server that is not there.
func TestUnderPostgresEachSessionLookupReadsTheDSNFileAfresh(t *testing.T) {
	const session = "01a1f5de-4835-7667-b005-e99e3e17edd6"
	row := "/home/legion/.omp/profiles/legion/agent/sessions/--state-workspaces-cybermonklabs-legion-legion-9--/2026-10-26T01-00-00-000Z_" + session + ".jsonl"
	dsn, _ := sessionTable(t, "legion_answerloop_reread_test", map[string]time.Time{row: testNow})
	dsnFile := filepath.Join(t.TempDir(), ompsessions.DSNFileName)
	if err := os.WriteFile(dsnFile, []byte(unreachableURL+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := postgresRig(t, dsnFile)
	var logs bytes.Buffer
	r.cfg.Log = slog.New(slog.NewTextHandler(&logs, nil))
	r.restart()
	r.rowConversation(session, row)
	r.receive(messageHandoff(session, "m-1", 1, "Why plum?"))
	r.drain()
	if q := r.only(); r.answerCount() != 0 || q.State != store.QuestionReceived || len(r.rec.passed) != 0 {
		t.Fatalf("while the DSN file names no server: the engine was asked %d times, question = %s, passed on %+v; want never asked, received still and passed to nobody",
			r.answerCount(), q.State, r.rec.passed)
	}

	if err := os.WriteFile(dsnFile, []byte(dsn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.drain()
	if r.answerCount() != 1 {
		t.Fatalf("after the DSN file was replaced, the engine was asked %d times; want once, its session's row found at the URL the file holds now; the loop logged: %s",
			r.answerCount(), logs.String())
	}
	if got, want := r.requests[0].Store, (answer.Store{DSNFile: dsnFile, SessionFile: row}); got != want {
		t.Fatalf("the engine was handed the store %+v; want %+v, the DSN file unchanged beside the session's row", got, want)
	}
	if q := r.only(); q.State != store.QuestionPosted {
		t.Fatalf("question = %s; want posted", q.State)
	}
}

// New takes the settings of each of the three stores and refuses every other combination: the
// files store names no DSN file, no database and no lookup URL; postgres names a DSN file alone,
// whose lookup connects with what that file holds; and cloudsql-iam names a DSN file, its database
// (Answers.ConversationStore.Database) and the loop's own lookup URL (SessionTableURL). A store
// that names its database and no lookup URL is refused, and so are a postgres store that gives
// one and a lookup URL or a database with no DSN file (Answers.ConversationStore.DSNFile), each
// refusal naming the settings and never a value: not the URL, whose password it would carry, nor
// the DSN file's path, nor the database.
func TestNewTakesEachStoresSettingsAndRefusesEveryOtherCombination(t *testing.T) {
	const dsnFile = "/run/legion/answers/OMP_SESSION_SQL_DSN"
	// lookupURL is built at run time, so the source holds no credential-shaped URL for a push's
	// leak check.
	lookupURL := (&url.URL{Scheme: "postgres", User: url.UserPassword("legion", "hunter2"), Host: "127.0.0.1:5432", Path: "/sessions", RawQuery: "sslmode=disable"}).String()
	const dsnFileSetting, databaseSetting, urlSetting = "Answers.ConversationStore.DSNFile", "Answers.ConversationStore.Database", "SessionTableURL"
	for _, tc := range []struct {
		name     string
		dsnFile  string
		database ompsessions.Database
		url      string
		// refusal is the settings New's refusal names; nil is a config New takes.
		refusal []string
	}{
		{name: "the files store: none of the three"},
		{name: "postgres: a DSN file alone", dsnFile: dsnFile},
		{name: "cloudsql-iam: a DSN file, the database and the lookup URL", dsnFile: dsnFile, database: cloudSQLDatabase, url: lookupURL},
		{name: "cloudsql-iam without its lookup URL", dsnFile: dsnFile, database: cloudSQLDatabase, refusal: []string{databaseSetting, urlSetting}},
		{name: "postgres with a lookup URL", dsnFile: dsnFile, url: lookupURL, refusal: []string{urlSetting, databaseSetting}},
		{name: "a database alone", database: cloudSQLDatabase, refusal: []string{databaseSetting, dsnFileSetting}},
		{name: "a lookup URL alone", url: lookupURL, refusal: []string{urlSetting, dsnFileSetting}},
		{name: "a database and a lookup URL with no DSN file", database: cloudSQLDatabase, url: lookupURL, refusal: []string{urlSetting, dsnFileSetting}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{SessionTableURL: tc.url}
			cfg.Answers.ConversationStore.DSNFile = tc.dsnFile
			cfg.Answers.ConversationStore.Database = tc.database
			loop, err := New(cfg)
			if tc.refusal == nil {
				if err != nil || loop == nil {
					t.Fatalf("New = %v, %v; want a loop", loop, err)
				}
				return
			}
			if err == nil || loop != nil {
				t.Fatalf("New = %v, %v; want the config refused and no loop", loop, err)
			}
			for _, setting := range tc.refusal {
				if !strings.Contains(err.Error(), setting) {
					t.Errorf("New refused the config as %q; want the refusal to name %s", err, setting)
				}
			}
			for _, value := range []string{"hunter2", lookupURL, dsnFile, cloudSQLDatabase.Instance, cloudSQLDatabase.Name, cloudSQLDatabase.User} {
				if strings.Contains(err.Error(), value) {
					t.Errorf("New refused the config as %q; want no setting's value in it, and it holds %q", err, value)
				}
			}
		})
	}
}

// An answer the provider metered nothing for is no answer (answer.Unmetered): it is unpriced, so
// it would move the day's spend by nothing however many calls it made and `daily_usd` would bound
// no answer. The daemon replies in the agent's name, the day's spend stands where it stood, and the
// question goes to the controller under that reason, as an unpriced model's question does.
func TestAnAnswerNothingMeteredIsPassedOnAndTheSpendStands(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.answer = func(answer.Request) (answer.Reply, error) {
		return answer.Reply{Kind: answer.NotAnswered, Fault: answer.Unmetered, Calls: 2}, nil
	}
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
	r.drain()
	q := r.only()
	posts := r.dispatch.posts()
	const reply = "My model provider reported no usage for the calls that answered, so my answer cannot be priced " +
		"and I am not answered on it. I passed your question to the Legion controller."
	switch {
	case q.State != store.QuestionPassedOn:
		t.Fatalf("question = %s; want it passed on", q.State)
	case len(posts) != 1 || !strings.HasPrefix(posts[0].Body["body"].(string), reply):
		t.Fatalf("posts = %s; want the daemon's unmetered reply in the agent's name", describe(posts))
	}
	if len(r.rec.passed) != 1 || r.rec.passed[0] != (passed{q.ID, "unmetered", "user:person@example.com", "dispatch://LEGION-9/message/m-1"}) {
		t.Fatalf("passed on = %+v; want the question passed on as unmetered", r.rec.passed)
	}
	if spent, err := r.st.AnswerSpend(r.ctx, project, testNow); err != nil || spent != 0 {
		t.Fatalf("spend = %v, %v; want the day's spend unmoved", spent, err)
	}
}

// What the engine gives decides what is posted and whether the question is passed on: a fault is
// the daemon's reply naming it, and the question goes to the controller under it (a bound passed,
// the provider's error while the project runs, a reply not in form, no reply, Oh My Pi failed, no
// provider or no price for the session's model); the tool list refused posts nothing, neither on
// Dispatch nor through the listener, and the question goes to the controller under it all the
// same; an answer the agent could not give, or a request for work, is its own text, and passed
// on; a message that asks nothing gets no reply.
func TestTheReplyKindDecidesWhatIsPostedAndPassedOn(t *testing.T) {
	fault := func(f answer.Fault) func(answer.Request) answer.Reply {
		return func(answer.Request) answer.Reply {
			return answer.Reply{Kind: answer.NotAnswered, Fault: f, CostUSD: 0.1}
		}
	}
	for _, tc := range []struct {
		name   string
		reply  func(req answer.Request) answer.Reply
		post   string
		reason string
		state  store.QuestionState
	}{
		{name: "past the time bound", reply: fault(answer.AnswerSeconds),
			post: "I could not answer within the 180-second bound. I passed your question to the Legion controller.", reason: "answer_seconds", state: store.QuestionPassedOn},
		{name: "past the model calls bound", reply: fault(answer.ModelCalls),
			post: "I could not answer within the bound of 8 model calls. I passed your question to the Legion controller.", reason: "model_calls", state: store.QuestionPassedOn},
		{name: "cut at the output bound", reply: fault(answer.Length),
			post: "My answer was cut off at the 4000-token output bound. I passed your question to the Legion controller.", reason: "length", state: store.QuestionPassedOn},
		{name: "not in the form", reply: fault(answer.Malformed),
			post: "My reply was not in the form the daemon checks, so it is not posted. I passed your question to the Legion controller.", reason: "malformed", state: store.QuestionPassedOn},
		{name: "no reply", reply: fault(answer.NoReply),
			post: "My model ended its answer with no reply, so nothing of it is posted. I passed your question to the Legion controller.", reason: "no_reply", state: store.QuestionPassedOn},
		{name: "the provider's error", reply: fault(answer.ProviderError),
			post: "My model provider failed to answer. I passed your question to the Legion controller.", reason: "provider_error", state: store.QuestionPassedOn},
		{name: "the tool list refused", reply: fault(answer.ToolList), reason: "tool_list", state: store.QuestionPassedOn},
		{name: "Oh My Pi failed", reply: fault(answer.OmpFailed),
			post: "The Oh My Pi that resumes my conversation failed, so I could not answer. I passed your question to the Legion controller.", reason: "omp_failed", state: store.QuestionPassedOn},
		{name: "no provider", reply: fault(answer.NoProvider),
			post: "No model provider is configured for the model my conversation ran on. I passed your question to the Legion controller.", reason: "no_provider", state: store.QuestionPassedOn},
		{name: "no price", reply: fault(answer.NoPrice),
			post: "No price is configured for the model my conversation ran on, so I am not answered on it. I passed your question to the Legion controller.", reason: "no_price", state: store.QuestionPassedOn},
		{name: "not answered", reply: func(req answer.Request) answer.Reply {
			reply := answered(req, "I would need my working copy.")
			reply.Kind = answer.NotAnswered
			return reply
		}, post: "I would need my working copy.", reason: "not_answered", state: store.QuestionPassedOn},
		{name: "needs work", reply: func(req answer.Request) answer.Reply {
			reply := answered(req, "That needs a run of my phase; nothing starts.")
			reply.Kind = answer.NeedsWork
			return reply
		}, post: "That needs a run of my phase; nothing starts.", reason: "needs_work", state: store.QuestionPassedOn},
		{name: "asks nothing", reply: func(req answer.Request) answer.Reply {
			reply := answered(req, "Noted.")
			reply.Kind = answer.None
			return reply
		}, state: store.QuestionDropped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.conversation("ses_tester", testerToken, 0)
			r.answer = func(req answer.Request) (answer.Reply, error) { return tc.reply(req), nil }
			r.receive(envoyHandoff("notifications.agent.ses_tester", "ses_tester", "evt-1", "agent.ses_tester.k1", "Run the suite?"))
			r.drain()
			q := r.only()
			sends := r.listener.posts()
			switch {
			case q.State != tc.state:
				t.Fatalf("question = %s; want %s", q.State, tc.state)
			case len(r.dispatch.posts()) != 0:
				t.Fatalf("Dispatch posts = %s; want none", describe(r.dispatch.posts()))
			case tc.post == "" && len(sends) != 0:
				t.Fatalf("sends = %s; want none", describe(sends))
			case tc.post != "" && (len(sends) != 1 || !strings.HasPrefix(sends[0].Body["message"].(string), tc.post+"\n\n"+intake.AnswerMarker)):
				t.Fatalf("sends = %s; want %q", describe(sends), tc.post)
			}
			if tc.reason == "" && len(r.rec.passed) != 0 || tc.reason != "" && (len(r.rec.passed) != 1 || r.rec.passed[0].Reason != tc.reason) {
				t.Fatalf("passed on = %+v; want %q", r.rec.passed, tc.reason)
			}
		})
	}
}

// A question the tool list refused whose pass stops after PassOn and before the question is
// marked passed on, the store refusing that write, is passed on by the next pass, after a
// restart, with no model call and nothing posted: the reason the pass recorded before PassOn is
// the question's reply (decided), and PassOn passes a question once by its id.
func TestAToolListPassThatStopsBeforeItsMarkIsPassedOnWithNothingPosted(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.cfg.Store = &failMark{Store: r.cfg.Store, state: store.QuestionPassedOn}
	r.restart()
	r.answer = func(answer.Request) (answer.Reply, error) {
		return answer.Reply{Kind: answer.NotAnswered, Fault: answer.ToolList, Detail: "Oh My Pi offers the model a tool the engine did not"}, nil
	}
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
	r.scheduleOnce()
	if q := r.only(); q.State != store.QuestionGenerating || q.PassReason != "tool_list" || q.ReplyText != "" || len(r.rec.passed) != 1 {
		t.Fatalf("after the stopped pass: question = %s, pass_reason %q, reply %q, passed on %+v; want it generating with the tool_list reason alone recorded, passed on once",
			q.State, q.PassReason, q.ReplyText, r.rec.passed)
	}
	r.restart()
	r.drain()
	q := r.only()
	switch {
	case q.State != store.QuestionPassedOn:
		t.Fatalf("question = %s; want passed on", q.State)
	case r.answerCount() != 1:
		t.Fatalf("the engine was asked %d times; want once", r.answerCount())
	case len(r.dispatch.posts()) != 0 || len(r.listener.posts()) != 0:
		t.Fatalf("Dispatch posts %s, listener posts %s; want none", describe(r.dispatch.posts()), describe(r.listener.posts()))
	}
	for _, p := range r.rec.passed {
		if p != (passed{q.ID, "tool_list", "user:person@example.com", "dispatch://LEGION-9/message/m-1"}) {
			t.Fatalf("passed on = %+v; want the question passed on as tool_list at each pass", r.rec.passed)
		}
	}
}

// A question whose agent's issue the daemon's record names no repository of, here an issue it
// holds no record of (IssueFacts.Recorded false), gets the daemon's reply in the agent's name and
// is passed on as no_repository, with no model call: the answer's gh tool opens on no repository
// (ghtool.Open, which the rig's gh tool refuses as), so an answer would meet that refusal at every
// pass. The question ends there rather than staying generating, so the conversation's next
// question is not left waiting behind it: it gets the same reply while the record names no
// repository, and once the record names one, the question after it is answered.
func TestAQuestionWhoseIssueNamesNoRepositoryIsPassedOnAndTheNextIsAnswered(t *testing.T) {
	r := newRig(t)
	var recorded atomic.Bool
	r.cfg.Issues = issuesFunc(func(string) IssueFacts {
		if !recorded.Load() {
			return IssueFacts{}
		}
		return IssueFacts{Recorded: true, DispatchStatus: "in_progress", Phase: "testing", Repository: ghrepo.MustParse("acme/widgets")}
	})
	r.restart()
	r.conversation("ses_tester", testerToken, 0)
	r.receive(messageHandoff("ses_tester", "m-1", 1, "First?"))
	r.receive(messageHandoff("ses_tester", "m-2", 1, "Second?"))
	r.drain()
	const reply = "The daemon records no repository for my issue, so my gh tool has none to call on and I cannot answer. " +
		"I passed your question to the Legion controller."
	question := func(message string) store.AnswerQuestion {
		return r.questions()[QuestionID(project, "dispatch:"+message, string(testerToken))]
	}
	posts := r.dispatch.posts()
	if r.answerCount() != 0 || len(posts) != 2 || len(r.rec.passed) != 2 {
		t.Fatalf("after %d answers: questions %s and %s, posts %s, passed on %+v; want both passed on with the daemon's reply, nothing answered",
			r.answerCount(), question("m-1").State, question("m-2").State, describe(posts), r.rec.passed)
	}
	for i, message := range []string{"m-1", "m-2"} {
		q := question(message)
		want := passed{q.ID, string(ReasonNoRepository), "user:person@example.com", "dispatch://LEGION-9/message/" + message}
		switch {
		case q.State != store.QuestionPassedOn:
			t.Fatalf("question %s = %s; want passed on", message, q.State)
		case !strings.HasPrefix(posts[i].Body["body"].(string), reply+"\n\n"+intake.AnswerMarker):
			t.Fatalf("post %d = %s; want the daemon's reply naming no repository", i, describe(posts[i:i+1]))
		case r.rec.passed[i] != want:
			t.Fatalf("pass %d = %+v; want %+v", i, r.rec.passed[i], want)
		}
	}
	recorded.Store(true)
	r.receive(messageHandoff("ses_tester", "m-3", 1, "Third?"))
	r.drain()
	if posts := r.dispatch.posts(); question("m-3").State != store.QuestionPosted || r.answerCount() != 1 || len(posts) != 3 ||
		!strings.HasPrefix(posts[2].Body["body"].(string), "Plum, from Third?") {
		t.Fatalf("the question after the record names the repository = %s after %d answers, posts %s; want it answered and posted",
			question("m-3").State, r.answerCount(), describe(posts))
	}
}

// An answer that ran gh and then passed model_calls is the daemon's reply naming each write the
// question's recorded calls ran, by its command, repository and exit, and no read and no refused
// call; and the question is passed on under the fault. The reply is recorded before the question
// is marked appended, so a pass whose mark of the question appended fails finds the reply on its
// next try and posts it, with the engine asked once.
func TestAFaultedAnswerNamesItsWritesAndIsRecordedBeforeItIsPosted(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.cfg.Store = &failMark{Store: r.cfg.Store, state: store.QuestionAppended}
	r.restart()
	r.answer = func(req answer.Request) (answer.Reply, error) {
		zero := 0
		for _, call := range []store.AnswerToolCall{
			{Seq: 1, Args: []string{"pr", "merge", "7", "-R", "acme/widgets", "--squash"}, Owner: "acme", Exit: &zero},
			{Seq: 2, Args: []string{"pr", "view", "7", "-R", "acme/widgets"}, Owner: "acme", Exit: &zero},
			{Seq: 3, Args: []string{"pr", "review", "7", "-R", "acme/widgets", "--approve"}},
		} {
			call.Question, call.Tool, call.App, call.StartedAt = req.Question.ID, store.ToolGH, "implement", testNow
			if err := r.st.StartAnswerToolCall(r.ctx, call); err != nil {
				return answer.Reply{}, err
			}
			if err := r.st.FinishAnswerToolCall(r.ctx, req.Question.ID, call.Seq, "done", call.Exit, testNow); err != nil {
				return answer.Reply{}, err
			}
		}
		return answer.Reply{Kind: answer.NotAnswered, Fault: answer.ModelCalls, Calls: 8, CostUSD: 0.25}, nil
	}
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Merge PR 7?"))
	r.drain()
	r.drain()
	const reply = "I could not answer within the bound of 8 model calls. I had already run these gh writes: `gh pr merge` on acme/widgets (exit 0). " +
		"I passed your question to the Legion controller."
	q := r.only()
	posts := r.dispatch.posts()
	switch {
	case r.answerCount() != 1:
		t.Errorf("the engine was asked %d times; want once", r.answerCount())
	case len(posts) != 1 || !strings.HasPrefix(posts[0].Body["body"].(string), reply+"\n\n"+intake.AnswerMarker):
		t.Errorf("posts = %s; want one reply naming the merge alone: %q", describe(posts), reply)
	case q.State != store.QuestionPassedOn || len(r.rec.passed) != 1 || r.rec.passed[0].Reason != "model_calls":
		t.Errorf("question = %s, passed on %+v; want it passed on once as model_calls", q.State, r.rec.passed)
	}
	if spent, err := r.st.AnswerSpend(r.ctx, project, testNow); err != nil || spent != 0.25 {
		t.Errorf("the day's spend = %v, %v; want the one run's 0.25", spent, err)
	}
}

// A reply Dispatch refuses for good is passed on as post_refused and the question dropped, and
// the question's row holds that reason before the pass marks it passed: `legion state` lists a
// passed question with its row's pass_reason, so a read between the two, or a stop before the
// question is dropped, would list it with none.
func TestARefusedReplyIsPassedOnWithItsReasonWrittenFirst(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	refusing := newStandIn(t, func(w http.ResponseWriter, _ request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"code":"BODY_TOO_LARGE","error":"the reply is over Dispatch's bound"}`))
	})
	r.cfg.Dispatch = dispatch.New(refusing.URL, dispatchtest.Contract, dispatch.BearerTransport("dispatch-token", nil))
	r.restart()
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
	r.drain()
	q := r.only()
	switch {
	case len(refusing.posts()) != 1:
		t.Fatalf("posts = %s; want the one refused reply", describe(refusing.posts()))
	case q.State != store.QuestionDropped || q.PassReason != string(ReasonPostRefused):
		t.Fatalf("question = %s, pass_reason %q; want dropped as post_refused", q.State, q.PassReason)
	case len(r.rec.passed) != 1 || r.rec.passed[0].Reason != string(ReasonPostRefused):
		t.Fatalf("passed on = %+v; want the question passed on once as post_refused", r.rec.passed)
	case r.rec.rowReasons[0] != string(ReasonPostRefused):
		t.Fatalf("the row's pass_reason at the pass = %q; want post_refused written before the pass", r.rec.rowReasons[0])
	}
}

// A reply Dispatch refuses as it refuses no write for good (dispatch.PermanentRefusal, the
// outbox's rule) is kept, appended, for a later pass to post, and nothing is passed on: a 401 of an
// expired token, which an operator restores, a 409 ISSUE_CHANGED, and a 400 with no code, which
// only something in front of Dispatch sends. Once Dispatch takes the post, the question is
// posted. A refusal the rule reads as permanent, a 404 of an issue Dispatch does not know, drops
// the question as post_refused.
func TestAReplyARetryMayPostIsKeptForALaterPass(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		kept   bool
	}{
		{"an expired token", http.StatusUnauthorized, `{"code":"UNAUTHORIZED","error":"the token expired"}`, true},
		{"an issue changed since it was read", http.StatusConflict, `{"code":"ISSUE_CHANGED","error":"the issue changed"}`, true},
		{"a 400 with no code", http.StatusBadRequest, `<html>Bad Request</html>`, true},
		{"an issue Dispatch does not know", http.StatusNotFound, `{"code":"ISSUE_NOT_FOUND","error":"no issue LEGION-9"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.conversation("ses_tester", testerToken, 0)
			var refusing atomic.Bool
			refusing.Store(true)
			stand := newStandIn(t, func(w http.ResponseWriter, _ request) {
				w.Header().Set("Content-Type", "application/json")
				if refusing.Load() {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"reply"}`))
			})
			r.cfg.Dispatch = dispatch.New(stand.URL, dispatchtest.Contract, dispatch.BearerTransport("dispatch-token", nil))
			r.restart()
			r.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
			r.drain()
			q := r.only()
			switch {
			case len(stand.posts()) == 0:
				t.Fatalf("posts = %s; want the reply posted", describe(stand.posts()))
			case !tc.kept && (q.State != store.QuestionDropped || len(r.rec.passed) != 1 || r.rec.passed[0].Reason != string(ReasonPostRefused)):
				t.Fatalf("after Dispatch answered %d: question = %s, passed on %+v; want it dropped and passed on once as post_refused", tc.status, q.State, r.rec.passed)
			case !tc.kept:
				return
			case q.State != store.QuestionAppended || q.PassReason != "" || q.ReplyText == "" || len(r.rec.passed) != 0:
				t.Fatalf("after Dispatch answered %d: question = %s, pass_reason %q, reply %q, passed on %+v; want it appended with its reply for a later pass, nothing passed on",
					tc.status, q.State, q.PassReason, q.ReplyText, r.rec.passed)
			}
			refusing.Store(false)
			r.drain()
			if q := r.only(); q.State != store.QuestionPosted || len(r.rec.passed) != 0 || r.answerCount() != 1 {
				t.Fatalf("once Dispatch takes the post: question = %s, passed on %+v, %d answers; want it posted from the one answer", q.State, r.rec.passed, r.answerCount())
			}
		})
	}
}

// issueMention is a person's comment id on LEGION-9 mentioning the tester, delivered to its stopped
// session, and the path the loop posts its answer at (ReplyToComment).
func issueMention(id string) (intake.Handoff, string) {
	return dispatchHandoff("ses_tester", frame("comment.created", person, new("LEGION-9"),
		map[string]any{"id": id, "issue_key": "LEGION-9", "body": "@tester why " + id + "?"},
		map[string]any{"attempt": 1, "mode": "steer", "comment_id": id, "target": "role:" + string(testerToken)})), "/api/v1/comments/" + id + "/reply"
}

// noRouteAsked is the question, a person's post id in the stopped tester's direct conversation,
// whose answer the no-route tests post to a Dispatch process that serves no route for it, and the
// path the loop posts that answer at, the post's direct-reply route under /api/v2.
func noRouteAsked(id string) (intake.Handoff, string) {
	return directPost("ses_tester", "ses_tester", id, 7, 1, "Why "+id+"?", nil)
}

// jitterEnds are the random factors (Config.Rand) the no-route tests pin, the two ends of its range,
// with the wait each makes of a delay of the schedule: three quarters of it at 0, and five quarters
// at the largest float64 below 1, to float64's precision.
var jitterEnds = []struct {
	name   string
	factor float64
	wait   func(delay time.Duration) time.Duration
}{
	{"the factor at 0", 0, func(delay time.Duration) time.Duration { return delay * 3 / 4 }},
	{"the factor just under 1", math.Nextafter(1, 0), func(delay time.Duration) time.Duration { return delay * 5 / 4 }},
}

// postsTo is how many times the rig's Dispatch was posted to at path.
func postsTo(r *rig, path string) int {
	n := 0
	for _, post := range r.dispatch.posts() {
		if post.Path == path {
			n++
		}
	}
	return n
}

// waited are the waits the loop asked of the rig's clock (Config.Sleep).
func waited(r *rig) []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.waits)
}

// An answer that meets a Dispatch process serving no route for it (dispatch.NoRoute: the router's
// 404, NO_ROUTE under /api/v2) is a wait, not a refusal: while a release of Dispatch rolls out, an
// older build answers too, and the build before release 1 serves no direct-reply route. Met with
// no route once, the answer to a post of the agent's direct conversation is sent again after one
// wait and stored by the process that serves the route: two sends, the question posted and nothing
// passed on. The wait is the first of the schedule, 1 second jittered by a quarter at most, on the
// rig's clock and random source, whose factor is pinned at each end of its range.
func TestAnAnswerThatMeetsNoRouteOnceIsStoredOnce(t *testing.T) {
	for _, end := range jitterEnds {
		t.Run(end.name, func(t *testing.T) {
			r := newRig(t)
			r.conversation("ses_tester", testerToken, 0)
			r.factor = end.factor
			asked, route := noRouteAsked("c-1")
			r.noRoute = map[string]int{route: 1}
			r.receive(asked)
			r.drain()
			q := r.only()
			switch waits := waited(r); {
			case postsTo(r, route) != 2:
				t.Errorf("posts = %s; want the send that met no route and the one stored", describe(r.dispatch.posts()))
			case q.State != store.QuestionPosted || q.PassReason != "" || len(r.rec.passed) != 0:
				t.Errorf("question = %s, pass_reason %q, passed on %+v; want it posted and nothing passed on", q.State, q.PassReason, r.rec.passed)
			case len(waits) != 1 || waits[0] < 750*time.Millisecond || waits[0] > 1250*time.Millisecond || waits[0] != end.wait(time.Second):
				t.Errorf("waits = %v; want one from 0.75 to 1.25 seconds, %v at this factor", waits, end.wait(time.Second))
			}
		})
	}
}

// An answer that meets a Dispatch process serving no route for it at every send is sent four
// times, after waits of 1, 2 and 4 seconds each jittered by a quarter at most (the factor pinned at
// each end of its range), and is then not posted: the question is passed on to the controller as
// post_no_route and ends. So it goes at each route the loop posts an answer at: a post of the
// agent's direct conversation at the direct-reply route, a comment mentioning the agent at the
// comment reply route, a message at the message reply route, and a reply on the agent's ask and a
// reply in its comment thread at the issue's comments. The loop logs each wait with its send and
// its length, and the question it passes on with its sends. For an agent whose claim the daemon
// released, the same answer gives the question to the agent through its wake, and nothing reaches
// the controller. In both claim states the question holds no later question of its conversation:
// a comment mentioning the agent on its issue, asked after it, is answered and stored.
func TestAnAnswerThatMeetsNoRouteThroughTheScheduleIsPassedOn(t *testing.T) {
	schedule := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	direct, directRoute := noRouteAsked("c-1")
	mention, mentionRoute := issueMention("c-1")
	for _, kind := range []struct {
		name, route, text string
		asked             intake.Handoff
	}{
		{"a direct post", directRoute, "Why c-1?", direct},
		{"a comment mentioning the agent", mentionRoute, "@tester why c-1?", mention},
		{"a message", "/api/v1/messages/m-1/reply", "Why m-1?", messageHandoff("ses_tester", "m-1", 1, "Why m-1?")},
		{"a reply on the agent's ask", "/api/v1/issues/LEGION-9/comments", "Why on the ask?", dispatchHandoff("ses_tester",
			bare("comment.created", person, new("LEGION-9"), map[string]any{"id": "c-1", "issue_key": "LEGION-9", "body": "Why on the ask?", "ask_id": askID}))},
		{"a reply in the agent's thread", "/api/v1/issues/LEGION-9/comments", "Why B?", threadReplyHandoff("ses_tester", "c-3", "Why B?")},
	} {
		for _, released := range []bool{false, true} {
			for _, end := range jitterEnds {
				t.Run(fmt.Sprintf("%s, released %t, %s", kind.name, released, end.name), func(t *testing.T) {
					r := newRig(t)
					var logs bytes.Buffer
					r.cfg.Log = slog.New(slog.NewJSONHandler(&logs, nil))
					r.restart()
					r.conversation("ses_tester", testerToken, 0)
					r.gate.set(r.gate.released, "ses_tester", released)
					r.factor = end.factor
					later, laterRoute := issueMention("c-2")
					r.noRoute = map[string]int{kind.route: -1}
					r.receive(kind.asked)
					r.receive(later)
					r.drain()
					if sends, laterSends := postsTo(r, kind.route), postsTo(r, laterRoute); sends != 4 || laterSends != 1 {
						t.Fatalf("posts = %s; want 4 sends of the first answer and the later one stored", describe(r.dispatch.posts()))
					}
					waits := waited(r)
					if len(waits) != len(schedule) {
						t.Fatalf("waits = %v; want one before each of the 3 sends again", waits)
					}
					for i, delay := range schedule {
						if waits[i] < delay*3/4 || waits[i] > delay*5/4 || waits[i] != end.wait(delay) {
							t.Errorf("wait %d = %v; want from %v to %v, %v at this factor", i+1, waits[i], delay*3/4, delay*5/4, end.wait(delay))
						}
					}
					var first, next store.AnswerQuestion
					for _, q := range r.questions() {
						if q.Identity == "dispatch:c-2" {
							next = q
						} else {
							first = q
						}
					}
					if next.State != store.QuestionPosted {
						t.Errorf("the later question = %s; want it answered and stored", next.State)
					}
					if first.PassReason != string(ReasonPostNoRoute) {
						t.Errorf("the first question's pass_reason = %q; want post_no_route", first.PassReason)
					}
					var logged []time.Duration
					passedOn := 0
					for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
						var entry map[string]any
						if err := json.Unmarshal([]byte(line), &entry); err != nil || entry["question"] != first.ID {
							continue
						}
						if wait, ok := entry["wait"].(float64); ok && entry["send"] == float64(len(logged)+1) {
							logged = append(logged, time.Duration(wait))
						}
						if entry["sends"] == float64(len(schedule)+1) && entry["level"] == "WARN" {
							passedOn++
						}
					}
					if !slices.Equal(logged, waits) || passedOn != 1 {
						t.Errorf("logged the waits %v and %d pass-ons of the first question; want the waits %v and one pass-on after 4 sends:\n%s", logged, passedOn, waits, logs.String())
					}
					if released {
						if first.State != store.QuestionWoken || len(r.rec.passed) != 0 || len(r.rec.wakes) != 1 || r.rec.wakes[0].Key != first.ID ||
							!strings.Contains(r.rec.wakes[0].Text, kind.text) {
							t.Errorf("the first question = %s, passed on %+v, wakes %+v; want it given to the agent through one wake and nothing passed on", first.State, r.rec.passed, r.rec.wakes)
						}
						return
					}
					if first.State != store.QuestionDropped || len(r.rec.wakes) != 0 || len(r.rec.passed) != 1 || r.rec.passed[0].ID != first.ID ||
						r.rec.passed[0].Reason != string(ReasonPostNoRoute) {
						t.Errorf("the first question = %s, passed on %+v, wakes %+v; want it ended and passed on to the controller once as post_no_route", first.State, r.rec.passed, r.rec.wakes)
					}
				})
			}
		}
	}
}

// The direct-reply route's refusals are read by its own finality, and each 403 REPLY_FORBIDDEN is
// final. A refusal Dispatch answers the same however often it is asked, 404 COMMENT_NOT_FOUND, 400
// COMMENT_NOT_DIRECT, 403 ACTOR_SESSION_MISMATCH, 403 DELEGATION_ONLY_TOKEN, an input refusal, 409
// DEFINITION_ANSWER_LATE, and 403 REPLY_FORBIDDEN to an attempt to the agent's own session, to an
// attempt to its role and to a copy the listener gave it from a session it replaced (the hand-off
// names session B, the attempt session A), takes one send, with no wait, and passes the question on
// as post_refused: a question held open would be tried at every sweep and hold each later question
// of its conversation. An answer Dispatch could take later, a 401, a 408, a 429, 409 KEY_IN_FLIGHT,
// 409 KEY_COMMITTED, a 400 or a 403 with no code, 503 ENVOY_UNAVAILABLE and a 500 with a code, keeps
// the question, appended, for the next pass, with no wait and nothing passed on, and the next pass
// posts it once Dispatch takes it.
func TestTheDirectReplyRoutesRefusalsAreReadAsTheSpecSays(t *testing.T) {
	type asked struct {
		handoff                intake.Handoff
		route, session, target string
	}
	askedOf := func(session, owner, target string) func() asked {
		return func() asked {
			h, route := directPost(session, owner, "d-1", 7, 1, "Why plum?", nil)
			return asked{handoff: h, route: route, session: session, target: target}
		}
	}
	own := askedOf("ses_tester", "ses_tester", "session:ses_tester")
	toRole := askedOf("ses_tester", "", "role:"+string(testerToken))
	successor := askedOf("ses_b", "ses_a", "session:ses_a")
	refusal := func(code, message string) string {
		encoded, _ := json.Marshal(map[string]string{"code": code, "error": message})
		return string(encoded)
	}
	forbidden := refusal("REPLY_FORBIDDEN", "the session may not answer this attempt")
	for _, tc := range []struct {
		name   string
		status int
		body   string
		asked  func() asked
		final  bool
	}{
		{"404 COMMENT_NOT_FOUND", http.StatusNotFound, refusal("COMMENT_NOT_FOUND", "no comment d-1 with attempt 1"), own, true},
		{"400 COMMENT_NOT_DIRECT", http.StatusBadRequest, refusal("COMMENT_NOT_DIRECT", "an issue owns comment d-1"), own, true},
		{"403 ACTOR_SESSION_MISMATCH", http.StatusForbidden, refusal("ACTOR_SESSION_MISMATCH", "the credential proves another session"), own, true},
		{"403 DELEGATION_ONLY_TOKEN", http.StatusForbidden, refusal("DELEGATION_ONLY_TOKEN", "the delegated operation takes no such member"), own, true},
		{"403 REPLY_FORBIDDEN to an attempt to the agent's own session", http.StatusForbidden, forbidden, own, true},
		{"403 REPLY_FORBIDDEN to an attempt to the agent's role", http.StatusForbidden, forbidden, toRole, true},
		{"403 REPLY_FORBIDDEN to a copy from a session the agent replaced", http.StatusForbidden, forbidden, successor, true},
		{"400 MENTION_INPUT", http.StatusBadRequest, refusal("MENTION_INPUT", "the body names a party with no route"), own, true},
		{"409 DEFINITION_ANSWER_LATE", http.StatusConflict, refusal("DEFINITION_ANSWER_LATE", "the side question's wait ended"), own, true},
		{"401", http.StatusUnauthorized, refusal("UNAUTHORIZED", "the token expired"), own, false},
		{"408", http.StatusRequestTimeout, refusal("REQUEST_TIMEOUT", "the request took too long"), own, false},
		{"429", http.StatusTooManyRequests, refusal("RATE_LIMITED", "too many requests"), own, false},
		{"409 KEY_IN_FLIGHT", http.StatusConflict, refusal(dispatch.IdempotencyKeyInFlight, "the key's first request runs"), own, false},
		{"409 KEY_COMMITTED", http.StatusConflict, refusal(dispatch.IdempotencyKeyCommitted, "the key's first request committed"), own, false},
		{"a 400 with no code", http.StatusBadRequest, `<html>Bad Request</html>`, own, false},
		{"a 403 with no code", http.StatusForbidden, `<html>Forbidden</html>`, own, false},
		{"503 ENVOY_UNAVAILABLE", http.StatusServiceUnavailable, refusal("ENVOY_UNAVAILABLE", "the listener did not answer"), own, false},
		{"a 500 with a code", http.StatusInternalServerError, refusal("INTERNAL", "the handler failed"), own, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			a := tc.asked()
			if a.session != "ses_tester" {
				r.conversation("ses_a", testerToken, 0)
			}
			r.conversation(a.session, testerToken, 10)
			var refusing atomic.Bool
			refusing.Store(true)
			r.dispatch = newStandIn(t, func(w http.ResponseWriter, req request) {
				w.Header().Set("Content-Type", "application/json")
				if req.Path == a.route && refusing.Load() {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"reply"}`))
			})
			r.cfg.Dispatch = dispatch.New(r.dispatch.URL, dispatchtest.Contract, dispatch.BearerTransport("dispatch-token", nil))
			r.restart()
			r.receive(a.handoff)
			r.drain()
			q := r.only()
			posts := r.dispatch.posts()
			if len(posts) == 0 || posts[0].Path != a.route ||
				!reflect.DeepEqual(posts[0].Body["actor"], map[string]any{"kind": "session", "id": a.session}) || posts[0].Body["target"] != a.target {
				t.Fatalf("posts = %s; want the answer posted at %s as %s to the attempt's target %s", describe(posts), a.route, a.session, a.target)
			}
			if waits := waited(r); len(waits) != 0 {
				t.Fatalf("waits = %v; want none: no refusal of the route is the router's 404", waits)
			}
			if tc.final {
				if len(posts) != 1 || q.State != store.QuestionDropped || q.PassReason != string(ReasonPostRefused) || len(r.rec.wakes) != 0 ||
					len(r.rec.passed) != 1 || r.rec.passed[0].Reason != string(ReasonPostRefused) {
					t.Fatalf("after Dispatch answered %d: %d sends, question = %s, pass_reason %q, passed on %+v; want one send and the question passed on once as post_refused",
						tc.status, len(posts), q.State, q.PassReason, r.rec.passed)
				}
				return
			}
			if q.State != store.QuestionAppended || q.PassReason != "" || q.ReplyText == "" || len(r.rec.passed) != 0 || len(r.rec.wakes) != 0 {
				t.Fatalf("after Dispatch answered %d: question = %s, pass_reason %q, reply %q, passed on %+v; want it appended with its reply for a later pass, nothing passed on",
					tc.status, q.State, q.PassReason, q.ReplyText, r.rec.passed)
			}
			refusing.Store(false)
			r.drain()
			if q := r.only(); q.State != store.QuestionPosted || len(r.rec.passed) != 0 || r.answerCount() != 1 {
				t.Fatalf("once Dispatch takes the post: question = %s, passed on %+v, %d answers; want it posted from the one answer", q.State, r.rec.passed, r.answerCount())
			}
		})
	}
}

// The loop waits on Dispatch's clients' own schedule for a request a process served no route for:
// noRouteRetryDelays is NO_ROUTE_RETRY_DELAYS_MS as packages/contracts declares it, which no
// package the daemon may import exports.
func TestTheNoRouteScheduleIsTheClientsSchedule(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "src", "dispatch-api-constants.ts"))
	if err != nil {
		t.Fatal(err)
	}
	declared := regexp.MustCompile(`export const NO_ROUTE_RETRY_DELAYS_MS\b[^=]*=\s*\[([^\]]*)\]`).FindSubmatch(source)
	if declared == nil {
		t.Fatal("packages/contracts/src/dispatch-api-constants.ts declares no NO_ROUTE_RETRY_DELAYS_MS array")
	}
	var schedule []time.Duration
	for _, ms := range strings.Split(string(declared[1]), ",") {
		n, err := strconv.Atoi(strings.ReplaceAll(strings.TrimSpace(ms), "_", ""))
		if err != nil {
			t.Fatalf("NO_ROUTE_RETRY_DELAYS_MS holds %q, no whole number of milliseconds: %v", ms, err)
		}
		schedule = append(schedule, time.Duration(n)*time.Millisecond)
	}
	if !slices.Equal(noRouteRetryDelays, schedule) {
		t.Fatalf("noRouteRetryDelays = %v; want NO_ROUTE_RETRY_DELAYS_MS, %v", noRouteRetryDelays, schedule)
	}
}

// A reply posted on Dispatch is cut, where it must be, so that its body with the question's
// marker fits whole in the Dispatch event of it (dispatchtool.EventBodyMax units), where the
// decoder and the loop read the marker: a reply that fits to the unit is posted whole, and one a
// unit longer, whose last character is outside the Basic Multilingual Plane and so two units, is
// cut before that character, its surrogate pair kept whole, and ends in "…". The row keeps the
// reply whole.
func TestAReplyIsCutSoItsMarkerFitsInTheDispatchEvent(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	markOf := func(message string) string {
		return "\n\n" + intake.AnswerMarker + QuestionID(project, "dispatch:"+message, string(testerToken)) + " -->"
	}
	room := dispatchtool.EventBodyMax - len(markOf("m-1"))
	whole, split := strings.Repeat("a", room), strings.Repeat("a", room-1)+"𝄞"
	replies := map[string]string{"Whole?": whole, "Split?": split}
	r.answer = func(req answer.Request) (answer.Reply, error) { return answered(req, replies[req.Question.Text]), nil }
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Whole?"))
	r.receive(messageHandoff("ses_tester", "m-2", 1, "Split?"))
	r.drain()
	posted := map[string]string{}
	for _, post := range r.dispatch.posts() {
		posted[post.Path], _ = post.Body["body"].(string)
	}
	for _, tc := range []struct{ message, reply, text string }{
		{"m-1", whole, whole},
		{"m-2", split, strings.Repeat("a", room-1) + "…"},
	} {
		got, want := posted["/api/v1/messages/"+tc.message+"/reply"], tc.text+markOf(tc.message)
		if got != want {
			t.Errorf("the reply to %s was posted as %d units ending %q; want %d units ending %q",
				tc.message, dispatchtool.Units16(got), got[max(0, len(got)-60):], dispatchtool.Units16(want), want[len(want)-60:])
		}
		if units := dispatchtool.Units16(want); units != dispatchtool.EventBodyMax {
			t.Errorf("the body wanted for %s is %d units; want the test's body at the bound of %d", tc.message, units, dispatchtool.EventBodyMax)
		}
		if q := r.questions()[QuestionID(project, "dispatch:"+tc.message, string(testerToken))]; q.State != store.QuestionPosted || q.ReplyText != tc.reply {
			t.Errorf("the question of %s = %s with a reply of %d units; want it posted, its reply kept whole", tc.message, q.State, dispatchtool.Units16(q.ReplyText))
		}
	}
}

// A reply to an Envoy asker that the listener's send route answers with an outage, a 408 or a 429
// that only something in front of the listener sends (listenerwire.Outage), is no refusal a retry
// would meet again: the question keeps its reply, appended, for a later pass to post, and nothing
// is passed on. The route's 404 is such a refusal, and the question is dropped as post_refused.
func TestAnEnvoyReplyAnsweredWithAnOutageIsKeptForARetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		state  store.QuestionState
		passed int
	}{
		{http.StatusRequestTimeout, store.QuestionAppended, 0},
		{http.StatusTooManyRequests, store.QuestionAppended, 0},
		{http.StatusNotFound, store.QuestionDropped, 1},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.conversation("ses_tester", testerToken, 0)
			listener := newStandIn(t, func(w http.ResponseWriter, req request) {
				if req.Path == "/v1/messages/send" {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(`{"error":"the send is answered ` + http.StatusText(tc.status) + `"}`))
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{}`))
			})
			r.cfg.Envoy = notify.New(listener.URL, "envoy-token")
			r.restart()
			r.receive(envoyHandoff("notifications.agent.ses_tester", "ses_tester", "evt-9", "agent.ses_tester.k9", "Which?"))
			r.drain()
			q := r.only()
			sends := 0
			for _, post := range listener.posts() {
				if post.Path == "/v1/messages/send" {
					sends++
				}
			}
			switch {
			case sends == 0:
				t.Fatalf("listener posts = %s; want the reply sent", describe(listener.posts()))
			case q.State != tc.state || q.ReplyText == "":
				t.Fatalf("question = %s with reply %q after a send answered %d; want %s with its reply", q.State, q.ReplyText, tc.status, tc.state)
			case len(r.rec.passed) != tc.passed:
				t.Fatalf("passed on = %+v after a send answered %d; want %d", r.rec.passed, tc.status, tc.passed)
			}
		})
	}
}
