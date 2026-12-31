package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	errPathUnread = errors.New("the table of the paths cannot be read")
	bothPaths     = []sessionpath.Path{sessionpath.Legacy, sessionpath.Native}
)

type pathQuestion struct {
	mu    sync.Mutex
	told  sessionpath.Told
	err   error
	asked []sessionpath.TokenRequest
}

func (q *pathQuestion) configure(c *oauth.Config) { c.Paths.Tell = q.tell }

func (q *pathQuestion) tell(_ context.Context, r sessionpath.TokenRequest) (sessionpath.Told, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.asked = append(q.asked, r)
	return q.told, q.err
}

func (q *pathQuestion) answers(told sessionpath.Told, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.told, q.err, q.asked = told, err, nil
}

func (q *pathQuestion) requests() []sessionpath.TokenRequest {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.asked)
}

func (q *pathQuestion) wasAsked(t *testing.T, want ...sessionpath.TokenRequest) {
	t.Helper()
	if got := q.requests(); len(got) != len(want) || len(want) > 0 && !reflect.DeepEqual(got, want) {
		t.Errorf("the path was asked for with %+v, want %+v", got, want)
	}
}

func placeSaid(place *int64) any {
	if place == nil {
		return "none"
	}
	return *place
}

func pathFields(body map[string]any) map[string]any {
	fields := map[string]any{}
	for name, value := range body {
		if strings.HasPrefix(name, "envoy_") {
			fields[name] = value
		}
	}
	return fields
}

func answersPath(t *testing.T, body, want map[string]any) {
	t.Helper()
	if got := pathFields(body); !reflect.DeepEqual(got, want) {
		t.Errorf("the token's answer names the path %v, want %v", got, want)
	}
}

func (f *exchangeFixture) carriesPath(t *testing.T, token string, want oauthwire.SessionPath) {
	t.Helper()
	if got := f.introspected(t, token).Path; !reflect.DeepEqual(got, want) {
		t.Errorf("the token names the path %+v, want %+v", got, want)
	}
}

func (f *exchangeFixture) podPathForm(t *testing.T, uid, session string, fields url.Values) url.Values {
	t.Helper()
	form := exchangeForm(f.podToken(t, uid, nil), oauthwire.SubjectTokenTypeKubernetes, session)
	for name, values := range fields {
		form[name] = values
	}
	return form
}

func TestATokenRequestThatSaysWhatItsProgramRunsIsToldThePath(t *testing.T) {
	t.Parallel()
	var question pathQuestion
	f := newExchangeFixture(t, question.configure)
	f.registers(t, account, "pod-uid-1", "implementer-g2")
	key := newKey(t)
	for _, row := range []struct {
		name   string
		told   sessionpath.Told
		err    error
		answer map[string]any
		token  oauthwire.SessionPath
	}{
		{"legacy", sessionpath.Told{Path: sessionpath.Legacy, Place: new(int64(0))}, nil,
			map[string]any{"envoy_path": "legacy", "envoy_path_place": 0.0}, oauthwire.SessionPath{Path: "legacy"}},
		{"native", sessionpath.Told{Path: sessionpath.Native, Place: new(int64(1))}, nil,
			map[string]any{"envoy_path": "native", "envoy_path_place": 1.0}, oauthwire.SessionPath{Path: "native"}},
		{"too_old", sessionpath.Told{Path: sessionpath.Native, Problem: sessionpath.ProgramTooOld}, nil,
			map[string]any{"envoy_path": "native", "envoy_path_problem": "program_too_old"},
			oauthwire.SessionPath{Path: "native", Problem: "program_too_old"}},
		{"unfinished_restore", sessionpath.Told{Problem: sessionpath.TryAgain}, nil,
			map[string]any{"envoy_path_problem": "try_again"}, oauthwire.SessionPath{Problem: "try_again"}},
		{"unread_table", sessionpath.Told{}, errPathUnread,
			map[string]any{"envoy_path_problem": "try_again"}, oauthwire.SessionPath{Problem: "try_again"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			question.answers(row.told, row.err)
			status, body := f.exchange(t, f.podPathForm(t, "pod-uid-1", "implementer-g2",
				url.Values{"envoy_paths": {"legacy native"}, "envoy_replaces": {"implementer-g1 Implementer-G0"}}), key)
			token := accessTokenOf(t, status, body)
			answersPath(t, body, row.answer)
			want := row.token
			want.Programs = []string{"legacy", "native"}
			f.carriesPath(t, token, want)
			question.wasAsked(t, sessionpath.TokenRequest{Session: "implementer-g2", Holder: "person:" + person,
				Programs: bothPaths, Replaces: []string{"implementer-g1", "Implementer-G0"}})
		})
	}
}

func TestANarrowedTokenCarriesItsSessionsPath(t *testing.T) {
	t.Parallel()
	var question pathQuestion
	f := newNarrowingFixture(t, question.configure)
	tr := narrowingRows["pod-entry"].trade(t, f)
	tr.form.Set("envoy_paths", "native")
	question.answers(sessionpath.Told{Path: sessionpath.Native}, nil)
	status, body := f.send(t, tr, oauthwire.ScopeRead, "")
	token := accessTokenOf(t, status, body)
	answersPath(t, body, map[string]any{"envoy_path": "native"})
	f.carriesPath(t, token, oauthwire.SessionPath{Path: "native", Programs: []string{"native"}})
}

var perMint = regexp.MustCompile(`"(access_token|credential_id|credential_expires_at|expires_in)":("[^"]+"|[0-9]+)`)

