package answerloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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

	"github.com/sjawhar/legion/daemon/internal/agenthistory"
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

func TestQueuedControllerWorkNeverEntersTheModel(t *testing.T) {
	r := newRig(t)
	token := claim.ControllerToken(project)
	const session = "ses_controller"
	if _, err := r.st.RegisterConversation(r.ctx, store.AgentConversation{Token: token, Session: session, Role: claim.RoleController,
		Project: project, Harness: runtime.BackendOmp, Location: "/sessions/controller.jsonl", StartedAt: testNow, RecordedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	h := messageHandoff(session, "controller-message", 1, "Which release?")
	h.RoleToken = string(token)
	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	if dropped, err := r.loop.Receive(r.ctx, h, raw); err != nil || !dropped || len(r.questions()) != 0 {
		t.Fatalf("controller received a direct question: dropped=%t err=%v", dropped, err)
	}
	q := store.AnswerQuestion{ID: QuestionID(project, "legacy-controller", string(token)), Identity: "legacy-controller", Session: session,
		Token: token, Project: project, Role: claim.RoleController, Kind: string(KindMessage), Handoff: raw, ReceivedAt: testNow}
	if _, created, err := r.st.ReceiveQuestion(r.ctx, q); err != nil || !created {
		t.Fatalf("seed queued controller row: created=%t, error=%v", created, err)
	}
	r.restart()
	r.drain()
	if got := r.only(); got.State != store.QuestionDropped || r.answerCount() != 0 || len(r.dispatch.posts()) != 0 || len(r.rec.wakes) != 0 || len(r.rec.passed) != 0 {
		t.Fatalf("queued controller work survived intake: state=%s, calls=%d", got.State, r.answerCount())
	}
}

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

func TestOneRoleEnvelopeHandedOffAgainAfterANewerSessionIsAnsweredOnce(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_old", testerToken, 0)
	roleTopic := "notifications.role." + string(testerToken)
	h := envoyHandoff(roleTopic, "ses_old", "evt-1", "publish.k1", "Which fruit did you test?")
	r.receive(h)
	r.drain()
	r.conversation("ses_new", testerToken, 10)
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

func TestA8DoesNotAnswerItsOwnReplyEditResolutionOrNotice(t *testing.T) {
	const target = "ses_tester"
	sender := intake.DispatchActor{Kind: "session", ID: "ses_other"}
	daemon := intake.DispatchActor{Kind: "session", ID: "legion-daemon:LEGION"}
	targeted := map[string]any{"attempt": 1, "mode": "btw"}
	issue := new("LEGION-9")
	const body = "Why did the budget change?"
	message := func(id, text string) map[string]any {
		return map[string]any{"id": id, "issue_key": "LEGION-9", "body": text, "target": "session:" + target}
	}
	for _, c := range []struct {
		name              string
		original, control string
	}{
		{
			"own_reply_without_its_answer_mark",
			frame("message.created", sender, issue, message("a8-own", body+"\n\n<!-- legion-answer:0123456789abcdef0123456789abcdef -->"), targeted),
			frame("message.created", sender, issue, message("a8-own", body), targeted),
		},
		{
			"edit_misclassified_as_new_mention",
			frame("comment.edited", person, issue, map[string]any{"id": "a8-edit", "issue_key": "LEGION-9", "body": body}, targeted),
			frame("comment.created", person, issue, map[string]any{"id": "a8-edit", "issue_key": "LEGION-9", "body": body},
				map[string]any{"attempt": 1, "mode": "btw", "comment_id": "a8-edit", "target": "session:" + target}),
		},
		{
			"resolution_misclassified_as_new_message",
			bare("ask.resolved", person, issue, map[string]any{"id": askID, "issue_key": "LEGION-9", "kind": "question", "state": "resolved"}),
			frame("message.created", person, issue, message("a8-resolution", body), targeted),
		},
		{
			"daemon_notice_misclassified_as_agent_message",
			frame("message.created", daemon, issue, message("a8-notice", body), targeted),
			frame("message.created", sender, issue, message("a8-notice", body), targeted),
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := func(t *testing.T, payload string) (dropped bool, questions, calls, posts int) {
				t.Helper()
				r := newRig(t)
				r.conversation(target, testerToken, 0)
				h := dispatchHandoff(target, payload)
				raw, err := json.Marshal(h)
				if err != nil {
					t.Fatal(err)
				}
				dropped, err = r.loop.Receive(r.ctx, h, raw)
				if err != nil {
					t.Fatal(err)
				}
				r.drain()
				return dropped, len(r.questions()), r.answerCount(), len(r.dispatch.posts())
			}
			quiet := func(dropped bool, questions, calls, posts int) bool {
				return dropped && questions == 0 && calls == 0 && posts == 0
			}
			if dropped, questions, calls, posts := run(t, c.original); !quiet(dropped, questions, calls, posts) {
				t.Fatalf("event disposition: dropped %t, %d questions, %d calls, %d posts; want taken without an answer", dropped, questions, calls, posts)
			}
			t.Run("control_bypasses_this_filter", func(t *testing.T) {
				dropped, questions, calls, posts := run(t, c.control)
				if dropped || questions != 1 || calls != 1 || posts != 1 || quiet(dropped, questions, calls, posts) {
					t.Fatalf("bypassed filter: dropped %t, %d questions, %d calls, %d posts; want the quiet check to reject the new answer", dropped, questions, calls, posts)
				}
			})
		})
	}
}

func TestRoleHandoffKeepsTheSessionChosenBeforeAReplacementRegistered(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_addressed", testerToken, 0)
	h := envoyHandoff(notify.RoleTopicPrefix+string(testerToken), "ses_addressed", "evt-1", "publish.original", "Which fruit did you test?")
	r.conversation("ses_replacement", testerToken, 10)
	r.receive(h)
	r.drain()
	r.restart()
	r.receive(h)
	r.drain()
	q := r.only()
	posts := r.listener.posts()
	if q.Session != "ses_addressed" || q.State != store.QuestionPosted || q.Deliveries != 2 || r.answerCount() != 1 ||
		len(posts) != 1 || posts[0].Body["source_session"] != "ses_addressed" || posts[0].Body["in_reply_to"] != "evt-1" {
		t.Fatalf("addressed A but registered B before consumption: question %s, session %s, deliveries %d, replies %s", q.State, q.Session, q.Deliveries, describe(posts))
	}
}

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

func TestARoleHandoffInTheProjectFormAnswersFromTheRolesNewest(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_old", testerToken, 0)
	r.conversation("ses_new", testerToken, 10)
	foreign := claim.Token("legion-other-other-9-tester")
	if _, err := r.st.RegisterConversation(r.ctx, store.AgentConversation{
		Session: "ses_foreign", Project: "other", Issue: "OTHER-9", Role: claim.RoleTester, Token: foreign,
		Harness: runtime.BackendOmp, Location: "/none.jsonl", StartedAt: testNow, RecordedAt: testNow,
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, topic, identity string
		dropped               bool
	}{
		{"a role topic under this project", "notifications.role.LEGION." + string(testerToken), "publish.project", false},
		{"a role topic in the old form", "notifications.role." + string(testerToken), "publish.old", false},
		{"a role topic under another project", "notifications.role.OTHER." + string(testerToken), "publish.other", true},
		{"a role topic under this project whose conversation is another project's", "notifications.role.LEGION." + string(foreign), "publish.foreign", true},
	} {
		h := envoyHandoff(tc.topic, "ses_new", "evt-"+tc.identity, tc.identity, "What did you test last?")
		raw, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		if dropped, err := r.loop.Receive(r.ctx, h, raw); err != nil || dropped != tc.dropped {
			t.Errorf("Receive of %s = dropped %t, %v; want dropped %t", tc.name, dropped, err, tc.dropped)
		}
	}
	answering := map[string]string{}
	for _, q := range r.questions() {
		answering[q.Identity] = q.Session
	}
	if want := map[string]string{"publish.project": "ses_new", "publish.old": "ses_new"}; !maps.Equal(answering, want) {
		t.Fatalf("questions by conversation = %v; want %v", answering, want)
	}
}

func TestA2PreChangeAnswerRequiresTitleDiscoveryButIndexedAnswersDoNot(t *testing.T) {
	for _, tc := range []struct {
		name string
		scan bool
	}{
		{name: "title discovery disabled"},
		{name: "title discovery enabled", scan: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.conversation("ses_current", testerToken, 10)
			r.conversation("ses_old", testerToken, 0)
			const legacy, issue, fact = "ses_legacy", "LEGION-41", "SBOM-LANTERN-48"
			token, err := claim.NewToken(project, issue, claim.RoleReviewer)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(r.dir, legacy+".jsonl")
			writeTestFile(t, path, fmt.Sprintf(
				`{"type":"session","version":3,"id":%q,"timestamp":"2026-10-26T00:00:00Z","cwd":"/work","title":"Legion reviewer · LEGION-41","titleSource":"auto"}`+"\n"+
					`{"id":"a1","parentId":null,"type":"custom","customType":"envoy-role-claim","data":{"role":%q}}`+"\n"+
					`{"id":"a2","parentId":"a1","type":"message","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`+"\n", legacy, token, fact))
			if _, found, err := r.st.AgentConversation(r.ctx, legacy); err != nil || found {
				t.Fatalf("old session indexed before the title scan: %v, %v", found, err)
			}
			if tc.scan {
				scan := agenthistory.Backfill{Project: project, Store: r.st, Now: r.cfg.Now, Log: r.cfg.Log}
				if err := scan.Files(r.ctx, r.dir); err != nil {
					t.Fatal(err)
				}
			}
			r.answer = func(req answer.Request) (answer.Reply, error) {
				file, err := os.ReadFile(filepath.Join(req.Store.SessionDir, req.Agent.Session+".jsonl"))
				if err != nil {
					return answer.Reply{}, err
				}
				for _, body := range []string{fact, "Tested: plum."} {
					if strings.Contains(string(file), body) {
						return answered(req, body), nil
					}
				}
				return answer.Reply{}, fmt.Errorf("neither saved fact was in %s's conversation", req.Agent.Session)
			}
			r.receive(envoyHandoff("notifications.agent."+legacy, legacy, "evt-legacy", "legacy.k1", "Which release marker?"))
			r.receive(envoyHandoff("notifications.agent.ses_old", "ses_old", "evt-old", "old.k1", "What did you test first?"))
			r.receive(envoyHandoff("notifications.role."+string(testerToken), "ses_current", "evt-role", "role.k1", "What did you test last?"))
			r.drain()
			replies := make(map[string]map[string]any)
			for _, post := range r.listener.posts() {
				if event, ok := post.Body["in_reply_to"].(string); ok {
					replies[event] = post.Body
				}
			}
			for event, session := range map[string]string{"evt-old": "ses_old", "evt-role": "ses_current"} {
				if got := replies[event]; got["source_session"] != session || !strings.Contains(fmt.Sprint(got["message"]), "Tested: plum.") {
					t.Errorf("indexed control %s got %+v; want an answer from %s", event, got, session)
				}
			}
			legacyReply, found := replies["evt-legacy"]
			if found != tc.scan || (tc.scan && (legacyReply["source_session"] != legacy ||
				!strings.Contains(fmt.Sprint(legacyReply["message"]), fact))) {
				t.Fatalf("legacy reply with title discovery %t = %+v, present %t", tc.scan, legacyReply, found)
			}
		})
	}
}

func TestA3DispatchReplyKeepsItsRouteAndAuthorWhenGivenTheWrongSavedConversation(t *testing.T) {
	const tester, other = "ses_current", "ses_old"
	const wantedFact, otherFact = "The rerun marker is VIOLET-OTTER-88.", "Three runs shared one temporary directory."
	for _, route := range []string{"closed issue mention", "conversation page"} {
		for _, useOther := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/wrong source=%t", route, useOther), func(t *testing.T) {
				r := newRig(t)
				for _, fixture := range []struct {
					session string
					fact    string
					minute  int
				}{{other, otherFact, 0}, {tester, wantedFact, 10}} {
					path := r.conversation(fixture.session, testerToken, fixture.minute)
					content, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					writeTestFile(t, path, strings.Replace(string(content), "Tested: plum.", fixture.fact, 1))
				}
				r.answer = func(req answer.Request) (answer.Reply, error) {
					source := req.Agent.Session
					if useOther {
						source = other
					}
					content, err := os.ReadFile(filepath.Join(req.Store.SessionDir, source+".jsonl"))
					if err != nil {
						return answer.Reply{}, err
					}
					for _, fact := range []string{wantedFact, otherFact} {
						if strings.Contains(string(content), fact) {
							return answered(req, fact), nil
						}
					}
					return answer.Reply{}, fmt.Errorf("session %s has neither planted fact", source)
				}

				path := "/api/v1/messages/m-a3/reply"
				if route == "closed issue mention" {
					path = "/api/v1/comments/c-a3/reply"
					r.receive(dispatchHandoff(tester, frame("comment.created", person, new("LEGION-9"),
						map[string]any{"id": "c-a3", "issue_key": "LEGION-9", "body": "@tester what was the rerun marker?"},
						map[string]any{"attempt": 2, "mode": "btw", "comment_id": "c-a3", "target": "role:" + string(testerToken)})))
				} else {
					r.receive(dispatchHandoff(tester, frame("message.created", person, nil,
						map[string]any{"id": "m-a3", "issue_key": nil, "body": "What was the rerun marker?", "target": "session:" + tester},
						map[string]any{"attempt": 3, "mode": "btw"})))
				}
				r.drain()
				posts := r.dispatch.posts()
				if len(posts) != 1 || posts[0].Path != path || !reflect.DeepEqual(posts[0].Body["actor"], map[string]any{"kind": "session", "id": tester}) {
					t.Fatalf("wrong source must not change the independently asserted author or destination: %+v", posts)
				}
				body := fmt.Sprint(posts[0].Body["body"])
				if strings.Contains(body, wantedFact) == useOther || strings.Contains(body, otherFact) != useOther {
					t.Fatalf("the answer body %q does not distinguish the intended conversation from the swapped one (wrong source: %t)", body, useOther)
				}
			})
		}
	}
}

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

