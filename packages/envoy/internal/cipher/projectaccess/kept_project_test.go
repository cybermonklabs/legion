package projectaccess_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func keptProjects() map[string]projectaccesstest.Row {
	return map[string]projectaccesstest.Row{
		"PUB":  {Visibility: "public", Owner: keptCarol},
		"PRIV": {Visibility: "private", Owner: keptCarol, Listed: []string{keptAda}},
	}
}

func (r *keptRig) projectUnchecked(t *testing.T, kept string) int {
	t.Helper()
	return r.sample(t, "broker_project_visibility_unchecked_total", kept)
}

func (r *keptRig) shown(t *testing.T, project, person, visibility, when string) {
	t.Helper()
	got, err := r.client.Access(projectaccess.OrKept(t.Context()), project, person)
	if err != nil || !got.Visible || got.Visibility != visibility || got.Project != project || !got.AskedAt.IsZero() {
		t.Fatalf("Access(OrKept, %s, %s) %s = %+v, %v; want %s and visible, asked at no time", project, person, when, got, err, visibility)
	}
}

func (r *keptRig) hidden(t *testing.T, project, person, when string) {
	t.Helper()
	if got, err := r.client.Access(projectaccess.OrKept(t.Context()), project, person); err == nil || !projectaccess.Unanswered(err) {
		t.Fatalf("Access(OrKept, %s, %s) %s = %+v, %v; want the failure of a read Dispatch did not answer", project, person, when, got, err)
	}
}

func (r *keptRig) noProject(t *testing.T, project, person, when string) {
	t.Helper()
	_, err := r.client.Access(projectaccess.OrKept(t.Context()), project, person)
	var missing *projectaccess.ProjectNotFoundError
	if !errors.As(err, &missing) || missing.Project != project || !missing.AskedAt.IsZero() {
		t.Fatalf("Access(OrKept, %s, %s) %s = %v; want the ProjectNotFoundError kept, asked at no time", project, person, when, err)
	}
}

func (r *keptRig) readAll(t *testing.T, reads map[string][]string) {
	t.Helper()
	for person, projects := range reads {
		for _, project := range projects {
			_, err := r.client.Access(t.Context(), project, person)
			if err != nil && !errors.Is(err, projectaccess.ErrProjectNotFound) {
				t.Fatalf("Access(%s, %s) while Dispatch answers: %v", project, person, err)
			}
		}
	}
}

func TestAProjectReadUnderOrKeptIsAnsweredFromTheKeptAnswer(t *testing.T) {
	url := storetest.URL(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, openStore(t, url))
	r.readAll(t, map[string][]string{keptAda: {"PUB", "PRIV", "SHA"}, keptBob: {"PRIV"}})
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)

	if got, err := r.client.Access(t.Context(), "PUB", keptAda); err == nil {
		t.Fatalf("Access(PUB, ada) with no OrKept while Dispatch is down = %+v; want a failure: the fallback is the person rule's alone", got)
	}
	for range 3 {
		r.shown(t, "PUB", keptAda, projectaccess.VisibilityPublic, "while Dispatch is down, kept public")
		r.shown(t, "PRIV", keptAda, projectaccess.VisibilityPrivate, "while Dispatch is down, kept visible to her")
	}
	r.noProject(t, "SHA", keptAda, "while Dispatch is down, kept as no project")
	r.noProject(t, "SHA", keptCarol, "while Dispatch is down, kept as no project for anyone")
	r.hidden(t, "PRIV", keptBob, "while Dispatch is down, kept hidden from him")
	r.hidden(t, "PUB", keptCarol, "while Dispatch is down, never asked")
	r.hidden(t, "GPT", keptAda, "while Dispatch is down, never answered")
	for kept, want := range map[string]int{"public": 1, "visible": 1, "missing": 2, "not_visible": 1, "none": 2} {
		if got := r.projectUnchecked(t, kept); got != want {
			t.Fatalf(`broker_project_visibility_unchecked_total{kept=%q} = %d; want %d`, kept, got, want)
		}
	}
	served := 0
	for _, line := range r.warned(projectaccess.KeptProjectMessage, keptAda) {
		if line["error"] == "" || line["asked_at"] == "" {
			t.Fatalf("a served read logged %v; want the error and asked_at", line)
		}
		served++
	}
	if served != 3 || len(r.warned(projectaccess.KeptProjectMessage, keptBob)) != 0 {
		t.Fatalf("serving ada's PUB, PRIV and SHA logged %d WARN lines, and bob's refusal %d; want 3 and 0",
			served, len(r.warned(projectaccess.KeptProjectMessage, keptBob)))
	}

	r.clock.advance(time.Minute)
	r.shown(t, "PUB", keptAda, projectaccess.VisibilityPublic, "a minute later")
	if got := r.projectUnchecked(t, "public"); got != 2 {
		t.Fatalf(`broker_project_visibility_unchecked_total{kept="public"} a minute later = %d; want 2`, got)
	}

	gone := openStore(t, url)
	gone.Close()
	unreadable := keepingClientOf(dispatch, gone)
	unreadable.hidden(t, "PUB", keptDave, "while Dispatch is down and the store is closed")
	if got := unreadable.projectUnchecked(t, "unreadable"); got != 1 {
		t.Fatalf(`broker_project_visibility_unchecked_total{kept="unreadable"} with the store closed = %d; want 1`, got)
	}
}

