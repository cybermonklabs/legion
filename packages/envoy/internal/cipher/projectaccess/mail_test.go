package projectaccess_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/accesscount"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

func TestMailKeepsTheTimeAndTheExplicitRefusalDuringAnOutage(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	asked := r.clock.read()
	r.readAll(t, map[string][]string{keptAda: {"PRIV", "SHA"}, keptBob: {"PRIV"}})
	dispatch.SetDown(true)
	r.clock.advance(15 * time.Minute)
	for _, row := range []struct {
		project, person  string
		visible, missing bool
	}{
		{"PRIV", keptAda, true, false},
		{"PRIV", keptBob, false, false},
		{"SHA", keptAda, false, true},
	} {
		answer, err := projectaccess.KeptMailAccess(t.Context(), r.client, row.project, row.person)
		var missing *projectaccess.ProjectNotFoundError
		if row.missing {
			if !errors.As(err, &missing) || !missing.AskedAt.Equal(asked) {
				t.Errorf("missing mail answer = %+v, %v; want refusal asked at %v", answer, err, asked)
			}
		} else if err != nil || answer.Visible != row.visible || !answer.AskedAt.Equal(asked) {
			t.Errorf("mail answer = %+v, %v; want visible %t, asked at %v", answer, err, row.visible, asked)
		}
		if answer, _, err := projectaccess.LiveMailAccess(t.Context(), r.client, row.project, row.person); err == nil || errors.Is(err, projectaccess.ErrProjectNotFound) {
			t.Errorf("live mail lookup during outage = %+v, %v; want an unanswered lookup", answer, err)
		}
	}
	if _, err := projectaccess.KeptMailAccess(t.Context(), r.client, "UNASKED", keptAda); err == nil {
		t.Error("a project without an answer was treated as an explicit refusal")
	}
}

func TestMailNeverRestoresAProjectAfterAnExplicitRefusalWasNotKept(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		name    string
		missing bool
		refuse  func(*projectaccesstest.Server)
	}{
		{"hidden", false, func(dispatch *projectaccesstest.Server) {
			dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: keptCarol})
		}},
		{"missing", true, func(dispatch *projectaccesstest.Server) {
			dispatch.SetAnswer(http.StatusNotFound, `{"code":"PROJECT_NOT_FOUND","error":"no such project"}`)
		}},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
			r := keepingClientOf(dispatch, st)
			r.readAll(t, map[string][]string{keptAda: {"PRIV"}})
			refuseProjectKeeps(t, st)
			r.clock.advance(projectaccess.CacheTTL)
			if answer, _, err := projectaccess.LiveMailAccess(t.Context(), r.client, "PRIV", keptAda); err != nil || !answer.Visible {
				t.Fatalf("live allow that was not kept = %+v, %v; want visible", answer, err)
			}
			refusal.refuse(dispatch)
			r.clock.advance(projectaccess.CacheTTL)
			refusedAt := r.clock.read()
			refused := func(answer projectaccess.Answer, err error) bool {
				if refusal.missing {
					var missing *projectaccess.ProjectNotFoundError
					return errors.As(err, &missing) && missing.AskedAt.Equal(refusedAt)
				}
				return err == nil && !answer.Visible && answer.AskedAt.Equal(refusedAt)
			}
			if answer, _, err := projectaccess.LiveMailAccess(t.Context(), r.client, "PRIV", keptAda); !refused(answer, err) {
				t.Fatalf("live refusal = %+v, %v; want not visible at %v", answer, err, refusedAt)
			}
			dispatch.SetDown(true)
			r.clock.advance(projectaccess.CacheTTL)
			for range 2 {
				if answer, err := projectaccess.KeptMailAccess(t.Context(), r.client, "PRIV", keptAda); !refused(answer, err) {
					t.Fatalf("unkept refusal during outage = %+v, %v; want original refusal at %v", answer, err, refusedAt)
				}
			}
			spent, cancel := context.WithCancel(t.Context())
			cancel()
			if answer, err := projectaccess.KeptMailAccess(spent, r.client, "PRIV", keptAda); !refused(answer, err) {
				t.Fatalf("unkept refusal with no time to read = %+v, %v; want original refusal at %v", answer, err, refusedAt)
			}
			st.Close()
			if answer, err := projectaccess.KeptMailAccess(t.Context(), r.client, "PRIV", keptAda); !refused(answer, err) {
				t.Fatalf("unkept refusal with the database away = %+v, %v; want original refusal at %v", answer, err, refusedAt)
			}
		})
	}
}