func a9StartsBeforeRelease(started, posted []string, overlapped bool) error {
	if overlapped || !reflect.DeepEqual(started, []string{"First?"}) || !reflect.DeepEqual(posted, []string{"First?", "Second?"}) {
		return fmt.Errorf("starts while the first answer was held = %q, overlapped = %t, post order = %q", started, overlapped, posted)
	}
	return nil
}

func TestA9SecondAnswerCannotStartWhileFirstIsHeld(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	held, release := make(chan struct{}), make(chan struct{})
	watchOverlap := func(run func(answer.Request) (answer.Reply, error)) (func(answer.Request) (answer.Reply, error), *atomic.Bool) {
		var firstFinished, overlapped atomic.Bool
		return func(req answer.Request) (answer.Reply, error) {
			if req.Question.Text == "First?" {
				defer firstFinished.Store(true)
			} else if !firstFinished.Load() {
				overlapped.Store(true)
			}
			return run(req)
		}, &overlapped
	}
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	runAnswer, overlapped := watchOverlap(func(req answer.Request) (answer.Reply, error) {
		if req.Question.Text == "First?" {
			close(held)
			<-release
		}
		return answered(req, req.Question.Text), nil
	})
	r.answer = runAnswer
	r.receive(messageHandoff("ses_tester", "m-1", 1, "First?"))
	r.loop.schedule(r.ctx)
	testwait.ReceiveWithin(t, 10*time.Second, "the first answer", "it must be held before the second hand-off", held)
	r.receive(messageHandoff("ses_tester", "m-2", 1, "Second?"))
	r.loop.schedule(r.ctx)
	second := QuestionID(project, "dispatch:m-2", string(testerToken))
	q, found, err := r.st.Question(r.ctx, second)
	if err != nil || !found || q.State != store.QuestionReceived || len(r.dispatch.posts()) != 0 {
		t.Fatalf("while held: second question = %+v, %t, %v; posts %s", q, found, err, describe(r.dispatch.posts()))
	}
	r.mu.Lock()
	var beforeRelease []string
	for _, req := range r.requests {
		beforeRelease = append(beforeRelease, req.Question.Text)
	}
	r.mu.Unlock()
	close(release)
	r.loop.workers.Wait()
	var postOrder []string
	for _, post := range r.dispatch.posts() {
		text, _, _ := strings.Cut(fmt.Sprint(post.Body["body"]), "\n\n")
		postOrder = append(postOrder, text)
	}
	if err := a9StartsBeforeRelease(beforeRelease, postOrder, overlapped.Load()); err != nil {
		t.Fatal(err)
	}
	t.Run("ordered_posts_do_not_hide_an_overlapping_start", func(t *testing.T) {
		control := newRig(t)
		control.conversation("ses_tester", testerToken, 0)
		control.receive(messageHandoff("ses_tester", "m-1", 1, "First?"))
		control.receive(messageHandoff("ses_tester", "m-2", 1, "Second?"))
		firstID := QuestionID(project, "dispatch:m-1", string(testerToken))
		queued := control.questions()
		firstQ, secondQ := queued[firstID], queued[second]
		if firstQ.ID == "" || secondQ.ID == "" {
			t.Fatalf("control did not queue both deliveries: %+v", queued)
		}
		ctx, cancel := context.WithTimeout(control.ctx, 30*time.Second)
		defer cancel()
		starts := make(chan string, 2)
		firstRelease, secondRelease := make(chan struct{}), make(chan struct{})
		runControlAnswer, controlOverlapped := watchOverlap(func(req answer.Request) (answer.Reply, error) {
			question := req.Question.Text
			starts <- question
			wait := firstRelease
			if question == "Second?" {
				wait = secondRelease
			}
			select {
			case <-wait:
				return answered(req, question), nil
			case <-ctx.Done():
				return answer.Reply{}, ctx.Err()
			}
		})
		control.answer = runControlAnswer
		// Bypass the per-conversation worker assignment, but use the real question and
		// post paths. Hold both answers so the second start cannot change the post order.
		doneFirst, doneSecond := make(chan error, 1), make(chan error, 1)
		go func() { doneFirst <- control.loop.process(ctx, firstQ) }()
		firstStart := testwait.ReceiveWithin(t, 5*time.Second, "the first start", "the first answer must remain in flight", starts)
		go func() { doneSecond <- control.loop.process(ctx, secondQ) }()
		secondStart := testwait.ReceiveWithin(t, 5*time.Second, "the overlapping start", "the control must start the second before the first ends", starts)
		started := []string{firstStart, secondStart}
		if !reflect.DeepEqual(started, []string{"First?", "Second?"}) || !controlOverlapped.Load() {
			t.Fatalf("control starts = %q; overlapping callback = %t", started, controlOverlapped.Load())
		}
		close(firstRelease)
		if err := testwait.ReceiveWithin(t, 5*time.Second, "the first completion", "post the first answer before releasing the second", doneFirst); err != nil {
			t.Fatal(err)
		}
		close(secondRelease)
		if err := testwait.ReceiveWithin(t, 5*time.Second, "the second completion", "both answers must post", doneSecond); err != nil {
			t.Fatal(err)
		}
		var posted []string
		for _, post := range control.dispatch.posts() {
			text, _, _ := strings.Cut(fmt.Sprint(post.Body["body"]), "\n\n")
			posted = append(posted, text)
		}
		if !reflect.DeepEqual(posted, postOrder) {
			t.Fatalf("the control changed post order: got %q, want %q", posted, postOrder)
		}
		if err := a9StartsBeforeRelease(started, posted, false); err == nil {
			t.Fatal("two recorded starts passed with unchanged post order")
		}
		// The callback must still catch the overlap if the pre-release snapshot missed it.
		if err := a9StartsBeforeRelease(started[:1], posted, controlOverlapped.Load()); err == nil {
			t.Fatal("an overlapping second start passed with unchanged post order")
		}
	})
}