func wholeAnswer(t *testing.T, f *signInFixture, tr narrowingTrade) (whole, token string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.url+"/token", strings.NewReader(tr.form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", dpopProof(t, tr.key, f.url+"/token"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if held := regexp.MustCompile(`"access_token":"([^"]+)"`).FindSubmatch(raw); held != nil {
		token = string(held[1])
	}
	resp.Header.Del("Date")
	resp.Header.Del("Content-Length")
	return fmt.Sprintf("%d %v\n%s", resp.StatusCode, resp.Header, perMint.ReplaceAll(raw, []byte(`"$1":0`))), token
}

func answerWithoutAPath(kind string) string {
	credential, scope := "", ""
	switch kind {
	case "google-identity-no-person", "google-identity-with-a-person", "person-sign-in":
		credential = `"credential_expires_at":0,"credential_id":0,`
	case "read-entry":
		scope = "read"
	}
	return "200 map[Cache-Control:[no-store] Content-Type:[application/json; charset=utf-8] Pragma:[no-cache]]\n" +
		`{"access_token":0,` + credential + `"expires_in":0,"issued_token_type":"urn:ietf:params:oauth:token-type:access_token","scope":"` + scope + `","token_type":"DPoP"}`
}

func TestAClientThatSendsNoPathFieldIsAnsweredAsWithoutTheQuestion(t *testing.T) {
	t.Parallel()
	var question pathQuestion
	asking := newNarrowingFixture(t, question.configure)
	for _, kinds := range tradeKinds {
		for _, kind := range kinds {
			t.Run(kind, func(t *testing.T) {
				want := answerWithoutAPath(kind)
				for name, err := range map[string]error{"told nothing": nil, "asked of an unread table": errPathUnread} {
					tr := narrowingRows[kind].trade(t, asking)
					question.answers(sessionpath.Told{Place: new(int64(1))}, err)
					got, token := wholeAnswer(t, asking, tr)
					if got != want {
						t.Errorf("a client that sends no path field, %s, is answered\n%s\nwant the answer of a broker without the question,\n%s", name, got, want)
					}
					answer := asking.introspected(t, token)
					if !reflect.DeepEqual(answer.Path, oauthwire.SessionPath{}) {
						t.Errorf("its token, %s, names the path %+v, want none", name, answer.Path)
					}
					question.wasAsked(t, sessionpath.TokenRequest{Session: tr.session, Holder: sessionpath.HolderOf(answer.Person, answer.Service)})
				}
			})
		}
	}
}

func TestAnActorsAnswerAndTokenCarryItsPathAtEachMint(t *testing.T) {
	t.Parallel()
	var question pathQuestion
	f := pilotFixtureWith(t, question.configure, nil)
	key := newKey(t)
	binding := registerPilot(t, f, key, 1)
	issue := func(t *testing.T) (int, map[string]any) {
		return f.exchange(t, exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key)
	}
	renew := func(t *testing.T) (int, map[string]any) {
		status, _, body := f.post(t, "/actor-bindings/"+binding.ID+"/renew", nil, key)
		return status, body
	}
	first, body := issue(t)
	accessTokenOf(t, first, body)
	for _, mint := range []struct {
		name string
		mint func(*testing.T) (int, map[string]any)
	}{{"issuance", issue}, {"renewal", renew}} {
		for _, row := range []struct {
			name   string
			told   sessionpath.Told
			err    error
			answer map[string]any
			token  oauthwire.SessionPath
		}{
			{"legacy", sessionpath.Told{Path: sessionpath.Legacy, Place: new(int64(2))}, nil,
				map[string]any{"envoy_path": "legacy", "envoy_path_place": 2.0}, oauthwire.SessionPath{Path: "legacy"}},
			{"not_moved", sessionpath.Told{Path: sessionpath.Native, Problem: sessionpath.NotMoved}, nil,
				map[string]any{"envoy_path": "native", "envoy_path_problem": "not_moved"}, oauthwire.SessionPath{Path: "native", Problem: "not_moved"}},
			{"native", sessionpath.Told{Path: sessionpath.Native}, nil, map[string]any{"envoy_path": "native"}, oauthwire.SessionPath{Path: "native"}},
			{"unread_table", sessionpath.Told{}, errPathUnread, map[string]any{"envoy_path_problem": "try_again"}, oauthwire.SessionPath{Problem: "try_again"}},
		} {
			t.Run(mint.name+"/"+row.name, func(t *testing.T) {
				question.answers(row.told, row.err)
				status, body := mint.mint(t)
				token := accessTokenOf(t, status, body)
				answersPath(t, body, row.answer)
				f.carriesPath(t, token, row.token)
				question.wasAsked(t, sessionpath.TokenRequest{Session: pilotSession, Holder: "person:" + person, Actor: true})
			})
		}
	}
}

// TestARefusedTokenRequestAsksNoPath holds that a request which gets no token changes nothing of the
// session that it names: the question stores what the session's program can run and who stands behind it.
func TestARefusedTokenRequestAsksNoPath(t *testing.T) {
	t.Parallel()
	var question pathQuestion
	f := newExchangeFixture(t, question.configure)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	f.exchanged(t, f.podPathForm(t, "pod-uid-1", "implementer-g1", nil), newKey(t))
	f.registers(t, otherAccount, "pod-uid-other", "implementer-g1")
	for _, row := range []struct{ name, subject string }{
		{"a session that another identity holds", f.podTokenOf(t, otherAccount, "pod-uid-other")},
		{"a pod that nobody registered for the session", f.podToken(t, "pod-uid-2", nil)},
	} {
		question.answers(sessionpath.Told{Path: sessionpath.Legacy}, nil)
		form := exchangeForm(row.subject, oauthwire.SubjectTokenTypeKubernetes, "implementer-g1")
		form.Set("envoy_paths", "legacy")
		if status, body := f.exchange(t, form, newKey(t)); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
			t.Errorf("%s: %d %v, want 400 invalid_grant", row.name, status, body)
		}
		if asked := question.requests(); len(asked) != 0 {
			t.Errorf("%s: the refused request asked for the path with %+v", row.name, asked)
		}
	}
}

func TestAPersonsSignInAsksForThePathOnceAndOnlyForItsOwnSession(t *testing.T) {
	t.Parallel()
	var question pathQuestion
	f := newSignInFixtureWith(t, question.configure)
	form := f.personTrade(t, "ada-box-1")
	form.Set("envoy_paths", "legacy native")
	question.answers(sessionpath.Told{Path: sessionpath.Native}, nil)
	status, body := f.exchange(t, form, newKey(t))
	f.carriesPath(t, accessTokenOf(t, status, body), oauthwire.SessionPath{Path: "native", Programs: []string{"legacy", "native"}})
	question.wasAsked(t, sessionpath.TokenRequest{Session: "ada-box-1", Holder: "person:" + person, Programs: bothPaths})
}

func TestAPlaceholderTradeAsksForNoPath(t *testing.T) {
	t.Parallel()
	var question pathQuestion
	f := newResultsFixture(t, question.configure)
	form := askingForThePlaceholder(f.resultRunForm(t, "7"))
	form.Set("envoy_paths", "native")
	status, body := f.exchange(t, form, newKey(t))
	accessTokenOf(t, status, body)
	answersPath(t, body, map[string]any{})
	question.wasAsked(t)
}

func TestARegisteredSessionsDelegationRefusesThePathFields(t *testing.T) {
	t.Parallel()
	f := ciphertest.NewDelegationRig(t)
	for _, field := range []string{"envoy_paths", "envoy_replaces"} {
		form := ciphertest.DelegationForm(f.Subject.Session, f.Daemon.AccessToken)
		form.Set(field, "legacy")
		refused := ciphertest.TokenForm(t, f.Broker.URL, f.Daemon.Key, form)
		if refused.Status != http.StatusBadRequest || !strings.Contains(string(refused.Body), oauthwire.DelegationRequestInvalid) || refused.AccessToken != "" {
			t.Errorf("a delegation with %s = %d %s, want 400 %s and no token", field, refused.Status, refused.Body, oauthwire.DelegationRequestInvalid)
		}
	}
}

func TestNoWordAndNoNameOfTheNewFieldsRefusesATokenRequest(t *testing.T) {
	t.Parallel()
	var question pathQuestion
	f := newExchangeFixture(t, question.configure)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	key := newKey(t)
	names := make([]string, sessionpath.ReplacesLimit+4)
	for i := range names {
		names[i] = fmt.Sprintf("example-session-%02d", i)
	}
	newest := names[:sessionpath.ReplacesLimit]
	noNames := "example-* > pod/ example\x01name " + strings.Repeat("a", exchange.MaxSessionBytes+1)
	for _, row := range []struct {
		name     string
		fields   url.Values
		programs []sessionpath.Path
		replaces []string
	}{
		{"an unknown word beside a known one", url.Values{"envoy_paths": {"example-later-path native"}}, []sessionpath.Path{sessionpath.Native}, nil},
		{"no word that this release knows", url.Values{"envoy_paths": {"example-later-path"}}, []sessionpath.Path{sessionpath.Legacy}, nil},
		{"no word at all", url.Values{"envoy_paths": {""}}, []sessionpath.Path{sessionpath.Legacy}, nil},
		{"both words, one of them twice", url.Values{"envoy_paths": {"native  legacy native"}}, bothPaths, nil},
		{"the names alone", url.Values{"envoy_replaces": {"example-session-01"}}, nil, []string{"example-session-01"}},
		{"more names than count", url.Values{"envoy_replaces": {strings.Join(names, " ")}}, nil, newest},
		{"names that are no session's", url.Values{"envoy_replaces": {noNames + " example-session-01"}}, nil, []string{"example-session-01"}},
		{"as many names as count behind ones that are no session's", url.Values{"envoy_replaces": {noNames + " " + strings.Join(newest, " ")}}, nil, newest},
	} {
		question.answers(sessionpath.Told{Path: sessionpath.Legacy}, nil)
		status, body := f.exchange(t, f.podPathForm(t, "pod-uid-1", "implementer-g1", row.fields), key)
		if status != http.StatusOK {
			t.Errorf("%s: %d %v, want a token", row.name, status, body)
			continue
		}
		want := sessionpath.TokenRequest{Session: "implementer-g1", Holder: "person:" + person, Programs: row.programs, Replaces: row.replaces}
		if asked := question.requests(); len(asked) != 1 || !reflect.DeepEqual(asked[0], want) {
			t.Errorf("%s: the path was asked for with %+v, want %+v", row.name, asked, want)
		}
	}
}

func TestAPathQuestionWithNoAnswerHoldsNoRequestUp(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(c *oauth.Config) {
		c.Paths.Tell = func(ctx context.Context, _ sessionpath.TokenRequest) (sessionpath.Told, error) {
			<-ctx.Done()
			return sessionpath.Told{}, ctx.Err()
		}
		c.Paths.Stored = func(ctx context.Context, _ sessionpath.Login) (sessionpath.Standing, error) {
			<-ctx.Done()
			return sessionpath.Standing{}, ctx.Err()
		}
	})
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	key := newKey(t)
	for _, row := range []struct {
		name   string
		fields url.Values
		answer map[string]any
		token  oauthwire.SessionPath
	}{
		{"a program that knows the fields", url.Values{"envoy_paths": {"native"}}, map[string]any{"envoy_path_problem": "try_again"},
			oauthwire.SessionPath{Problem: "try_again", Programs: []string{"native"}}},
		{"a released client", nil, map[string]any{}, oauthwire.SessionPath{}},
	} {
		status, body := f.exchange(t, f.podPathForm(t, "pod-uid-1", "implementer-g1", row.fields), key)
		token := accessTokenOf(t, status, body)
		answersPath(t, body, row.answer)
		f.carriesPath(t, token, row.token)
		if row.fields == nil {
			continue
		}
		answer, err := f.provider.IntrospectStoredPathAs(t.Context(), token, testReader)
		if err != nil || !answer.Active || answer.StoredPath != "unknown" || answer.PathProblem != "try_again" {
			t.Errorf("the introspection that asks for the path = %+v, %v; want a live token whose session's path is unknown, with try_again", answer, err)
		}
	}
}

// TestATokenWhosePathCannotBeWrittenIsNoOldProgramsToken holds that a program which knows the fields
// gets no token that is silent of its path: the hub takes a silent token for one of a program that can
// run legacy alone, and stores that path for a new session.
func TestATokenWhosePathCannotBeWrittenIsNoOldProgramsToken(t *testing.T) {
	t.Parallel()
	var question pathQuestion
	f := newExchangeFixture(t, question.configure)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	key := newKey(t)
	if _, err := f.pool.Exec(t.Context(), `create function refuse_update() returns trigger language plpgsql as $$ begin raise exception 'example outage'; end $$;
		create trigger refuse_update before update on oauth_access_tokens for each row execute function refuse_update()`); err != nil {
		t.Fatalf("refuse each rewrite of a token: %v", err)
	}
	question.answers(sessionpath.Told{Path: sessionpath.Native}, nil)
	status, body := f.exchange(t, f.podPathForm(t, "pod-uid-1", "implementer-g1", url.Values{"envoy_paths": {"native"}}), key)
	if status != http.StatusInternalServerError || body["error"] != "server_error" || body["access_token"] != nil {
		t.Errorf("a program that knows the fields = %d %v, want 500 server_error and no token", status, body)
	}
	status, body = f.exchange(t, f.podPathForm(t, "pod-uid-1", "implementer-g1", nil), key)
	token := accessTokenOf(t, status, body)
	answersPath(t, body, map[string]any{})
	f.carriesPath(t, token, oauthwire.SessionPath{})
}

// TestATokenOfAnotherBuildIntrospects reads a token's row as a broker from before the path claims
// wrote it, and one that holds a claim and a path of a later broker.
func TestATokenOfAnotherBuildIntrospects(t *testing.T) {
	t.Parallel()
	var question pathQuestion
	f := newExchangeFixture(t, question.configure)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	question.answers(sessionpath.Told{Path: sessionpath.Native}, nil)
	token := f.exchanged(t, f.podPathForm(t, "pod-uid-1", "implementer-g1", url.Values{"envoy_paths": {"native"}}), newKey(t))
	_, signature, _ := strings.Cut(token, ".")
	request := f.idOf(t, `select request_id from oauth_access_tokens where signature = $1`, signature)
	for _, row := range []struct {
		name, stored string
		path         oauthwire.SessionPath
		records      oauthwire.TokenRecords
	}{
		{"a later broker's", `jsonb_set(jsonb_set(request, '{session,extra,example_later_claim}', '{"example": true}'), '{session,extra,envoy_path}', '"example-later-path"')`,
			oauthwire.SessionPath{Path: "example-later-path", Programs: []string{"native"}},
			oauthwire.TokenRecords{Request: request, Registration: `["pod","pod-uid-1","implementer-g1"]`}},
		{"an earlier broker's", `request #- '{session,extra,envoy_path}' #- '{session,extra,envoy_paths}' #- '{session,extra,session_registration}'`,
			oauthwire.SessionPath{}, oauthwire.TokenRecords{Request: request}},
	} {
		tag, err := f.pool.Exec(t.Context(), `update oauth_access_tokens set request = `+row.stored+` where signature = $1`, signature)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s token: rewrite its row: %v, %v", row.name, tag, err)
		}
		answer, err := f.provider.IntrospectAs(t.Context(), token, testReader)
		if err != nil || !answer.Active || answer.Session != "implementer-g1" || answer.Person != person {
			t.Errorf("%s token introspects as %+v, %v; want the live token of its session", row.name, answer, err)
		}
		if !reflect.DeepEqual(answer.Path, row.path) || answer.Records != row.records {
			t.Errorf("%s token names the path %+v and the records %+v, want %+v and %+v", row.name, answer.Path, answer.Records, row.path, row.records)
		}
	}
}