func TestMailAnUnkeptNoSuchProjectEndsEveryonesOlderAllow(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(dispatch, st)
	people := []string{keptAda, keptBob}
	for _, person := range people {
		if err := st.KeepProjectStanding(t.Context(), person, "ACME", store.ProjectStanding{
			Visibility: projectaccess.VisibilityPrivate, Visible: true, AskedAt: r.clock.read(),
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	refuseProjectKeeps(t, st)
	r.clock.advance(projectaccess.CacheTTL)
	missingAt := r.clock.read()
	if answer, _, err := projectaccess.LiveMailAccess(t.Context(), r.client, "ACME", keptAda); !errors.Is(err, projectaccess.ErrProjectNotFound) {
		t.Fatalf("live lookup of a project Dispatch does not hold = %+v, %v; want no such project", answer, err)
	}
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	for _, person := range people {
		answer, err := projectaccess.KeptMailAccess(t.Context(), r.client, "ACME", person)
		var missing *projectaccess.ProjectNotFoundError
		if !errors.As(err, &missing) || !missing.AskedAt.Equal(missingAt) {
			t.Errorf("%s's project after an unkept no such project = %+v, %v; want no such project at %v", person, answer, err, missingAt)
		}
	}

	dispatch.SetDown(false)
	dispatch.SetRow("ACME", acmeRow)
	if answer, _, err := projectaccess.LiveMailAccess(t.Context(), r.client, "ACME", keptAda); err != nil || !answer.Visible {
		t.Fatalf("live project once it is made again = %+v, %v; want visible", answer, err)
	}
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	for _, person := range people {
		if answer, err := projectaccess.KeptMailAccess(t.Context(), r.client, "ACME", person); !errors.Is(err, projectaccess.ErrUnchecked) {
			t.Errorf("%s's project after an unkept answer that it exists again = %+v, %v; want an unanswered lookup", person, answer, err)
		}
	}

	allowProjectKeeps(t, st)
	dispatch.SetDown(false)
	shownAt := r.clock.read()
	if answer, _, err := projectaccess.LiveMailAccess(t.Context(), r.client, "ACME", keptAda); err != nil || !answer.Visible {
		t.Fatalf("live project once writes are kept again = %+v, %v; want visible", answer, err)
	}
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	if answer, err := projectaccess.KeptMailAccess(t.Context(), r.client, "ACME", keptAda); err != nil || !answer.Visible || !answer.AskedAt.Equal(shownAt) {
		t.Errorf("the project kept after the unkept no such project = %+v, %v; want visible at %v", answer, err, shownAt)
	}
	if answer, err := projectaccess.KeptMailAccess(t.Context(), r.client, "ACME", keptBob); !errors.Is(err, projectaccess.ErrUnchecked) {
		t.Errorf("another person's older allow once the project is kept again = %+v, %v; want an unanswered lookup", answer, err)
	}
	r.shown(t, "ACME", keptAda, projectaccess.VisibilityPrivate, "while Dispatch is down, kept visible after the unkept no such project")
	r.hidden(t, "ACME", keptBob, "while Dispatch is down, kept visible before the unkept no such project alone")
}

func TestMailWithNeitherDispatchNorAKeptAnswerHasNoVerdict(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.readAll(t, map[string][]string{keptAda: {"PRIV"}})
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	st.Close()
	if answer, err := projectaccess.KeptMailAccess(t.Context(), r.client, "PRIV", keptAda); err == nil {
		t.Fatalf("unreadable project standing = %+v; want an unanswered lookup", answer)
	}
}

func TestMailPrefersACurrentVerdictThatCouldNotBeKept(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.readAll(t, map[string][]string{keptBob: {"PRIV"}})
	refuseProjectKeeps(t, st)
	dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: keptBob})
	r.clock.advance(projectaccess.CacheTTL)
	allowedAt := r.clock.read()
	if answer, _, err := projectaccess.LiveMailAccess(t.Context(), r.client, "PRIV", keptBob); err != nil || !answer.Visible {
		t.Fatalf("live project after adding the member = %+v, %v", answer, err)
	}
	dispatch.SetDown(true)
	answer, err := projectaccess.KeptMailAccess(t.Context(), r.client, "PRIV", keptBob)
	if err != nil || !answer.Visible || !answer.AskedAt.Equal(allowedAt) {
		t.Fatalf("mail before the live lookup = %+v, %v; want the current verdict at %v rather than the older kept refusal", answer, err, allowedAt)
	}
}

type mailCountedKeptReads struct {
	projectaccess.Keeper
	reads int
}

func (k *mailCountedKeptReads) KeptProjectStanding(ctx context.Context, person, project string) (store.ProjectStanding, bool, error) {
	k.reads++
	return k.Keeper.KeptProjectStanding(ctx, person, project)
}

func TestMailAnswersFromMemoryWithoutAKeptReadOnceItsTimeIsSpent(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	keeper := &mailCountedKeptReads{Keeper: st}
	r := keepingClientOf(dispatch, keeper)
	r.readAll(t, map[string][]string{keptAda: {"PRIV", "PUB"}})
	refuseProjectKeeps(t, st)
	dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: keptCarol})
	r.clock.advance(projectaccess.CacheTTL)
	refusedAt := r.clock.read()
	if answer, _, err := projectaccess.LiveMailAccess(t.Context(), r.client, "PRIV", keptAda); err != nil || answer.Visible {
		t.Fatalf("live refusal = %+v, %v; want not visible", answer, err)
	}
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	allowProjectKeeps(t, st)
	allowedAt := refusedAt.Add(time.Second)
	if err := st.KeepProjectStanding(t.Context(), keptAda, "PRIV", store.ProjectStanding{
		Visibility: projectaccess.VisibilityPrivate, Visible: true, AskedAt: allowedAt,
	}, nil); err != nil {
		t.Fatal(err)
	}
	spent, cancel := context.WithCancel(t.Context())
	cancel()
	if answer, err := projectaccess.KeptMailAccess(spent, r.client, "PRIV", keptAda); err != nil || answer.Visible || !answer.AskedAt.Equal(refusedAt) {
		t.Errorf("remembered refusal with no time to read = %+v, %v; want not visible at %v", answer, err, refusedAt)
	}
	if answer, err := projectaccess.KeptMailAccess(spent, r.client, "PUB", keptAda); !errors.Is(err, projectaccess.ErrUnchecked) {
		t.Errorf("kept answer with no time to read = %+v, %v; want an unanswered lookup", answer, err)
	}
	if keeper.reads != 0 {
		t.Errorf("lookups with no time left read the store %d times, want none", keeper.reads)
	}
	if answer, err := projectaccess.KeptMailAccess(t.Context(), r.client, "PRIV", keptAda); err != nil || !answer.Visible || !answer.AskedAt.Equal(allowedAt) {
		t.Errorf("newer kept answer with time to read = %+v, %v; want visible at %v", answer, err, allowedAt)
	}
}