func TestNoMoreConversationsAreAnsweredAtOnceThanTheBound(t *testing.T) {
	for _, bound := range []int{1, 2} {
		answersAtTheBound(t, bound)
	}
	t.Run("bound four releases the exact queued fifth delivery", func(t *testing.T) {
		witness := observeFifthAnswerSlot(t)
		if err := verifyFifthAnswerSlot(witness); err != nil {
			t.Fatal(err)
		}
		t.Logf("fifth answer %+v started after %+v left, with three earlier answers still held", witness.fifth, witness.freed)
		t.Run("dropped fifth delivery is rejected", func(t *testing.T) {
			dropped := witness
			dropped.started = maps.Clone(witness.started)
			dropped.active = maps.Clone(witness.active)
			delete(dropped.started, dropped.fifth)
			delete(dropped.active, dropped.fifth)
			if err := verifyFifthAnswerSlot(dropped); !errors.Is(err, errFifthAnswerMissing) {
				t.Fatalf("the live verifier returned %v for the dropped delivery; want the missing fifth delivery error", err)
			}
			t.Logf("the live verifier rejected the dropped delivery: %+v", dropped.fifth)
		})
	})
}

func TestA27AnotherProjectCanAnswerWhileAllFourSlotsAreHeld(t *testing.T) {
	for _, shared := range []bool{true, false} {
		name := "independent projects"
		if shared {
			name = "planted global project limit"
		}
		t.Run(name, func(t *testing.T) {
			first, second := newRig(t), newRig(t)
			second.cfg.Project = "other"
			second.restart()
			ctx, cancel := context.WithCancel(t.Context())
			firstStarted := make(chan string, 4)
			first.answer = func(req answer.Request) (answer.Reply, error) {
				firstStarted <- req.Agent.Session
				<-ctx.Done()
				return answer.Reply{}, ctx.Err()
			}
			for _, session := range []string{"ses_full_a", "ses_full_b", "ses_full_c", "ses_full_d"} {
				first.conversation(session, testerToken, 0)
				first.receive(messageHandoff(session, session, 1, "Hold this answer?"))
			}
			firstDone := make(chan struct{})
			go func() { defer close(firstDone); first.loop.Run(ctx) }()
			defer func() { cancel(); <-firstDone }()
			occupied := make(map[string]bool)
			for range 4 {
				session := testwait.ReceiveWithin(t, 5*time.Second, "the first project's answer", "a default slot was not used", firstStarted)
				occupied[session] = true
			}
			if len(occupied) != 4 {
				t.Fatalf("held first-project sessions = %v, want four", occupied)
			}
			if shared {
				// Share the actual scheduler's occupancy, not the fake engine's result.
				// Project one's map has no writers until its four calls are released below.
				first.loop.mu.Lock()
				second.loop.running = first.loop.running
				first.loop.mu.Unlock()
			}
			const session = "ses_other"
			handoff := envoyHandoff("notifications.agent."+session, session, "a27-other-event", "a27-other-key", "Can the other project answer?")
			handoff.Project = second.cfg.Project
			second.conversation(session, testerToken, 0)
			second.receive(handoff)
			id := QuestionID(second.cfg.Project, handoff.Envelope.DedupeKey, string(testerToken))
			if row, found, err := second.st.Question(second.ctx, id); err != nil || !found || row.State != store.QuestionReceived {
				t.Fatalf("second project did not keep %s before scheduling: %+v, %t, %v", id, row, found, err)
			}
			started := make(chan answerSlotInvocation, 1)
			waiting := make(chan string, 1)
			second.answer = func(req answer.Request) (answer.Reply, error) {
				started <- answerSlotInvocation{question: req.Question.ID, session: req.Agent.Session}
				return answered(req, "A."), nil
			}
			second.loop.leftForSlot = func(s string) {
				select {
				case waiting <- s:
				default:
				}
			}
			// Sample the real scheduling pass. Do not Run a loop with an occupied
			// map it does not own: its shutdown would wait for the planted workers.
			second.loop.schedule(ctx)
			if shared {
				select {
				case s := <-waiting:
					if s != session {
						t.Fatalf("shared limit queued %q, want %q", s, session)
					}
				default:
					t.Fatal("planted global limit did not leave the other project waiting")
				}
				if second.answerCount() != 0 {
					t.Fatal("the other project's answer started despite the planted global limit")
				}
				return
			}
			got := testwait.ReceiveWithin(t, 5*time.Second, "the other project's answer", "the first project used all global slots", started)
			if got != (answerSlotInvocation{question: id, session: session}) {
				t.Fatalf("other project's start = %+v, want %s for %s", got, id, session)
			}
			testwait.Eventually(t, "other project posts while four first-project answers remain held", func() bool {
				row, found, err := second.st.Question(second.ctx, id)
				return err == nil && found && row.State == store.QuestionPosted
			})
		})
	}
}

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

type answerSlotInvocation struct {
	question, session string
}

type fifthAnswerSlotWitness struct {
	occupied, started, active map[answerSlotInvocation]int
	freed, fifth              answerSlotInvocation
	startedWhileFull          bool
}

var errFifthAnswerMissing = errors.New("the persisted fifth delivery did not start")

// A free slot proves nothing unless the exact waiting question starts while the other three run.
func verifyFifthAnswerSlot(w fifthAnswerSlotWitness) error {
	if w.started[w.fifth] == 0 {
		return fmt.Errorf("%w: %+v", errFifthAnswerMissing, w.fifth)
	}
	if w.startedWhileFull {
		return fmt.Errorf("fifth delivery %+v started while all four earlier answers were still held", w.fifth)
	}
	want := maps.Clone(w.occupied)
	want[w.fifth] = 1
	if !reflect.DeepEqual(w.started, want) {
		return fmt.Errorf("answers started = %v; want the original four and the fifth once each: %v", w.started, want)
	}
	delete(want, w.freed)
	if !reflect.DeepEqual(w.active, want) {
		return fmt.Errorf("active answers = %v; want only the fifth and the three unreleased answers: %v", w.active, want)
	}
	return nil
}

