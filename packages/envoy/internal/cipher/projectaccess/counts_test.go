package projectaccess_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

// loses has the broker of st take the note of loss, recorded a minute ago. It reports a failure without
// ending the test, since the stand-in calls it too.
func loses(ctx context.Context, t *testing.T, st *store.Store, loss wire.AccessLoss) {
	t.Helper()
	loss.ID, loss.RecordedAt = uuid.NewString(), time.Now().Add(-time.Minute)
	if err := oauthstore.New(st.Pool).EndLost(ctx, []wire.AccessLoss{loss}); err != nil {
		t.Errorf("EndLost(%+v): %v", loss, err)
	}
}

func TestASharedQuestionCarriesItsOwnCounts(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(dispatch, st)
	ctx := testwait.Context(t)
	joined := make(chan struct{})
	projectaccess.SetJoined(r.client, func() { close(joined) })
	first, second := accesscount.Track(ctx), accesscount.Track(ctx)
	answered := make(chan error, 1)
	dispatch.WhileOnItsWay(keptAda, func() {
		loses(ctx, t, st, wire.AccessLoss{Person: keptAda, Project: "ACME"})
		go func() {
			_, err := r.client.MemberKind(second, keptAda)
			answered <- err
		}()
		select {
		case <-joined:
		case <-ctx.Done():
			t.Error("the decision that starts after the loss did not join the question on its way")
		}
	})
	if kind, err := r.client.MemberKind(first, keptAda); err != nil || kind != projectaccess.MemberFull {
		t.Fatalf("MemberKind in the decision before the loss = %q, %v; want full", kind, err)
	}
	if err := testwait.Receive(t, "the answer for the decision that joined", answered); err != nil {
		t.Fatalf("MemberKind in the decision that joined = %v, want the shared answer", err)
	}
	if accesscount.From(first).Moved(nil) {
		t.Error("the decision that asked the question itself is marked, want its answer to carry the count that it read")
	}
	if !accesscount.From(second).Moved(nil) {
		t.Error("the decision that started after the loss and used the answer from before it is not marked")
	}

	third := accesscount.Track(ctx)
	if _, err := r.client.MemberKind(third, keptAda); err != nil || accesscount.From(third).Moved(nil) {
		t.Errorf("MemberKind in the next decision = %v, marked %t; want an answer and no mark", err, accesscount.From(third).Moved(nil))
	}
	if calls := dispatch.Calls(); calls != 2 {
		t.Errorf("three decisions asked Dispatch %d times, want 2: one shared question, and one after the loss", calls)
	}
}

func TestALateFullIsNotRemembered(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(dispatch, st)
	dispatch.WhileOnItsWay(keptAda, func() {
		loses(context.WithoutCancel(t.Context()), t, st, wire.AccessLoss{Person: keptAda, Limited: true})
	})
	r.kindOf(t, keptAda, projectaccess.MemberFull, "whose answer the note overtook")
	keptKind(t, st, keptAda, projectaccess.MemberRestricted, "an answer from before the note")
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.refused(t, keptAda, "while Dispatch is down, after an answer from before the note")
	if err := projectaccess.ListAllowed(t.Context(), r.client, keptAda, nil); !errors.Is(err, projectaccess.ErrKeptLimited) || errors.Is(err, projectaccess.ErrUnchecked) {
		t.Fatalf("ListAllowed(%s, no projects) after an answer from before the note = %v; want ErrKeptLimited and not ErrUnchecked, which lets the list pass", keptAda, err)
	}
}

