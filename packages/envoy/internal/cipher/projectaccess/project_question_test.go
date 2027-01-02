package projectaccess_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

// projectWrites counts the writes of whether a person may see a project.
type projectWrites struct {
	projectaccess.Keeper
	writes atomic.Int32
}

func (k *projectWrites) KeepProjectStanding(ctx context.Context, person, project string, standing store.ProjectStanding, counts accesscount.Counts) error {
	k.writes.Add(1)
	return k.Keeper.KeepProjectStanding(ctx, person, project, standing, counts)
}

type projectAnswer struct {
	answer projectaccess.Answer
	err    error
}

// heldQuestion is a broker whose next question about PRIV reaches Dispatch, which makes its answer and keeps
// it back until release.
type heldQuestion struct {
	*keptRig
	dispatch *projectaccesstest.Server
	keeper   *projectWrites
	st       *store.Store
	entered  chan struct{}
	release  func()
	joined   chan struct{}
}

func newHeldQuestion(t *testing.T) *heldQuestion {
	t.Helper()
	st := storetest.Open(t)
	h := &heldQuestion{
		dispatch: projectaccesstest.NewServer(t, keptProjects(), keptKinds()), keeper: &projectWrites{Keeper: st}, st: st,
		entered: make(chan struct{}), joined: make(chan struct{}, 16),
	}
	h.keptRig = keepingClientOf(h.dispatch, h.keeper)
	_, fault, _ := strings.Cut(t.Name(), "/fault_")
	fault, _, _ = strings.Cut(fault, "/")
	projectaccess.SetFault(h.client, fault)
	projectaccess.SetJoined(h.client, func() { h.joined <- struct{}{} })
	held := make(chan struct{})
	h.release = sync.OnceFunc(func() { close(held) })
	t.Cleanup(h.release)
	h.dispatch.WhileOnItsWay("PRIV", func() {
		close(h.entered)
		<-held
	})
	return h
}

func (h *heldQuestion) ask(ctx context.Context) <-chan projectAnswer {
	answered := make(chan projectAnswer, 1)
	go func() {
		answer, err := h.client.Access(ctx, "PRIV", keptAda)
		answered <- projectAnswer{answer, err}
	}()
	return answered
}

// begin asks the question that Dispatch keeps back.
func (h *heldQuestion) begin(ctx context.Context, t *testing.T) <-chan projectAnswer {
	t.Helper()
	answered := h.ask(ctx)
	testwait.Receive(t, "the first question to reach Dispatch", h.entered)
	return answered
}

func (h *heldQuestion) join(ctx context.Context, t *testing.T) <-chan projectAnswer {
	t.Helper()
	answered := h.ask(ctx)
	h.awaitJoined(t, 1)
	return answered
}

func (h *heldQuestion) awaitJoined(t *testing.T, more int) {
	t.Helper()
	testwait.Until(t, "the callers to join the question on its way, or to ask Dispatch themselves", func() (int, bool) {
		for more > 0 {
			select {
			case <-h.joined:
				more--
			default:
				return more, h.dispatch.ProjectCalls() > 1
			}
		}
		return 0, true
	})
}

func (h *heldQuestion) asked(t *testing.T, want int) {
	t.Helper()
	if calls := h.dispatch.ProjectCalls(); calls != want {
		t.Errorf("Dispatch was asked about the project %d times; want %d", calls, want)
	}
}

func TestConcurrentAsksForOneProjectShareOneCall(t *testing.T) {
	for _, fault := range []string{"none", "alone", "loss", "status", "each", "asker"} {
		t.Run("fault_"+fault, func(t *testing.T) {
			t.Parallel()
			runTestConcurrentAsksForOneProjectShareOneCall(t)
		})
	}
}

func runTestConcurrentAsksForOneProjectShareOneCall(t *testing.T) {
	h := newHeldQuestion(t)
	answers := []<-chan projectAnswer{h.begin(t.Context(), t)}
	for range 7 {
		answers = append(answers, h.ask(t.Context()))
	}
	h.awaitJoined(t, 7)
	h.release()
	for _, answered := range answers {
		if got := testwait.Receive(t, "the answer of each caller", answered); got.err != nil || !got.answer.Visible {
			t.Errorf("one of eight callers at once got %+v, %v; want that ada sees PRIV", got.answer, got.err)
		}
	}
	h.asked(t, 1)
	if writes := h.keeper.writes.Load(); writes != 1 {
		t.Errorf("the answer that eight callers share was stored %d times; want once", writes)
	}
}