// If this test fails because it is brittle, delete it.
func TestAVisibleKeptProjectAnswerExpiresWhileDispatchIsDown(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.readAll(t, map[string][]string{keptAda: {"PRIV"}})
	dispatch.SetDown(true)

	r.clock.advance(projectaccess.CacheTTL)
	r.clock.advance(projectaccess.KeptAnswerTTL - projectaccess.CacheTTL - time.Nanosecond)
	r.shown(t, "PRIV", keptAda, projectaccess.VisibilityPrivate, "a nanosecond before the kept-answer bound")
	if got := r.projectUnchecked(t, "visible"); got != 1 {
		t.Fatalf(`broker_project_visibility_unchecked_total{kept="visible"} before the bound = %d, want 1`, got)
	}

	r.clock.advance(time.Nanosecond)
	r.hidden(t, "PRIV", keptAda, "at the kept-answer bound")
	if got := r.projectUnchecked(t, "stale"); got != 1 {
		t.Fatalf(`broker_project_visibility_unchecked_total{kept="stale"} at the bound = %d, want 1: the expired answer is refused stale`, got)
	}
	if warned := r.warned(projectaccess.KeptStaleProjectMessage, keptAda); len(warned) != 1 {
		t.Fatalf("the expired visible read logged %v; want one WARN %q", warned, projectaccess.KeptStaleProjectMessage)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPublicKeptProjectAnswerExpiresWhileDispatchIsDown(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.readAll(t, map[string][]string{keptAda: {"PUB"}})
	dispatch.SetDown(true)

	r.clock.advance(projectaccess.CacheTTL)
	r.clock.advance(projectaccess.KeptAnswerTTL - projectaccess.CacheTTL - time.Nanosecond)
	r.shown(t, "PUB", keptAda, projectaccess.VisibilityPublic, "a nanosecond before the kept-answer bound")
	if got := r.projectUnchecked(t, "public"); got != 1 {
		t.Fatalf(`broker_project_visibility_unchecked_total{kept="public"} before the bound = %d, want 1`, got)
	}

	r.clock.advance(time.Nanosecond)
	r.hidden(t, "PUB", keptAda, "at the kept-answer bound")
	if got := r.projectUnchecked(t, "stale"); got != 1 {
		t.Fatalf(`broker_project_visibility_unchecked_total{kept="stale"} at the bound = %d, want 1: the expired answer is refused stale`, got)
	}
	if warned := r.warned(projectaccess.KeptStaleProjectMessage, keptAda); len(warned) != 1 {
		t.Fatalf("the expired public read logged %v; want one WARN %q", warned, projectaccess.KeptStaleProjectMessage)
	}
}

func TestAKeptPublicProjectServedDuringAnOutageIsLoggedAndCounted(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch answers")
	answer, err := r.client.Access(t.Context(), "PUB", keptAda)
	if err != nil || !answer.Visible || !answer.Public() || answer.AskedAt.IsZero() {
		t.Fatalf("Access(PUB, ada) while Dispatch answers = %+v, %v; want a dated public answer", answer, err)
	}
	dispatch.SetDown(true)
	r.clock.advance(2 * time.Hour)

	for range 2 {
		kept, err := r.client.Access(projectaccess.OrKeptPublic(t.Context()), "PUB", keptAda)
		if err != nil || !kept.Visible || !kept.Public() {
			t.Fatalf("Access(OrKeptPublic, PUB, ada) during the outage = %+v, %v; want a saved public answer", kept, err)
		}
	}
	if kept, err := r.client.Access(projectaccess.Fresh(projectaccess.OrKeptPublic(t.Context())), "PUB", keptAda); !projectaccess.Unanswered(err) {
		t.Fatalf("Access(Fresh, OrKeptPublic, PUB, ada) during the outage = %+v, %v; want the failure of a read that Dispatch did not answer", kept, err)
	}
	warnings := r.warned(projectaccess.KeptProjectMessage, keptAda)
	asked := answer.AskedAt.UTC().Format(time.RFC3339Nano)
	if len(warnings) != 1 || warnings[0]["project"] != "PUB" || warnings[0]["kept"] != "public" ||
		warnings[0]["asked_at"] != asked || warnings[0]["error"] == "" {
		t.Errorf("two reads using a saved public answer logged %v; want one WARN %q with PUB, public, asked_at=%s and the Dispatch error",
			warnings, projectaccess.KeptProjectMessage, asked)
	}
	if got := r.projectUnchecked(t, "public"); got != 1 {
		t.Errorf(`broker_project_visibility_unchecked_total{kept="public"} after two reads in a minute = %d; want 1`, got)
	}
}

func TestAnUndatedSavedPublicProjectIsRefusedDuringAnOutage(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch answers")
	if err := st.KeepProjectStanding(t.Context(), keptAda, "PUB", store.ProjectStanding{
		Visibility: projectaccess.VisibilityPublic, Visible: true,
	}, nil); err != nil {
		t.Fatalf("seed an undated public project answer: %v", err)
	}
	standing, found, err := st.KeptProjectStanding(t.Context(), keptAda, "PUB")
	if err != nil || !found || !standing.Visible || standing.Visibility != projectaccess.VisibilityPublic || !standing.AskedAt.IsZero() {
		t.Fatalf("stored project = %+v (found %t, %v); want a public, visible answer with the zero time", standing, found, err)
	}

	dispatch.SetDown(true)
	r.clock.advance(2 * time.Hour)
	got, err := r.client.Access(projectaccess.OrKeptPublic(t.Context()), "PUB", keptAda)
	if got.Visible || err == nil || !projectaccess.Unanswered(err) {
		t.Fatalf("the undated public project during the outage = %+v, %v; want refusal", got, err)
	}
}

type waitingProjectKeeper struct {
	projectaccess.Keeper
	reading chan<- context.Context
}

func (k waitingProjectKeeper) KeptProjectStanding(ctx context.Context, _, _ string) (store.ProjectStanding, bool, error) {
	k.reading <- ctx
	<-ctx.Done()
	return store.ProjectStanding{}, false, ctx.Err()
}

func TestTheSavedPublicProjectReadEndsWhenItsCallerCancels(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	dispatch.SetDown(true)
	reading := make(chan context.Context, 1)
	r := keepingClientOf(dispatch, waitingProjectKeeper{Keeper: storetest.Open(t), reading: reading})
	caller, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := r.client.Access(projectaccess.OrKeptPublic(caller), "PUB", keptAda)
		done <- err
	}()

	read := testwait.Receive(t, "the unanswered project lookup to read the saved project", reading)
	if err := read.Err(); err != nil {
		t.Fatalf("the saved project read began with %v; want a live context", err)
	}
	cancel()
	if err := read.Err(); !errors.Is(err, context.Canceled) {
		t.Errorf("the saved project read after its caller canceled has error %v; want context.Canceled", err)
	}
	if err := testwait.Receive(t, "the canceled lookup to return", done); !projectaccess.Unanswered(err) {
		t.Errorf("the canceled lookup returned %v; want the unanswered Dispatch error", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAKeptNoProjectAnswerExpiresWhileDispatchIsDown(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.readAll(t, map[string][]string{keptAda: {"SHA"}})
	dispatch.SetDown(true)

	r.clock.advance(projectaccess.CacheTTL)
	r.clock.advance(projectaccess.KeptAnswerTTL - projectaccess.CacheTTL - time.Nanosecond)
	r.noProject(t, "SHA", keptAda, "a nanosecond before the kept-answer bound")
	if got := r.projectUnchecked(t, "missing"); got != 1 {
		t.Fatalf(`broker_project_visibility_unchecked_total{kept="missing"} before the bound = %d, want 1`, got)
	}

	r.clock.advance(time.Nanosecond)
	r.hidden(t, "SHA", keptAda, "at the kept-answer bound")
	if got := r.projectUnchecked(t, "stale"); got != 1 {
		t.Fatalf(`broker_project_visibility_unchecked_total{kept="stale"} at the bound = %d, want 1: the expired no-project answer is refused stale`, got)
	}
	if warned := r.warned(projectaccess.KeptStaleProjectMessage, keptAda); len(warned) != 1 {
		t.Fatalf("the expired no-project read logged %v; want one WARN %q", warned, projectaccess.KeptStaleProjectMessage)
	}
}

func TestTheKeptProjectAnswerSurvivesARestart(t *testing.T) {
	url := storetest.URL(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	keepingClientOf(dispatch, openStore(t, url)).readAll(t, map[string][]string{keptAda: {"PUB", "PRIV", "SHA"}, keptBob: {"PRIV"}})
	dispatch.SetDown(true)

	bare := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	if got, err := bare.Access(projectaccess.OrKept(t.Context()), "PUB", keptAda); err == nil {
		t.Fatalf("Access(OrKept, PUB, ada) at a client with no keeper while Dispatch is down = %+v; want a failure: the outage is not real", got)
	}
	second := keepingClientOf(dispatch, openStore(t, url))
	second.shown(t, "PUB", keptAda, projectaccess.VisibilityPublic, "at a second process")
	second.shown(t, "PRIV", keptAda, projectaccess.VisibilityPrivate, "at a second process")
	second.noProject(t, "SHA", keptAda, "at a second process")
	second.hidden(t, "PRIV", keptBob, "at a second process")
}

func TestAProjectChangeTakesEffectWhenDispatchAnswersAgain(t *testing.T) {
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, storetest.Open(t))
	r.readAll(t, map[string][]string{keptAda: {"PRIV"}})
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: keptCarol})
	r.shown(t, "PRIV", keptAda, projectaccess.VisibilityPrivate, "while Dispatch is down, taken off the list since")

	dispatch.SetDown(false)
	r.clock.advance(projectaccess.CacheTTL)
	if got, err := r.client.Access(projectaccess.OrKept(t.Context()), "PRIV", keptAda); err != nil || got.Visible {
		t.Fatalf("Access(OrKept, PRIV, ada) once Dispatch answers = %+v, %v; want Dispatch's answer: not visible", got, err)
	}
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.hidden(t, "PRIV", keptAda, "while Dispatch is down again, kept off the list")
	if got := r.projectUnchecked(t, "not_visible"); got != 1 {
		t.Fatalf(`broker_project_visibility_unchecked_total{kept="not_visible"} = %d; want 1`, got)
	}

	dispatch.SetDown(false)
	dispatch.SetRow("PRIV", keptProjects()["PRIV"])
	r.clock.advance(projectaccess.CacheTTL)
	r.readAll(t, map[string][]string{keptAda: {"PRIV"}})
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.shown(t, "PRIV", keptAda, projectaccess.VisibilityPrivate, "while Dispatch is down, put back on the list")
}

func TestAnOlderProjectAnswerDoesNotReplaceTheKeptOne(t *testing.T) {
	url := storetest.URL(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	later := keepingClientOf(dispatch, openStore(t, url))
	earlier := keepingClientOf(dispatch, openStore(t, url))
	later.clock.advance(time.Second)
	dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: keptCarol})
	later.readAll(t, map[string][]string{keptAda: {"PRIV"}})
	dispatch.SetRow("PRIV", keptProjects()["PRIV"])
	earlier.readAll(t, map[string][]string{keptAda: {"PRIV"}})
	st := openStore(t, url)
	if standing, found, err := st.KeptProjectStanding(t.Context(), keptAda, "PRIV"); err != nil || !found || standing.Visibility != projectaccess.VisibilityPrivate ||
		standing.Visible || !standing.AskedAt.Equal(later.clock.read()) {
		t.Fatalf("KeptProjectStanding(ada, PRIV) = %+v (found %t, %v); want private, not visible, as asked at the later clock %v",
			standing, found, err, later.clock.read())
	}
	dispatch.SetDown(true)
	keepingClientOf(dispatch, st).hidden(t, "PRIV", keptAda, "after an earlier-asked answer was written last")
}

func TestAProjectAnswerNoWriteKeptStandsOverTheKeptOne(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.readAll(t, map[string][]string{keptAda: {"PRIV"}})
	refuseProjectKeeps(t, st)
	dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: keptCarol})
	r.clock.advance(projectaccess.CacheTTL)
	if got, err := r.client.Access(t.Context(), "PRIV", keptAda); err != nil || got.Visible {
		t.Fatalf("Access(PRIV, ada) once she is off the list = %+v, %v; want not visible", got, err)
	}
	if lines := r.warned("broker: Dispatch's answer of whether a person may see a project could not be kept", keptAda); len(lines) != 1 {
		t.Fatalf("the refused write logged %v; want one WARN line", lines)
	}
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.hidden(t, "PRIV", keptAda, "while Dispatch is down after an answer no write kept")
}

