package answerloop

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/notify/rolestandin"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type throughService struct {
	Envoy
	service *rolestandin.Service
}

func (e throughService) Publish(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return e.service.Client().Publish(ctx, topic, message, payload, key)
}

type onReceived struct {
	Store
	then func()
}

func (s *onReceived) UpdateQuestion(ctx context.Context, q store.AnswerQuestion, from ...store.QuestionState) error {
	err := s.Store.UpdateQuestion(ctx, q, from...)
	if q.State == store.QuestionReceived {
		s.then()
	}
	return err
}

type forwardRig struct {
	*rig
	service *rolestandin.Service
	lane    struct {
		sync.Mutex
		events []workerevent.Event
	}
}

func newForwardRig(t *testing.T, reply rolestandin.Reply) *forwardRig {
	t.Helper()
	r := &forwardRig{rig: newRig(t)}
	r.st.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
		r.lane.Lock()
		defer r.lane.Unlock()
		r.lane.events = append(r.lane.events, event)
		return nil
	})
	r.service = rolestandin.New(t, project, reply)
	r.cfg.Envoy = throughService{r.cfg.Envoy, r.service}
	r.restart()
	r.conversation("ses_tester", testerToken, 0)
	r.gate.set(r.gate.running, "ses_tester", true)
	r.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
	r.scheduleOnce()
	return r
}

func (r *forwardRig) told() []string {
	r.lane.Lock()
	defer r.lane.Unlock()
	var sessions []string
	for _, event := range r.lane.events {
		sessions = append(sessions, event.Session)
	}
	return sessions
}

func (r *forwardRig) passes() []passed {
	r.rec.mu.Lock()
	defer r.rec.mu.Unlock()
	return slices.Clone(r.rec.passed)
}

func (r *forwardRig) wantOneSend(when string) {
	r.t.Helper()
	if keys := r.service.Keys(); len(keys) != 1 {
		r.t.Fatalf("%s the question went out under %v, want one send", when, keys)
	}
}