func TestALateYesKeepsOnlyThatTheProjectExists(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		later time.Duration
		first bool
	}{
		{"asked after there was no such project", projectaccess.CacheTTL, false},
		{"asked at the same moment", 0, false},
		{"stored before the older no such project", time.Second, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
			r, other := keepingClientOf(dispatch, st), keepingClientOf(dispatch, st)
			r.clock.advance(row.later)
			yes := func() {
				ctx := context.WithoutCancel(t.Context())
				dispatch.SetRow("NEWP", projectaccesstest.Row{Visibility: "private", Owner: keptCarol, Listed: []string{keptAda}})
				dispatch.WhileOnItsWay("NEWP", func() { loses(ctx, t, st, wire.AccessLoss{Person: keptAda, Project: "PRIV"}) })
				if answer, err := r.client.Access(ctx, "NEWP", keptAda); err != nil || !answer.Visible {
					t.Errorf("Access(NEWP, ada), whose answer the loss overtook, = %+v, %v; want Dispatch's yes", answer, err)
				}
			}
			if row.first {
				dispatch.WhileOnItsWay("NEWP", yes)
			}
			if answer, err := other.client.Access(t.Context(), "NEWP", keptBob); !errors.Is(err, projectaccess.ErrProjectNotFound) {
				t.Fatalf("Access(NEWP, bob), asked before NEWP was made, = %+v, %v; want no such project", answer, err)
			}
			if !row.first {
				yes()
			}
			if lines := r.warned("broker: Dispatch's answer of whether a person may see a project could not be kept", keptAda); len(lines) != 0 {
				t.Errorf("the answer that the loss overtook is logged as a failed write: %v", lines)
			}
			dispatch.SetDown(true)
			r.clock.advance(projectaccess.CacheTTL)
			other.clock.advance(projectaccess.CacheTTL)
			for _, person := range []string{keptAda, keptBob, ""} {
				r.hidden(t, "NEWP", person, "while Dispatch is down, after a yes that the loss overtook")
				other.hidden(t, "NEWP", person, "at another copy, after a yes that the loss overtook")
			}
		})
	}
}

func TestALossEndsThatThereIsNoSuchProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		loss wire.AccessLoss
		late bool
	}{
		{"a person loses it once that is kept", wire.AccessLoss{Person: keptAda, Project: "NEWP"}, false},
		{"a person loses it while that is on its way", wire.AccessLoss{Person: keptAda, Project: "NEWP"}, true},
		{"it becomes private once that is kept", wire.AccessLoss{Project: "NEWP"}, false},
		{"it becomes private while that is on its way", wire.AccessLoss{Project: "NEWP"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
			r, other := keepingClientOf(dispatch, st), keepingClientOf(dispatch, st)
			lose := func() { loses(context.WithoutCancel(t.Context()), t, st, row.loss) }
			if row.late {
				dispatch.WhileOnItsWay("NEWP", lose)
			}
			if answer, err := r.client.Access(t.Context(), "NEWP", keptAda); !errors.Is(err, projectaccess.ErrProjectNotFound) {
				t.Fatalf("Access(NEWP, ada) = %+v, %v; want Dispatch's answer that there is no such project", answer, err)
			}
			if !row.late {
				lose()
			}
			if lines := r.warned("broker: Dispatch's answer of whether a person may see a project could not be kept", keptAda); len(lines) != 0 {
				t.Errorf("the answer is logged as a failed write: %v", lines)
			}
			dispatch.SetDown(true)
			r.clock.advance(projectaccess.CacheTTL)
			for _, person := range []string{keptAda, keptBob, ""} {
				r.hidden(t, "NEWP", person, "while Dispatch is down, after the loss")
				other.hidden(t, "NEWP", person, "at another copy, after the loss")
			}
		})
	}
}

func TestALateNoSuchProjectShutsNobodyOutPastItsLife(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r, other := keepingClientOf(dispatch, st), keepingClientOf(dispatch, st)
	other.clock.advance(time.Second)
	dispatch.WhileOnItsWay("NEWP", func() {
		dispatch.SetRow("NEWP", projectaccesstest.Row{Visibility: "private", Owner: keptCarol, Listed: []string{keptAda}})
		if answer, err := other.client.Access(context.WithoutCancel(t.Context()), "NEWP", keptAda); err != nil || !answer.Visible {
			t.Errorf("Access(NEWP, ada) at another copy once NEWP is made = %+v, %v; want Dispatch's yes", answer, err)
		}
	})
	if answer, err := r.client.Access(t.Context(), "NEWP", keptAda); !errors.Is(err, projectaccess.ErrProjectNotFound) {
		t.Fatalf("Access(NEWP, ada), asked before NEWP was made, = %+v, %v; want no such project", answer, err)
	}
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.shown(t, "NEWP", keptAda, "private", "while Dispatch is down, once the late answer is no longer remembered")
	dispatch.SetDown(false)
	r.clock.advance(projectaccess.CacheTTL)
	if answer, err := r.client.Access(t.Context(), "NEWP", keptAda); err != nil || !answer.Visible {
		t.Errorf("Access(NEWP, ada) once Dispatch answers again = %+v, %v; want its yes", answer, err)
	}
}

