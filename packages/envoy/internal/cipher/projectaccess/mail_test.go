package projectaccess_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.readAll(t, map[string][]string{keptAda: {"PRIV"}})
	refuseProjectKeeps(t, st)
	dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: keptCarol})
	r.clock.advance(projectaccess.CacheTTL)
	refusedAt := r.clock.read()
	answer, _, err := projectaccess.LiveMailAccess(t.Context(), r.client, "PRIV", keptAda)
	if err != nil || answer.Visible || !answer.AskedAt.Equal(refusedAt) {
		t.Fatalf("live refusal = %+v, %v; want not visible at %v", answer, err, refusedAt)
	}
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	for range 2 {
		answer, err := projectaccess.KeptMailAccess(t.Context(), r.client, "PRIV", keptAda)
		if err != nil || answer.Visible || !answer.AskedAt.Equal(refusedAt) {
			t.Fatalf("unkept refusal during outage = %+v, %v; want original refusal at %v", answer, err, refusedAt)
		}
	}
	st.Close()
	answer, err = projectaccess.KeptMailAccess(t.Context(), r.client, "PRIV", keptAda)
	if err != nil || answer.Visible || !answer.AskedAt.Equal(refusedAt) {
		t.Fatalf("unkept refusal with the database away = %+v, %v; want original refusal", answer, err)
	}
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

type mailKeepAfterCancel struct {
	projectaccess.Keeper
	cancel context.CancelFunc
	seen   error
}

func (k *mailKeepAfterCancel) KeepProjectStanding(ctx context.Context, _, _ string, _ store.ProjectStanding) error {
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
