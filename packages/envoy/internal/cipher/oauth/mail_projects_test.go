package oauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func TestOnlyTheOptedInMailReaderLosesTheLastProject(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: {Visibility: "private", Owner: person}}, person)
	f := newExchangeFixture(t, d.configure)
	f.registers(t, account, "mail-pod", "mail-session")
	token := f.exchanged(t, exchangeForm(f.podToken(t, "mail-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "mail-session"), newKey(t))
	ctx := oauth.WithMailProjects(t.Context())
	before, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || !before.Active || !slices.Equal(before.Projects, []string{project}) || before.ProjectsCheckedAt == 0 {
		t.Fatalf("before removal = %+v, %v", before, err)
	}
	d.standIn.SetRow(project, projectaccesstest.Row{Visibility: "private", Owner: otherPerson})
	d.ahead.Add(int64(2 * time.Minute))
	after, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || !after.Active || after.Projects == nil || len(after.Projects) != 0 || !slices.Equal(after.IssuedProjects, []string{project}) {
		t.Fatalf("after removal = %+v, %v; want active with explicit empty effective projects", after, err)
	}
	oldCaller, oldErr := ciphertoken.SessionCaller(before)
	caller, callErr := ciphertoken.SessionCaller(after)
	if oldErr != nil || callErr != nil || caller.Principal() != oldCaller.Principal() || len(caller.Projects) != 0 {
		t.Errorf("identity before %q (%v), after %q (%v); effective %v", oldCaller.Principal(), oldErr, caller.Principal(), callErr, caller.Projects)
	}
	wire, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(wire, &fields); err != nil || string(fields["projects"]) != "[]" {
		t.Errorf("effective projects on wire = %s, %v; want []", fields["projects"], err)
	}
	legacy, err := f.provider.IntrospectAs(t.Context(), token, testReader)
	if err != nil || !slices.Equal(legacy.Projects, []string{project}) || legacy.IssuedProjects != nil || legacy.ProjectsCheckedAt != 0 {
		t.Errorf("old reader = %+v, %v; want its issued projects and no new members", legacy, err)
	}
	batch, err := f.provider.IntrospectBatch(ctx, []string{token, token}, testReader)
	if err != nil || len(batch) != 2 {
		t.Fatalf("mail batch = %+v, %v", batch, err)
	}
	for _, got := range batch {
		if got.Err != nil || !got.Answer.Active || got.Answer.Projects == nil || len(got.Answer.Projects) != 0 || !slices.Equal(got.Answer.IssuedProjects, []string{project}) {
			t.Errorf("batch position = %+v; want explicit empty projects with issued identity", got)
		}
	}
}

func TestMailIntrospectionKeepsAProjectsOriginalTimeWhileDispatchIsAway(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: {Visibility: "private", Owner: person}}, person)
	f := newExchangeFixture(t, d.configure)
	f.registers(t, account, "outage-pod", "outage-session")
	token := f.exchanged(t, exchangeForm(f.podToken(t, "outage-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "outage-session"), newKey(t))
	ctx := oauth.WithMailProjects(t.Context())
	before, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || before.ProjectsCheckedAt == 0 {
		t.Fatalf("before outage = %+v, %v", before, err)
	}
	d.standIn.SetProjectsDown(true)
	d.ahead.Add(int64(15 * time.Minute))
	for range 2 {
		after, err := f.provider.IntrospectAs(ctx, token, testReader)
		if err != nil || !after.Active || !slices.Equal(after.Projects, before.Projects) || after.ProjectsCheckedAt != before.ProjectsCheckedAt {
			t.Fatalf("during outage = %+v, %v; want projects %v checked at %d", after, err, before.Projects, before.ProjectsCheckedAt)
		}
	}
	d.standIn.SetProjectsDown(false)
	d.pastCache()
	after, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || after.ProjectsCheckedAt <= before.ProjectsCheckedAt {
		t.Errorf("after recovery = %+v, %v; want a new Dispatch check", after, err)
	}
}

func TestAMailReaderWithNoDispatchAnswerKeepsTheProjectWithoutATime(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	f.registers(t, account, "unchecked-pod", "unchecked-session")
	token := f.exchanged(t, exchangeForm(f.podToken(t, "unchecked-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "unchecked-session"), newKey(t))
	answer, err := f.provider.IntrospectAs(oauth.WithMailProjects(t.Context()), token, testReader)
	if err != nil || !answer.Active || !slices.Equal(answer.Projects, []string{project}) || answer.ProjectsCheckedAt != 0 {
		t.Fatalf("unchecked = %+v, %v; want the project retained without a usable time", answer, err)
	}
	if answer.IssuedProjects == nil {
		t.Error("an opted-in answer omitted its issued claim")
	}
}

func TestMailIntrospectionUsesTheSelectedProjectReader(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: {Visibility: "private", Owner: person}}, person)
	var checkProjects atomic.Bool
	checkProjects.Store(true)
	f := newExchangeFixture(t, func(c *oauth.Config) {
		d.configure(c)
		c.Exchange.ProjectsUnder = func(_ *policy.Set, access projectaccess.Access) projectaccess.Access {
			if checkProjects.Load() {
				return access
			}
			return nil
		}
	})
	const session = "selected-mail-reader"
	f.registers(t, account, "selected-mail-pod", session)
	token := f.exchanged(t, exchangeForm(f.podToken(t, "selected-mail-pod", nil), oauthwire.SubjectTokenTypeKubernetes, session), newKey(t))
	ctx := oauth.WithMailProjects(t.Context())
	checked, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || !checked.Active || checked.ProjectsCheckedAt == 0 {
		t.Fatalf("selected reader = %+v, %v; want an active token with a check time", checked, err)
	}
	checkProjects.Store(false)
	unchecked, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || !unchecked.Active || unchecked.ProjectsCheckedAt != 0 ||
		!slices.Equal(unchecked.Projects, []string{project}) || !slices.Equal(unchecked.IssuedProjects, []string{project}) {
		t.Fatalf("disabled reader = %+v, %v; want issued and effective projects without a check time", unchecked, err)
	}
}

func TestAPartialProjectOutageNeverRefreshesTheOldestMailCheck(t *testing.T) {
	t.Parallel()
	const removed, unavailable, visible = "AAA", "BBB", "CCC"
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{
		removed: {Visibility: "private", Owner: person}, unavailable: {Visibility: "private", Owner: person}, visible: {Visibility: "private", Owner: person},
	}, person)
	target, err := url.Parse(d.standIn.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var partial atomic.Bool
	var unanswered atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if partial.Load() && (r.URL.Path == "/api/v1/projects/BBB/membership" || r.URL.Path == "/api/v1/projects/NEW/membership") {
			unanswered.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"the project read is unavailable"}`))
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	d.access = projectaccess.New(server.URL, d.account, nil)
	d.access.UseClock(d.now)
	d.access.Keep(d.store, nil, nil)
	f := newExchangeFixture(t, d.configure)
	mint := func(session string, projects []string) string {
		t.Helper()
		token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, oauthstore.MintedGrant{
			ID: session, Session: session, Principal: person, Subject: person, ExpiresAt: time.Now().Add(time.Hour),
			Claims: oauthwire.Claims{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: projects},
		}), "mail-key")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	token := mint("mail-partial", []string{removed, unavailable, visible})
	ctx := oauth.WithMailProjects(t.Context())
	before, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || before.ProjectsCheckedAt == 0 {
		t.Fatalf("before partial outage = %+v, %v", before, err)
	}
	kept, err := projectaccess.KeptMailAccess(ctx, d.access, unavailable, person)
	if err != nil || kept.AskedAt.IsZero() {
		t.Fatalf("unavailable project's kept check = %+v, %v", kept, err)
	}
	d.standIn.SetRow(removed, projectaccesstest.Row{Visibility: "private", Owner: otherPerson})
	d.ahead.Add(int64(2 * time.Minute))
	partial.Store(true)
	for range 2 {
		after, err := f.provider.IntrospectAs(ctx, token, testReader)
		if err != nil || !after.Active || !slices.Equal(after.Projects, []string{unavailable, visible}) || after.ProjectsCheckedAt != kept.AskedAt.UnixMilli() {
			t.Fatalf("partial outage = %+v, %v; want only explicit removal and original check %d", after, err, kept.AskedAt.UnixMilli())
		}
	}
	calls := unanswered.Load()
	results, err := f.provider.IntrospectBatch(ctx, []string{token, token}, testReader)
	if err != nil || len(results) != 2 || unanswered.Load()-calls != 1 {
		t.Fatalf("duplicate batch = %+v, %v; unavailable project asked %d times, want once", results, err, unanswered.Load()-calls)
	}
	for _, result := range results {
		if result.Err != nil || !slices.Equal(result.Answer.Projects, []string{unavailable, visible}) || result.Answer.ProjectsCheckedAt != kept.AskedAt.UnixMilli() {
			t.Errorf("partial batch position = %+v", result)
		}
	}
	unchecked, err := f.provider.IntrospectAs(ctx, mint("mail-unknown", []string{"NEW"}), testReader)
	if err != nil || !unchecked.Active || !slices.Equal(unchecked.Projects, []string{"NEW"}) || unchecked.ProjectsCheckedAt != 0 {
		t.Errorf("never answered project = %+v, %v; want retained project with no time", unchecked, err)
	}
}

func TestHungDispatchReadsKeepEveryProjectsOriginalMailVerdict(t *testing.T) {
	t.Parallel()
	projects := make([]string, oauthwire.MaxProjects)
	rows := make(map[string]projectaccesstest.Row, len(projects))
	for i := range projects {
		projects[i] = fmt.Sprintf("P%02d", i)
		rows[projects[i]] = projectaccesstest.Row{Visibility: "private", Owner: person}
	}
	d := newHoldDispatch(t, rows, person)
	target, err := url.Parse(d.standIn.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var hangs atomic.Bool
	var started atomic.Int64
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hangs.Load() && strings.HasPrefix(r.URL.Path, "/api/v1/projects/") {
			started.Add(1)
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	d.access = projectaccess.New(server.URL, d.account, nil)
	d.access.UseClock(d.now)
	d.access.Keep(d.store, nil, nil)
	for _, project := range projects {
		if answer, _, err := projectaccess.LiveMailAccess(t.Context(), d.access, project, person); err != nil || !answer.Visible {
			t.Fatalf("seeded project %s = %+v, %v", project, answer, err)
		}
	}
	f := newExchangeFixture(t, d.configure)
	token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, oauthstore.MintedGrant{
		ID: "hung-mail", Session: "hung-mail", Principal: person, Subject: person,
		ExpiresAt: time.Now().Add(time.Hour),
		Claims:    oauthwire.Claims{Session: "hung-mail", Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: projects},
	}), "mail-key")
	if err != nil {
		t.Fatal(err)
	}
	ctx := oauth.WithMailProjects(t.Context())
	before, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || before.ProjectsCheckedAt <= 0 || !slices.Equal(before.Projects, projects) {
		t.Fatalf("initial mail = %+v, %v", before, err)
	}
	var oldestKept time.Time
	for _, project := range projects[:len(projects)-1] {
		kept, err := projectaccess.KeptMailAccess(ctx, d.access, project, person)
		if err != nil || kept.AskedAt.IsZero() {
			t.Fatalf("project %s's kept check = %+v, %v", project, kept, err)
		}
		if oldestKept.IsZero() || kept.AskedAt.Before(oldestKept) {
			oldestKept = kept.AskedAt
		}
	}
	refused := projects[len(projects)-1]
	d.standIn.SetRow(refused, projectaccesstest.Row{Visibility: "private", Owner: otherPerson})
	d.ahead.Add(int64(2 * time.Minute))
	answer, _, err := projectaccess.LiveMailAccess(t.Context(), d.access, refused, person)
	if err != nil || answer.Visible {
		t.Fatalf("last project's refusal = %+v, %v", answer, err)
	}
	d.pastCache()
	hangs.Store(true)
	for _, batch := range []bool{false, true} {
		start := time.Now()
		var answers []oauth.IntrospectionResult
		if batch {
			answers, err = f.provider.IntrospectBatch(ctx, []string{token, token}, testReader)
		} else {
			answer, readErr := f.provider.IntrospectAs(ctx, token, testReader)
			answers = []oauth.IntrospectionResult{{Answer: answer, Err: readErr}}
		}
		if err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took >= 1500*time.Millisecond {
			t.Fatalf("mail projection took %v while Dispatch hung; want its one-second shared budget", took)
		}
		for _, got := range answers {
			if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, projects[:len(projects)-1]) ||
				got.Answer.ProjectsCheckedAt != oldestKept.UnixMilli() {
				t.Errorf("mail during hung Dispatch = %+v; want every kept project except %s and original time %d", got, refused, oldestKept.UnixMilli())
			}
		}
	}
	if started.Load() < 4 {
		t.Fatalf("only %d project requests reached the hanging Dispatch", started.Load())
	}
}

type mailSlowKeptReader struct {
	projectaccess.Keeper
}

func (k *mailSlowKeptReader) KeptProjectStanding(ctx context.Context, _, _ string) (store.ProjectStanding, bool, error) {
	<-ctx.Done()
	return store.ProjectStanding{}, false, ctx.Err()
}

func TestSlowKeptReadsLeaveTimeForEveryHealthyLiveMailProject(t *testing.T) {
	t.Parallel()
	for _, batch := range []bool{false, true} {
		name := "scalar"
		if batch {
			name = "batch"
		}
		t.Run(name, func(t *testing.T) {
			projects := make([]string, oauthwire.MaxProjects)
			rows := make(map[string]projectaccesstest.Row, len(projects))
			for i := range projects {
				projects[i] = fmt.Sprintf("P%02d", i)
				rows[projects[i]] = projectaccesstest.Row{Visibility: "private", Owner: person}
			}
			d := newHoldDispatch(t, rows, person)
			checked := time.Now().Truncate(time.Millisecond)
			d.access.UseClock(func() time.Time { return checked })
			d.access.Keep(&mailSlowKeptReader{Keeper: d.store}, nil, nil)
			f := newExchangeFixture(t, d.configure)
			mint := func(session string, scope []string) string {
				t.Helper()
				token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, oauthstore.MintedGrant{
					ID: session, Session: session, Principal: person, Subject: person,
					ExpiresAt: time.Now().Add(time.Hour),
					Claims:    oauthwire.Claims{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: scope},
				}), "mail-key")
				if err != nil {
					t.Fatal(err)
				}
				return token
			}
			var tokens []string
			if batch {
				for i, project := range projects {
					tokens = append(tokens, mint(fmt.Sprintf("slow-kept-%d", i), []string{project}))
				}
			} else {
				tokens = []string{mint("slow-kept", projects)}
			}
			ctx := oauth.WithMailProjects(t.Context())
			start := time.Now()
			var answers []oauth.IntrospectionResult
			if batch {
				var err error
				answers, err = f.provider.IntrospectBatch(ctx, tokens, testReader)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				answer, err := f.provider.IntrospectAs(ctx, tokens[0], testReader)
				answers = []oauth.IntrospectionResult{{Answer: answer, Err: err}}
			}
			if took := time.Since(start); took >= 1500*time.Millisecond {
				t.Fatalf("mail projection took %v with a blocked kept store; want its one-second shared budget", took)
			}
			if len(answers) != len(tokens) {
				t.Fatalf("mail answers = %d, want %d", len(answers), len(tokens))
			}
			for i, got := range answers {
				want := projects
				if batch {
					want = projects[i : i+1]
				}
				if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, want) ||
					got.Answer.ProjectsCheckedAt != checked.UnixMilli() {
					t.Errorf("healthy live mail position %d = %+v; want projects %v checked at %d", i, got, want, checked.UnixMilli())
				}
			}
		})
	}
}

func TestMailKeepsARememberedRefusalAfterSlowKeptReadsSpendTheirTime(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name, refused string
		retained      []string
	}{
		{"refused_first", "AAA", []string{"BBB", "CCC", "DDD", "EEE"}},
		{"refused_last", "EEE", []string{"AAA", "BBB", "CCC", "DDD"}},
	} {
		for _, batch := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/batch_%t", order.name, batch), func(t *testing.T) {
				projects := []string{"AAA", "BBB", "CCC", "DDD", "EEE"}
				rows := make(map[string]projectaccesstest.Row, len(projects))
				for _, key := range projects {
					rows[key] = projectaccesstest.Row{Visibility: "private", Owner: person}
				}
				d := newHoldDispatch(t, rows, person)
				refusedAt := time.Now().Truncate(time.Millisecond)
				now := refusedAt.Add(-2 * time.Minute)
				remembering := projectaccess.New(d.standIn.URL, d.account, nil)
				remembering.UseClock(func() time.Time { return now })
				remembering.Keep(&mailSlowKeptReader{Keeper: d.store}, nil, nil)
				for _, key := range projects {
					if answer, _, err := projectaccess.LiveMailAccess(t.Context(), remembering, key, person); err != nil || !answer.Visible || !answer.AskedAt.Equal(now) {
						t.Fatalf("initial authorization of %s = %+v, %v; want visible at %s", key, answer, err, now)
					}
				}
				f := newExchangeFixture(t, func(c *oauth.Config) {
					c.Exchange.Projects, c.Exchange.Hold = remembering, d.gate
				})
				scopes := [][]string{projects}
				if batch {
					scopes = [][]string{{"AAA"}, {"BBB"}, {"CCC"}, {"DDD"}, {"EEE"}}
				}
				tokens := make([]string, len(scopes))
				for i, scope := range scopes {
					session := fmt.Sprintf("spent-kept-%d", i)
					token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, oauthstore.MintedGrant{
						ID: session, Session: session, Principal: person, Subject: person,
						ExpiresAt: time.Now().Add(time.Hour),
						Claims:    oauthwire.Claims{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: scope},
					}), "mail-key")
					if err != nil {
						t.Fatal(err)
					}
					mailSetRequestedAt(t, f.fixture, token, now)
					tokens[i] = token
				}
				mailRefuseStandingWrites(t, d.store)
				d.standIn.SetRow(order.refused, projectaccesstest.Row{Visibility: "private", Owner: otherPerson})
				now = refusedAt
				if answer, _, err := projectaccess.LiveMailAccess(t.Context(), remembering, order.refused, person); err != nil || answer.Visible || !answer.AskedAt.Equal(refusedAt) {
					t.Fatalf("live refusal = %+v, %v; want not visible at %s", answer, err, refusedAt)
				}
				if standing, found, err := d.store.KeptProjectStanding(t.Context(), person, order.refused); err != nil || !found || !standing.Visible || !standing.AskedAt.Equal(refusedAt.Add(-2*time.Minute)) {
					t.Fatalf("standing after the failed refusal write = %+v, %t, %v; want the original authorization", standing, found, err)
				}
				now = refusedAt.Add(projectaccess.CacheTTL + time.Second)
				spent, cancel := context.WithCancel(t.Context())
				cancel()
				if answer, err := projectaccess.KeptMailAccess(spent, remembering, order.refused, person); err != nil || answer.Visible || !answer.AskedAt.Equal(refusedAt) {
					t.Fatalf("remembered refusal = %+v, %v; want not visible at %s", answer, err, refusedAt)
				}
				t.Run("dispatch_away", func(t *testing.T) {
					d.standIn.SetProjectsDown(true)
					for i, got := range mailIntrospect(t, f.provider, tokens, batch) {
						want, checkedAt := order.retained, int64(0)
						if batch {
							want = scopes[i]
							if projects[i] == order.refused {
								want, checkedAt = []string{}, refusedAt.UnixMilli()
							}
						}
						if got.Err != nil || !got.Answer.Active || got.Answer.Projects == nil || !slices.Equal(got.Answer.Projects, want) ||
							got.Answer.ProjectsCheckedAt != checkedAt {
							t.Errorf("mail position %d after the kept reads spent their time = %+v; want projects %v checked at %d", i, got, want, checkedAt)
						}
					}
				})
				t.Run("dispatch_shows_it_again", func(t *testing.T) {
					d.standIn.SetRow(order.refused, projectaccesstest.Row{Visibility: "private", Owner: person})
					d.standIn.SetProjectsDown(false)
					for i, got := range mailIntrospect(t, f.provider, tokens, batch) {
						if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, scopes[i]) ||
							got.Answer.ProjectsCheckedAt != now.UnixMilli() {
							t.Errorf("mail position %d while Dispatch shows every project = %+v; want projects %v checked at %d", i, got, scopes[i], now.UnixMilli())
						}
					}
				})
			})
		}
	}
}

func TestMailBatchKeepsEachProjectsIndependentOriginalTime(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{
		"AAA": {Visibility: "private", Owner: person},
		"BBB": {Visibility: "private", Owner: person},
	}, person)
	first := time.Now().Add(-2 * time.Minute).Truncate(time.Millisecond)
	second := first.Add(time.Minute)
	checked := first
	d.access.UseClock(func() time.Time { return checked })
	if answer, _, err := projectaccess.LiveMailAccess(t.Context(), d.access, "AAA", person); err != nil || !answer.Visible {
		t.Fatalf("first project's live check = %+v, %v", answer, err)
	}
	checked = second
	if answer, _, err := projectaccess.LiveMailAccess(t.Context(), d.access, "BBB", person); err != nil || !answer.Visible {
		t.Fatalf("second project's live check = %+v, %v", answer, err)
	}
	d.standIn.SetProjectsDown(true)
	d.access = projectaccess.New(d.standIn.URL, d.account, nil)
	d.access.Keep(d.store, nil, nil)
	f := newExchangeFixture(t, d.configure)
	var tokens []string
	for _, project := range []string{"AAA", "BBB"} {
		token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, oauthstore.MintedGrant{
			ID: "independent-" + project, Session: "independent-" + project, Principal: person, Subject: person,
			ExpiresAt: time.Now().Add(time.Hour),
			Claims:    oauthwire.Claims{Session: "independent-" + project, Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{project}},
		}), "mail-key")
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, token)
	}
	answers, err := f.provider.IntrospectBatch(oauth.WithMailProjects(t.Context()), tokens, testReader)
	if err != nil || len(answers) != 2 {
		t.Fatalf("independent mail batch = %+v, %v", answers, err)
	}
	for i, want := range []struct {
		project string
		asked   time.Time
	}{{"AAA", first}, {"BBB", second}} {
		got := answers[i]
		if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, []string{want.project}) ||
			got.Answer.ProjectsCheckedAt != want.asked.UnixMilli() {
			t.Errorf("independent project position %d = %+v; want %s checked at %d", i, got, want.project, want.asked.UnixMilli())
		}
	}
}

func mailRefuseStandingWrites(t *testing.T, st *store.Store) func() {
	t.Helper()
	for _, statement := range []string{
		`create function refuse_mail_project_writes() returns trigger language plpgsql as $$
			begin raise exception 'the test refuses project standing writes'; end $$`,
		`create trigger mail_project_writes_refused before insert or update on project_standing
			for each row execute function refuse_mail_project_writes()`,
	} {
		if _, err := st.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	return func() {
		t.Helper()
		if _, err := st.Pool.Exec(t.Context(), `drop trigger mail_project_writes_refused on project_standing`); err != nil {
			t.Fatal(err)
		}
	}
}

func mailIntrospect(t *testing.T, provider *oauth.Provider, tokens []string, batch bool) []oauth.IntrospectionResult {
	t.Helper()
	ctx := oauth.WithMailProjects(t.Context())
	if batch {
		answers, err := provider.IntrospectBatch(ctx, tokens, testReader)
		if err != nil || len(answers) != len(tokens) {
			t.Fatalf("mail batch = %+v, %v; want %d positions", answers, err, len(tokens))
		}
		return answers
	}
	answers := make([]oauth.IntrospectionResult, len(tokens))
	for i, token := range tokens {
		answers[i].Answer, answers[i].Err = provider.IntrospectAs(ctx, token, testReader)
	}
	return answers
}

func mailReplica(t *testing.T, f *exchangeFixture, d *holdDispatch, access *projectaccess.Client) *oauth.Provider {
	t.Helper()
	return newFixtureOn(t, f.dsn, func(c *oauth.Config) {
		c.Exchange = f.config
		c.Exchange.Projects, c.Exchange.Hold = access, d.gate
	}).provider
}

func mailSetRequestedAt(t *testing.T, f *fixture, token string, at time.Time) {
	t.Helper()
	_, signature, _ := strings.Cut(token, ".")
	tag, err := f.pool.Exec(t.Context(), `update oauth_access_tokens set request = jsonb_set(request, '{requestedAt}', to_jsonb($2::timestamptz)) where signature = $1`, signature, at)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the token's request time: %d rows, %v; want one", tag.RowsAffected(), err)
	}
}

func mailSameSecondUnkeptAllow(t *testing.T, renewal, batch bool) {
	t.Helper()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{
		project: {Visibility: "private", Owner: person},
	}, person)
	at := time.Now().Truncate(time.Second)
	checked := at.Add(-2 * time.Minute)
	d.access.UseClock(func() time.Time { return checked })
	var f *exchangeFixture
	var issue func() string
	if renewal {
		moving := clocktest.Held()
		moving.Set(checked)
		pilot := pilotFixtureWith(t, func(c *oauth.Config) {
			d.configure(c)
			c.Exchange.Clock = moving
		}, nil)
		key := newKey(t)
		binding := registerPilot(t, pilot, key, 1)
		pilot.exchanged(t, exchangeForm(pilot.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key)
		f = pilot.exchangeFixture
		f.config.MachineCredentials, f.config.PersonSignIns = recordCredential, pilot.record
		issue = func() string {
			moving.Set(checked)
			status, _, body := pilot.post(t, "/actor-bindings/"+binding.ID+"/renew", nil, key)
			return accessTokenOf(t, status, body)
		}
	} else {
		f = newExchangeFixture(t, d.configure)
		f.registers(t, account, "same-second-pod", "same-second-mail")
		issue = func() string {
			token := f.exchanged(t, exchangeForm(f.podToken(t, "same-second-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "same-second-mail"), newKey(t))
			mailSetRequestedAt(t, f.fixture, token, at)
			return token
		}
	}
	d.standIn.SetRow(project, projectaccesstest.Row{Visibility: "private", Owner: otherPerson})
	refusedAt := at.Add(100 * time.Millisecond)
	refusing := projectaccess.New(d.standIn.URL, d.account, nil)
	refusing.Keep(d.store, nil, nil)
	refusing.UseClock(func() time.Time { return refusedAt })
	if answer, _, err := projectaccess.LiveMailAccess(t.Context(), refusing, project, person); err != nil || answer.Visible {
		t.Fatalf("same-second stored refusal = %+v, %v", answer, err)
	}
	cached := projectaccess.New(d.standIn.URL, d.account, nil)
	cached.UseClock(func() time.Time { return refusedAt })
	if answer, err := cached.Access(t.Context(), project, person); err != nil || answer.Visible {
		t.Fatalf("same-second cached refusal = %+v, %v", answer, err)
	}
	restore := mailRefuseStandingWrites(t, d.store)
	d.standIn.SetRow(project, projectaccesstest.Row{Visibility: "private", Owner: person})
	checked = at.Add(600 * time.Millisecond)
	token := issue()
	_, signature, _ := strings.Cut(token, ".")
	request, err := f.store.GetAccessTokenSession(t.Context(), signature, oauthstore.NewExchangeSession())
	if err != nil {
		t.Fatal(err)
	}
	if !request.GetRequestedAt().Equal(at) {
		t.Fatalf("same-second token requested at %s, want %s", request.GetRequestedAt(), at)
	}
	if answer, err := projectaccess.KeptMailAccess(t.Context(), d.access, project, person); err != nil || !answer.Visible || !answer.AskedAt.Equal(checked) {
		t.Fatalf("same-second unkept allow = %+v, %v; want live yes at %s", answer, err, checked)
	}
	d.standIn.SetProjectsDown(true)
	checked = checked.Add(projectaccess.CacheTTL + time.Second)
	sibling := projectaccess.New(d.standIn.URL, d.account, nil)
	sibling.Keep(d.store, nil, nil)
	for _, provider := range []*oauth.Provider{
		f.provider,
		mailReplica(t, f, d, cached),
		mailReplica(t, f, d, sibling),
	} {
		for _, got := range mailIntrospect(t, provider, []string{token, token}, batch) {
			if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, []string{project}) || got.Answer.ProjectsCheckedAt != 0 {
				t.Fatalf("same-second refusal after failed allow write = %+v; want the project retained with no check time", got)
			}
		}
	}
	restore()
}

func TestMailKeepsANewTokensProjectWhenAnOlderRefusalOutlivesAFailedAllowWrite(t *testing.T) {
	t.Parallel()
	for _, renewal := range []bool{false, true} {
		for _, batch := range []bool{false, true} {
			t.Run(fmt.Sprintf("same_second/renewal_%t/batch_%t", renewal, batch), func(t *testing.T) {
				mailSameSecondUnkeptAllow(t, renewal, batch)
			})
		}
	}
	for _, persisted := range []bool{false, true} {
		for _, batch := range []bool{false, true} {
			t.Run(fmt.Sprintf("persisted_%t/batch_%t", persisted, batch), func(t *testing.T) {
				d := newHoldDispatch(t, map[string]projectaccesstest.Row{
					project: {Visibility: "private", Owner: otherPerson},
				}, person)
				deniedAt := time.Now().Add(-2 * time.Minute).Truncate(time.Millisecond)
				checked := deniedAt
				d.access.UseClock(func() time.Time { return checked })
				var restore func()
				if !persisted {
					restore = mailRefuseStandingWrites(t, d.store)
				}
				if answer, _, err := projectaccess.LiveMailAccess(t.Context(), d.access, project, person); err != nil || answer.Visible {
					t.Fatalf("initial refusal = %+v, %v", answer, err)
				}
				cachedRefusal := projectaccess.New(d.standIn.URL, d.account, nil)
				cachedRefusal.UseClock(func() time.Time { return deniedAt })
				if answer, err := cachedRefusal.Access(t.Context(), project, person); err != nil || answer.Visible {
					t.Fatalf("cached refusal = %+v, %v", answer, err)
				}
				if persisted {
					restore = mailRefuseStandingWrites(t, d.store)
				}
				d.standIn.SetRow(project, projectaccesstest.Row{Visibility: "private", Owner: person})
				checked = time.Now().Truncate(time.Millisecond)
				f := newExchangeFixture(t, d.configure)
				f.registers(t, account, "rejoined-pod", "rejoined-mail")
				token := f.exchanged(t, exchangeForm(f.podToken(t, "rejoined-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "rejoined-mail"), newKey(t))
				allowedAt := checked
				for _, got := range mailIntrospect(t, f.provider, []string{token, token}, batch) {
					if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, []string{project}) ||
						got.Answer.ProjectsCheckedAt != allowedAt.UnixMilli() {
						t.Fatalf("current unkept allow = %+v; want original live time %d", got, allowedAt.UnixMilli())
					}
				}
				d.standIn.SetProjectsDown(true)
				checked = checked.Add(projectaccess.CacheTTL + time.Second)
				for _, got := range mailIntrospect(t, f.provider, []string{token, token}, batch) {
					if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, []string{project}) || got.Answer.ProjectsCheckedAt != 0 {
						t.Fatalf("old refusal after unkept allow = %+v; want the issued project without a usable time", got)
					}
				}
				cached := mailReplica(t, f, d, cachedRefusal)
				for _, got := range mailIntrospect(t, cached, []string{token, token}, batch) {
					if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, []string{project}) || got.Answer.ProjectsCheckedAt != 0 {
						t.Fatalf("cached refusal before the new token = %+v; want the issued project without a usable time", got)
					}
				}
				sibling := projectaccess.New(d.standIn.URL, d.account, nil)
				sibling.Keep(d.store, nil, nil)
				second := mailReplica(t, f, d, sibling)
				for _, got := range mailIntrospect(t, second, []string{token, token}, batch) {
					if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, []string{project}) || got.Answer.ProjectsCheckedAt != 0 {
						t.Fatalf("second broker after unkept allow = %+v; want the issued project without a usable time", got)
					}
				}
				restore()
				d.standIn.SetProjectsDown(false)
				recoveredAt := time.Now().Add(time.Minute).Truncate(time.Millisecond)
				sibling.UseClock(func() time.Time { return recoveredAt })
				for _, got := range mailIntrospect(t, second, []string{token, token}, batch) {
					if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, []string{project}) ||
						got.Answer.ProjectsCheckedAt != recoveredAt.UnixMilli() {
						t.Fatalf("mail after recovery = %+v; want the project's new live time %d", got, recoveredAt.UnixMilli())
					}
				}
			})
		}
	}
}

func TestMailComparesAStoredRefusalWithEachTokensOwnAuthorizationTime(t *testing.T) {
	t.Parallel()
	for _, batch := range []bool{false, true} {
		t.Run(fmt.Sprintf("batch_%t", batch), func(t *testing.T) {
			d := newHoldDispatch(t, map[string]projectaccesstest.Row{
				project: {Visibility: "private", Owner: person},
			}, person)
			f := newExchangeFixture(t, d.configure)
			f.registers(t, account, "before-refusal-pod", "before-refusal-mail")
			before := f.exchanged(t, exchangeForm(f.podToken(t, "before-refusal-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "before-refusal-mail"), newKey(t))
			d.standIn.SetRow(project, projectaccesstest.Row{Visibility: "private", Owner: otherPerson})
			refusedAt := time.Now().Truncate(time.Microsecond)
			mailSetRequestedAt(t, f.fixture, before, refusedAt.Add(-time.Minute-time.Millisecond))
			refusing := projectaccess.New(d.standIn.URL, d.account, nil)
			refusing.Keep(d.store, nil, nil)
			refusing.UseClock(func() time.Time { return refusedAt })
			if answer, _, err := projectaccess.LiveMailAccess(t.Context(), refusing, project, person); err != nil || answer.Visible {
				t.Fatalf("refusal after first token = %+v, %v", answer, err)
			}
			restore := mailRefuseStandingWrites(t, d.store)
			d.standIn.SetRow(project, projectaccesstest.Row{Visibility: "private", Owner: person})
			d.pastCache()
			f.registers(t, account, "after-refusal-pod", "after-refusal-mail")
			after := f.exchanged(t, exchangeForm(f.podToken(t, "after-refusal-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "after-refusal-mail"), newKey(t))
			mailSetRequestedAt(t, f.fixture, after, refusedAt.Add(-time.Minute))
			d.standIn.SetProjectsDown(true)
			sibling := projectaccess.New(d.standIn.URL, d.account, nil)
			sibling.Keep(d.store, nil, nil)
			second := mailReplica(t, f, d, sibling)
			answers := mailIntrospect(t, second, []string{before, after, before, after}, batch)
			for i, got := range answers {
				want := []string{}
				if i%2 == 1 {
					want = []string{project}
				}
				if got.Err != nil || !got.Answer.Active || got.Answer.Projects == nil || !slices.Equal(got.Answer.Projects, want) ||
					(i%2 == 1 && got.Answer.ProjectsCheckedAt != 0) || (i%2 == 0 && got.Answer.ProjectsCheckedAt != refusedAt.UnixMilli()) {
					t.Errorf("per-token refusal position %d = %+v; want projects %v and uncertainty only for the newer token", i, got, want)
				}
			}
			restore()
		})
	}
}

func TestMailKeepsAProjectOutAfterANoSuchProjectAnswerWasNotKept(t *testing.T) {
	t.Parallel()
	for _, batch := range []bool{false, true} {
		t.Run(fmt.Sprintf("batch_%t", batch), func(t *testing.T) {
			d := newHoldDispatch(t, map[string]projectaccesstest.Row{
				project: {Visibility: "private", Owner: person},
			}, person)
			f := newExchangeFixture(t, d.configure)
			f.registers(t, account, "before-missing-pod", "before-missing-mail")
			before := f.exchanged(t, exchangeForm(f.podToken(t, "before-missing-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "before-missing-mail"), newKey(t))
			f.registers(t, account, "after-missing-pod", "after-missing-mail")
			after := f.exchanged(t, exchangeForm(f.podToken(t, "after-missing-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "after-missing-mail"), newKey(t))
			missingAt := time.Now().Truncate(time.Microsecond)
			mailSetRequestedAt(t, f.fixture, before, missingAt.Add(-time.Minute-time.Millisecond))
			mailSetRequestedAt(t, f.fixture, after, missingAt.Add(-time.Minute))
			dispatch := projectaccesstest.NewServer(t, nil, nil)
			now := missingAt
			remembering := projectaccess.New(dispatch.URL, dispatch.Account, nil)
			remembering.Keep(d.store, nil, nil)
			remembering.UseClock(func() time.Time { return now })
			mailRefuseStandingWrites(t, d.store)
			if answer, _, err := projectaccess.LiveMailAccess(t.Context(), remembering, project, person); !errors.Is(err, projectaccess.ErrProjectNotFound) {
				t.Fatalf("live lookup of a project Dispatch does not hold = %+v, %v; want no such project", answer, err)
			}
			if standing, found, err := d.store.KeptProjectStanding(t.Context(), person, project); err != nil || !found || !standing.Visible || !standing.AskedAt.Before(missingAt) {
				t.Fatalf("standing after the failed write = %+v, %t, %v; want the allow from before %s", standing, found, err, missingAt)
			}
			dispatch.SetProjectsDown(true)
			now = missingAt.Add(projectaccess.CacheTTL + time.Second)
			broker := mailReplica(t, f, d, remembering)
			tokens := []string{before, after, before, after}
			for i, got := range mailIntrospect(t, broker, tokens, batch) {
				want, checkedAt := []string{}, missingAt.UnixMilli()
				if i%2 == 1 {
					want, checkedAt = []string{project}, 0
				}
				if got.Err != nil || !got.Answer.Active || got.Answer.Projects == nil || !slices.Equal(got.Answer.Projects, want) ||
					got.Answer.ProjectsCheckedAt != checkedAt {
					t.Errorf("mail position %d after an unkept no such project = %+v; want projects %v checked at %d", i, got, want, checkedAt)
				}
			}
			dispatch.SetRow(project, projectaccesstest.Row{Visibility: "private", Owner: person})
			dispatch.SetProjectsDown(false)
			for i, got := range mailIntrospect(t, broker, tokens, batch) {
				if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, []string{project}) ||
					got.Answer.ProjectsCheckedAt != now.UnixMilli() {
					t.Errorf("mail position %d once Dispatch shows the project again = %+v; want projects %v checked at %d", i, got, []string{project}, now.UnixMilli())
				}
			}
		})
	}
}

type mailLateStandingWriter struct {
	projectaccess.Keeper
}

func (k *mailLateStandingWriter) KeepProjectStanding(ctx context.Context, _, _ string, _ store.ProjectStanding, _ accesscount.Counts) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestMailRestoresAnOldAllowWithItsOriginalTimeAfterAnUnkeptLossInAnotherBroker(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		for _, late := range []bool{false, true} {
			for _, batch := range []bool{false, true} {
				t.Run(fmt.Sprintf("missing_%t/late_%t/batch_%t", missing, late, batch), func(t *testing.T) {
					d := newHoldDispatch(t, map[string]projectaccesstest.Row{
						project: {Visibility: "private", Owner: person},
					}, person)
					f := newExchangeFixture(t, d.configure)
					f.registers(t, account, "old-allow-pod", "old-allow-mail")
					token := f.exchanged(t, exchangeForm(f.podToken(t, "old-allow-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "old-allow-mail"), newKey(t))
					original, err := projectaccess.KeptMailAccess(t.Context(), d.access, project, person)
					if err != nil || !original.Visible || original.AskedAt.IsZero() {
						t.Fatalf("original allow = %+v, %v", original, err)
					}
					dispatch := projectaccesstest.NewServer(t, nil, nil)
					if !missing {
						dispatch.SetRow(project, projectaccesstest.Row{Visibility: "private", Owner: otherPerson})
					}
					losing := projectaccess.New(dispatch.URL, dispatch.Account, nil)
					losing.UseClock(func() time.Time { return original.AskedAt.Add(projectaccess.CacheTTL + time.Second) })
					if late {
						losing.Keep(&mailLateStandingWriter{Keeper: d.store}, nil, nil)
					} else {
						losing.Keep(d.store, nil, nil)
						mailRefuseStandingWrites(t, d.store)
					}
					current := mailReplica(t, f, d, losing)
					for _, got := range mailIntrospect(t, current, []string{token}, batch) {
						if got.Err != nil || !got.Answer.Active || got.Answer.Projects == nil || len(got.Answer.Projects) != 0 {
							t.Fatalf("current unkept loss = %+v; want explicit empty projects", got)
						}
					}
					d.standIn.SetProjectsDown(true)
					sibling := projectaccess.New(d.standIn.URL, d.account, nil)
					sibling.Keep(d.store, nil, nil)
					sibling.UseClock(func() time.Time { return original.AskedAt.Add(15 * time.Minute) })
					second := mailReplica(t, f, d, sibling)
					for _, got := range mailIntrospect(t, second, []string{token, token}, batch) {
						if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, []string{project}) ||
							got.Answer.ProjectsCheckedAt != original.AskedAt.UnixMilli() {
							t.Fatalf("second broker after unkept loss = %+v; want original allow time %d", got, original.AskedAt.UnixMilli())
						}
					}
				})
			}
		}
	}
}

func TestMailALiveAnswerWinsOverAStoredVerdictWithALaterTime(t *testing.T) {
	t.Parallel()
	for _, visible := range []bool{false, true} {
		for _, batch := range []bool{false, true} {
			t.Run(fmt.Sprintf("visible_%t/batch_%t", visible, batch), func(t *testing.T) {
				d := newHoldDispatch(t, map[string]projectaccesstest.Row{
					project: {Visibility: "private", Owner: person},
				}, person)
				f := newExchangeFixture(t, d.configure)
				f.registers(t, account, "live-wins-pod", "live-wins-mail")
				token := f.exchanged(t, exchangeForm(f.podToken(t, "live-wins-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "live-wins-mail"), newKey(t))
				if !visible {
					d.standIn.SetRow(project, projectaccesstest.Row{Visibility: "private", Owner: otherPerson})
				}
				if err := d.store.KeepProjectStanding(t.Context(), person, project, store.ProjectStanding{
					Visibility: "private", Visible: !visible, AskedAt: time.Now().Add(time.Minute),
				}, nil); err != nil {
					t.Fatal(err)
				}
				current := projectaccess.New(d.standIn.URL, d.account, nil)
				current.Keep(d.store, nil, nil)
				checked := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
				current.UseClock(func() time.Time { return checked })
				broker := mailReplica(t, f, d, current)
				for _, got := range mailIntrospect(t, broker, []string{token}, batch) {
					want := []string{}
					if visible {
						want = []string{project}
					}
					if got.Err != nil || !got.Answer.Active || got.Answer.Projects == nil || !slices.Equal(got.Answer.Projects, want) ||
						got.Answer.ProjectsCheckedAt != checked.UnixMilli() {
						t.Fatalf("Dispatch answered now = %+v; want projects %v from the live answer", got, want)
					}
				}
			})
		}
	}
}

func TestMailNeverRefreshesAStoredRefusalWhileDispatchIsAway(t *testing.T) {
	t.Parallel()
	for _, batch := range []bool{false, true} {
		t.Run(fmt.Sprintf("batch_%t", batch), func(t *testing.T) {
			d := newHoldDispatch(t, map[string]projectaccesstest.Row{
				project: {Visibility: "private", Owner: person},
			}, person)
			f := newExchangeFixture(t, d.configure)
			f.registers(t, account, "aging-refusal-pod", "aging-refusal-mail")
			token := f.exchanged(t, exchangeForm(f.podToken(t, "aging-refusal-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "aging-refusal-mail"), newKey(t))
			d.standIn.SetRow(project, projectaccesstest.Row{Visibility: "private", Owner: otherPerson})
			refusedAt := time.Now().Add(2 * time.Minute).Truncate(time.Millisecond)
			refusing := projectaccess.New(d.standIn.URL, d.account, nil)
			refusing.Keep(d.store, nil, nil)
			refusing.UseClock(func() time.Time { return refusedAt })
			if answer, _, err := projectaccess.LiveMailAccess(t.Context(), refusing, project, person); err != nil || answer.Visible {
				t.Fatalf("stored refusal = %+v, %v", answer, err)
			}
			d.standIn.SetProjectsDown(true)
			sibling := projectaccess.New(d.standIn.URL, d.account, nil)
			sibling.Keep(d.store, nil, nil)
			now := refusedAt
			sibling.UseClock(func() time.Time { return now })
			second := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
				c.Exchange = f.config
				c.Exchange.Projects, c.Exchange.Hold = sibling, d.gate
				c.IntrospectionNow = func() time.Time { return now }
			}).provider
			for registration := range 8 {
				now = refusedAt.Add(time.Duration(registration) * 90 * time.Second)
				for _, got := range mailIntrospect(t, second, []string{token, token}, batch) {
					if got.Err != nil || !got.Answer.Active || got.Answer.Projects == nil || len(got.Answer.Projects) != 0 ||
						got.Answer.ProjectsCheckedAt != refusedAt.UnixMilli() {
						t.Fatalf("refusal after registration %d = %+v; want no project and original refusal time %d", registration, got, refusedAt.UnixMilli())
					}
				}
			}
		})
	}
}

func TestMailARememberedRefusalIsNotTakenAsAnsweredNow(t *testing.T) {
	t.Parallel()
	for _, batch := range []bool{false, true} {
		t.Run(fmt.Sprintf("batch_%t", batch), func(t *testing.T) {
			d := newHoldDispatch(t, map[string]projectaccesstest.Row{
				project: {Visibility: "private", Owner: otherPerson},
			}, person)
			refusedAt := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
			now := refusedAt
			remembering := projectaccess.New(d.standIn.URL, d.account, nil)
			remembering.Keep(d.store, nil, nil)
			remembering.UseClock(func() time.Time { return now })
			if answer, err := remembering.Access(t.Context(), project, person); err != nil || answer.Visible {
				t.Fatalf("the first broker's refusal = %+v, %v", answer, err)
			}
			d.standIn.SetRow(project, projectaccesstest.Row{Visibility: "private", Owner: person})
			f := newExchangeFixture(t, d.configure)
			f.registers(t, account, "readded-pod", "readded-mail")
			token := f.exchanged(t, exchangeForm(f.podToken(t, "readded-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "readded-mail"), newKey(t))
			first := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
				c.Exchange = f.config
				c.Exchange.Projects, c.Exchange.Hold = remembering, d.gate
				c.IntrospectionNow = func() time.Time { return now }
			}).provider
			now = refusedAt.Add(projectaccess.CacheTTL - time.Millisecond)
			for _, got := range mailIntrospect(t, first, []string{token, token}, batch) {
				if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, []string{project}) || got.Answer.ProjectsCheckedAt != 0 {
					t.Fatalf("a remembered refusal while Dispatch answers = %+v; want the project retained with no check time", got)
				}
			}
			now = refusedAt.Add(projectaccess.CacheTTL)
			for _, got := range mailIntrospect(t, first, []string{token, token}, batch) {
				if got.Err != nil || !got.Answer.Active || !slices.Equal(got.Answer.Projects, []string{project}) ||
					got.Answer.ProjectsCheckedAt != now.UnixMilli() {
					t.Fatalf("the check after the memory ends = %+v; want the project with Dispatch's new time %d", got, now.UnixMilli())
				}
			}
		})
	}
}