func (f *fixture) idOf(t *testing.T, query string, args ...any) string {
	t.Helper()
	var id string
	if err := f.pool.QueryRow(t.Context(), query, args...).Scan(&id); err != nil || id == "" {
		t.Fatalf("read a record's id with %s: %q, %v", query, id, err)
	}
	return id
}

func TestEachSignInNamesTheRecordsBehindIt(t *testing.T) {
	t.Parallel()
	exchanged := func(t *testing.T, f *signInFixture, form url.Values, key *ecdsa.PrivateKey) string {
		t.Helper()
		return f.exchanged(t, form, key)
	}
	credentialOf := func(t *testing.T, f *signInFixture, key *ecdsa.PrivateKey) string {
		t.Helper()
		return f.idOf(t, `select id::text from launcher_credentials where key_thumbprint = $1`, thumbprint(t, key))
	}
	for _, row := range []struct {
		name string
		mint func(t *testing.T) (*signInFixture, string, oauthwire.TokenRecords)
	}{
		{"a pod with a registered session", func(t *testing.T) (*signInFixture, string, oauthwire.TokenRecords) {
			f := newNarrowingFixture(t, func(*oauth.Config) {})
			f.registers(t, account, "Pod-UID-1", "implementer-g1")
			token := exchanged(t, f, f.podPathForm(t, "Pod-UID-1", "implementer-g1", nil), newKey(t))
			return f, token, oauthwire.TokenRecords{
				Registration: f.idOf(t, `select '["pod","' || pod_uid || '","' || session || '"]' from oauth_pod_sessions where session = 'implementer-g1'`)}
		}},
		{"a pod whose entry fixes its session", func(t *testing.T) (*signInFixture, string, oauthwire.TokenRecords) {
			f := newNarrowingFixture(t, func(*oauth.Config) {})
			form := exchangeForm(f.podTokenOf(t, daemonAccount, "pod-uid-daemon"), oauthwire.SubjectTokenTypeKubernetes, "")
			return f, exchanged(t, f, form, newKey(t)), oauthwire.TokenRecords{}
		}},
		{"a pane", func(t *testing.T) (*signInFixture, string, oauthwire.TokenRecords) {
			f := newNarrowingFixture(t, func(*oauth.Config) {})
			pane, machine := newKey(t), kubernetes.Principal(daemonAccount)
			for _, generation := range []int64{3, 7} {
				if _, err := f.provider.RegisterPaneSession(t.Context(), machine, "pane-1", thumbprint(t, pane), generation); err != nil {
					t.Fatalf("register the pane at generation %d: %v", generation, err)
				}
			}
			token := exchanged(t, f, exchangeForm(machine, oauthwire.SubjectTokenTypePaneSession, "pane-1"), pane)
			return f, token, oauthwire.TokenRecords{
				Registration: f.idOf(t, `select '["pane","' || machine || '","' || session || '"]' from oauth_pane_sessions where session = 'pane-1'`)}
		}},
		{"a person on a machine", func(t *testing.T) (*signInFixture, string, oauthwire.TokenRecords) {
			f := newNarrowingFixture(t, func(c *oauth.Config) { c.Exchange.PersonSignIns = realSignIns(t) })
			box := newKey(t)
			token := exchanged(t, f, f.personTrade(t, "ada-box-1"), box)
			return f, token, oauthwire.TokenRecords{Credential: credentialOf(t, f, box),
				SignIn: f.idOf(t, `select id::text from person_signins where thumbprint = $1`, thumbprint(t, box))}
		}},
		{"a machine login", func(t *testing.T) (*signInFixture, string, oauthwire.TokenRecords) {
			f := newNarrowingFixture(t, func(*oauth.Config) {})
			key, credential := newKey(t), f.newCredential(t)
			form := exchangeForm(f.devBoxTokenOf(t, key, person, credential), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox")
			return f, exchanged(t, f, form, key), oauthwire.TokenRecords{Credential: credential}
		}},
		{"a Dispatch sign-in", func(t *testing.T) (*signInFixture, string, oauthwire.TokenRecords) {
			f := newNarrowingFixture(t, func(c *oauth.Config) { c.DispatchSignIn = true })
			key := newKey(t)
			form := exchangeForm(f.signInToken(t, key, person, []string{oauthwire.ScopePerson}), oauthwire.SubjectTokenTypeAccessToken, "ada-signin")
			return f, exchanged(t, f, form, key), oauthwire.TokenRecords{
				Credential: f.idOf(t, `select id::text from launcher_credentials where dispatch_scopes is not null`)}
		}},
		{"a machine by its Google identity", func(t *testing.T) (*signInFixture, string, oauthwire.TokenRecords) {
			f := newNarrowingFixture(t, func(*oauth.Config) {})
			key := newKey(t)
			token := exchanged(t, f, machineForm(t, f, "fleet-1"), key)
			return f, token, oauthwire.TokenRecords{Credential: credentialOf(t, f, key)}
		}},
		{"an actor", func(t *testing.T) (*signInFixture, string, oauthwire.TokenRecords) {
			f := pilotFixture(t)
			key := newKey(t)
			registerPilot(t, f, key, 1)
			token := exchanged(t, f, machineForm(t, f, pilotSession), key)
			return f, token, oauthwire.TokenRecords{Binding: f.idOf(t, `select id::text from oauth_actor_bindings where session = $1`, pilotSession)}
		}},
		{"an actor that renewed its token", func(t *testing.T) (*signInFixture, string, oauthwire.TokenRecords) {
			f := pilotFixture(t)
			key := newKey(t)
			registered := registerPilot(t, f, key, 1)
			exchanged(t, f, machineForm(t, f, pilotSession), key)
			status, _, body := f.post(t, "/actor-bindings/"+registered.ID+"/renew", nil, key)
			return f, accessTokenOf(t, status, body), oauthwire.TokenRecords{
				Binding: f.idOf(t, `select id::text from oauth_actor_bindings where session = $1`, pilotSession)}
		}},
		{"a GitHub workflow", func(t *testing.T) (*signInFixture, string, oauthwire.TokenRecords) {
			f := newNarrowingFixture(t, func(*oauth.Config) {})
			form := exchangeForm(f.workflowToken(t, "7", nil), oauthwire.SubjectTokenTypeGitHub, "ci-1")
			return f, exchanged(t, f, form, newKey(t)), oauthwire.TokenRecords{}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f, token, want := row.mint(t)
			_, signature, _ := strings.Cut(token, ".")
			want.Request = f.idOf(t, `select request_id from oauth_access_tokens where signature = $1`, signature)
			answer, err := f.provider.IntrospectAs(t.Context(), token, testReader)
			if err != nil || !answer.Active || answer.Records != want {
				t.Errorf("the token's answer = active %t with the records %+v, %v; want the live token's, %+v", answer.Active, answer.Records, err, want)
			}
		})
	}
}

func TestAPersonsNextSessionStartsWhereTheOlderOneIsWhateverWayTheySignIn(t *testing.T) {
	t.Parallel()
	var paths sessionpath.Store
	var rules sessionpath.Rules
	f := newNarrowingFixture(t, func(c *oauth.Config) {
		c.Exchange.PersonSignIns, c.DispatchSignIn = realSignIns(t), true
		c.Paths.Tell = func(ctx context.Context, r sessionpath.TokenRequest) (sessionpath.Told, error) {
			return paths.Tell(ctx, rules, r)
		}
	})
	paths = sessionpath.Store{Pool: f.pool, Schema: f.idOf(t, `select current_schema()`)}
	signsIn := func(who string) func(*testing.T, *ecdsa.PrivateKey, string) url.Values {
		return func(t *testing.T, _ *ecdsa.PrivateKey, session string) url.Values {
			return signInForm(f.personToken(t, who, deviceAudience, true, signInDomain), f.machineToken(t, signInMachine, machineAudience, true), session)
		}
	}
	type way struct {
		name string
		form func(t *testing.T, key *ecdsa.PrivateKey, session string) url.Values
		want string
	}
	ways := []way{
		{"a-sign-in-on-a-shared-machine", signsIn(person), "native"},
		{"a-machine-login", func(t *testing.T, key *ecdsa.PrivateKey, session string) url.Values {
			return exchangeForm(f.devBoxTokenOf(t, key, person, f.newCredential(t)), oauthwire.SubjectTokenTypeAccessToken, session)
		}, "native"},
		{"a-dispatch-sign-in", func(t *testing.T, key *ecdsa.PrivateKey, session string) url.Values {
			return exchangeForm(f.signInToken(t, key, person, []string{oauthwire.ScopePerson}), oauthwire.SubjectTokenTypeAccessToken, session)
		}, "native"},
	}
	start := func(t *testing.T, w way, session, replaces string) (path any, login sessionpath.Login) {
		key := newKey(t)
		form := w.form(t, key, session)
		form.Set(oauthwire.FormPaths, "legacy native")
		if replaces != "" {
			form.Set(oauthwire.FormReplaces, replaces)
		}
		status, body := f.exchange(t, form, key)
		answer := f.introspected(t, accessTokenOf(t, status, body))
		return body["envoy_path"], sessionpath.Login{Session: session, Holder: sessionpath.HolderOf(answer.Person, answer.Service),
			Told: sessionpath.Told{Path: sessionpath.Path(answer.Path.Path)}, Programs: bothPaths}
	}
	for i, older := range ways {
		rules = sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}
		olderSession := fmt.Sprintf("older-%d", i)
		path, login := start(t, older, olderSession, "")
		if path != "native" {
			t.Fatalf("the older session of %s is told %v, want native", older.name, path)
		}
		if _, refused, err := paths.Admit(t.Context(), rules, login); err != nil || refused != nil {
			t.Fatalf("the older session's first connection: refused %+v, %v", refused, err)
		}
		rules = sessionpath.Rules{Offer: sessionpath.Offered}
		for j, next := range append(slices.Clone(ways), way{"another-persons-sign-in-on-the-same-machine", signsIn(otherPerson), "legacy"}) {
			t.Run(older.name+"/then-"+next.name, func(t *testing.T) {
				if path, _ := start(t, next, fmt.Sprintf("next-%d-%d", i, j), olderSession); path != next.want {
					t.Errorf("the next session is told %v, want %s", path, next.want)
				}
			})
		}
	}
}

