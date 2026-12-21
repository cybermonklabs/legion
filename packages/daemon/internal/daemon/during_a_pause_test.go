package daemon

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// launched is how many launches the runtime took since the rig's stop.
func (r *releasedRig) launched() int {
	return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")) - r.launches
}

// spent is the project's spend on answers today.
func (r *releasedRig) spent() float64 {
	r.t.Helper()
	spent, err := r.st.AnswerSpend(r.ctx, "legion", time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	return spent
}

// resume ends the pause that stopped the implementer as the operator's resume does: the store's
// pause ended, the flag the machines and the loop read cleared, and the machine told the pause has
// ended (projectPause.Resumed).
func (r *releasedRig) resume() {
	r.t.Helper()
	pause, on := r.pause.Paused()
	if !on {
		r.t.Fatal("the rig's project is not paused")
	}
	endLegionPause(r.t, r.pool, pause, time.Now())
	r.refreshPause()
	if err := r.machine.Handle(r.ctx, supervise.ResumePause{Claim: r.token, Pause: pause}); err != nil {
		r.t.Fatalf("tell the implementer the pause ended: %v", err)
	}
	r.loop.Poke()
}

// While the project is paused a question to an agent the pause stopped is answered from its
// conversation and posted where it was asked, and its cost counts in the day's spend; the machine
// launches nothing, no wake row is written, and the controller is told nothing.
func TestDuringAPauseAQuestionToAnAgentThePauseStoppedIsAnsweredPostedAndCounted(t *testing.T) {
	t.Parallel()
	r := newReleasedRig(t, stopByPause)
	pausedAtAnswer := false
	r.answer = func(req answer.Request) answer.Reply {
		pausedAtAnswer = req.Paused != nil && req.Paused()
		return answer.Reply{Kind: answer.Answered, Text: "Answered: " + req.Question.Text, CostUSD: 0.25}
	}
	r.handOff(releasedMessage("m-1", "Why A?"))
	r.work()
	r.wantAnswerSession(releasedSession, r.path)
	posts, sends := r.requests()
	switch {
	case !pausedAtAnswer:
		t.Fatal("the answer request reads the project running; want it paused throughout")
	case len(r.states()) != 1 || r.states()[0] != string(store.QuestionPosted):
		t.Fatalf("questions = %v; want the one posted while paused", r.states())
	case len(posts) != 1 || !strings.HasPrefix(posts[0], "/api/v1/messages/m-1/reply ") || !strings.Contains(posts[0], "Answered: Why A?"):
		t.Fatalf("Dispatch posts = %q; want the answer to the message", posts)
	case len(sends) != 0:
		t.Fatalf("listener requests = %q; want none", sends)
	case r.spent() != 0.25:
		t.Fatalf("the day's spend = %v; want the answer's 0.25", r.spent())
	case r.rows(record.OutboxKindAgentMessage) != 0 || r.rows(record.OutboxKindControllerNotice) != 0 || len(r.passedToController()) != 0:
		t.Fatalf("%d wake rows, %d controller notices, %+v passed to the controller; want none", r.rows(record.OutboxKindAgentMessage),
			r.rows(record.OutboxKindControllerNotice), r.passedToController())
	}
	r.assertStillReleased()
}

// While the project is paused a person's answer to the ask of an agent the pause stopped, which
// also asks it a question, is answered and posted on the ask's thread, and then the one wake row
// carrying the person's answer is written.
// The pause holds that row: the outbox publishes nothing of it and wakes nothing, the machine
// launches nothing and the claim stays released, and the architect and the controller are told
// nothing. Once the project resumes the row wakes the claim and the machine launches it.
func TestDuringAPauseAPersonsAnswerToItsAskWakesTheAgentThePauseStoppedOnlyAfterTheResume(t *testing.T) {
	t.Parallel()
	for _, stop := range []stopBy{stopByPause, stopByIdleRelease} {
		t.Run(string(stop), func(t *testing.T) {
			r := newReleasedRig(t, stop)
			trace := mixedPauseTrace{paused: stop == stopByPause, token: r.token}
			r.answer = func(req answer.Request) answer.Reply {
				trace.answeredWhilePaused = req.Paused != nil && req.Paused()
				return answer.Reply{Kind: answer.Answered, Text: "Answered: " + req.Question.Text, CostUSD: mixedPauseCharge}
			}
			decision := personsAnswer(mixedPauseQuestion)
			r.handOff(decision)
			r.work()
			// Re-offer the original hand-off after its question is posted, but before we
			// wake its worker. This exercises the daemon's existing replay path.
			r.handOff(decision)
			r.work()
			r.wantAnswerSession(releasedSession, r.path)
			if trace.paused {
				if err := r.runner.RunOnce(r.ctx); err != nil {
					t.Fatalf("drain the outbox during the pause: %v", err)
				}
			}
			trace.before = r.mixedPauseStage()
			if trace.paused {
				r.resume()
			}
			if err := r.runner.RunOnce(r.ctx); err != nil {
				t.Fatalf("wake the implementer through the outbox: %v", err)
			}
			generation := r.machine.View().Generation
			if err := r.machine.Handle(r.ctx, supervise.RequestRegister{Claim: r.token, Generation: generation, Session: releasedSession, SessionFile: r.path}); err != nil {
				t.Fatalf("register the woken implementer: %v", err)
			}
			if err := r.machine.Handle(r.ctx, supervise.RequestReady{Claim: r.token, Generation: generation, Session: releasedSession}); err != nil {
				t.Fatalf("ready the woken implementer: %v", err)
			}
			r.publisher.holds(string(r.token), releasedSession)
			r.publisher.holdBy(func() string { return r.machine.Claim().Session })
			r.runner.now = func() time.Time { return time.Now().Add(time.Minute) }
			for i := range 2 {
				if err := r.runner.RunOnce(r.ctx); err != nil {
					t.Fatalf("drain the outbox for the registered worker (%d): %v", i+1, err)
				}
			}
			trace.after = r.mixedPauseStage()
			if err := verifyMixedPause(trace); err != nil {
				t.Fatal(err)
			}
			t.Logf("paused=%t; answer spend %.2f, %d hand-offs and %d worker launches before resume; decision %s delivered once to %s after the wake",
				trace.paused, trace.before.spent, trace.before.handoffs, trace.before.launches, trace.before.queued[0].Decision.ID, trace.after.published[0].holder)
			if trace.paused {
				testMixedPauseControls(t, trace)
			}
		})
	}
}

const (
	mixedPauseQuestion = "Use B. Why did you implement A?"
	mixedPauseDecision = "Selected: B\n\n" + mixedPauseQuestion
	mixedPauseCharge   = 0.25
)

type mixedPauseStage struct {
	paused, released              bool
	posts, sends, states          []string
	published                     []outboxPublish
	queued                        []record.AgentMessage
	attempts, launches, wakes     int
	answers, handoffs, noticeRows int
	spent                         float64
}

type mixedPauseTrace struct {
	token                       claim.Token
	paused, answeredWhilePaused bool
	before, after               mixedPauseStage
}

func (r *releasedRig) mixedPauseStage() mixedPauseStage {
	r.t.Helper()
	posts, sends := r.requests()
	attempts, published := r.publisher.snapshot()
	_, paused := r.pause.Paused()
	var handoffs int
	if err := r.pool.QueryRow(r.ctx, `SELECT deliveries FROM answer_questions WHERE identity = $1`, "dispatch:34").Scan(&handoffs); err != nil {
		r.t.Fatalf("read hand-offs of the original mixed question: %v", err)
	}
	return mixedPauseStage{
		paused: paused, released: r.machine.Claim().Released(), posts: posts, sends: sends,
		states: r.states(), published: published, queued: r.agentMessages(), attempts: attempts,
		launches: r.launched(), wakes: podResumes(r.t, r.pool, releasedIssue), answers: len(r.answered),
		handoffs: handoffs, noticeRows: r.rows(record.OutboxKindNotice) + r.rows(record.OutboxKindControllerNotice), spent: r.spent(),
	}
}

func verifyMixedPause(trace mixedPauseTrace) error {
	before, after := trace.before, trace.after
	switch {
	case len(before.published) != 0:
		return fmt.Errorf("decision delivered before resume: %+v", before.published)
	case before.launches != 0:
		return fmt.Errorf("worker launches before resume = %d; want zero", before.launches)
	case before.paused != trace.paused || trace.answeredWhilePaused != trace.paused || after.paused:
		return fmt.Errorf("pause flags at answer, held outbox, and final drain = %t/%t/%t; want %t/%t/false",
			trace.answeredWhilePaused, before.paused, after.paused, trace.paused, trace.paused)
	case before.attempts != 0 || before.wakes != 0 || !before.released || len(before.queued) != 1:
		return fmt.Errorf("before resume: %d publish attempts, %d wakes, released %t, %d queued decisions; want 0/0/true/1",
			before.attempts, before.wakes, before.released, len(before.queued))
	case len(before.states) != 1 || before.states[0] != string(store.QuestionPosted) ||
		before.answers != 1 || before.handoffs != 2 || len(before.posts) != 1:
		return fmt.Errorf("before resume: question states %v, %d answers on %d hand-offs, Dispatch posts %q; want one posted answer from two hand-offs",
			before.states, before.answers, before.handoffs, before.posts)
	case before.spent != mixedPauseCharge || after.spent != mixedPauseCharge:
		return fmt.Errorf("answer spend before and after resume = %v/%v; want the same positive charge %v",
			before.spent, after.spent, mixedPauseCharge)
	case before.noticeRows != 0 || after.noticeRows != 0 || len(before.sends) != 0 || len(after.sends) != 0:
		return fmt.Errorf("unexpected notice or HTTP relay: before %d/%q, after %d/%q",
			before.noticeRows, before.sends, after.noticeRows, after.sends)
	}
	path, body, _ := strings.Cut(before.posts[0], " ")
	var post struct {
		AskID string `json:"ask_id"`
		Body  string `json:"body"`
		Actor struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
	}
	if path != "/api/v1/issues/"+releasedIssue+"/comments" || json.Unmarshal([]byte(body), &post) != nil ||
		post.AskID != releasedAsk || post.Actor.Kind != "session" || post.Actor.ID != releasedSession ||
		!strings.HasPrefix(post.Body, "Answered: "+mixedPauseDecision+"\n\n<!-- legion-answer:") {
		return fmt.Errorf("Dispatch post = %q; want the mixed question's answer on the original ask", before.posts[0])
	}
	wantDecision := record.AgentMessageDecision{
		ID: "dispatch:34", Asker: "user:" + releasedPerson.ID, Ref: "dispatch://" + releasedIssue + "/ask/" + releasedAsk,
		Text: mixedPauseDecision, Answered: true, AskKind: "question", AskIssue: releasedIssue,
	}
	queued := before.queued[0]
	if queued.Claim != trace.token || queued.Role != claim.RoleImplementer || queued.Session != releasedSession ||
		queued.Decision == nil || *queued.Decision != wantDecision ||
		!strings.Contains(queued.Text, "\n"+wantDecision.Text+"\n\nThe Legion daemon already answered the question in this message") ||
		!strings.HasSuffix(queued.Text, "do not answer it again.") {
		return fmt.Errorf("queued wake payload = %s, decision %+v; want the original decision for %s annotated as answered",
			queued.Text, queued.Decision, trace.token)
	}
	if after.answers != before.answers || after.handoffs != before.handoffs ||
		len(after.posts) != 1 || after.posts[0] != before.posts[0] ||
		len(after.states) != 1 || after.states[0] != string(store.QuestionPosted) {
		return fmt.Errorf("answered question changed after resume: %d answers, %d hand-offs, posts %q, states %v",
			after.answers, after.handoffs, after.posts, after.states)
	}
	for _, delivery := range after.published {
		if strings.Contains(delivery.message, mixedPauseQuestion) &&
			!strings.Contains(delivery.message, "already answered the question in this message") {
			return fmt.Errorf("answered question was delivered again: %q", delivery.message)
		}
	}
	if len(after.published) != 1 {
		return fmt.Errorf("decision deliveries after resume = %d; want one", len(after.published))
	}
	delivery := after.published[0]
	payload, _ := delivery.payload.(string)
	if delivery.topic != notify.RoleTopicPrefix+string(trace.token) || delivery.holder != releasedSession ||
		delivery.message != queued.Text || payload != queued.Text {
		return fmt.Errorf("delivered %+v; want the exact queued decision for %s on its role topic", delivery, releasedSession)
	}
	if after.attempts != 1 || after.launches != 1 || after.wakes != 1 || after.released || len(after.queued) != 0 {
		return fmt.Errorf("after resume: %d publish attempts, %d launches, %d wakes, released %t, %d queued decisions; want 1/1/1/false/0",
			after.attempts, after.launches, after.wakes, after.released, len(after.queued))
	}
	return nil
}

// Plant each fault in its own copy of the observed pause trace, not in the real outbox.
// The positive and the four controls use the same verifier.
func testMixedPauseControls(t *testing.T, observed mixedPauseTrace) {
	t.Helper()
	for _, tc := range []struct {
		name, want string
		plant      func(*mixedPauseTrace)
	}{
		{
			name: "early decision delivery", want: "decision delivered before resume",
			plant: func(trace *mixedPauseTrace) {
				trace.before.published = []outboxPublish{trace.after.published[0]}
				trace.before.attempts++
			},
		},
		{
			name: "decision delivered twice after resume", want: "decision deliveries after resume = 2",
			plant: func(trace *mixedPauseTrace) {
				trace.after.published = append([]outboxPublish{trace.after.published[0]}, trace.after.published...)
				trace.after.attempts++
			},
		},
		{
			name: "worker starts during pause", want: "worker launches before resume = 1",
			plant: func(trace *mixedPauseTrace) {
				trace.before.launches++
			},
		},
		{
			name: "answered question delivered again", want: "answered question was delivered again",
			plant: func(trace *mixedPauseTrace) {
				repeated := trace.after.published[0]
				repeated.message = mixedPauseQuestion
				repeated.payload = mixedPauseQuestion
				trace.after.published = append([]outboxPublish{repeated}, trace.after.published...)
				trace.after.attempts++
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planted := observed
			tc.plant(&planted)
			err := verifyMixedPause(planted)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the live verifier rejected the planted trace with %v; want %q", err, tc.want)
			}
			t.Logf("planted fault rejected: %v", err)
		})
	}
}