// TestAProjectQuestionFromBeforeTheLossAnswersNobodyAfterIt has ada lose the project after Dispatch made its
// answer, which still shows it to her, and before that answer arrives.
func TestAProjectQuestionFromBeforeTheLossAnswersNobodyAfterIt(t *testing.T) {
	for _, fault := range []string{"none", "alone", "loss", "status", "each", "asker"} {
		t.Run("fault_"+fault, func(t *testing.T) {
			t.Parallel()
			runTestAProjectQuestionFromBeforeTheLossAnswersNobodyAfterIt(t)
		})
	}
}

func runTestAProjectQuestionFromBeforeTheLossAnswersNobodyAfterIt(t *testing.T) {
	request := func(ctx context.Context) context.Context { return ctx }
	for _, row := range []struct {
		name          string
		before, after int
		within        func(context.Context) context.Context
		visible       bool
		calls         int
	}{
		{name: "a request that joined before the loss", before: 1, within: request, visible: true, calls: 1},
		{name: "a request that joined after it", after: 1, within: request, calls: 2},
		{name: "a trade that joined after it", after: 1, within: accesscount.Track, calls: 2},
		{name: "requests that joined after it share the next question too", after: 5, within: request, calls: 2},
		{name: "trades that joined after it share the next question too", after: 5, within: accesscount.Track, calls: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHeldQuestion(t)
			first := h.begin(t.Context(), t)
			var answers []<-chan projectAnswer
			for range row.before {
				answers = append(answers, h.join(row.within(t.Context()), t))
			}
			h.dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: keptCarol})
			loses(t.Context(), t, h.st, wire.AccessLoss{Person: keptAda, Project: "PRIV"})
			for range row.after {
				answers = append(answers, h.join(row.within(t.Context()), t))
			}
			h.release()
			if got := testwait.Receive(t, "the first caller's answer", first); got.err != nil || !got.answer.Visible {
				t.Errorf("the caller from before the loss got %+v, %v; want the answer from before it", got.answer, got.err)
			}
			for _, answered := range answers {
				if got := testwait.Receive(t, "the answer of who joined", answered); got.err != nil || got.answer.Visible != row.visible {
					t.Errorf("who joined got %+v, %v; want visible %t", got.answer, got.err, row.visible)
				}
			}
			h.asked(t, row.calls)
		})
	}
}

func TestAProjectQuestionFromBeforeTheStatusIsNoProofOfMembership(t *testing.T) {
	for _, fault := range []string{"none", "alone", "loss", "status", "each", "asker"} {
		t.Run("fault_"+fault, func(t *testing.T) {
			t.Parallel()
			runTestAProjectQuestionFromBeforeTheStatusIsNoProofOfMembership(t)
		})
	}
}

func runTestAProjectQuestionFromBeforeTheStatusIsNoProofOfMembership(t *testing.T) {
	h := newHeldQuestion(t)
	first := h.begin(t.Context(), t)
	h.clock.advance(time.Second)
	statusAskedAt := h.clock.read()
	h.dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: keptCarol})
	member := make(chan error, 1)
	go func() {
		_, err := projectaccess.SecretMembershipAsOf(t.Context(), h.client, keptAda, "PRIV", statusAskedAt)
		member <- err
	}()
	h.awaitJoined(t, 1)
	h.release()
	if got := testwait.Receive(t, "the first caller's answer", first); got.err != nil || !got.answer.Visible {
		t.Errorf("the caller who asked before the status got %+v, %v; want the answer from then", got.answer, got.err)
	}
	if err := testwait.Receive(t, "the check of the membership", member); !errors.Is(err, projectaccess.ErrNotVisible) {
		t.Errorf("the membership as of a status read after the question = %v; want that ada does not see PRIV", err)
	}
	h.asked(t, 2)
}