func TestANoSuchProjectNoWriteKeptEndsTheKeptYesAndShowsNothingNew(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.readAll(t, map[string][]string{keptAda: {"PRIV", "SHA"}, keptBob: {"PRIV"}})
	refuseProjectKeeps(t, st)
	dispatch.SetAnswer(http.StatusNotFound, `{"code":"PROJECT_NOT_FOUND","error":"no such project"}`)
	r.clock.advance(projectaccess.CacheTTL)
	for _, project := range []string{"PRIV", "SHA"} {
		if got, err := r.client.Access(t.Context(), project, keptAda); !errors.Is(err, projectaccess.ErrProjectNotFound) {
			t.Fatalf("Access(%s, ada) once Dispatch holds no such project = %+v, %v; want no such project", project, got, err)
		}
	}
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.hidden(t, "PRIV", keptAda, "while Dispatch is down, kept visible before the no such project no write kept")
	r.hidden(t, "PRIV", keptBob, "while Dispatch is down, kept hidden before the no such project no write kept")
	r.noProject(t, "SHA", keptAda, "while Dispatch is down, kept as no project before the same answer no write kept")
}

var acmeRow = projectaccesstest.Row{Visibility: "private", Owner: keptDave, Listed: []string{keptAda}}

func TestAKeptNoSuchProjectIsNotServedBesideALaterAnswerThatItExists(t *testing.T) {
	st := storetest.Open(t)
	t0 := time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC)
	t2 := t0.Add(time.Hour)
	if err := st.KeepProjectStanding(t.Context(), "", "NEWP", store.ProjectStanding{AskedAt: t0}, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.KeepProjectStanding(t.Context(), keptAda, "NEWP", store.ProjectStanding{Visibility: "private", Visible: true, AskedAt: t2}, nil); err != nil {
		t.Fatal(err)
	}
	down := projectaccesstest.NewServer(t, nil, nil)
	down.SetDown(true)
	r := keepingClientOf(down, st)
	_, err := r.client.Access(projectaccess.OrKept(t.Context()), "NEWP", keptBob)
	var missing *projectaccess.ProjectNotFoundError
	if err == nil || errors.As(err, &missing) {
		t.Fatalf("Access(OrKept, NEWP, bob) while Dispatch is down = %v; want refused: NEWP exists since the kept 404 and bob was never asked", err)
	}
}