func TestSessionsThatShareAPodOrAMachineNameTheirOwnRegistrations(t *testing.T) {
	t.Parallel()
	machine := kubernetes.Principal(daemonAccount)
	for _, row := range []struct {
		name     string
		sessions [2]string
		mint     func(t *testing.T, f *signInFixture, session string) string
	}{
		{"two sessions of one pod", [2]string{"implementer-g1", "reviewer-g1"}, func(t *testing.T, f *signInFixture, session string) string {
			f.registers(t, account, "pod-uid-1", session)
			return f.exchanged(t, f.podPathForm(t, "pod-uid-1", session, nil), newKey(t))
		}},
		{"two panes of one machine", [2]string{"pane-1", "pane-2"}, func(t *testing.T, f *signInFixture, session string) string {
			pane := newKey(t)
			if _, err := f.provider.RegisterPaneSession(t.Context(), machine, session, thumbprint(t, pane), 7); err != nil {
				t.Fatalf("register the pane %s: %v", session, err)
			}
			return f.exchanged(t, exchangeForm(machine, oauthwire.SubjectTokenTypePaneSession, session), pane)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newNarrowingFixture(t, func(*oauth.Config) {})
			var registrations [2]string
			for i, session := range row.sessions {
				answer, err := f.provider.IntrospectAs(t.Context(), row.mint(t, f, session), testReader)
				if err != nil || !answer.Active || answer.Records.Registration == "" {
					t.Fatalf("the token of %s names the records %+v, active %t, %v; want a live token that names its registration", session, answer.Records, answer.Active, err)
				}
				registrations[i] = answer.Records.Registration
			}
			if registrations[0] == registrations[1] {
				t.Errorf("%s and %s name one registration, %s: a cut by its label after one of them is released ends the other too", row.sessions[0], row.sessions[1], registrations[0])
			}
		})
	}
}

