package oauth_test

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionlist"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

var errListUnread = errors.New("the table of the lists cannot be read")

type askedList struct {
	session string
	list    sessionlist.List
}

type listQuestion struct {
	mu      sync.Mutex
	differs []string
	err     error
	asked   []askedList
}

func (q *listQuestion) ask(_ context.Context, session string, list sessionlist.List) ([]string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	list.Projects = append([]string{}, list.Projects...)
	q.asked = append(q.asked, askedList{session, list})
	return q.differs, q.err
}

func (q *listQuestion) answers(differs []string, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.differs, q.err, q.asked = differs, err, nil
}

func (q *listQuestion) wasAsked(t *testing.T, want ...askedList) {
	t.Helper()
	q.mu.Lock()
	defer q.mu.Unlock()
	if !slices.EqualFunc(q.asked, want, func(a, b askedList) bool { return reflect.DeepEqual(a, b) }) {
		t.Errorf("the held list was compared with %+v, want %+v", q.asked, want)
	}
}

func seenBy(answer oauthwire.Introspection) askedList {
	return askedList{answer.Session, sessionlist.List{
		Access: answer.ProjectScope, Projects: append([]string{}, answer.Projects...), Identity: sessionpath.HolderOf(answer.Person, answer.Service),
	}}
}

func TestATokenRequestIsToldWhatDiffersFromTheListThatItsSessionHolds(t *testing.T) {
	t.Parallel()
	var paths pathQuestion
	var lists listQuestion
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Paths = oauth.PathSettings{Tell: paths.tell, ListDiffers: lists.ask} })
	f.registers(t, account, "pod-uid-1", "implementer-g2")
	key := newKey(t)
	runs := url.Values{"envoy_paths": {"legacy native"}}
	native := sessionpath.Told{Path: sessionpath.Native, Place: new(int64(1))}
	for _, row := range []struct {
		name    string
		fields  url.Values
		told    sessionpath.Told
		differs []string
		err     error
		asks    bool
		answer  map[string]any
		problem string
	}{
		{"the_same_list", runs, native, nil, nil, true, map[string]any{"envoy_path": "native", "envoy_path_place": 1.0}, ""},
		{"another_list", runs, native, []string{"projects", "identity"}, nil, true,
			map[string]any{"envoy_path": "native", "envoy_path_place": 1.0, "envoy_path_problem": "another_list", "envoy_list_differs": "projects identity"}, "another_list"},
		{"a_list_that_cannot_be_read", runs, native, nil, errListUnread, true, map[string]any{"envoy_path_problem": "try_again"}, "try_again"},
		{"a_session_on_legacy", runs, sessionpath.Told{Path: sessionpath.Legacy}, []string{"projects"}, nil, false, map[string]any{"envoy_path": "legacy"}, ""},
		{"a_program_that_is_too_old", url.Values{"envoy_paths": {"legacy"}}, sessionpath.Told{Path: sessionpath.Native, Problem: sessionpath.ProgramTooOld},
			[]string{"projects"}, nil, false, map[string]any{"envoy_path": "native", "envoy_path_problem": "program_too_old"}, "program_too_old"},
		{"a_program_that_knows_no_field", nil, native, []string{"projects"}, nil, false, map[string]any{}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			paths.answers(row.told, nil)
			lists.answers(row.differs, row.err)
			status, body := f.exchange(t, f.podPathForm(t, "pod-uid-1", "implementer-g2", row.fields), key)
			token := accessTokenOf(t, status, body)
			answersPath(t, body, row.answer)
			answer := f.introspected(t, token)
			if answer.Path.Problem != row.problem {
				t.Errorf("the token names the problem %q, want %q", answer.Path.Problem, row.problem)
			}
			if !row.asks {
				lists.wasAsked(t)
				return
			}
			lists.wasAsked(t, seenBy(answer))
		})
	}
}

