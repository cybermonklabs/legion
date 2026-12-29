package oauth_test

import (
	"encoding/json"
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

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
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
	d.pastCache()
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
		token, err := f.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{
			ID: session, Session: session, Principal: person, Subject: person, ExpiresAt: time.Now().Add(time.Hour),
			Claims: oauthwire.Claims{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: projects},
		}, "mail-key")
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
		if answer, err := projectaccess.MailAccess(t.Context(), d.access, project, person); err != nil || !answer.Visible {
			t.Fatalf("seeded project %s = %+v, %v", project, answer, err)
		}
	}
	f := newExchangeFixture(t, d.configure)
	token, err := f.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{
		ID: "hung-mail", Session: "hung-mail", Principal: person, Subject: person,
		ExpiresAt: time.Now().Add(time.Hour),
		Claims:    oauthwire.Claims{Session: "hung-mail", Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: projects},
	}, "mail-key")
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
	d.pastCache()
	answer, err := projectaccess.MailAccess(t.Context(), d.access, refused, person)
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