func TestARefusalIsNotAnsweredFromTheKeptProjectAnswer(t *testing.T) {
	st := storetest.Open(t)
	if err := st.KeepProjectStanding(t.Context(), keptAda, "PUB", store.ProjectStanding{Visibility: "public", Visible: true, AskedAt: time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC)}, nil); err != nil {
		t.Fatal(err)
	}
	for _, refusal := range []struct {
		name   string
		status int
		body   string
	}{
		{"a 401 refusing the broker's own account", http.StatusUnauthorized, `{"code":"NO_IDENTITY","error":"no credential"}`},
		{"a 403 refusing the broker's own account", http.StatusForbidden, `{"code":"ACCESS_ACCOUNT_REQUIRED","error":"not listed"}`},
		{"a 404 naming another code", http.StatusNotFound, `{"code":"NOT_FOUND","error":"no such route"}`},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(refusal.status)
				_, _ = w.Write([]byte(refusal.body))
			}))
			t.Cleanup(server.Close)
			r := newKeptRig(server.URL, "token", st)
			got, err := r.client.Access(projectaccess.OrKept(t.Context()), "PUB", keptAda)
			if err == nil || projectaccess.Unanswered(err) || got.Visible {
				t.Fatalf("Access(OrKept, PUB, ada) on %s = %+v, %v; want the failure, not Unanswered, and nothing served", refusal.name, got, err)
			}
			if served := r.projectUnchecked(t, "public"); served != 0 {
				t.Fatalf(`broker_project_visibility_unchecked_total{kept="public"} on %s = %d; want 0`, refusal.name, served)
			}
		})
	}
}

