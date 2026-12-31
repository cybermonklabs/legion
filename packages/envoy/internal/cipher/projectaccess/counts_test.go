package projectaccess_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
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