// keeperWithoutCounts cannot read how often access was lost.
type keeperWithoutCounts struct{ projectaccess.Keeper }

func (keeperWithoutCounts) AccessCounts(context.Context, []accesscount.Name) (accesscount.Counts, error) {
	return nil, errors.New("the store answers no count now")
}

func TestAnAnswerWithoutItsCountsIsAFailedWrite(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	st := storetest.Open(t)
	keepingClientOf(dispatch, st).readAll(t, map[string][]string{keptBob: {"NEWP"}})
	r := keepingClientOf(dispatch, keeperWithoutCounts{st})
	r.clock.advance(projectaccess.CacheTTL)
	dispatch.SetRow("NEWP", projectaccesstest.Row{Visibility: "private", Owner: keptCarol, Listed: []string{keptAda}})
	if answer, err := r.client.Access(t.Context(), "NEWP", keptAda); err != nil || !answer.Visible {
		t.Fatalf("Access(NEWP, ada) while no count can be read = %+v, %v; want Dispatch's yes", answer, err)
	}
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while no count can be read")
	for what, message := range map[string]string{
		"that ada sees NEWP":        "broker: Dispatch's answer of whether a person may see a project could not be kept",
		"that ada is a full member": keepFailedLine,
	} {
		if lines := r.warned(message, keptAda); len(lines) != 1 || !strings.Contains(lines[0]["error"], "could not be read") {
			t.Errorf("the answer %s, which was not kept, is logged as %v; want one line that says that the counts could not be read", what, lines)
		}
	}
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.hidden(t, "NEWP", keptBob, "while Dispatch is down, kept as no project before the answer that it exists")
}

// keeperWithoutNone fails to keep that a person is no member.
type keeperWithoutNone struct{ projectaccess.Keeper }

func (k keeperWithoutNone) KeepPersonAnswer(ctx context.Context, person, kind string, held *bool, asOf time.Time, until *time.Time, count int64) error {
	if kind == projectaccess.MemberNone {
		return errors.New("the store takes no answer now")
	}
	return k.Keeper.KeepPersonAnswer(ctx, person, kind, held, asOf, until, count)
}

func TestAKeptRestrictedStandsOverALaterNoneThatIsNotKept(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(dispatch, keeperWithoutNone{st})
	r.kindOf(t, keptBob, projectaccess.MemberRestricted, "while Dispatch answers")
	dispatch.SetMemberKind(keptBob, projectaccess.MemberNone)
	r.clock.advance(projectaccess.CacheTTL)
	r.kindOf(t, keptBob, projectaccess.MemberNone, "once Dispatch answers none")
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	if err := projectaccess.ListAllowed(t.Context(), r.client, keptBob, nil); !errors.Is(err, projectaccess.ErrKeptLimited) || errors.Is(err, projectaccess.ErrUnchecked) {
		t.Fatalf("ListAllowed(%s, no projects) with restricted kept and a later none that is not = %v; want ErrKeptLimited and not ErrUnchecked, which lets the list pass", keptBob, err)
	}
}

// countsKeeper counts the reads of the counts of losses. It fails each one while broken is set, and the next
// one where failsOnce is.
type countsKeeper struct {
	projectaccess.Keeper
	reads     atomic.Int64
	broken    atomic.Bool
	failsOnce atomic.Bool
}

func (k *countsKeeper) AccessCounts(ctx context.Context, names []accesscount.Name) (accesscount.Counts, error) {
	k.reads.Add(1)
	if k.failsOnce.CompareAndSwap(true, false) || k.broken.Load() {
		return nil, errors.New("the database does not answer now")
	}
	return k.Keeper.AccessCounts(ctx, names)
}