func TestAnExistenceAnswerNoWriteKeptEndsTheKeptNoSuchProject(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, keptProjects(), keptKinds())
	r := keepingClientOf(dispatch, st)
	r.readAll(t, map[string][]string{keptBob: {"ACME"}})
	refuseProjectKeeps(t, st)
	dispatch.SetRow("ACME", acmeRow)
	r.clock.advance(projectaccess.CacheTTL)
	if got, err := r.client.Access(t.Context(), "ACME", keptAda); err != nil || !got.Visible {
		t.Fatalf("Access(ACME, ada) once ACME is made = %+v, %v; want visible", got, err)
	}
	if lines := r.warned("broker: Dispatch's answer of whether a person may see a project could not be kept", keptAda); len(lines) != 1 {
		t.Fatalf("the refused write logged %v; want one WARN line", lines)
	}
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	r.hidden(t, "ACME", keptCarol, "while Dispatch is down after an answer that ACME exists no write kept")
}

func TestAKeptPublicIsNotServedBesideALaterAnswerThatItIsPrivate(t *testing.T) {
	for _, later := range []struct {
		name, person string
		visible      bool
	}{
		{"a listed person's answer", keptAda, true},
		{"the no-person answer", "", false},
	} {
		t.Run(later.name, func(t *testing.T) {
			st := storetest.Open(t)
			t1 := time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC)
			t2 := t1.Add(time.Hour)
			if err := st.KeepProjectStanding(t.Context(), keptBob, "PUBP", store.ProjectStanding{Visibility: "public", Visible: true, AskedAt: t1}, nil); err != nil {
				t.Fatal(err)
			}
			if err := st.KeepProjectStanding(t.Context(), later.person, "PUBP", store.ProjectStanding{Visibility: "private", Visible: later.visible, AskedAt: t2}, nil); err != nil {
				t.Fatal(err)
			}
			down := projectaccesstest.NewServer(t, nil, nil)
			down.SetDown(true)
			r := keepingClientOf(down, st)
			if got, err := r.client.Access(projectaccess.OrKept(t.Context()), "PUBP", keptBob); err == nil && got.Visible {
				t.Fatalf("Access(OrKept, PUBP, bob) while Dispatch is down = %+v; want refused: the broker keeps a later answer that PUBP is private, and bob was not asked since", got)
			}
		})
	}
}