type storedPaths struct {
	stands sessionpath.Standing
	err    error
	asked  []sessionpath.Login
}

func (s *storedPaths) stored(_ context.Context, l sessionpath.Login) (sessionpath.Standing, error) {
	s.asked = append(s.asked, l)
	return s.stands, s.err
}

func TestAnIntrospectionThatAsksIsAnsweredTheStoredPathAndTheHubsJudgement(t *testing.T) {
	t.Parallel()
	const install = "example-program 1.2.3 or later"
	var paths storedPaths
	f := newExchangeFixture(t, func(c *oauth.Config) {
		c.Paths.Stored, c.Paths.Install = paths.stored, install
		c.Paths.Member = func(context.Context, string) (rights.Member, error) {
			t.Error("a stored-path read asked Dispatch for the member kind")
			return rights.MemberUnknown, errors.New("membership is unavailable")
		}
	})
	mint := func(t *testing.T, change func(*oauthstore.MintedGrant)) string {
		t.Helper()
		grant := oauthstore.MintedGrant{ID: uuid.NewString(), Session: "Ada-Box-1", Subject: person, Principal: person, ExpiresAt: time.Now().Add(time.Hour),
			Claims: oauthwire.Claims{Session: "Ada-Box-1", Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}}
		change(&grant)
		token, err := f.provider.MintGrantToken(t.Context(), grant, "example-key-"+grant.ID)
		if err != nil {
			t.Fatalf("mint the token: %v", err)
		}
		return token
	}
	told := func(path, problem string, programs ...string) func(*oauthstore.MintedGrant) {
		return func(g *oauthstore.MintedGrant) {
			g.Claims.Path, g.Claims.PathProblem, g.Claims.Programs = path, problem, programs
		}
	}
	actor := func(path, problem string) func(*oauthstore.MintedGrant) {
		return func(g *oauthstore.MintedGrant) {
			told(path, problem)(g)
			g.Claims.ActorUID, g.Claims.Owner, g.Claims.BindingGeneration = pilotUID, pilotOwner, 1
		}
	}
	reads := func(g *oauthstore.MintedGrant) {
		g.Scopes = []string{oauthwire.ScopeRead}
		g.Claims.Person, g.Claims.Service, g.Claims.ProjectScope, g.Claims.Projects = "", readService, oauthwire.ProjectScopeNone, []string{}
	}
	type answer struct {
		path, problem, install string
		place                  *int64
	}
	runs := []string{"legacy", "native"}
	const holder = "person:" + person
	for _, row := range []struct {
		name  string
		token func(*oauthstore.MintedGrant)
		paths storedPaths
		login sessionpath.Login
		want  answer
	}{
		{"on_native", told("native", "", runs...), storedPaths{stands: sessionpath.Standing{Path: "native", Place: new(int64(1))}},
			sessionpath.Login{Holder: holder, Told: sessionpath.Told{Path: "native"}, Programs: bothPaths}, answer{path: "native", place: new(int64(1))}},
		{"without_a_path", told("legacy", "", "legacy"), storedPaths{stands: sessionpath.Standing{Path: "none"}},
			sessionpath.Login{Holder: holder, Told: sessionpath.Told{Path: "legacy"}, Programs: bothPaths[:1]}, answer{path: "none"}},
		{"too_old", told("native", "program_too_old", "legacy"), storedPaths{stands: sessionpath.Standing{Path: "native", Problem: "program_too_old"}},
			sessionpath.Login{Holder: holder, Told: sessionpath.Told{Path: "native", Problem: "program_too_old"}, Programs: bothPaths[:1]},
			answer{"native", "program_too_old", install, nil}},
		{"an_actor_not_moved", actor("native", "not_moved"), storedPaths{stands: sessionpath.Standing{Path: "legacy", Place: new(int64(0)), Problem: "not_moved"}},
			sessionpath.Login{Holder: holder, Told: sessionpath.Told{Path: "native", Problem: "not_moved"}, Actor: true}, answer{"legacy", "not_moved", "", new(int64(0))}},
		{"unread_table", told("", "try_again", runs...), storedPaths{err: errPathUnread},
			sessionpath.Login{Holder: holder, Told: sessionpath.Told{Problem: "try_again"}, Programs: bothPaths}, answer{"unknown", "try_again", "", nil}},
		{"token_that_the_hub_takes_for_no_session", reads, storedPaths{stands: sessionpath.Standing{Path: "native", Problem: "program_too_old"}},
			sessionpath.Login{Holder: "service:" + readService}, answer{path: "native"}},
		{"such_a_token_and_an_unread_table", reads, storedPaths{err: errPathUnread},
			sessionpath.Login{Holder: "service:" + readService}, answer{"unknown", "try_again", "", nil}},
	} {
		t.Run(row.name, func(t *testing.T) {
			paths = row.paths
			token := mint(t, row.token)
			plain, err := f.provider.IntrospectAs(t.Context(), token, testReader)
			if err != nil || !plain.Active {
				t.Fatalf("IntrospectAs = %+v, %v; want a live token", plain, err)
			}
			if got := (answer{plain.StoredPath, plain.PathProblem, plain.PathInstall, plain.StoredPathPlace}); got != (answer{}) || len(paths.asked) != 0 {
				t.Errorf("an introspection that does not ask is answered the path %+v and asked for that of %+v, want neither", got, paths.asked)
			}
			asked, err := f.provider.IntrospectStoredPathAs(t.Context(), token, testReader)
			if err != nil {
				t.Fatalf("IntrospectStoredPathAs: %v", err)
			}
			if got := (answer{asked.StoredPath, asked.PathProblem, asked.PathInstall, asked.StoredPathPlace}); !reflect.DeepEqual(got, row.want) {
				t.Errorf("the introspection that asks is answered %+v with the place %v, want %+v with %v", got, placeSaid(got.place), row.want, placeSaid(row.want.place))
			}
			row.login.Session = "Ada-Box-1"
			if !reflect.DeepEqual(paths.asked, []sessionpath.Login{row.login}) {
				t.Errorf("it asked for the paths of %+v, want its login's alone, %+v", paths.asked, row.login)
			}
			asked.StoredPath, asked.PathProblem, asked.PathInstall, asked.StoredPathPlace = "", "", "", nil
			asked.ValidFor = plain.ValidFor
			if !reflect.DeepEqual(asked, plain) {
				t.Errorf("beside the path the introspection that asks is answered %+v, want the plain one's %+v", asked, plain)
			}
		})
	}
	t.Run("not_live", func(t *testing.T) {
		paths = storedPaths{stands: sessionpath.Standing{Path: "native"}}
		answer, err := f.provider.IntrospectStoredPathAs(t.Context(), "no-token-of-this-broker", testReader)
		if err != nil || !reflect.DeepEqual(answer, oauthwire.Introspection{}) || len(paths.asked) != 0 {
			t.Errorf("a token that is not live is answered %+v, %v and asked for the path of %+v, want not live alone", answer, err, paths.asked)
		}
	})
}