// TestWhatALossLeavesInMemory is each answer in the memory of a copy of the broker that is not told of a
// loss. Outside a trade, Dispatch is asked again for one that lets in whom the loss can concern.
func TestWhatALossLeavesInMemory(t *testing.T) {
	t.Parallel()
	seen := func(project, person string) func(context.Context, *projectaccess.Client) (string, error) {
		return func(ctx context.Context, client *projectaccess.Client) (string, error) {
			answer, err := client.Access(ctx, project, person)
			if errors.Is(err, projectaccess.ErrProjectNotFound) {
				return "missing", nil
			}
			return strconv.FormatBool(answer.Visible), err
		}
	}
	kind := func(person string) func(context.Context, *projectaccess.Client) (string, error) {
		return func(ctx context.Context, client *projectaccess.Client) (string, error) {
			return client.MemberKind(ctx, person)
		}
	}
	lost := func(person, project string) wire.AccessLoss { return wire.AccessLoss{Person: person, Project: project} }
	for _, row := range []struct {
		name  string
		loss  wire.AccessLoss
		ask   func(context.Context, *projectaccess.Client) (string, error)
		says  string
		again bool
	}{
		{"a project that its person sees, after their loss", lost(keptAda, "OTHER"), seen("PRIV", keptAda), "true", true},
		{"a project that its person sees, after its own loss", lost("", "PRIV"), seen("PRIV", keptAda), "true", true},
		{"a project that its person sees, after the loss of somebody else", lost(keptBob, "PRIV"), seen("PRIV", keptAda), "true", false},
		{"a project that its person does not see, after their loss", lost(keptBob, "PRIV"), seen("PRIV", keptBob), "false", false},
		{"a public project, after its own loss", lost("", "PUB"), seen("PUB", ""), "true", true},
		{"a project that there is not, after its own loss", lost("", "NEWP"), seen("NEWP", keptAda), "missing", true},
		{"a full member, after their loss", lost(keptAda, "PRIV"), kind(keptAda), projectaccess.MemberFull, true},
		{"a full member, after the loss of somebody else", lost(keptBob, "PRIV"), kind(keptAda), projectaccess.MemberFull, false},
		{"a limited member, after their loss", lost(keptBob, "PRIV"), kind(keptBob), projectaccess.MemberRestricted, false},
		{"a person who is not held, after their loss", lost(keptAda, "PRIV"), func(ctx context.Context, client *projectaccess.Client) (string, error) {
			answer, err := client.Person(ctx, keptAda)
			return strconv.FormatBool(answer.Held), err
		}, "false", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
			r := keepingClientOf(dispatch, st)
			asks := func(when string, want int) {
				t.Helper()
				before := dispatch.Calls()
				r.clock.advance(time.Millisecond)
				if got, err := row.ask(t.Context(), r.client); err != nil || got != row.says {
					t.Fatalf("%s = %q, %v; want %s", when, got, err, row.says)
				}
				if questions := dispatch.Calls() - before; questions != want {
					t.Errorf("%s asked Dispatch %d times; want %d", when, questions, want)
				}
			}
			asks("the first question", 1)
			asks("the next one", 0)
			loses(t.Context(), t, st, row.loss)
			again := 0
			if row.again {
				again = 1
			}
			asks("the first one after the loss", again)
			asks("the last one", 0)
		})
	}
}

func TestWithoutTheCountsDispatchIsAsked(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	keeper := &countsKeeper{Keeper: storetest.Open(t)}
	r := keepingClientOf(dispatch, keeper)
	r.readAll(t, map[string][]string{keptAda: {"PRIV"}, keptBob: {"PRIV"}})
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while the counts are read")

	keeper.broken.Store(true)
	r.clock.advance(time.Millisecond)
	before := dispatch.Calls()
	r.readAll(t, map[string][]string{keptAda: {"PRIV"}, keptBob: {"PRIV"}})
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while no count is read")
	if questions := dispatch.Calls() - before; questions != 2 {
		t.Errorf("without the counts a yes, a no and a full member asked Dispatch %d times; want 2, since the no stands", questions)
	}
	dispatch.SetDown(true)
	if answer, err := r.client.Access(t.Context(), "PRIV", keptAda); !projectaccess.Unanswered(err) {
		t.Errorf("Access(PRIV, ada) without the counts and without Dispatch = %+v, %v; want the failure of a read Dispatch did not answer", answer, err)
	}
	keeper.broken.Store(false)
	if answer, err := r.client.Access(t.Context(), "PRIV", keptAda); err == nil {
		t.Errorf("Access(PRIV, ada) without Dispatch, whose last answer has no count, = %+v; want an error", answer)
	}
}