type mailKeepAfterCancel struct {
	projectaccess.Keeper
	cancel context.CancelFunc
	seen   error
}

func (k *mailKeepAfterCancel) KeepProjectStanding(ctx context.Context, _, _ string, _ store.ProjectStanding, _ accesscount.Counts) error {
	k.cancel()
	k.seen = ctx.Err()
	return k.seen
}

func TestMailProjectPersistenceEndsWithItsLookup(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	keeper := &mailKeepAfterCancel{Keeper: storetest.Open(t), cancel: cancel}
	r := keepingClientOf(dispatch, keeper)
	answer, _, err := projectaccess.LiveMailAccess(ctx, r.client, "PRIV", keptAda)
	if err != nil || !answer.Visible {
		t.Fatalf("mail answer = %+v, %v; want Dispatch's answer although nothing kept it", answer, err)
	}
	if !errors.Is(keeper.seen, context.Canceled) {
		t.Errorf("the kept answer's write saw %v after its lookup ended, want context.Canceled", keeper.seen)
	}
}

// timedCounts keeps how long the last read of the counts of losses could take.
type timedCounts struct {
	projectaccess.Keeper
	left time.Duration
}

func (k *timedCounts) AccessCounts(ctx context.Context, names []accesscount.Name) (accesscount.Counts, error) {
	if until, limited := ctx.Deadline(); limited {
		k.left = time.Until(until)
	}
	return k.Keeper.AccessCounts(ctx, names)
}

func TestALiveMailAnswerReadsTheCountsWithinItsOwnTime(t *testing.T) {
	t.Parallel()
	keeper := &timedCounts{Keeper: storetest.Open(t)}
	r := keepingClientOf(projectaccesstest.NewServer(t, keptProjects(), keptKinds()), keeper)
	if answer, asked, err := projectaccess.LiveMailAccess(t.Context(), r.client, "PRIV", keptAda); err != nil || !asked || !answer.Visible {
		t.Fatalf("LiveMailAccess(PRIV, ada) = %+v, asked %t, %v; want the yes of Dispatch", answer, asked, err)
	}
	if keeper.left <= 0 || keeper.left > projectaccess.MailAnswerWait {
		t.Errorf("the read of the counts had %s; want a limit within the %s of the whole answer", keeper.left, projectaccess.MailAnswerWait)
	}
}