func observeFifthAnswerSlot(t *testing.T) fifthAnswerSlotWitness {
	t.Helper()
	r := newRig(t)
	const bound = 4
	const subject = "notifications.agent."
	r.cfg.Answers.Bounds.Concurrent = bound
	// Verify the wake from the freeing worker, not a later periodic sweep.
	r.cfg.Sweep = time.Hour
	r.restart()

	sessions := [bound + 1]string{"ses_slot_a", "ses_slot_b", "ses_slot_c", "ses_slot_d", "ses_slot_fifth"}
	release := make(map[string]chan struct{}, len(sessions))
	occupied := make(map[answerSlotInvocation]int, bound)
	var freed answerSlotInvocation
	for i, session := range sessions {
		r.conversation(session, testerToken, 0)
		release[session] = make(chan struct{})
		if i == bound {
			break
		}
		h := envoyHandoff(subject+session, session, "event-"+session, "key-"+session, "Which answer?")
		r.receive(h)
		slot := answerSlotInvocation{
			question: QuestionID(project, h.Envelope.DedupeKey, string(testerToken)),
			session:  session,
		}
		occupied[slot] = 1
		if i == 0 {
			freed = slot
		}
	}

	ctx, cancel := context.WithCancel(r.ctx)
	var mu sync.Mutex
	var waiting string
	startedWhileFull := false
	started := make(map[answerSlotInvocation]int, len(sessions))
	active := make(map[answerSlotInvocation]int, bound)
	r.loop.leftForSlot = func(session string) {
		mu.Lock()
		waiting = session
		mu.Unlock()
	}
	r.answer = func(req answer.Request) (answer.Reply, error) {
		slot := answerSlotInvocation{question: req.Question.ID, session: req.Agent.Session}
		mu.Lock()
		if slot.session == sessions[bound] && active[freed] != 0 {
			startedWhileFull = true
		}
		started[slot]++
		active[slot]++
		mu.Unlock()
		defer func() {
			mu.Lock()
			active[slot]--
			if active[slot] == 0 {
				delete(active, slot)
			}
			mu.Unlock()
		}()
		select {
		case <-release[slot.session]:
			return answered(req, "A."), nil
		case <-ctx.Done():
			return answer.Reply{}, ctx.Err()
		}
	}
	done := make(chan struct{})
	go func() { r.loop.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	testwait.Eventually(t, "four different conversations hold the four answer slots", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return reflect.DeepEqual(active, occupied)
	})
	session := sessions[bound]
	fifth := envoyHandoff(subject+session, session, "event-"+session, "key-"+session, "Which answer should wait?")
	r.receive(fifth)
	testwait.Eventually(t, "the scheduler sees the fifth conversation while all slots are occupied", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return waiting != "" || len(started) > bound
	})
	mu.Lock()
	left, beforeStarted, beforeActive := waiting, maps.Clone(started), maps.Clone(active)
	mu.Unlock()
	if left != session || !reflect.DeepEqual(beforeStarted, occupied) || !reflect.DeepEqual(beforeActive, occupied) {
		t.Fatalf("before release: waiting=%q, starts=%v, active=%v; want %s waiting behind %v", left, beforeStarted, beforeActive, session, occupied)
	}
	id := QuestionID(project, fifth.Envelope.DedupeKey, string(testerToken))
	queued, found, err := r.st.Question(r.ctx, id)
	if err != nil || !found || queued.ID != id || queued.Session != session || queued.Identity != fifth.Envelope.DedupeKey ||
		queued.Token != testerToken || queued.State != store.QuestionReceived {
		t.Fatalf("fifth question %s before release = %+v, found %t, err %v; want the exact received row for %s", id, queued, found, err, session)
	}
	persisted, err := intake.DecodeHandoff(queued.Handoff)
	if err != nil || persisted.TargetSession != session || persisted.Envelope.EventID != fifth.Envelope.EventID {
		t.Fatalf("persisted fifth hand-off = %+v, err %v; want event %s for %s", persisted, err, fifth.Envelope.EventID, session)
	}
	witness := fifthAnswerSlotWitness{
		occupied: occupied, freed: freed,
		fifth: answerSlotInvocation{question: queued.ID, session: queued.Session},
	}
	close(release[freed.session])
	// If the scheduler drops the delivery, give the observed absence to the same verifier
	// exercised by the planted drop rather than failing in the wait.
	testwait.Holds(testwait.Bounded(t, 5*time.Second, time.Second), testwait.Poll, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(started) > bound
	})
	mu.Lock()
	witness.started, witness.active = maps.Clone(started), maps.Clone(active)
	witness.startedWhileFull = startedWhileFull
	mu.Unlock()
	return witness
}