func TestWithoutDispatchAnAnswerThatNoLossConcernsStands(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.readAll(t, map[string][]string{keptAda: {"PRIV"}, keptCarol: {"PRIV"}})
	dispatch.SetDown(true)
	loses(t.Context(), t, st, wire.AccessLoss{Person: keptCarol, Project: "PRIV"})
	r.clock.advance(projectaccess.CacheTTL - time.Nanosecond)
	if answer, err := r.client.Access(t.Context(), "PRIV", keptAda); err != nil || !answer.Visible {
		t.Errorf("Access(PRIV, ada) just before %s, carol's loss since, = %+v, %v; want the yes in memory", projectaccess.CacheTTL, answer, err)
	}
	if answer, err := r.client.Access(t.Context(), "PRIV", keptCarol); !projectaccess.Unanswered(err) {
		t.Errorf("Access(PRIV, carol) after her loss = %+v, %v; want the failure of a read Dispatch did not answer", answer, err)
	}
	r.clock.advance(time.Nanosecond)
	if answer, err := r.client.Access(t.Context(), "PRIV", keptAda); !projectaccess.Unanswered(err) {
		t.Errorf("Access(PRIV, ada) after %s = %+v, %v; want the failure of a read Dispatch did not answer", projectaccess.CacheTTL, answer, err)
	}
}

// TestAQuestionFromBeforeTheLossAnswersNobodyAfterIt is a request that starts after a loss while an older
// question about the same person is on its way.
func TestAQuestionFromBeforeTheLossAnswersNobodyAfterIt(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(dispatch, st)
	ctx := testwait.Context(t)
	joined := make(chan struct{})
	projectaccess.SetJoined(r.client, func() { close(joined) })
	answered := make(chan string, 1)
	dispatch.WhileOnItsWay(keptAda, func() {
		dispatch.SetMemberKind(keptAda, projectaccess.MemberRestricted)
		loses(ctx, t, st, wire.AccessLoss{Person: keptAda, Limited: true})
		go func() {
			kind, err := r.client.MemberKind(ctx, keptAda)
			if err != nil {
				kind = err.Error()
			}
			answered <- kind
		}()
		select {
		case <-joined:
		case <-ctx.Done():
			t.Error("the request after the loss did not join the question on its way")
		}
	})
	if kind, err := r.client.MemberKind(ctx, keptAda); err != nil || kind != projectaccess.MemberFull {
		t.Fatalf("MemberKind in the request before the loss = %q, %v; want full", kind, err)
	}
	if kind := testwait.Receive(t, "the answer for the request after the loss", answered); kind != projectaccess.MemberRestricted {
		t.Errorf("MemberKind in the request after the loss = %q; want restricted", kind)
	}
	if calls := dispatch.Calls(); calls != 2 {
		t.Errorf("the two requests asked Dispatch %d times; want 2", calls)
	}
}

func TestARequestReadsTheCountsOfAllItsNamesOnce(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	keeper := &countsKeeper{Keeper: storetest.Open(t)}
	r := keepingClientOf(dispatch, keeper)
	r.readAll(t, map[string][]string{keptAda: {"PRIV", "PUB"}})
	for name, spent := range map[string]bool{"a request": false, "a request whose first question has no time left": true} {
		before := keeper.reads.Load()
		request := projectaccess.Expect(t.Context(), keptAda, "PRIV")
		projectaccess.Expect(request, "", "PUB")
		question, end := context.WithCancel(request)
		defer end()
		if spent {
			end()
		}
		var asking sync.WaitGroup
		for _, project := range []string{"PRIV", "PUB", "PRIV", "PUB"} {
			asking.Go(func() {
				if answer, err := r.client.Access(question, project, keptAda); err != nil || !answer.Visible {
					t.Errorf("%s: Access(%s, ada) = %+v, %v; want the yes in memory", name, project, answer, err)
				}
			})
		}
		asking.Wait()
		if reads := keeper.reads.Load() - before; reads != 1 {
			t.Errorf("%s read the counts %d times; want once", name, reads)
		}
	}
}

