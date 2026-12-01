package api

import (
	"cmp"
	"context"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// going_quick.go holds the bounds of the two model calls that stay in the server and out of the
// agent's runs (R15): the short answer of R3, which streams as the person types, and Jev's choice
// of R2, which its run asks first. Both are one going_requests row with its going_events, which
// startGoingRun answers, and each is bounded so that typing cannot take the server's memory or
// the chat model's quota (R16; section 5 of the background-runs design).
//
// The short answer is one request of one person: a loop of at most contracts.GoingModelCallMax
// (4) model calls, its searches and reads between them. Its bounds are:
//
//   - one in flight for each person: a newer question of the same credential ends the one before
//     it with ANSWER_SUPERSEDED, as its author's cancel ends it with ANSWER_STOPPED
//     (cancelGoingRequest), so a keystroke stops the answer to the words before it and every
//     reader of that answer's stream is told so at once;
//   - goingQuickSlots at once in this server: the next waits for a free slot, within its window;
//   - each model call's stream read through going's 4 MiB limit (answerStreamLimit), past which
//     that call fails the answer, and Jev's answer through agentloop's own limit of a decision;
//   - goingQuickTime, 20 minutes from the POST, for the whole loop - every call, search and read
//     of it together: the time contracts.GoingModelCallMax model calls of a background run may
//     take (going/agent's five minutes for one model call), which no card a person waits on
//     meets. Its end ends a run nobody stopped with the code of what the run waits on then:
//     ANSWER_DID_NOT_ARRIVE where a model call waits on its reply, and SERVER_BUSY where none
//     does - the run waits for a slot or on the pacer, a read the model asked for runs out of
//     time, or the window is spent before the run's next model call;
//   - the server's shutdown, which ends each one in flight with SERVER_RESTARTED rather than
//     wait out its window (endGoingRunsAtShutdown);
//   - 25% of the chat model's quota, which the answerer paces its calls to (going's
//     answerQuotaShare), the agent pacing its runs to the other 75%; a call the pacer cannot fit
//     into what is left of the window is never sent, and the run ends SERVER_BUSY, as it does
//     where the model service answered a 429 that agentloop did not or could not wait out.

// goingQuickSlots is how many short answers this server answers at once.
const goingQuickSlots = 32

// goingQuickTime is how long one short answer may take, from the POST that asked it: its
// record's window (going_requests.ends_at), contracts.GoingRunWindow unless the server's
// Deps.GoingRunWindow sets another (cmd/dispatch: DISPATCH_GOING_RUN_WINDOW).
func (s *server) goingQuickTime() time.Duration {
	return cmp.Or(s.deps.GoingRunWindow, contracts.GoingRunWindow)
}

// goingQuick is this server's bounds of its short answers: their slots, and the turn of each
// person with a question in flight. Its zero value is ready.
type goingQuick struct {
	once  sync.Once
	slots chan struct{}
	mu    sync.Mutex
	turns map[string]*goingQuickTurn
}

// goingQuickTurn is one question's turn as its person's one question in flight: its context
// ends once a newer question of the person takes the turn, or once the question leaves it.
type goingQuickTurn struct {
	person string
	ctx    context.Context
	end    context.CancelFunc
}

// init makes the slots and the turns, once.
func (q *goingQuick) init() {
	q.once.Do(func() {
		q.slots = make(chan struct{}, goingQuickSlots)
		q.turns = map[string]*goingQuickTurn{}
	})
}

// take makes a new turn person's one question in flight, ending the turn of the question before
// it, and answers the new turn.
func (q *goingQuick) take(person string) *goingQuickTurn {
	q.init()
	turn := &goingQuickTurn{person: person}
	turn.ctx, turn.end = context.WithCancel(context.Background())
	q.mu.Lock()
	before := q.turns[person]
	q.turns[person] = turn
	q.mu.Unlock()
	if before != nil {
		before.end()
	}
	return turn
}

// leave ends turn, whose question is over, and frees its person's turn unless a newer question
// took it.
func (q *goingQuick) leave(turn *goingQuickTurn) {
	q.init()
	q.mu.Lock()
	if q.turns[turn.person] == turn {
		delete(q.turns, turn.person)
	}
	q.mu.Unlock()
	turn.end()
}

// slot waits for one of the server's slots until ctx ends, and answers its release; false where
// ctx ended first.
func (q *goingQuick) slot(ctx context.Context) (func(), bool) {
	q.init()
	select {
	case q.slots <- struct{}{}:
		return func() { <-q.slots }, true
	case <-ctx.Done():
		return nil, false
	}
}

// goingQuickPerson is the key a question's author is one person by: the credential's kind and
// id, and the person and the workload it names, which model.Actor.SameCredential compares.
func goingQuickPerson(author model.Actor) string {
	var owner, service string
	if author.Owner != nil {
		owner = *author.Owner
	}
	if author.Service != nil {
		service = *author.Service
	}
	return strings.Join([]string{author.Kind, author.ID, owner, service}, "\x00")
}