func TestACallerWhoseTimeEndsLeavesTheProjectQuestionToTheOthers(t *testing.T) {
	for _, fault := range []string{"none", "alone", "loss", "status", "each", "asker"} {
		t.Run("fault_"+fault, func(t *testing.T) {
			t.Parallel()
			runTestACallerWhoseTimeEndsLeavesTheProjectQuestionToTheOthers(t)
		})
	}
}

func runTestACallerWhoseTimeEndsLeavesTheProjectQuestionToTheOthers(t *testing.T) {
	for name, firstLeaves := range map[string]bool{"who asked it leaves": true, "who joined it leaves": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHeldQuestion(t)
			leaving, leave := context.WithCancel(t.Context())
			defer leave()
			var left, stayed <-chan projectAnswer
			if firstLeaves {
				left = h.begin(leaving, t)
				stayed = h.join(t.Context(), t)
			} else {
				stayed = h.begin(t.Context(), t)
				left = h.join(leaving, t)
			}
			leave()
			if got := testwait.Receive(t, "the answer of who leaves", left); !errors.Is(got.err, context.Canceled) {
				t.Errorf("who left got %+v, %v; want the end of its own time", got.answer, got.err)
			}
			h.release()
			if got := testwait.Receive(t, "the answer of who stays", stayed); got.err != nil || !got.answer.Visible {
				t.Errorf("who stayed got %+v, %v; want that ada sees PRIV", got.answer, got.err)
			}
			h.asked(t, 1)
			if writes := h.keeper.writes.Load(); writes != 1 {
				t.Errorf("the answer was stored %d times; want once", writes)
			}
		})
	}
}

// TestEachCallerOfASilentDispatchGoesItsOwnWay is one question that Dispatch does not answer, with one caller
// who takes the answer kept before and others who do not.
func TestEachCallerOfASilentDispatchGoesItsOwnWay(t *testing.T) {
	for _, fault := range []string{"none", "alone", "loss", "status", "each", "asker"} {
		t.Run("fault_"+fault, func(t *testing.T) {
			t.Parallel()
			runTestEachCallerOfASilentDispatchGoesItsOwnWay(t)
		})
	}
}

func runTestEachCallerOfASilentDispatchGoesItsOwnWay(t *testing.T) {
	for name, keptFirst := range map[string]bool{"who takes the kept answer asked": true, "who takes the kept answer joined": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHeldQuestion(t)
			if err := h.st.KeepProjectStanding(t.Context(), keptAda, "PRIV", store.ProjectStanding{Visibility: "private", Visible: true, AskedAt: h.clock.read()},
				accesscount.Counts{accesscount.Person(keptAda): 0, accesscount.Project("PRIV"): 0}); err != nil {
				t.Fatalf("keep that ada sees PRIV: %v", err)
			}
			h.dispatch.SetDown(true)
			var kept, refused <-chan projectAnswer
			if keptFirst {
				kept = h.begin(projectaccess.OrKept(t.Context()), t)
				refused = h.join(t.Context(), t)
			} else {
				refused = h.begin(t.Context(), t)
				kept = h.join(projectaccess.OrKept(t.Context()), t)
			}
			h.clock.advance(projectaccess.FailureTTL)
			if got := testwait.Receive(t, "the answer of who comes while the question hangs", h.ask(t.Context())); !projectaccess.Unanswered(got.err) {
				t.Errorf("who came %s after the question got %+v, %v; want at once that Dispatch does not answer", projectaccess.FailureTTL, got.answer, got.err)
			}
			h.shown(t, "PRIV", keptAda, projectaccess.VisibilityPrivate, "while the question hangs")
			h.release()
			if got := testwait.Receive(t, "the answer of who takes the kept one", kept); got.err != nil || !got.answer.Visible || !got.answer.AskedAt.IsZero() {
				t.Errorf("who takes the kept answer got %+v, %v; want that ada sees PRIV, asked at no time", got.answer, got.err)
			}
			if got := testwait.Receive(t, "the answer of who takes no kept one", refused); !projectaccess.Unanswered(got.err) {
				t.Errorf("who takes no kept answer got %+v, %v; want the failure of a question Dispatch did not answer", got.answer, got.err)
			}
			h.asked(t, 1)
		})
	}
}