// TestADecisionIsMadeAnewWhenALossOvertakesIt is a decision that asks about ada, whose member kind is in
// memory, and then goes on for so long that during comes before its verdict.
func TestADecisionIsMadeAnewWhenALossOvertakesIt(t *testing.T) {
	t.Parallel()
	type rig struct {
		dispatch *projectaccesstest.Server
		keeper   *countsKeeper
		st       *store.Store
	}
	limited := func(person string) func(*testing.T, rig, int) {
		return func(t *testing.T, r rig, run int) {
			if run == 1 {
				r.dispatch.SetMemberKind(person, projectaccess.MemberRestricted)
				loses(t.Context(), t, r.st, wire.AccessLoss{Person: person, Limited: true})
			}
		}
	}
	for _, row := range []struct {
		name        string
		within      func(context.Context) context.Context
		uncounted   bool
		during      func(*testing.T, rig, int)
		says        string
		runs, reads int
		err         error
	}{
		{name: "nothing happens", during: func(*testing.T, rig, int) {}, says: projectaccess.MemberFull, runs: 1, reads: 2},
		{name: "somebody else loses access", during: limited(keptCarol), says: projectaccess.MemberFull, runs: 1, reads: 2},
		{name: "the person becomes limited", during: limited(keptAda), says: projectaccess.MemberRestricted, runs: 2, reads: 3},
		{name: "the person loses access each time", during: func(t *testing.T, r rig, _ int) {
			loses(t.Context(), t, r.st, wire.AccessLoss{Person: keptAda, Project: "PRIV"})
		}, runs: 2, reads: 3, err: projectaccess.ErrOvertaken},
		{name: "the counts can be read no more", during: func(_ *testing.T, r rig, _ int) { r.keeper.broken.Store(true) }, says: projectaccess.MemberFull, runs: 2, reads: 4},
		{name: "one read of the counts fails at the verdict", during: func(_ *testing.T, r rig, run int) { r.keeper.failsOnce.Store(run == 1) }, says: projectaccess.MemberFull, runs: 2, reads: 4},
		{name: "somebody whom the decision never asks about loses access each time", within: func(ctx context.Context) context.Context { return projectaccess.Expect(ctx, keptCarol) }, during: func(t *testing.T, r rig, _ int) {
			loses(t.Context(), t, r.st, wire.AccessLoss{Person: keptCarol, Project: "PRIV"})
		}, says: projectaccess.MemberFull, runs: 1, reads: 2},
		{name: "the counts cannot be read", uncounted: true, during: func(*testing.T, rig, int) {}, says: projectaccess.MemberFull, runs: 1, reads: 2},
		{name: "the person becomes limited before the counts can be read again", uncounted: true, during: func(t *testing.T, r rig, run int) {
			limited(keptAda)(t, r, run)
			r.keeper.broken.Store(false)
		}, says: projectaccess.MemberRestricted, runs: 2, reads: 3},
		{name: "the person becomes limited while a list is built", within: projectaccess.AsOfNow, during: limited(keptAda), says: projectaccess.MemberFull, runs: 1, reads: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			r := rig{dispatch: projectaccesstest.NewServer(t, keptProjects(), keptKinds()), keeper: &countsKeeper{Keeper: st}, st: st}
			kept := keepingClientOf(r.dispatch, r.keeper)
			kept.kindOf(t, keptAda, projectaccess.MemberFull, "before the decision")
			ctx := t.Context()
			if row.within != nil {
				ctx = row.within(ctx)
			}
			r.keeper.broken.Store(row.uncounted)
			runs, before := 0, r.keeper.reads.Load()
			got, err := projectaccess.Settle(ctx, func(ctx context.Context) (string, error) {
				runs++
				kept.clock.advance(time.Millisecond)
				kind, err := kept.client.MemberKind(ctx, keptAda)
				row.during(t, r, runs)
				return kind, err
			})
			if got != row.says || !errors.Is(err, row.err) {
				t.Errorf("the decision = %q, %v; want %q, %v", got, err, row.says, row.err)
			}
			if reads := int(r.keeper.reads.Load() - before); runs != row.runs || reads != row.reads {
				t.Errorf("the decision was made %d times and read the counts %d times; want %d and %d", runs, reads, row.runs, row.reads)
			}
		})
	}
}