var theHub = identity.Account{Kind: "nats", Address: "auth"}

func spelled(readers ...identity.Account) []string {
	var names []string
	for _, reader := range readers {
		names = append(names, string(reader.Kind)+":"+reader.Address)
	}
	return names
}

type tablePaths struct {
	store sessionpath.Store
	rules sessionpath.Rules
}

func (p *tablePaths) configure(c *oauth.Config) {
	c.Paths.Hub = theHub
	c.Paths.Tell = func(ctx context.Context, r sessionpath.TokenRequest) (sessionpath.Told, error) {
		return p.store.Tell(ctx, p.rules, r)
	}
	c.Paths.Stored = func(ctx context.Context, l sessionpath.Login) (sessionpath.Standing, error) {
		return p.store.Stored(ctx, p.rules, l)
	}
	c.Paths.Serves = func(ctx context.Context, l sessionpath.Login) (sessionpath.Standing, error) {
		return p.store.Serves(ctx, p.rules, l)
	}
}

func (p *tablePaths) connects(t *testing.T, session string, on sessionpath.Path) {
	t.Helper()
	login := sessionpath.Login{Session: session, Holder: "person:" + person, Told: sessionpath.Told{Path: on}, Programs: bothPaths}
	if _, refused, err := p.store.Admit(t.Context(), p.rules, login); err != nil || refused != nil {
		t.Fatalf("the first connection of %s: refused %+v, %v", session, refused, err)
	}
}