func TestAPrivateAnswerNoWriteKeptEndsTheKeptPublic(t *testing.T) {
	publicRow := projectaccesstest.Row{Visibility: "public", Owner: keptBob}
	for _, later := range []struct {
		name string
		read func(t *testing.T, r *keptRig)
	}{
		{"a listed person's read", func(t *testing.T, r *keptRig) {
			if got, err := r.client.Access(t.Context(), "PUBP", keptAda); err != nil || !got.Visible || got.Visibility != projectaccess.VisibilityPrivate {
				t.Fatalf("Access(PUBP, ada) once PUBP is private = %+v, %v; want private and visible", got, err)
			}
		}},
		{"the no-person read of States", func(t *testing.T, r *keptRig) {
			states, err := r.client.States(t.Context(), []string{"PUBP"})
			if err != nil || states["PUBP"].Visibility != projectaccess.VisibilityPrivate {
				t.Fatalf("States(PUBP) once PUBP is private = %+v, %v; want private", states, err)
			}
		}},
	} {
		t.Run(later.name, func(t *testing.T) {
			st := storetest.Open(t)
			dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{"PUBP": publicRow}, keptKinds())
			r := keepingClientOf(dispatch, st)
			r.readAll(t, map[string][]string{keptCarol: {"PUBP"}})
			refuseProjectKeeps(t, st)
			dispatch.SetRow("PUBP", projectaccesstest.Row{Visibility: "private", Owner: keptBob, Listed: []string{keptAda}})
			r.clock.advance(projectaccess.CacheTTL)
			later.read(t, r)
			dispatch.SetDown(true)
			r.clock.advance(projectaccess.CacheTTL)
			r.hidden(t, "PUBP", keptCarol, "while Dispatch is down after an answer that PUBP is private no write kept")

			allowProjectKeeps(t, st)
			dispatch.SetDown(false)
			dispatch.SetRow("PUBP", publicRow)
			r.clock.advance(projectaccess.CacheTTL)
			r.readAll(t, map[string][]string{keptDave: {"PUBP"}})
			dispatch.SetDown(true)
			r.clock.advance(projectaccess.CacheTTL)
			r.shown(t, "PUBP", keptDave, projectaccess.VisibilityPublic, "while Dispatch is down, kept public after the unkept private answer")
			r.hidden(t, "PUBP", keptCarol, "while Dispatch is down, after dave's later public answer was kept")
		})
	}
}

func refuseProjectKeeps(t *testing.T, st *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`create or replace function refuse_project_standing_writes() returns trigger language plpgsql as $$
			begin raise exception 'this test refuses every write to project_standing'; end $$`,
		`create trigger project_standing_refused before insert or update on project_standing
			for each row execute function refuse_project_standing_writes()`,
	} {
		if _, err := st.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func allowProjectKeeps(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := st.Pool.Exec(context.Background(), `drop trigger project_standing_refused on project_standing`); err != nil {
		t.Fatal(err)
	}
}