// TestALossThatIsTakenBackKeepsNobodyOut is a person who gets the project back right after the loss.
func TestALossThatIsTakenBackKeepsNobodyOut(t *testing.T) {
	t.Parallel()
	for name, askedBetween := range map[string]bool{"asked in between": true, "not asked in between": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
			r := keepingClientOf(dispatch, st)
			sees := func(when string, want bool) {
				t.Helper()
				r.clock.advance(time.Millisecond)
				if answer, err := r.client.Access(t.Context(), "PRIV", keptAda); err != nil || answer.Visible != want {
					t.Errorf("Access(PRIV, ada) %s = %+v, %v; want visible %v", when, answer, err, want)
				}
			}
			sees("before the loss", true)
			held := keptProjects()["PRIV"]
			lost := held
			lost.Listed = slices.DeleteFunc(slices.Clone(held.Listed), func(person string) bool { return person == keptAda })
			dispatch.SetRow("PRIV", lost)
			loses(t.Context(), t, st, wire.AccessLoss{Person: keptAda, Project: "PRIV"})
			if askedBetween {
				sees("after the loss", false)
			}
			dispatch.SetRow("PRIV", held)
			if askedBetween {
				r.clock.advance(projectaccess.CacheTTL)
			}
			sees("once she has it again", true)
		})
	}
}

// idleKeeper counts each use of it beside the read of the counts.
type idleKeeper struct {
	countsKeeper
	uses atomic.Int64
}

func (k *idleKeeper) KeepPersonAnswer(ctx context.Context, person, kind string, held *bool, asOf time.Time, until *time.Time, count int64) error {
	k.uses.Add(1)
	return k.Keeper.KeepPersonAnswer(ctx, person, kind, held, asOf, until, count)
}

func (k *idleKeeper) KeptMemberKind(ctx context.Context, person string) (store.MemberKind, bool, error) {
	k.uses.Add(1)
	return k.Keeper.KeptMemberKind(ctx, person)
}

func (k *idleKeeper) PersonStanding(ctx context.Context, person string) (store.Standing, bool, error) {
	k.uses.Add(1)
	return k.Keeper.PersonStanding(ctx, person)
}

func (k *idleKeeper) KeepProjectStanding(ctx context.Context, person, project string, standing store.ProjectStanding, counts accesscount.Counts) error {
	k.uses.Add(1)
	return k.Keeper.KeepProjectStanding(ctx, person, project, standing, counts)
}

func (k *idleKeeper) KeptProjectStanding(ctx context.Context, person, project string) (store.ProjectStanding, bool, error) {
	k.uses.Add(1)
	return k.Keeper.KeptProjectStanding(ctx, person, project)
}

func TestATradeWithoutItsCountsAsksNothing(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	keeper := &idleKeeper{countsKeeper: countsKeeper{Keeper: storetest.Open(t)}}
	r := keepingClientOf(dispatch, keeper)
	gate := hold.New(hold.Config{Access: r.client, Log: slog.New(r.logs), Now: r.clock.read})
	questions := map[string]func(context.Context) error{
		"whether ada sees a project": func(ctx context.Context) error {
			_, err := r.client.Access(ctx, "PRIV", keptAda)
			return err
		},
		"what kind of member ada is": func(ctx context.Context) error {
			_, err := r.client.MemberKind(ctx, keptAda)
			return err
		},
		"whether ada is held": func(ctx context.Context) error { return gate.Decide(ctx, keptAda).Err },
	}
	for what, ask := range questions {
		if err := ask(t.Context()); err != nil {
			t.Fatalf("%s, while the counts are read: %v", what, err)
		}
	}
	if err := r.client.AwaitKept(testwait.Context(t)); err != nil {
		t.Fatalf("wait until Dispatch's answers are kept: %v", err)
	}
	keeper.broken.Store(true)
	for _, answers := range []struct {
		are   string
		older time.Duration
	}{{"still remembered", 0}, {"kept and no longer remembered", projectaccess.CacheTTL}} {
		r.clock.advance(answers.older)
		for what, ask := range questions {
			trade := accesscount.Track(t.Context())
			calls, reads, uses := dispatch.Calls(), keeper.reads.Load(), keeper.uses.Load()
			for range 2 {
				if err := ask(trade); !errors.Is(err, accesscount.ErrUnread) {
					t.Errorf("%s, in a trade without its counts whose answers are %s = %v, want accesscount.ErrUnread", what, answers.are, err)
				}
			}
			if calls, reads, uses = dispatch.Calls()-calls, keeper.reads.Load()-reads, keeper.uses.Load()-uses; calls != 0 || reads != 1 || uses != 0 {
				t.Errorf("%s, asked twice in a trade without its counts whose answers are %s, took %d questions to Dispatch, %d reads of the counts and %d other uses of the store; want 0, 1 and 0",
					what, answers.are, calls, reads, uses)
			}
		}
	}
}