func TestAnActorIsToldWhatDiffersAtEachMint(t *testing.T) {
	t.Parallel()
	var paths pathQuestion
	var lists listQuestion
	f := pilotFixtureWith(t, func(c *oauth.Config) { c.Paths = oauth.PathSettings{Tell: paths.tell, ListDiffers: lists.ask} }, nil)
	key := newKey(t)
	binding := registerPilot(t, f, key, 1)
	want := map[string]any{"envoy_path": "native", "envoy_path_problem": "another_list", "envoy_list_differs": "access"}
	for _, mint := range []struct {
		name string
		mint func(*testing.T) (int, map[string]any)
	}{
		{"issuance", func(t *testing.T) (int, map[string]any) {
			return f.exchange(t, exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key)
		}},
		{"renewal", func(t *testing.T) (int, map[string]any) {
			status, _, body := f.post(t, "/actor-bindings/"+binding.ID+"/renew", nil, key)
			return status, body
		}},
	} {
		t.Run(mint.name, func(t *testing.T) {
			paths.answers(sessionpath.Told{Path: sessionpath.Native}, nil)
			lists.answers([]string{"access"}, nil)
			status, body := mint.mint(t)
			answer := f.introspected(t, accessTokenOf(t, status, body))
			answersPath(t, body, want)
			lists.wasAsked(t, seenBy(answer))
		})
	}
}

func TestAnIntrospectionThatAsksIsAnsweredByTheListAsItIsNow(t *testing.T) {
	t.Parallel()
	var paths storedPaths
	var lists listQuestion
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Paths = oauth.PathSettings{Stored: paths.stored, ListDiffers: lists.ask} })
	mint := func(t *testing.T, change func(*oauthstore.MintedGrant)) string {
		t.Helper()
		grant := oauthstore.MintedGrant{ID: uuid.NewString(), Session: "Ada-Box-1", Subject: person, Principal: person, ExpiresAt: time.Now().Add(time.Hour),
			Claims: oauthwire.Claims{Session: "Ada-Box-1", Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project},
				Path: "native", PathProblem: "another_list", Programs: []string{"legacy", "native"}}}
		change(&grant)
		token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, grant), "example-key-"+grant.ID)
		if err != nil {
			t.Fatalf("mint the token: %v", err)
		}
		return token
	}
	session := mint(t, func(*oauthstore.MintedGrant) {})
	reads := mint(t, func(g *oauthstore.MintedGrant) {
		g.Scopes = []string{oauthwire.ScopeRead}
		g.Claims.Person, g.Claims.Service, g.Claims.ProjectScope, g.Claims.Projects = "", readService, oauthwire.ProjectScopeNone, []string{}
	})
	type answer struct{ path, problem, differs string }
	onNative := sessionpath.Standing{Path: "native", Place: new(int64(1))}
	for _, row := range []struct {
		name    string
		token   string
		stands  sessionpath.Standing
		differs []string
		err     error
		asks    bool
		want    answer
	}{
		{"before_the_other_list_is_free", session, onNative, []string{"projects", "access"}, nil, true, answer{"native", "another_list", "projects access"}},
		{"after_it", session, onNative, nil, nil, true, answer{path: "native"}},
		{"a_list_that_cannot_be_read", session, onNative, nil, errListUnread, true, answer{"native", "try_again", ""}},
		{"a_token_from_before_a_move", session, sessionpath.Standing{Path: "native", Refused: true}, []string{"projects"}, nil, false, answer{path: "native"}},
		{"a_session_that_went_back", session, sessionpath.Standing{Path: "legacy"}, []string{"projects"}, nil, false, answer{path: "legacy"}},
		{"another_problem", session, sessionpath.Standing{Path: "native", Problem: "program_too_old"}, []string{"projects"}, nil, false, answer{"native", "program_too_old", ""}},
		{"a_token_that_the_hub_takes_for_no_session", reads, onNative, []string{"projects"}, nil, true, answer{path: "native"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			paths = storedPaths{stands: row.stands}
			lists.answers(row.differs, row.err)
			asked, err := f.provider.IntrospectStoredPathAs(t.Context(), row.token, testReader)
			if err != nil || !asked.Active {
				t.Fatalf("IntrospectStoredPathAs = %+v, %v; want a live token", asked, err)
			}
			if got := (answer{asked.StoredPath, asked.PathProblem, asked.ListDiffers}); got != row.want {
				t.Errorf("the introspection that asks is answered %+v, want %+v", got, row.want)
			}
			if !reflect.DeepEqual(asked.StoredPathPlace, row.stands.Place) {
				t.Errorf("the introspection that asks is answered the place %v, want %v", placeSaid(asked.StoredPathPlace), placeSaid(row.stands.Place))
			}
			if !row.asks {
				lists.wasAsked(t)
				return
			}
			lists.wasAsked(t, seenBy(asked))
		})
	}
	plain, err := f.provider.IntrospectAs(t.Context(), session, testReader)
	if err != nil || plain.ListDiffers != "" {
		t.Errorf("an introspection that does not ask is answered %+v, %v; want nothing of the list", plain, err)
	}
}