// Each reason for which the hub would refuse a session's token stores no first path when a listener says
// that it serves the session, and the same token without that reason stores legacy. A token that its
// entry binds to the listener alone, which the hub refuses for that, is judged by the same reasons and by
// no other. One that is bound to another listener is not live to this one and stores nothing. A path that
// is stored already is renewed whatever the reason.
func TestAListenersWordJudgesATokenAsTheHubDoesButForItsBinding(t *testing.T) {
	t.Parallel()
	told := func(path, problem string) func(*oauthstore.MintedGrant) {
		return func(g *oauthstore.MintedGrant) {
			g.Claims.Path, g.Claims.PathProblem, g.Claims.Programs = path, problem, []string{"legacy", "native"}
		}
	}
	actor := func(path string) func(*oauthstore.MintedGrant) {
		return func(g *oauthstore.MintedGrant) {
			g.Claims.Path, g.Claims.ActorUID, g.Claims.Owner, g.Claims.BindingGeneration = path, pilotUID, pilotOwner, 1
		}
	}
	for _, row := range []struct {
		name   string
		suffix string
		closed bool
		token  func(*oauthstore.MintedGrant)
		person func(*holdDispatch)
		ahead  time.Duration
		took   time.Duration
		serves bool
		reads  bool
		ended  bool
	}{
		{name: "no-reason", serves: true},
		{name: "told-legacy", token: told("legacy", ""), serves: true},
		{name: "a-person-who-is-not-held", person: func(*holdDispatch) {}, serves: true},
		{name: "a-deadline-still-ahead", person: func(d *holdDispatch) { d.standIn.SetNotHeldUntil(person, time.Now().Add(time.Hour)) }, serves: true},
		{name: "a-held-person", person: func(d *holdDispatch) { d.hold(person) }},
		{name: "a-passed-deadline", person: func(d *holdDispatch) { d.standIn.SetNotHeldUntil(person, time.Now().Add(-time.Hour)) }},
		{name: "within-a-second-of-its-end", ahead: time.Hour - 500*time.Millisecond},
		{name: "a-lookup-as-long-as-its-answer-holds", ahead: time.Hour - 7*time.Second, took: 6 * time.Second},
		{name: "a-lookup-shorter-than-its-answer-holds", ahead: time.Hour - 7*time.Second, took: time.Second, serves: true},
		{name: "a-name-that-is-no-subject-token", suffix: ".box"},
		{name: "told-native", token: told("native", "")},
		{name: "told-to-try-again", token: told("", "try_again")},
		{name: "an-actor-before-the-offer", closed: true, token: actor("legacy"), serves: true},
		{name: "an-actor-told-native", token: actor("native")},
		{name: "only-reads", reads: true, token: func(g *oauthstore.MintedGrant) {
			g.Scopes = []string{oauthwire.ScopeRead}
			g.Claims.Person, g.Claims.Service, g.Claims.ProjectScope, g.Claims.Projects = "", readService, oauthwire.ProjectScopeNone, []string{}
		}},
		{name: "ended", ended: true, token: func(g *oauthstore.MintedGrant) { g.ExpiresAt = time.Now().Add(-time.Minute) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			paths := tablePaths{rules: sessionpath.Rules{Offer: sessionpath.Offered}}
			if row.closed {
				paths.rules = sessionpath.Rules{}
			}
			lookedUp := false
			f := newExchangeFixture(t, func(c *oauth.Config) {
				paths.configure(c)
				c.IntrospectionNow = func() time.Time {
					now := time.Now().Add(row.ahead)
					if !lookedUp {
						lookedUp = true
						return now.Add(-row.took)
					}
					return now
				}
				if row.person != nil {
					d := newHoldDispatch(t, nil, person)
					d.configure(c)
					row.person(d)
				}
			})
			paths.store = sessionpath.Store{Pool: f.pool, Schema: f.idOf(t, `select current_schema()`)}
			for binding, readers := range map[string][]string{
				"bound-to-nobody": nil, "bound-to-the-listener-and-the-hub": spelled(testReader, theHub), "bound-to-the-listener-alone": spelled(testReader),
				"bound-to-another-listener": spelled(identity.Account{Kind: testReader.Kind, Address: "system:serviceaccount:example-ns:another-listener"}),
			} {
				live := !row.ended && binding != "bound-to-another-listener"
				for _, stands := range []string{"none", "legacy"} {
					t.Run(binding+"/on-"+stands, func(t *testing.T) {
						session := binding + "-" + stands + row.suffix
						if stands == "legacy" {
							paths.connects(t, session, sessionpath.Legacy)
							if _, err := f.pool.Exec(t.Context(), `update session_paths set used_at = now() - interval '2 days' where session = $1`, session); err != nil {
								t.Fatal(err)
							}
						}
						grant := oauthstore.MintedGrant{ID: uuid.NewString(), Session: session, Subject: person, Principal: person, ExpiresAt: time.Now().Add(time.Hour),
							Claims: oauthwire.Claims{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}, Introspectors: readers}}
						if row.token != nil {
							row.token(&grant)
						}
						token, err := f.provider.MintGrantToken(t.Context(), grant, "example-key-"+grant.ID)
						if err != nil {
							t.Fatalf("mint the token: %v", err)
						}
						lookedUp = false
						answer, err := f.provider.IntrospectServedPathAs(t.Context(), token, testReader)
						if err != nil || answer.Active != live {
							t.Fatalf("the listener is told %+v, %v; want a token that is live: %t", answer, err, live)
						}
						path, renewed := stands, !row.reads && live
						if row.serves && live {
							path = "legacy"
						}
						if live && (answer.StoredPath != path || path == "none" && answer.PathProblem != "try_again" || row.serves && answer.PathProblem != "") {
							t.Errorf("the listener is told %q and the problem %q, want %s, with try_again beside none and no problem for a token without a fault", answer.StoredPath, answer.PathProblem, path)
						}
						want := path
						if path == "legacy" {
							want = fmt.Sprintf("legacy, used within the hour: %t", renewed)
						}
						if got := f.idOf(t, `select coalesce((select path || ', used within the hour: ' || (used_at > now() - interval '1 hour')::text
							from session_paths where session = $1), 'none')`, session); got != want {
							t.Errorf("the stored path is %q, want %q", got, want)
						}
					})
				}
			}
		})
	}
}

// A question that waits for the broker's signing keys spends its token's time, as the hub counts it. So a
// listener's word stores no first path for a token whose time is over once the keys are read.
func TestAListenersWordCountsTheWaitForTheSigningKeys(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	for name, row := range map[string]struct {
		waits  time.Duration
		stored string
	}{
		"as-long-as-its-answer-holds": {6 * time.Second, "none"},
		"shorter":                     {time.Second, "legacy"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paths := tablePaths{rules: sessionpath.Rules{Offer: sessionpath.Offered}}
			f := newExchangeFixture(t, paths.configure)
			paths.store = sessionpath.Store{Pool: f.pool, Schema: f.idOf(t, `select current_schema()`)}
			expires := time.Now().Add(time.Hour)
			token, err := f.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{ID: uuid.NewString(), Session: session, Subject: person, Principal: person, ExpiresAt: expires,
				Claims: oauthwire.Claims{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}}, "example-key")
			if err != nil {
				t.Fatalf("mint the token: %v", err)
			}
			var waited atomic.Int64
			withoutKeys := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
				c.Exchange = f.config
				paths.configure(c)
				c.IntrospectionNow = func() time.Time {
					return expires.Add(-7*time.Second - row.waits + time.Duration(waited.Load()))
				}
			})
			holder, pid := holdTable(t, f.fixture, "oauth_issuer_keys")
			type told struct {
				answer oauthwire.Introspection
				err    error
			}
			answered := make(chan told, 1)
			go func() {
				answer, err := withoutKeys.provider.IntrospectServedPathAs(testwait.Context(t), token, testReader)
				answered <- told{answer, err}
			}()
			waitForBlocked(t, f.pool, pid, "%oauth_issuer_keys%")
			waited.Store(int64(row.waits))
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatalf("let the keys be read: %v", err)
			}
			got := testwait.Receive(t, "the listener's answer", answered)
			if got.err != nil || !got.answer.Active || got.answer.StoredPath != row.stored {
				t.Errorf("the listener is told %+v, %v; want a live token and the path %s", got.answer, got.err, row.stored)
			}
			if stored := f.idOf(t, `select coalesce((select path from session_paths where session = $1), 'none')`, session); stored != row.stored {
				t.Errorf("the stored path is %q, want %q", stored, row.stored)
			}
		})
	}
}