func TestAForwardHasTheOutcomeOfTheTable(t *testing.T) {
	delivered := rolestandin.Delivers("ses_tester", 0)
	unavailable := rolestandin.Example("unavailable")
	for _, tc := range []struct {
		reply  rolestandin.Reply
		newKey bool
	}{
		{rolestandin.Example("refused as unclaimed"), true},
		{rolestandin.Lapsed("ses_deleted", native.HolderGone), true},
		{rolestandin.Lapsed("ses_silent", native.HolderUnresponsive), true},
		{rolestandin.Example("refused as forbidden_mode"), true},
		{rolestandin.Example("refused as too_large"), true},
		{rolestandin.Example("refused as forbidden_caller"), true},
		{rolestandin.Example("refused as topic_not_in_project"), true},
		{rolestandin.Example("refused as key_taken"), true},
		{rolestandin.Example("refused for a reason that this build does not know"), true},
		{rolestandin.Reply{Name: "the error 400", Code: 400}, true},
		{rolestandin.Reply{Name: "the error 403", Code: 403}, true},
		{rolestandin.Reply{Name: "the error 409", Code: 409}, true},
		{rolestandin.Reply{Name: "the error 500", Code: 500}, false},
		{unavailable, false},
		{rolestandin.Example("unavailable while the message may be stored"), false},
		{rolestandin.Example("unavailable to a sender past its rate"), false},
		{rolestandin.Reply{Name: "an answer that cannot be read", Answer: unavailable.Answer, Unheard: true}, false},
		{rolestandin.Reply{Name: "no answer", Silent: true}, false},
	} {
		t.Run(tc.reply.Name, func(t *testing.T) {
			r := newForwardRig(t, tc.reply)
			waits := store.QuestionForwarded
			if tc.newKey {
				waits = store.QuestionReceived
			}
			if q := r.only(); q.State != waits || q.ForwardDelivered || len(r.told()) != 0 || r.answerCount() != 0 {
				t.Fatalf("after the answer the question is %s, delivered %t, told %v, answered %d times; want it to wait as %s", q.State, q.ForwardDelivered, r.told(), r.answerCount(), waits)
			}
			held := len(r.service.Keys())
			r.restart()
			r.service.Answers(delivered)
			r.drain()
			var want []string
			for sends := range held + 1 {
				if !tc.newKey {
					sends = 0
				}
				want = append(want, record.AfterRefusals(record.AnswerKeyPrefix+r.only().ID, sends))
			}
			if keys := r.service.Keys(); held == 0 || !slices.Equal(keys, want) {
				t.Fatalf("the question went out under %v, want %v", keys, want)
			}
			if q := r.only(); !q.ForwardDelivered || !slices.Equal(r.told(), []string{"ses_tester"}) {
				t.Fatalf("the question is %s, delivered %t, told %v; want it delivered to ses_tester", q.State, q.ForwardDelivered, r.told())
			}
		})
	}

	t.Run("delivered", func(t *testing.T) {
		r := newForwardRig(t, delivered)
		r.drain()
		r.wantOneSend("after delivered")
		if q := r.only(); !q.ForwardDelivered || !slices.Equal(r.told(), []string{"ses_tester"}) {
			t.Fatalf("the question is %s, delivered %t, told %v; want it delivered to ses_tester", q.State, q.ForwardDelivered, r.told())
		}
	})

	for _, tc := range []struct {
		name string
		seen uint64
		told []string
	}{
		{"delivered to an earlier holder", 7, nil},
		{"control: delivered to the holder that the daemon has seen", 6, []string{"ses_tester"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newForwardRig(t, unavailable)
			logs := &testlog.Buffer{}
			r.cfg.Log = slog.New(slog.NewTextHandler(logs, nil))
			r.restart()
			epoch := func(sql string, args ...any) (epoch int64) {
				t.Helper()
				if err := r.st.Pool().QueryRow(t.Context(), sql, args...).Scan(&epoch); err != nil {
					t.Fatal(err)
				}
				return epoch
			}
			epoch(`insert into role_epochs (role, epoch) values ($1, $2) returning epoch`, string(testerToken), int64(tc.seen))
			r.service.Answers(rolestandin.Delivers("ses_tester", 6))
			r.drain()
			sends := len(r.service.Keys())
			r.restart()
			r.drain()
			if again := len(r.service.Keys()); !r.only().ForwardDelivered || again != sends || sends != 2 {
				t.Fatalf("the question is delivered: %t after %d sends and %d more, want it finished with the second", r.only().ForwardDelivered, sends, again-sends)
			}
			if told := r.told(); !slices.Equal(told, tc.told) {
				t.Fatalf("the worker lane says that %v have the question, want %v", told, tc.told)
			}
			if lines := strings.Count(logs.String(), supersededForwardLine); lines != map[bool]int{true: 1}[tc.told == nil] {
				t.Fatalf("the log says %d times that the record is left out, want it once and only for the earlier holder", lines)
			}
			if got := epoch(`select epoch from role_epochs where role = $1`, string(testerToken)); got != int64(tc.seen) {
				t.Fatalf("the highest epoch of the role is %d, want %d", got, tc.seen)
			}
		})
	}

	t.Run("stored", func(t *testing.T) {
		r := newForwardRig(t, rolestandin.Example("stored"))
		r.gate.set(r.gate.running, "ses_tester", false)
		r.restart()
		r.drain()
		r.wantOneSend("after stored")
		if q := r.only(); !q.ForwardDelivered || r.answerCount() != 0 || len(r.passes()) != 0 {
			t.Fatalf("the question is %s, delivered %t, answered %d times, passed on %v; want it done", q.State, q.ForwardDelivered, r.answerCount(), r.passes())
		}
		if told := strings.Join(r.told(), ""); told != "" {
			t.Fatalf("the worker lane says that %s has the question, want nobody", told)
		}
	})

	ended := rolestandin.Example("ended as expired")
	wantPassedOn := func(r *forwardRig) {
		r.t.Helper()
		r.wantOneSend("after ended")
		if q, passes := r.only(), r.passes(); q.State != store.QuestionPassedOn || len(passes) != 1 || passes[0].Reason != string(ReasonNotAnswered) || r.answerCount() != 0 || len(r.told()) != 0 {
			r.t.Fatalf("the question is %s, passed on %v, answered %d times, told %v; want it passed on once and told to nobody", q.State, passes, r.answerCount(), r.told())
		}
	}
	t.Run("ended while the agent runs", func(t *testing.T) {
		r := newForwardRig(t, ended)
		r.drain()
		wantPassedOn(r)
	})

	t.Run("ended while the agent runs, and the daemon stops before the question is passed on", func(t *testing.T) {
		r := newForwardRig(t, unavailable)
		r.cfg.Store = &failMark{Store: r.st, state: store.QuestionPassedOn}
		r.restart()
		r.service.Answers(ended)
		r.scheduleOnce()
		sends := len(r.service.Keys())
		r.restart()
		r.drain()
		if again := len(r.service.Keys()); again != sends || r.only().State != store.QuestionPassedOn {
			t.Fatalf("after the restart the question went out %d times more and is %s, want it passed on with no send", again-sends, r.only().State)
		}
	})

	t.Run("ended once the agent has stopped", func(t *testing.T) {
		r := newForwardRig(t, unavailable)
		r.service.Answers(ended)
		r.service.OnAnswer(func(rolestandin.Reply) { r.gate.set(r.gate.running, "ses_tester", false) })
		r.drain()
		if keys := r.service.Keys(); len(keys) != 2 || keys[0] != keys[1] {
			t.Fatalf("the question went out under %v, want once before the end and once with it", keys)
		}
		if q := r.only(); q.State != store.QuestionPosted || r.answerCount() != 1 || len(r.told()) != 0 {
			t.Fatalf("the question is %s, answered %d times, told %v; want the loop's own answer", q.State, r.answerCount(), r.told())
		}
	})

	t.Run("ended once the agent has stopped, and it runs again before the loop answers", func(t *testing.T) {
		r := newForwardRig(t, unavailable)
		r.answer = func(answer.Request) (answer.Reply, error) {
			t.Error("the loop answers for an agent that runs")
			return answer.Reply{}, nil
		}
		r.service.Answers(ended)
		r.service.OnAnswer(func(rolestandin.Reply) { r.gate.set(r.gate.running, "ses_tester", false) })
		r.cfg.Store = &onReceived{Store: r.st, then: func() { r.gate.set(r.gate.running, "ses_tester", true) }}
		r.restart()
		r.drain()
		if keys := r.service.Keys(); len(keys) != 2 {
			t.Fatalf("the question went out under %v, want no send after the one that ended", keys)
		}
		if q := r.only(); q.State != store.QuestionPassedOn || len(r.passes()) != 1 {
			t.Fatalf("the question is %s, passed on %v; want it passed on once", q.State, r.passes())
		}
	})

	t.Run("no answer, and then a restart with the other setting", func(t *testing.T) {
		for _, toService := range []bool{true, false} {
			r := newForwardRig(t, unavailable)
			if toService {
				r = &forwardRig{rig: newRig(t)}
				r.busDown = true
				r.conversation("ses_tester", testerToken, 0)
				r.gate.set(r.gate.running, "ses_tester", true)
				r.receive(messageHandoff("ses_tester", "m-1", 1, "Why plum?"))
				r.scheduleOnce()
				r.service = rolestandin.New(t, project, delivered)
				r.cfg.Envoy = throughService{r.cfg.Envoy, r.service}
			} else {
				r.cfg.Envoy = r.cfg.Envoy.(throughService).Envoy
				r.holder = "ses_tester"
			}
			r.restart()
			r.drain()
			var onListener []rolestandin.Send
			for _, post := range r.listener.posts() {
				if post.Path == "/v1/messages/publish" {
					said := func(field string) string { return post.Body[field].(string) }
					onListener = append(onListener, rolestandin.Send{Topic: said("topic"), Message: rolecaller.OneLineSummary(said("message")),
						Payload: said("payload"), Key: said("dedupe_key")})
				}
			}
			onService, key := r.service.Sends(), record.AnswerKeyPrefix+r.only().ID
			if len(onListener) != 1 || onListener[0].Key != key || !slices.Equal(onListener, onService) || !r.only().ForwardDelivered {
				t.Fatalf("to the role service %t: the listener got %+v and the role service %+v, delivered %t; want one send each with the id %s and one text, and the question delivered",
					toService, onListener, onService, r.only().ForwardDelivered, key)
			}
		}
	})
}