func TestAnswersAtOnceEachReachTheStoreOnAHoldMarkOfTheirOwn(t *testing.T) {
	r := newRig(t)
	first, second := "ses_a", "ses_b"
	for _, session := range []string{first, second} {
		r.conversation(session, testerToken, 0)
		r.receive(messageHandoff(session, "m-"+session, 1, "Q?"))
	}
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

func TestEachAnswerIsPostedWhereItWasAskedAsTheAgent(t *testing.T) {
	t.Run("standalone", func(t *testing.T) { testEachAnswerIsPostedWhereItWasAsked(t, false) })
	t.Run("delegation", func(t *testing.T) { testEachAnswerIsPostedWhereItWasAsked(t, true) })
}

func testEachAnswerIsPostedWhereItWasAsked(t *testing.T, delegated bool) {
	t.Helper()
	r := newRig(t)
	var dispatchReplies, envoyReplies atomic.Int64
	if delegated {
		// The old loop has no per-session writers: the same route matrix still runs on
		// that baseline and fails the writer counts rather than failing to compile.
		fields := reflect.ValueOf(&r.cfg).Elem()
		if field := fields.FieldByName("ReplyDispatch"); field.IsValid() {
			field.Set(reflect.ValueOf(func(session string) Dispatch {
				if session != "ses_tester" {
					t.Errorf("Dispatch reply session = %q, want ses_tester", session)
				}
				dispatchReplies.Add(1)
				return dispatch.New(r.dispatch.URL, dispatchtest.Contract, dispatch.BearerTransport("fixture-dispatch-delegation", nil))
			}))
		}
		if field := fields.FieldByName("ReplyEnvoy"); field.IsValid() {
			field.Set(reflect.ValueOf(func(session string) Envoy {
				if session != "ses_tester" {
					t.Errorf("Envoy reply session = %q, want ses_tester", session)
				}
				envoyReplies.Add(1)
				return notify.New(r.listener.URL, "fixture-envoy-delegation")
			}))
		}
		r.restart()
	}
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
		{"POST", "/api/v2/messages/m-1/replies", map[string]any{"actor": agent, "attempt": float64(1), "body": "Plum, from Why?" + marker("dispatch:m-1")}},
		{"POST", "/api/v2/messages/m-page/replies", map[string]any{"actor": agent, "attempt": float64(3), "body": "Plum, from Hi?" + marker("dispatch:m-page")}},
		{"POST", "/api/v2/comments/c-1/replies", map[string]any{"actor": agent, "attempt": float64(2), "target": "role:" + string(testerToken),
			"body": "Plum, from @tester why?" + marker("dispatch:c-1")}},
		{"POST", "/api/v2/issues/LEGION-9/comments", map[string]any{"actor": agent, "ask_id": askID, "body": "Plum, from Why A?" + marker("dispatch:c-2")}},
		{"POST", "/api/v2/issues/LEGION-9/comments", map[string]any{"actor": agent, "reply_to": "c-3", "body": "Plum, from Why B?" + marker("dispatch:c-3")}},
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
	if delegated && (dispatchReplies.Load() != int64(len(want)) || envoyReplies.Load() != 1) {
		t.Errorf("replies delegated to Dispatch/Envoy = %d/%d; want %d/1", dispatchReplies.Load(), envoyReplies.Load(), len(want))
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

func directFrame(eventID int64, actor intake.DispatchActor, payload, delivery map[string]any) string {
	encoded, _ := json.Marshal(map[string]any{
		"event": map[string]any{"id": eventID, "seq": eventID, "type": "comment.created", "actor": actor, "issue_key": nil,
			"artifact_id": nil, "project": "", "notify": false, "payload": payload},
		"delivery": delivery,
	})
	return string(encoded)
}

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
	return h, "/api/v2/comments/" + id + "/replies"
}

func TestADirectPostABroadcastCopyAndASideQuestionAreAnsweredAtTheDirectReplyRoute(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	directRoute := regexp.MustCompile(`^/api/v2/comments/([^/]+)/direct-replies$`)
	replyRoute := regexp.MustCompile(`^/api/v2/(comments|messages)/[^/]+/replies$`)
	var mu sync.Mutex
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
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "NO_ROUTE", "error": "no route for " + req.Method + " " + req.Path})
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
	if comment, direct := postsTo(r, "/api/v2/comments/c-doc/replies"), postsTo(r, "/api/v2/comments/c-doc/direct-replies"); comment != 1 || direct != 0 {
		t.Errorf("the document mention's answer went %d times to the comment reply route and %d times to the direct-reply route; want once to the comment reply route", comment, direct)
	}
	if posts := postsTo(r, "/api/v2/messages/m-1/replies"); posts != 1 {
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
	r.ask["thread"] = map[string]any{"replies": []any{map[string]any{"id": "c-3", "author": map[string]any{"kind": "session", "id": "ses_tester"},
		"body": "Because B.\n\n" + intake.AnswerMarker + q.ID + " -->"}}}
	r.restart()
	r.drain()
	if posts := r.dispatch.posts(); len(posts) != 0 {
		t.Fatalf("Dispatch posts = %s; want none, the thread holds the answer", describe(posts))
	}
	if got := r.only(); got.State != store.QuestionPosted || r.answerCount() != 0 {
		t.Fatalf("question = %s after %d answers; want posted, never answered again", got.State, r.answerCount())
	}
}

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

type a8PersistentThread struct {
	Dispatch
	rig  *rig
	hide bool
}

func (d a8PersistentThread) ReplyInThread(ctx context.Context, issue, commentID, session, body string) error {
	if err := d.Dispatch.ReplyInThread(ctx, issue, commentID, session, body); err != nil {
		return err
	}
	d.rig.mu.Lock()
	defer d.rig.mu.Unlock()
	replies := d.rig.thread["replies"].([]any)
	d.rig.thread["replies"] = append(replies, map[string]any{
		"id": fmt.Sprintf("accepted-%d", len(replies)+1), "body": body,
		"author": map[string]any{"kind": "session", "id": session},
	})
	return nil
}

func (d a8PersistentThread) Thread(ctx context.Context, id string) (dispatch.Thread, error) {
	th, err := d.Dispatch.Thread(ctx, id)
	if d.hide {
		th.Replies = slices.DeleteFunc(th.Replies, func(c dispatch.Comment) bool {
			return strings.HasPrefix(c.ID, "accepted-")
		})
	}
	return th, err
}

func TestA8RestartAtSuccessfulPostBeforeCompletion(t *testing.T) {
	for _, hide := range []bool{false, true} {
		name := "reconcile_the_accepted_post"
		if hide {
			name = "control_hide_only_the_accepted_post_on_restart"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.conversation("ses_tester", testerToken, 0)
			thread := a8PersistentThread{Dispatch: r.cfg.Dispatch, rig: r}
			r.cfg.Dispatch = thread
			mark := &failMark{Store: r.st, state: store.QuestionPosted}
			r.cfg.Store = mark
			r.restart()

			h := threadReplyHandoff("ses_tester", "c-3", "Why B?")
			r.receive(h)
			r.loop.schedule(r.ctx)
			r.loop.workers.Wait()
			q := r.only()
			readPosts := func() int {
				posts := 0
				r.mu.Lock()
				defer r.mu.Unlock()
				for _, item := range r.thread["replies"].([]any) {
					if strings.Contains(fmt.Sprint(item.(map[string]any)["body"]), answerMark(q.ID)) {
						posts++
					}
				}
				return posts
			}
			if postCount := readPosts(); !mark.failed || q.State != store.QuestionAppended || postCount != 1 || len(r.dispatch.posts()) != 1 {
				t.Fatalf("before restart: %d stored answers, state %s, completion attempted %t; want one accepted answer without a completion mark", postCount, q.State, mark.failed)
			}

			thread.hide = hide
			r.cfg.Dispatch, r.cfg.Store = thread, r.st
			r.restart()
			r.receive(h)
			r.drain()
			if got := r.only(); got.State != store.QuestionPosted || got.ID != q.ID || got.Deliveries != 2 || r.answerCount() != 1 {
				t.Fatalf("after redelivery: %+v and %d model starts; want that same question completed without regenerating", got, r.answerCount())
			}
			count := readPosts()
			if hide {
				if count != 2 || len(r.dispatch.posts()) != 2 {
					t.Fatalf("hiding the accepted post must produce two stored replies; got %d", count)
				}
			} else if count != 1 || len(r.dispatch.posts()) != 1 {
				t.Fatalf("reconciliation left %d stored replies; want one", count)
			}
		})
	}
}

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
	want := []request{{"POST", "/api/v2/issues/LEGION-9/comments", map[string]any{"actor": agent, "ask_id": askID,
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
		if len(publishes) != 1 || publishes[0].Path != "/v1/messages/send" || publishes[0].Body["target_session"] != "ses_tester" ||
			publishes[0].Body["source_session"] != "legion-daemon:LEGION" || publishes[0].Body["connected_only"] != true ||
			publishes[0].Body["idempotency_key"] != "legion-answer:"+r.only().ID || publishes[0].Body["handoff"] != false {
			t.Fatalf("listener posts = %s; want one direct send to the original tester", describe(publishes))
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
		r.cfg.SendInterrupted = r.cfg.Envoy.Send
		r.restart()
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
		r.cfg.SendInterrupted = r.cfg.Envoy.Send
		r.conversation("ses_tester", testerToken, 0)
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

func TestRestartGivesTheModelThePendingApprovalRetry(t *testing.T) {
	r := newRig(t)
	r.conversation("ses_tester", testerToken, 0)
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Approve the pull request."))
	q := r.only()
	q.State, q.UpdatedAt = store.QuestionGenerating, testNow
	if err := r.st.UpdateQuestion(r.ctx, q, store.QuestionReceived); err != nil {
		t.Fatal(err)
	}
	args := []string{"pr", "review", "7", "-R", "o/r", "--approve", "--body", "Approved.\n\n<!-- legion: {\"session\":\"ses_tester\"} -->"}
	if err := r.st.StartAnswerToolCall(r.ctx, store.AnswerToolCall{Question: q.ID, Seq: 1, Tool: store.ToolGH, Args: args, App: "review", Owner: "o", StartedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	r.tool.err[1] = ghtool.ErrApprovalOutcomeUnknown
	r.restart()
	r.drain()
	if r.answerCount() != 1 || len(r.requests[0].Earlier) != 1 {
		t.Fatalf("answers = %d; want one resumed answer with one earlier call", r.answerCount())
	}
	earlier := r.requests[0].Earlier[0]
	if earlier.Exit != nil || earlier.Result == nil ||
		!strings.Contains(*earlier.Result, "no committed approval") ||
		!strings.Contains(*earlier.Result, "Only the stopped-answer tool may retry this call.") ||
		!strings.Contains(*earlier.Result, "Retry the identical approval") ||
		!strings.Contains(*earlier.Result, "gh pr review <number> -R <owner>/<repo> --approve") ||
		!strings.Contains(*earlier.Result, "without the tool-added Legion footer") {
		t.Fatalf("prior tool result passed to the model = %+v; want an unknown result that tells the model how to retry", earlier.Result)
	}
	stored, ok, err := r.st.AnswerToolCall(r.ctx, q.ID, 1)
	if err != nil || !ok || stored.Exit != nil || stored.Result == nil || *stored.Result != *earlier.Result {
		t.Fatalf("recorded call = %+v, %t, %v; want the same retry guidance, without a success exit", stored, ok, err)
	}
}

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
	if q := r.only(); q.State != store.QuestionReceived || q.ForwardDelivered || r.answerCount() != 0 {
		t.Fatalf("question = %s, delivered %t; want it taken back from the refused forward, nothing answered", q.State, q.ForwardDelivered)
	}
	forwards := func() []string {
		var keys []string
		for _, published := range r.listener.posts() {
			if published.Path == "/v1/messages/publish" {
				keys = append(keys, fmt.Sprint(published.Body["dedupe_key"]))
			}
		}
		return keys
	}
	if got := notices(); len(got) != 0 {
		t.Fatalf("worker lane = %+v while the forward is held; want no notice for a message the listener did not take", got)
	}
	refused := forwards()
	r.held, r.busDown = false, true
	r.drain()
	if q := r.only(); q.ForwardDelivered {
		t.Fatalf("UNKNOWN: the forward was delivered while the listener's bus did not answer, so the 503 tests nothing")
	}
	r.busDown = false
	r.drain()
	q := r.only()
	if !q.ForwardDelivered || len(r.dispatch.posts()) != 0 {
		t.Fatalf("question = %s, delivered %t; want delivered to the agent alone", q.State, q.ForwardDelivered)
	}
	keys := forwards()
	if len(refused) == 0 || len(keys) < len(refused)+2 {
		t.Fatalf("forwards under %v, %d of them refused; want the refused ones, then at least one the 503 met and the delivered one", keys, len(refused))
	}
	base := "legion-answer:" + r.only().ID
	for i, key := range keys {
		want := fmt.Sprintf("%s:r%d", base, min(i, len(refused)))
		if i == 0 {
			want = base
		}
		if key != want {
			t.Fatalf("forwards under %v; want the first under %s, each after a refusal under the count of the refusals before it, and each after the 503 under the key the 503 met", keys, base)
		}
	}
	delivered := keys[len(keys)-1]
	for _, tc := range []struct {
		key string
		own bool
	}{{delivered, true}, {strings.TrimPrefix(delivered, "legion-"), false}} {
		verdict, err := Classify(r.ctx, envoyHandoff(notify.RoleTopicPrefix+string(testerToken), "ses_tester", "evt-forward", tc.key, "A question for the tester"),
			store.AgentConversation{Session: "ses_tester"}, reads{})
		if err != nil || (verdict.Because == "the loop's own answer") != tc.own || (tc.own && verdict.Question != nil) {
			t.Fatalf("a hand-off under %s is classified %+v (%v); want the loop's own forward: %t", tc.key, verdict, err, tc.own)
		}
	}
	publishes := r.listener.posts()
	last := publishes[len(publishes)-1]
	want := workerevent.Event{Kind: workerevent.Notice, Issue: q.Issue, Role: string(claim.RoleTester), Session: "ses_tester",
		Notice: "agent-question", Reason: "question forwarded", TextSHA256: workerevent.TextDigest(forwardedText(t, last))}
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
		if post.Path == "/v1/messages/send" && post.Body["connected_only"] == true {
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

const unreachableURL = "postgres://legion@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"

var cloudSQLDatabase = ompsessions.Database{
	Instance: "example-project:us-central1:example-instance", Name: "legion_sessions", User: "legion-daemon@example-project.iam",
}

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
		stem := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		header := `{"type":"session","version":3,"id":"` + stem[strings.LastIndex(stem, "_")+1:] + `"}` + "\n"
		if _, err := ompsessions.Import(context.Background(), conn, path, []byte(header), at); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	return dsn, dsnFile
}

func postgresRig(t *testing.T, dsnFile string) *rig {
	t.Helper()
	r := newRig(t)
	r.cfg.Answers.ConversationStore.DSNFile = dsnFile
	r.restart()
	return r
}

func (r *rig) rowConversation(session, location string) {
	r.t.Helper()
	if _, err := r.st.RegisterConversation(r.ctx, store.AgentConversation{
		Session: session, Project: project, Issue: "LEGION-9", Role: claim.RoleTester, Token: testerToken,
		Harness: runtime.BackendOmp, Location: location, StartedAt: testNow, RecordedAt: testNow,
	}); err != nil {
		r.t.Fatal(err)
	}
}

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

	t.Run("a session whose row only its name leads to", func(t *testing.T) {
		dsn, dsnFile := sessionTable(t, "legion_answerloop_unlisted_test", map[string]time.Time{older: testNow})
		admin, err := pgx.Connect(context.Background(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close(context.Background())
		if _, err := admin.Exec(context.Background(), "CREATE TABLE public.omp_session_files_ids (path TEXT PRIMARY KEY, session_id TEXT NOT NULL)"); err != nil {
			t.Fatal(err)
		}
		r := newRig(t)
		var logs bytes.Buffer
		r.cfg.Log = slog.New(slog.NewTextHandler(&logs, nil))
		r.cfg.Answers.ConversationStore.DSNFile = dsnFile
		r.restart()
		r.rowConversation(kept, older)
		r.receive(messageHandoff(kept, "m-1", 1, "Why plum?"))
		r.drain()
		if r.answerCount() != 1 || r.requests[0].Store != (answer.Store{DSNFile: dsnFile, SessionFile: older}) {
			t.Fatalf("the engine was handed %+v; want one request for %s", r.requests, older)
		}
		if logged := logs.String(); strings.Count(logged, "level=WARN msg=\"answers: the id table leads to no file of the session, which was found by its name\"") != 1 ||
			!strings.Contains(logged, "session="+kept+" sessionFile="+older) {
			t.Errorf("the loop logged %q; want one warning that names the session and its file", logged)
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

func TestUnderCloudSQLIAMTheSessionLookupOpensSessionTableURLAndHandsTheEngineTheDSNFileUnchanged(t *testing.T) {
	const session = "01a1f5de-4835-7667-b005-e99e3e17edd5"
	row := "/home/legion/.omp/profiles/legion/agent/sessions/--state-workspaces-cybermonklabs-legion-legion-9--/2026-10-26T01-00-00-000Z_" + session + ".jsonl"
	dsn, _ := sessionTable(t, "legion_answerloop_lookup_test", map[string]time.Time{row: testNow})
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

func TestNewTakesEachStoresSettingsAndRefusesEveryOtherCombination(t *testing.T) {
	const dsnFile = "/run/legion/answers/OMP_SESSION_SQL_DSN"
	lookupURL := (&url.URL{Scheme: "postgres", User: url.UserPassword("legion", "hunter2"), Host: "127.0.0.1:5432", Path: "/sessions", RawQuery: "sslmode=disable"}).String()
	const dsnFileSetting, databaseSetting, urlSetting = "Answers.ConversationStore.DSNFile", "Answers.ConversationStore.Database", "SessionTableURL"
	for _, tc := range []struct {
		name     string
		dsnFile  string
		database ompsessions.Database
		url      string
		refusal  []string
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

type interruptedController struct{}

func (interruptedController) PassOn(context.Context, store.AnswerQuestion, Reason, Origin) error {
	return errors.New("interrupted before the controller received the refusal")
}

func TestControllerRetryNeverRepostsATerminalRefusal(t *testing.T) {
	for _, row := range []struct {
		code   string
		status int
		posts  int
		reason Reason
	}{
		{"REPLY_FORBIDDEN", http.StatusForbidden, 1, ReasonPostRefused},
		{"ACTOR_SESSION_MISMATCH", http.StatusForbidden, 1, ReasonPostRefused},
		{"ANSWER_KEY_MISMATCH", http.StatusUnprocessableEntity, 1, ReasonPostRefused},
		{"NOT_FOUND", http.StatusNotFound, 4, ReasonPostNoRoute},
	} {
		t.Run(row.code, func(t *testing.T) {
			r := newRig(t)
			r.conversation("ses_tester", testerToken, 0)
			server := newStandIn(t, func(w http.ResponseWriter, req request) {
				w.Header().Set("Content-Type", "application/json")
				if req.Path == "/api/v1/messages/first/reply" {
					w.WriteHeader(row.status)
					message := "reply refused"
					if row.status == http.StatusNotFound {
						message = "no route for POST " + req.Path
					}
					_, _ = fmt.Fprintf(w, `{"code":%q,"error":%q}`, row.code, message)
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"answer"}`))
			})
			delegated := dispatch.New(server.URL, dispatchtest.Contract, dispatch.BearerTransport("delegated-fixture", nil))
			r.cfg.ReplyDispatch = func(session string) Dispatch {
				if session != "ses_tester" {
					t.Errorf("requested the reply client for %s; want ses_tester", session)
				}
				return delegated
			}
			r.cfg.Sleep = func(context.Context, time.Duration) error { return nil }
			r.restart()
			r.loop.cfg.PassOn = interruptedController{}
			r.receive(messageHandoff("ses_tester", "first", 1, "Which fruit?"))
			r.scheduleOnce()
			q := r.only()
			if q.State != store.QuestionAppended || q.PassReason != string(row.reason) || len(server.posts()) != row.posts {
				t.Fatalf("terminal refusal not recorded before interruption: %s/%s, %d posts", q.State, q.PassReason, len(server.posts()))
			}
			r.restart()
			r.receive(messageHandoff("ses_tester", "second", 1, "Which tree?"))
			r.drain()
			posts := server.posts()
			if len(posts) != row.posts+1 || posts[row.posts].Path != "/api/v1/messages/second/reply" ||
				len(r.rec.passed) != 1 || r.rec.passed[0].Reason != string(row.reason) || r.answerCount() != 2 {
				t.Fatalf("refused answer was posted again or blocked the next question: %s, controller %+v", describe(posts), r.rec.passed)
			}
			if posts := r.dispatch.posts(); len(posts) != 0 {
				t.Fatalf("the shared Dispatch client posted %s after a delegated refusal", describe(posts))
			}
		})
	}
}

func TestDispatchAnswerUsesSavedGrantAfterRestart(t *testing.T) {
	const session = "ses_tester"
	const recipient = "role:legion-legion-legion-9-tester"
	const delivery = "delivery:stored-for-first-holder"
	for _, row := range []struct {
		name, route, id, path, key string
		firstStatus                int
		firstCode                  string
	}{
		{"message", "dispatch.message_reply", "keyed-message", "/api/v1/messages/keyed-message/reply", "7defc5aae505c7851d9d508d4df05eea", http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE"},
		{"mention", "dispatch.comment_reply", "keyed-mention", "/api/v1/comments/keyed-mention/reply", "64d224b9235c2296f1d5d5ca3d423d41", http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE"},
		{"direct", "dispatch.comment_reply", "keyed-direct", "/api/v1/comments/keyed-direct/reply", "96da293bbc02fae859d0ca7f15ecc4cd", http.StatusForbidden, "FORBIDDEN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t)
			r.conversation(session, testerToken, 0)
			var posted atomic.Int32
			server := newStandIn(t, func(w http.ResponseWriter, req request) {
				w.Header().Set("Content-Type", "application/json")
				if posted.Add(1) == 1 {
					w.WriteHeader(row.firstStatus)
					_, _ = fmt.Fprintf(w, `{"code":%q,"error":"the reply route is temporarily unavailable"}`, row.firstCode)
					return
				}
				w.Header().Set("Dispatch-Answer-Replayed", "?1")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":"saved-answer"}`))
			})
			delegated := dispatch.New(server.URL, dispatchtest.Contract, dispatch.BearerTransport("delegated-fixture", nil))
			r.cfg.ReplyDispatch = func(actor string) Dispatch {
				if actor != session {
					t.Errorf("reply client actor = %q, want %q", actor, session)
				}
				return delegated
			}
			r.restart()

			var h intake.Handoff
			switch row.name {
			case "message":
				h = dispatchHandoff(session, frame("message.created", person, new("LEGION-9"),
					map[string]any{"id": row.id, "body": "Which fruit?", "target": recipient},
					map[string]any{"attempt": 2, "mode": "btw"}))
			case "mention":
				h = dispatchHandoff(session, frame("comment.created", person, new("LEGION-9"),
					map[string]any{"id": row.id, "issue_key": "LEGION-9", "body": "@tester which fruit?"},
					map[string]any{"attempt": 2, "mode": "steer", "comment_id": row.id, "target": recipient}))
			case "direct":
				h, _ = directPost(session, "", row.id, 7, 2, "Which fruit?", nil)
			}
			h.Envelope.DedupeKey = "unrelated-forwarding-key"
			h.Envelope.Payload = strings.TrimSuffix(h.Envelope.Payload, "}") +
				fmt.Sprintf(`,"answer_origin":{"recipient":%q,"delivery":%q,"route":%q,"origin":%q}}`, recipient, delivery, row.route, row.id)
			r.receive(h)
			r.scheduleOnce()
			if q := r.only(); q.State != store.QuestionAppended || q.PassReason != "" {
				t.Fatalf("question after Dispatch returned %d %s = %s/%s, want appended for retry",
					row.firstStatus, row.firstCode, q.State, q.PassReason)
			}
			r.restart()
			r.drain()
			posts := server.posts()
			if len(posts) != 2 || len(r.dispatch.posts()) != 0 {
				t.Fatalf("posts = %s, shared posts = %s, want two delegated attempts", describe(posts), describe(r.dispatch.posts()))
			}
			for _, post := range posts {
				if post.Path != row.path || post.Body["answer_recipient"] != recipient ||
					post.Body["answer_delivery"] != delivery || post.Body["answer_key"] != row.key ||
					post.Body["attempt"] != float64(2) || !reflect.DeepEqual(post.Body["actor"], map[string]any{"kind": "session", "id": session}) {
					t.Errorf("keyed POST = %s %+v, want %s and the original grant %s", post.Path, post.Body, row.path, row.key)
				}
				if row.name != "message" && post.Body["target"] != recipient {
					t.Errorf("keyed comment target = %v, want %q", post.Body["target"], recipient)
				}
			}
			if posts[0].Body["body"] != posts[1].Body["body"] || r.only().State != store.QuestionPosted || r.answerCount() != 1 {
				t.Fatalf("the restarted loop did not finish posting the first answer: %s, state %s, model turns %d",
					describe(posts), r.only().State, r.answerCount())
			}
		})
	}
}

func TestDispatchAnswerRejectsUnusableGrant(t *testing.T) {
	for _, value := range []string{
		`null`,
		`{"recipient":"role:tester","route":"dispatch.message_reply","origin":"question"}`,
		`{"recipient":"role:tester","delivery":"delivery:1","route":"dispatch.comment_reply","origin":"question"}`,
		`{"recipient":"role:tester","delivery":"delivery:1","route":"dispatch.message_reply","origin":"another-question"}`,
	} {
		h := messageHandoff("ses_tester", "question", 1, "Which fruit?")
		h.Envelope.Payload = strings.TrimSuffix(h.Envelope.Payload, "}") + `,"answer_origin":` + value + `}`
		if _, err := ReadOrigin(h); err == nil {
			t.Errorf("accepted unusable answer_origin %s", value)
		}
	}
}

func TestDispatchAnswerRejectsAnotherRecipientOfTheSameComment(t *testing.T) {
	h, _ := issueMention("shared-comment")
	h.Envelope.Payload = strings.TrimSuffix(h.Envelope.Payload, "}") +
		`,"answer_origin":{"recipient":"session:ses_tester","delivery":"delivery:2","route":"dispatch.comment_reply","origin":"shared-comment"}}`
	if _, err := ReadOrigin(h); err == nil {
		t.Fatal("accepted a grant for a direct mention of the session in the frame for its role")
	}
}

func TestAReplyARetryMayPostIsKeptForALaterPass(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		kept      bool
		delegated bool
	}{
		{"an expired token", http.StatusUnauthorized, `{"code":"UNAUTHORIZED","error":"the token expired"}`, true, false},
		{"an issue changed since it was read", http.StatusConflict, `{"code":"ISSUE_CHANGED","error":"the issue changed"}`, true, false},
		{"a 400 with no code", http.StatusBadRequest, `<html>Bad Request</html>`, true, false},
		{"an issue Dispatch does not know", http.StatusNotFound, `{"code":"ISSUE_NOT_FOUND","error":"no issue LEGION-9"}`, false, false},
		{"delegated reply outside policy", http.StatusForbidden, `{"code":"DELEGATION_ONLY_TOKEN","error":"the reply is out of scope"}`, false, true},
		{"same policy answer on the standalone client", http.StatusForbidden, `{"code":"DELEGATION_ONLY_TOKEN","error":"the reply is out of scope"}`, true, false},
		{"delegated client during auth rollout", http.StatusForbidden, `{"code":"FORBIDDEN","error":"the proxy does not recognize the token"}`, true, true},
		{"delegated client times out", http.StatusRequestTimeout, `{"code":"DELEGATION_ONLY_TOKEN"}`, true, true},
		{"delegated client throttled", http.StatusTooManyRequests, `{"code":"DELEGATION_ONLY_TOKEN"}`, true, true},
		{"delegated client server error", http.StatusServiceUnavailable, `{"code":"DELEGATION_ONLY_TOKEN"}`, true, true},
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
			if tc.delegated {
				r.cfg.ReplyDispatch = func(string) Dispatch { return r.cfg.Dispatch }
			}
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

func TestAnAnswerToAMessageAtAnEndedAddressIsPostedOnItsComment(t *testing.T) {
	const ended = `{"code":"API_ROUTE_ENDED","error":"this address of Dispatch's API ended"}`
	message := func(issue, target any) intake.Handoff {
		event := person
		var key *string
		if named, ok := issue.(string); ok {
			key = &named
		}
		return dispatchHandoff("ses_tester", frame("message.created", event, key,
			map[string]any{"id": "m-1", "issue_key": issue, "body": "Why plum?", "target": target}, map[string]any{"attempt": 2, "mode": "btw"}))
	}
	for _, tc := range []struct {
		name   string
		asked  intake.Handoff
		target string
	}{
		{"a message to the agent's session", message("LEGION-9", "session:ses_tester"), "session:ses_tester"},
		{"a message to the agent's role", message("LEGION-9", "role:"+string(testerToken)), "role:" + string(testerToken)},
		{"a message on the conversation page", message(nil, "session:ses_tester"), "session:ses_tester"},
		{"a message whose event names no target", message("LEGION-9", nil), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.conversation("ses_tester", testerToken, 0)
			stand := newStandIn(t, func(w http.ResponseWriter, req request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasPrefix(req.Path, "/api/v2/messages/") {
					w.WriteHeader(http.StatusGone)
					_, _ = w.Write([]byte(ended))
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"reply"}`))
			})
			var logs bytes.Buffer
			r.cfg.Log = slog.New(slog.NewJSONHandler(&logs, nil))
			r.cfg.Dispatch = dispatch.New(stand.URL, dispatchtest.Contract, dispatch.BearerTransport("dispatch-token", nil))
			r.restart()
			r.receive(tc.asked)
			r.drain()
			q := r.only()
			agent := map[string]any{"kind": "session", "id": "ses_tester"}
			text := "Plum, from Why plum?\n\n" + intake.AnswerMarker + q.ID + " -->"
			want := []request{{"POST", "/api/v2/messages/m-1/replies", map[string]any{"actor": agent, "attempt": float64(2), "body": text}}}
			if tc.target != "" {
				want = append(want, request{"POST", "/api/v2/comments/m-1/replies",
					map[string]any{"actor": agent, "attempt": float64(2), "target": tc.target, "body": text}})
			}
			if got := stand.posts(); !reflect.DeepEqual(got, want) {
				t.Fatalf("Dispatch posts:\n%s\nwant:\n%s", describe(got), describe(want))
			}
			if tc.target != "" {
				if q.State != store.QuestionPosted || len(r.rec.passed) != 0 {
					t.Fatalf("question = %s, passed on %+v; want it posted and nothing passed on", q.State, r.rec.passed)
				}
				return
			}
			if q.State != store.QuestionDropped || len(r.rec.passed) != 1 || r.rec.passed[0].Reason != string(ReasonPostRefused) {
				t.Fatalf("question = %s, passed on %+v; want it passed on once as post_refused", q.State, r.rec.passed)
			}
			if !strings.Contains(logs.String(), "answer Dispatch message m-1 as a comment: the message's event names no target") {
				t.Fatalf("log = %s; want the message and its missing target named", logs.String())
			}
		})
	}
}

func issueMention(id string) (intake.Handoff, string) {
	return dispatchHandoff("ses_tester", frame("comment.created", person, new("LEGION-9"),
		map[string]any{"id": id, "issue_key": "LEGION-9", "body": "@tester why " + id + "?"},
		map[string]any{"attempt": 1, "mode": "steer", "comment_id": id, "target": "role:" + string(testerToken)})), "/api/v2/comments/" + id + "/replies"
}

func noRouteAsked(id string) (intake.Handoff, string) {
	return directPost("ses_tester", "ses_tester", id, 7, 1, "Why "+id+"?", nil)
}

var jitterEnds = []struct {
	name   string
	factor float64
	wait   func(delay time.Duration) time.Duration
}{
	{"the factor at 0", 0, func(delay time.Duration) time.Duration { return delay * 3 / 4 }},
	{"the factor just under 1", math.Nextafter(1, 0), func(delay time.Duration) time.Duration { return delay * 5 / 4 }},
}

func postsTo(r *rig, path string) int {
	n := 0
	for _, post := range r.dispatch.posts() {
		if post.Path == path {
			n++
		}
	}
	return n
}

func waited(r *rig) []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.waits)
}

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
		{"a message", "/api/v2/messages/m-1/replies", "Why m-1?", messageHandoff("ses_tester", "m-1", 1, "Why m-1?")},
		{"a reply on the agent's ask", "/api/v2/issues/LEGION-9/comments", "Why on the ask?", dispatchHandoff("ses_tester",
			bare("comment.created", person, new("LEGION-9"), map[string]any{"id": "c-1", "issue_key": "LEGION-9", "body": "Why on the ask?", "ask_id": askID}))},
		{"a reply in the agent's thread", "/api/v2/issues/LEGION-9/comments", "Why B?", threadReplyHandoff("ses_tester", "c-3", "Why B?")},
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

func TestAnswerDelegationRefusalPassesOrWakes(t *testing.T) {
	for _, wake := range []bool{false, true} {
		name := "passes and advances the queue"
		if wake {
			name = "wakes a released agent"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			const session, question = "ses_tester", "Why plum?"
			r.conversation(session, testerToken, 0)
			var firstAttempts atomic.Int64
			r.cfg.ReplyDispatch = func(string) Dispatch {
				return dispatch.New(r.dispatch.URL, dispatchtest.Contract, refusedDelegationFixture(func(req *http.Request) (*http.Response, error) {
					if req.URL.Path != "/api/v1/messages/m-1/reply" {
						return http.DefaultTransport.RoundTrip(req)
					}
					firstAttempts.Add(1)
					if wake {
						r.gate.set(r.gate.released, session, true)
					}
					return nil, fmt.Errorf("trade failed: %w", ErrDelegationRefused)
				}))
			}
			r.restart()
			r.receive(messageHandoff(session, "m-1", 1, question))
			if !wake {
				r.receive(messageHandoff(session, "m-2", 1, "Which other fruit?"))
			}
			r.drain()
			questions := r.questions()
			first := questions[QuestionID(project, "dispatch:m-1", string(testerToken))]
			if firstAttempts.Load() != 1 || first.PassReason != string(ReasonPostRefused) {
				t.Fatalf("refused question state=%s, pass_reason=%q after %d attempts; want one attempt and post_refused", first.State, first.PassReason, firstAttempts.Load())
			}
			if wake {
				if first.State != store.QuestionWoken || len(r.rec.passed) != 0 || len(r.rec.wakes) != 1 ||
					r.rec.wakes[0].Key != first.ID || !strings.Contains(r.rec.wakes[0].Text, question) {
					t.Fatalf("question=%s, wakes=%+v, passes=%+v; want one wake carrying the original question", first.State, r.rec.wakes, r.rec.passed)
				}
				return
			}
			second := questions[QuestionID(project, "dispatch:m-2", string(testerToken))]
			if first.State != store.QuestionDropped || len(r.rec.passed) != 1 || r.rec.passed[0].Reason != string(ReasonPostRefused) || second.State != store.QuestionPosted {
				t.Fatalf("first=%s, second=%s, passes=%+v; want first passed on and second posted", first.State, second.State, r.rec.passed)
			}
		})
	}
}

type refusedDelegationFixture func(*http.Request) (*http.Response, error)

func (f refusedDelegationFixture) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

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
		got, want := posted["/api/v2/messages/"+tc.message+"/replies"], tc.text+markOf(tc.message)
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

// The listener's holder changes after the gate check, as the loop loads
// completed tool results. Check the recipient before any post is accepted.
type switchForwardStore struct {
	Store
	switchHolder func()
}

func (s switchForwardStore) AnswerToolCalls(ctx context.Context, question string) ([]store.AnswerToolCall, error) {
	calls, err := s.Store.AnswerToolCalls(ctx, question)
	if err == nil && len(calls) != 0 {
		s.switchHolder()
	}
	return calls, err
}

func TestInterruptedAnswerCannotFollowAChangedRole(t *testing.T) {
	r := newRig(t)
	r.cfg.SendInterrupted = r.cfg.Envoy.Send
	const original, successor = "ses_tester", "ses_successor"
	r.conversation(original, testerToken, 0)
	var switched bool
	r.holder = original
	r.cfg.Store = switchForwardStore{r.st, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if !switched && r.gate.Running(testerToken, original) {
			r.holder, switched = successor, true
		}
	}}
	r.answer = func(req answer.Request) (answer.Reply, error) {
		zero := 0
		if err := r.st.StartAnswerToolCall(r.ctx, store.AnswerToolCall{Question: req.Question.ID, Seq: 1,
			Tool: store.ToolDispatch, Args: []string{"comment", "--issue", "LEGION-12", "--body", "Done."}, StartedAt: testNow}); err != nil {
			t.Error(err)
		}
		if err := r.st.FinishAnswerToolCall(r.ctx, req.Question.ID, 1, "private result 914", &zero, testNow); err != nil {
			t.Error(err)
		}
		r.gate.set(r.gate.started, original, true)
		return answer.Reply{Kind: answer.NotAnswered, Fault: answer.Ended, Calls: 1}, nil
	}
	r.restart()
	r.receive(messageHandoff(original, "m-99", 1, "Private question 914?"))
	r.drain()
	requests := r.listener.posts()
	if !switched || len(requests) == 0 {
		t.Fatal("the forward missed the holder switch")
	}
	for _, req := range requests {
		if req.Path == "/v1/messages/publish" || req.Body["target_session"] == successor {
			t.Fatalf("the successor received the interrupted question and tool result: %v", req.Body["payload"])
		}
		if req.Path != "/v1/messages/send" || req.Body["target_session"] != original || req.Body["connected_only"] != true {
			t.Fatalf("the interrupted question was not bound to the original live session: %+v", req)
		}
	}
	if r.only().ForwardDelivered {
		t.Fatal("the listener refused the former holder but the question was marked delivered")
	}
	r.mu.Lock()
	r.holder = original
	r.mu.Unlock()
	r.restart()
	r.drain()
	posts := r.listener.posts()
	last := posts[len(posts)-1]
	if !r.only().ForwardDelivered || r.answerCount() != 1 || len(posts) != len(requests)+1 || last.Body["target_session"] != original ||
		last.Body["idempotency_key"] != requests[0].Body["idempotency_key"] || !strings.Contains(fmt.Sprint(last.Body["payload"]), "private result 914") ||
		!strings.Contains(fmt.Sprint(last.Body["payload"]), "Private question 914?") {
		t.Fatalf("original forward did not recover once with the same key, question and tools: %s", describe(posts))
	}
	t.Log("successor copies=0, original received question and tool result once after reclaim")
}