// Once new sessions start on native, a session whose entry binds its tokens to a listener alone starts on
// legacy, also where it replaces a session on native: the hub takes no such token, so on native nobody
// would give the session mail. The listener then stores legacy for it, with all that the session's program
// can run, or a move of the session would be refused later. A stored path is told as ever.
func TestASessionWhoseTokensTheHubDoesNotTakeStartsOnTheOldPath(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		readers       []identity.Account
		first, served string
	}{
		"bound-to-nobody":                   {nil, "native", "none"},
		"bound-to-the-listener-and-the-hub": {[]identity.Account{testReader, theHub}, "native", "none"},
		"bound-to-the-listener-alone":       {[]identity.Account{testReader}, "legacy", "legacy"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paths := tablePaths{rules: sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}}
			f := newExchangeFixture(t, func(c *oauth.Config) {
				paths.configure(c)
				if row.readers != nil {
					c.Exchange.Introspectors = map[identity.Account][]identity.Account{{Kind: c.Exchange.Registry.Pods().Kind(), Address: account}: row.readers}
				}
			})
			paths.store = sessionpath.Store{Pool: f.pool, Schema: f.idOf(t, `select current_schema()`)}
			paths.connects(t, "on-native", sessionpath.Native)
			for session, want := range map[string]struct{ replaces, path, served string }{
				"on-native": {path: "native", served: "native"},
				"new":       {path: row.first, served: row.served},
				"next":      {replaces: "on-native", path: row.first, served: row.served},
			} {
				uid := "pod-of-" + session
				f.registers(t, account, uid, session)
				fields := url.Values{oauthwire.FormPaths: {"legacy native"}}
				if want.replaces != "" {
					fields.Set(oauthwire.FormReplaces, want.replaces)
				}
				status, body := f.exchange(t, f.podPathForm(t, uid, session, fields), newKey(t))
				token := accessTokenOf(t, status, body)
				if body["envoy_path"] != want.path || body["envoy_path_problem"] != nil {
					t.Errorf("the session %s is told %v, want %s and no problem", session, pathFields(body), want.path)
				}
				answer, err := f.provider.IntrospectServedPathAs(t.Context(), token, testReader)
				if err != nil || !answer.Active || answer.StoredPath != want.served {
					t.Errorf("the listener that would serve %s is told %q, %v; want %s", session, answer.StoredPath, err, want.served)
				}
				if stored, err := paths.store.Read(t.Context(), session); err != nil || want.served != "none" && !reflect.DeepEqual(stored.Programs, bothPaths) {
					t.Errorf("the program of %s is stored as able to run %v, %v; want %v", session, stored.Programs, err, bothPaths)
				}
			}
		})
	}
}

// The gate that refuses a held person asks first, so the kind is asked anew only when the answer that the
// gate used gets too old in between. A Dispatch that never answers then leaves the kept kind, which the
// listener hears before it hangs up.
func TestAListenerHearsTheKeptKindOfAnAnswerThatGotOldAtTheGate(t *testing.T) {
	t.Parallel()
	list := accesswire.List{Projects: []accesswire.Project{{Key: project, State: accesswire.Public}}}
	state := &people.State{Usable: true, Source: people.Source{Rights: rights.New(list)}}
	for kind, want := range map[string]error{projectaccess.MemberFull: nil, projectaccess.MemberRestricted: rights.ErrRenew} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			dispatch := newHoldDispatch(t, nil, person)
			dispatch.standIn.SetMemberKind(person, kind)
			if got, err := dispatch.access.MemberKind(t.Context(), person); err != nil || got != kind {
				t.Fatalf("Dispatch answers the kind %q, %v; want %s", got, err, kind)
			}
			if err := dispatch.access.AwaitKept(t.Context()); err != nil {
				t.Fatal(err)
			}
			dispatch.standIn.SetStall(time.Minute)
			served := storedPaths{stands: sessionpath.Standing{Path: "legacy", Place: new(int64(0))}}
			f := newExchangeFixture(t, func(c *oauth.Config) {
				dispatch.configure(c)
				c.Paths.Serves = served.stored
				c.Paths.Member = func(ctx context.Context, person string) (rights.Member, error) {
					dispatch.pastCache()
					kind, err := dispatch.access.MemberKindOrKept(ctx, person)
					if err != nil {
						return rights.MemberUnknown, err
					}
					return projectaccess.ClassifyMember(kind, person, nil)
				}
			})
			token, err := f.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{ID: uuid.NewString(), Session: "ses_a", Subject: person, Principal: person, ExpiresAt: time.Now().Add(time.Hour),
				Claims: oauthwire.Claims{Session: "ses_a", Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}}, "example-key")
			if err != nil {
				t.Fatalf("mint the token: %v", err)
			}
			request, cancel := context.WithTimeout(t.Context(), wire.RequestDeadline)
			defer cancel()
			hangsUp := time.AfterFunc(ciphertoken.IntrospectTimeout, cancel)
			answer, err := f.provider.IntrospectServedPathAs(request, token, testReader)
			if !hangsUp.Stop() {
				t.Errorf("the listener hung up after %s without an answer", ciphertoken.IntrospectTimeout)
			}
			if err != nil || answer.StoredPath != "legacy" || len(served.asked) != 1 {
				t.Fatalf("the listener is told the path %q, %v, with the store asked %d times; want legacy and once", answer.StoredPath, err, len(served.asked))
			}
			if got := served.asked[0].Judge(state); !errors.Is(got, want) {
				t.Errorf("a person kept as %s is judged %v, want %v", kind, got, want)
			}
		})
	}
}

func TestAListenersWordReachesTheStoreForASessionsTokenAlone(t *testing.T) {
	t.Parallel()
	var asked, served storedPaths
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Paths.Stored, c.Paths.Serves = asked.stored, served.stored })
	legacy, none := sessionpath.Standing{Path: "legacy", Place: new(int64(0))}, sessionpath.Standing{Path: "none", Place: new(int64(0))}
	for _, row := range []struct {
		name          string
		reads         bool
		stands        sessionpath.Standing
		err           error
		path, problem string
	}{
		{"a_session", false, legacy, nil, "legacy", ""},
		{"a_session_that_cannot_be_served", false, sessionpath.Standing{Path: "none", Place: new(int64(0)), Problem: "try_again"}, nil, "none", "try_again"},
		{"no_answer_from_the_database", false, sessionpath.Standing{}, errPathUnread, "unknown", "try_again"},
		{"a_token_that_only_reads_and_no_path", true, none, nil, "none", "try_again"},
		{"a_token_that_only_reads_and_a_path", true, legacy, nil, "legacy", ""},
		{"a_token_that_only_reads_and_no_answer_from_the_database", true, sessionpath.Standing{}, errPathUnread, "unknown", "try_again"},
	} {
		t.Run(row.name, func(t *testing.T) {
			asked, served = storedPaths{stands: row.stands, err: row.err}, storedPaths{stands: row.stands, err: row.err}
			grant := oauthstore.MintedGrant{ID: uuid.NewString(), Session: "Ada-Box-1", Subject: person, Principal: person, ExpiresAt: time.Now().Add(time.Hour),
				Claims: oauthwire.Claims{Session: "Ada-Box-1", Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}}
			if row.reads {
				grant.Scopes = []string{oauthwire.ScopeRead}
				grant.Claims.Person, grant.Claims.Service, grant.Claims.ProjectScope, grant.Claims.Projects = "", readService, oauthwire.ProjectScopeNone, []string{}
			}
			token, err := f.provider.MintGrantToken(t.Context(), grant, "example-key-"+grant.ID)
			if err != nil {
				t.Fatalf("mint the token: %v", err)
			}
			answer, err := f.provider.IntrospectServedPathAs(t.Context(), token, testReader)
			if err != nil || answer.StoredPath != row.path || answer.PathProblem != row.problem || !reflect.DeepEqual(answer.StoredPathPlace, row.stands.Place) {
				t.Errorf("the listener is told %q, the problem %q and the place %v, %v; want %q, %q and %v",
					answer.StoredPath, answer.PathProblem, placeSaid(answer.StoredPathPlace), err, row.path, row.problem, placeSaid(row.stands.Place))
			}
			if len(served.asked) == 1 == row.reads || len(asked.asked) == 1 != row.reads {
				t.Errorf("the store was told of %+v and asked for %+v, want one of them, by whether the token only reads (%t)", served.asked, asked.asked, row.reads)
			}
		})
	}
}