func TestTheLoopAnswersNoQuestionThatTheAgentMayHave(t *testing.T) {
	const call = "https://github.com/o/r/pull/7#issuecomment-1"
	for _, taken := range []rolestandin.Reply{rolestandin.Example("stored"), rolestandin.Delivers("ses_tester", 0)} {
		stopsUnheard := func(t *testing.T) *forwardRig {
			t.Helper()
			unheard := taken
			unheard.Unheard = true
			r := newForwardRig(t, unheard)
			if q := r.only(); q.State != store.QuestionForwarded || q.ForwardDelivered || len(r.service.Sends()) != 1 {
				t.Fatalf("the question is %s, delivered %t, after %d sends; want one send with no answer that the daemon can read", q.State, q.ForwardDelivered, len(r.service.Sends()))
			}
			r.gate.set(r.gate.running, "ses_tester", false)
			r.service.Answers(taken)
			return r
		}
		t.Run(taken.Name+", and the agent comes back once the loop had time to answer", func(t *testing.T) {
			r := stopsUnheard(t)
			r.drain()
			r.gate.set(r.gate.running, "ses_tester", true)
			r.drain()
			if posts := r.dispatch.posts(); r.answerCount() != 0 || len(posts) != 0 || !r.only().ForwardDelivered {
				t.Fatalf("the agent has the question and is to answer it, and the loop answered it %d times and posted %s; the question is %s, delivered %t; want it left to the agent",
					r.answerCount(), describe(posts), r.only().State, r.only().ForwardDelivered)
			}
		})
		t.Run(taken.Name+", and the agent comes back while the loop answers", func(t *testing.T) {
			r := stopsUnheard(t)
			ran := 0
			r.answer = func(req answer.Request) (answer.Reply, error) {
				ran++
				exit := 0
				if err := r.st.StartAnswerToolCall(r.ctx, store.AnswerToolCall{Question: req.Question.ID, Seq: 1, Tool: store.ToolGH, Args: []string{"pr", "comment", "7", "--body", "Done."},
					App: "review", Owner: "o", StartedAt: testNow}); err != nil {
					t.Error(err)
				}
				if err := r.st.FinishAnswerToolCall(r.ctx, req.Question.ID, 1, call, &exit, testNow); err != nil {
					t.Error(err)
				}
				r.gate.set(r.gate.running, "ses_tester", true)
				return answer.Reply{Kind: answer.NotAnswered, Fault: answer.Ended, Calls: 1, CostUSD: 0.1}, nil
			}
			r.drain()
			kept := map[string]string{}
			for _, send := range r.service.Sends() {
				if _, repeated := kept[send.Key]; !repeated {
					kept[send.Key] = send.Payload
				}
			}
			for key, text := range kept {
				if ran != 0 && !strings.Contains(text, call) {
					t.Errorf("the loop ran %d call, and the agent reads under %s a text that does not name it: %s", ran, key, text)
				}
			}
			if !r.only().ForwardDelivered {
				t.Fatalf("the question is %s, delivered %t; want it with the agent", r.only().State, r.only().ForwardDelivered)
			}
		})
	}
	t.Run("nobody knows, and then nothing is stored", func(t *testing.T) {
		r := newForwardRig(t, rolestandin.Example("unavailable while the message may be stored"))
		r.gate.set(r.gate.running, "ses_tester", false)
		r.drain()
		if q := r.only(); q.State != store.QuestionForwarded || r.answerCount() != 0 {
			t.Fatalf("while nobody knows whether the agent has the question, it is %s and answered %d times; want it to wait", q.State, r.answerCount())
		}
		r.service.Answers(rolestandin.Lapsed("ses_tester", native.HolderGone))
		r.drain()
		if posts := r.dispatch.posts(); r.only().State != store.QuestionPosted || r.answerCount() != 1 || len(posts) != 1 {
			t.Fatalf("the agent has no such question, and the loop answered it %d times and posted %s; the question is %s; want one answer of the loop", r.answerCount(), describe(posts), r.only().State)
		}
	})
}
