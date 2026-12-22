// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_test.go
//
// The GitHub stand-in (github.go) does what it says it does, driven through the broker's own
// GitHub App minter. Its routes that leave the API, git and a job log's redirect, are in
// github_routes_test.go, and a token's expiry on every route in github_expiry_test.go; the other
// stand-ins' rows, and the service helpers these files use, are in airlocktest_test.go.
package proxyrulestest

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestTheGitHubStandAnswersTheInstallationsItWasGiven drives the broker's own GitHub App minter
// against the stand-in: the two routes answer what that minter needs, so a github-app secret
// released against this stand-in holds a token for each account the profile's scope names that
// it was given an installation on, and for no other.
func TestTheGitHubStandAnswersTheInstallationsItWasGiven(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme-org": 7, "zed-org": 9}}).Answer)

	minted, err := secrets.GitHubApp{Base: service.URL()}.Mint(t.Context(), secrets.MintRequest{Value: gitHubAppValue(t), GitHub: acmeScope()})
	if err != nil {
		t.Fatalf("mint a github-app secret against the stand-in: %v", err)
	}
	var held struct {
		Installations map[string]struct {
			InstallationID int64  `json:"installation_id"`
			Token          string `json:"token"`
		} `json:"installations"`
	}
	if err := json.Unmarshal([]byte(minted.Value), &held); err != nil {
		t.Fatalf("the minted value is no JSON object of installations: %v", err)
	}
	if len(held.Installations) != 1 {
		t.Fatalf("the mint holds %d installations; want the one account its scope names", len(held.Installations))
	}
	if got := held.Installations["acme-org"]; got.InstallationID != 7 || got.Token != "ghs_standin_acme-org" {
		t.Errorf("acme-org's installation is %+v; want installation 7 and its own token", got)
	}
	if minted.Expires.IsZero() {
		t.Error("the mint has no expiry; want the expires_at the stand-in answered")
	}
	if seen := service.Requests(); len(seen) != 2 || seen[1].Path != "/app/installations/7/access_tokens" {
		t.Errorf("the stand-in was asked %v; want the installations and then acme-org's token", seen)
	}
}

// gitHubAppValue is a github-app secret's stored value for the stand-in: the App id the stand
// answers for, and a key of this row's own, which is what the minter signs its App JWT with.
func gitHubAppValue(t *testing.T) string {
	t.Helper()
	_, pemText := githubtest.Key(t)
	value, err := json.Marshal(map[string]string{"app_id": "123456", "private_key": pemText})
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

// acmeScope is the profile's scope each GitHub row below mints for unless it says otherwise:
// contents at read on acme-org, with the metadata at read every GitHub profile names, on the
// repositories of acme-org these names name, or on every repository the installation reaches
// where it names none, released as the JSON of installations.
func acmeScope(names ...string) *secrets.GitHubScope {
	scope := &secrets.GitHubScope{
		Accounts:    []string{"acme-org"},
		Permissions: map[string]string{"contents": "read", "metadata": "read"}, Value: githubname.ValueInstallations,
	}
	for _, name := range names {
		scope.Repositories = append(scope.Repositories, "acme-org/"+name)
	}
	return scope
}

// mintedGitHubToken is the installation token a github-app release holds for owner.
func mintedGitHubToken(t *testing.T, value, owner string) string {
	t.Helper()
	var held struct {
		Installations map[string]struct {
			Token string `json:"token"`
		} `json:"installations"`
	}
	if err := json.Unmarshal([]byte(value), &held); err != nil {
		t.Fatalf("the minted value is no JSON object of installations: %v", err)
	}
	return held.Installations[owner].Token
}

// TestTheGitHubStandHasTheMinterRefuseAScopeThatLeavesMetadataOut: GitHub grants metadata at read
// with every installation token, and the minter refuses a token holding a permission its request
// did not name (secrets' heldBy), so against the stand-in, as against GitHub, a scope that leaves
// metadata out releases nothing, and the same scope naming it is released. It is the local driver
// of the rule the profiles file holds every GitHub profile to (policy.ParseProfiles).
func TestTheGitHubStandHasTheMinterRefuseAScopeThatLeavesMetadataOut(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme-org": 7}}).Answer)
	app := secrets.GitHubApp{Base: service.URL()}

	bare := acmeScope()
	bare.Permissions = map[string]string{"contents": "read"}
	minted, err := app.Mint(t.Context(), secrets.MintRequest{Value: gitHubAppValue(t), GitHub: bare})
	if err == nil || minted.Value != "" || secrets.MintErrorClass(err) != "upstream" || !strings.Contains(err.Error(), "did not name") {
		t.Fatalf("mint of a scope leaving metadata out = %q, %v (class %s); want nothing released, class upstream, naming the permission the request did not name", minted.Value, err, secrets.MintErrorClass(err))
	}
	if _, err := app.Mint(t.Context(), secrets.MintRequest{Value: gitHubAppValue(t), GitHub: acmeScope()}); err != nil {
		t.Fatalf("mint of the same scope naming metadata at read: %v", err)
	}
}

// TestTheGitHubStandHoldsThePermissionsItWasGiven: what an installation holds is what the minter
// cuts a profile's permissions to (secrets' cut), so the installations listing names each owner's
// own map of GitHubOptions.Permissions, and an owner with no entry holds standInGitHubPermissions.
// The token route answers 422, as GitHub does, to a request naming a permission at a level past
// what that owner's map holds, to one naming a permission the map does not name at all, and to
// workflows at read, a level GitHub never gives it; it mints a request within the map, and each
// owner's own map decides that owner's requests. Driven through the broker's own minter, a profile
// asking past the map is cut to it, and the release names what the cut left out.
func TestTheGitHubStandHoldsThePermissionsItWasGiven(t *testing.T) {
	acme := map[string]string{"contents": "read", "metadata": "read", "workflows": "write"}
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewGitHubStand(GitHubOptions{
		Installations: map[string]int64{"acme-org": 7, "zed-org": 9},
		Permissions:   map[string]map[string]string{"acme-org": acme},
	}).Answer)
	client := clientOf(service)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.URL()+"/app/installations", nil)
	if err != nil {
		t.Fatal(err)
	}
	status, body := answerOf(t, client, request)
	var listed []struct {
		Account struct {
			Login string `json:"login"`
		} `json:"account"`
		Permissions map[string]string `json:"permissions"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &listed) != nil {
		t.Fatalf("the installations listing answered %d: %s; want 200 and a list of installations", status, body)
	}
	held := map[string]map[string]string{}
	for _, installation := range listed {
		held[installation.Account.Login] = installation.Permissions
	}
	if len(held) != 2 || !maps.Equal(held["acme-org"], acme) || !maps.Equal(held["zed-org"], standInGitHubPermissions) {
		t.Fatalf("the listing says the installations hold %v; want acme-org's own map, and zed-org the stand-in's default", held)
	}

	for _, tc := range []struct {
		name, installation, body string
		want                     int
	}{
		{"a permission within acme-org's map", "7", `{"permissions":{"contents":"read"}}`, http.StatusCreated},
		{"workflows at the write acme-org holds it at", "7", `{"permissions":{"workflows":"write","metadata":"read"}}`, http.StatusCreated},
		{"a permission at a level past acme-org's map", "7", `{"permissions":{"contents":"write"}}`, http.StatusUnprocessableEntity},
		{"a permission acme-org's map does not name", "7", `{"permissions":{"pull_requests":"read"}}`, http.StatusUnprocessableEntity},
		{"workflows at read, a level GitHub never gives it", "7", `{"permissions":{"workflows":"read"}}`, http.StatusUnprocessableEntity},
		{"that same level past acme-org's map, for zed-org, which holds the default", "9", `{"permissions":{"contents":"write","pull_requests":"write"}}`, http.StatusCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.URL()+"/app/installations/"+tc.installation+"/access_tokens", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if status, body := answerOf(t, client, request); status != tc.want {
				t.Fatalf("the token request answered %d: %s; want %d", status, body, tc.want)
			}
		})
	}

	t.Run("the broker's minter, for a profile asking past acme-org's map", func(t *testing.T) {
		scope := acmeScope()
		scope.Permissions = map[string]string{"contents": "write", "issues": "read", "metadata": "read", "workflows": "write"}
		minted, err := secrets.GitHubApp{Base: service.URL()}.Mint(t.Context(), secrets.MintRequest{Value: gitHubAppValue(t), GitHub: scope})
		if err != nil {
			t.Fatalf("mint a profile asking past acme-org's map: %v", err)
		}
		if left := minted.LeftOut["acme-org"]; len(minted.LeftOut) != 1 || !slices.Equal(left, []string{"contents:write", "issues"}) {
			t.Fatalf("the release says the cut left out %v; want contents at write and issues, of acme-org alone", minted.LeftOut)
		}
		asked := service.Requests()
		last := asked[len(asked)-1]
		var sent struct {
			Permissions map[string]string `json:"permissions"`
		}
		if last.Path != "/app/installations/7/access_tokens" || json.Unmarshal([]byte(last.Body), &sent) != nil ||
			!maps.Equal(sent.Permissions, map[string]string{"contents": "read", "metadata": "read", "workflows": "write"}) {
			t.Fatalf("the stand-in was last asked %s %s with %s; want acme-org's token asking for contents at read, metadata at read and workflows at write", last.Method, last.Path, last.Body)
		}
	})
}

// TestTheGitHubStandReleasesAProfilesTokenAndRefusesAWiderOne drives the broker's own minter at
// the stand-in, which is the assertion the rows above rest on: a profile's scope the stand-in
// answers as GitHub does is released, so every check of this stack has a token to spend, of named
// repositories or of every one; and the token the widening option answers is refused with
// nothing released, which is the path a check cannot otherwise drive, since GitHub itself never
// widens.
func TestTheGitHubStandReleasesAProfilesTokenAndRefusesAWiderOne(t *testing.T) {
	value := gitHubAppValue(t)
	for _, tc := range []struct {
		name   string
		answer GitHubTokenAnswer
		scope  *secrets.GitHubScope
		class  string
	}{
		{name: "the repositories the scope named", scope: acmeScope("proofs")},
		{name: "the permissions the profile named, on every repository", scope: acmeScope()},
		{name: "every repository, for a scope that named one", answer: GitHubTokensWider, class: "upstream", scope: acmeScope("proofs")},
		{name: "a grant the profile did not name, for a scope of every repository", answer: GitHubTokensWider, class: "upstream", scope: acmeScope()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := newService(t, ServiceOptions{Plain: true})
			service.AnswerWith(NewGitHubStand(GitHubOptions{
				Installations: map[string]int64{"acme-org": 7}, Answer: GitHubAnswer{Mode: tc.answer},
			}).Answer)
			minted, err := secrets.GitHubApp{Base: service.URL()}.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: tc.scope})
			if tc.class == "" {
				if err != nil {
					t.Fatalf("mint a profile's token against the stand-in: %v", err)
				}
				if token := mintedGitHubToken(t, minted.Value, "acme-org"); token == "" {
					t.Error("the release holds no token for acme-org")
				}
				return
			}
			if err == nil || secrets.MintErrorClass(err) != tc.class || minted.Value != "" {
				t.Fatalf("mint against the widened answer = %q, %v (class %s); want nothing released and class %s",
					minted.Value, err, secrets.MintErrorClass(err), tc.class)
			}
		})
	}
}

// TestTheGitHubStandRefusesEveryTokenWhenItIsAskedTo: the refusing option answers the 422 GitHub
// answers a body it will not mint for, and the minter must read that as the caller's scope
// rather than as the upstream's trouble, so no profile's token driven against it is released.
// The refusal names what the scope likely got wrong: its repositories where it names some, and
// else the permissions it asked for.
func TestTheGitHubStandRefusesEveryTokenWhenItIsAskedTo(t *testing.T) {
	value := gitHubAppValue(t)
	for _, tc := range []struct {
		name  string
		scope *secrets.GitHubScope
		names string
	}{
		{"a scope that named repositories", acmeScope("proofs"), "proofs"},
		{"a scope of every repository", acmeScope(), "contents: read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := newService(t, ServiceOptions{Plain: true})
			service.AnswerWith(NewGitHubStand(GitHubOptions{
				Installations: map[string]int64{"acme-org": 7}, Answer: GitHubAnswer{Mode: GitHubTokensRefused},
			}).Answer)
			minted, err := secrets.GitHubApp{Base: service.URL()}.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: tc.scope})
			if err == nil {
				t.Fatalf("mint against the refusing stand-in released %q; want a refusal", minted.Value)
			}
			if minted.Value != "" || secrets.MintErrorClass(err) != "narrowing" ||
				!strings.Contains(err.Error(), "422") || !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("mint = %q, %v (class %s); want nothing released and class narrowing naming the 422 and %s",
					minted.Value, err, secrets.MintErrorClass(err), tc.names)
			}
		})
	}
}

// TestTheGitHubStandRefusesOnePartOfATokenRequest: the two answers that refuse one part of a
// request and mint every other. The repository answer refuses the scope naming its repository,
// mints the one naming another, and mints the request that names no repository at all - the
// probe that finds the repositories to be the refused part, which the broker's check makes by
// asking again with fewer repositories (requests' narrowingCause). The permissions answer refuses
// a request naming permissions, which every profile's token request does (secrets' cut), so it
// refuses every scope the minter mints, of named repositories or of every one; and it mints a
// request naming none, which only a caller other than the minter sends.
func TestTheGitHubStandRefusesOnePartOfATokenRequest(t *testing.T) {
	value := gitHubAppValue(t)
	refusedRepository := GitHubAnswer{Mode: GitHubTokensRefusedRepository, Repository: "proofs"}
	refusedPermissions := GitHubAnswer{Mode: GitHubTokensRefusedPermissions}
	for _, tc := range []struct {
		name    string
		answer  GitHubAnswer
		scope   *secrets.GitHubScope
		refused bool
	}{
		{name: "the repository the answer names", answer: refusedRepository, refused: true, scope: acmeScope("proofs")},
		{name: "another repository, under that same answer", answer: refusedRepository, scope: acmeScope("ledger")},
		{name: "a request naming no repository, under that same answer", answer: refusedRepository, scope: acmeScope()},
		{name: "the permissions a scope of every repository names", answer: refusedPermissions, refused: true, scope: acmeScope()},
		{name: "the permissions a scope of named repositories names too", answer: refusedPermissions, refused: true, scope: acmeScope("proofs")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := newService(t, ServiceOptions{Plain: true})
			service.AnswerWith(NewGitHubStand(GitHubOptions{
				Installations: map[string]int64{"acme-org": 7}, Answer: tc.answer,
			}).Answer)
			minted, err := secrets.GitHubApp{Base: service.URL()}.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: tc.scope})
			if !tc.refused {
				if err != nil {
					t.Fatalf("mint the scope the answer leaves alone: %v", err)
				}
				if token := mintedGitHubToken(t, minted.Value, "acme-org"); token == "" {
					t.Error("the release holds no token for acme-org")
				}
				return
			}
			if minted.Value != "" || secrets.MintErrorClass(err) != "narrowing" ||
				err == nil || !strings.Contains(err.Error(), "422") {
				t.Fatalf("mint against the %s = %q, %v (class %s); want nothing released and class narrowing naming the 422",
					tc.name, minted.Value, err, secrets.MintErrorClass(err))
			}
		})
	}

	t.Run("a request naming repositories alone, under the permissions answer", func(t *testing.T) {
		service := newService(t, ServiceOptions{Plain: true})
		service.AnswerWith(NewGitHubStand(GitHubOptions{
			Installations: map[string]int64{"acme-org": 7}, Answer: refusedPermissions,
		}).Answer)
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.URL()+"/app/installations/7/access_tokens", strings.NewReader(`{"repositories":["proofs"]}`))
		if err != nil {
			t.Fatal(err)
		}
		if status, body := answerOf(t, clientOf(service), request); status != http.StatusCreated {
			t.Fatalf("a token request naming no permissions answered %d: %s; want 201, the part the answer leaves alone", status, body)
		}
	})
}

// TestTheGitHubStandsAnswerIsSetWhileItRuns: the answers one after another against one
// running stand, which is what a check of a profile drives on one stack - the ordinary mint,
// the 422 that releases nothing, the token wider than asked that the minter revokes, and the
// ordinary mint again as that check's negative control - and the one outage, which a minter
// that makes one attempt fails at as the upstream's and a minter with a Retry mints through at
// its second attempt, after which the stand answers as ordinary again with no call to Answers.
// A stand built with no option starts on the ordinary answer.
func TestTheGitHubStandsAnswerIsSetWhileItRuns(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme-org": 7}})
	service.AnswerWith(stand.Answer)
	value := gitHubAppValue(t)
	scope := acmeScope("proofs")
	// retry waits no real time: the row is about what the stand answers, not the backoff.
	retry := &secrets.Retry{Sleep: func(context.Context, time.Duration) error { return nil }}
	mint := func(retried bool) (secrets.Minted, error) {
		app := secrets.GitHubApp{Base: service.URL()}
		if retried {
			app.Retry = retry
		}
		return app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: scope})
	}

	for _, tc := range []struct {
		name    string
		answer  GitHubTokenAnswer
		retried bool
		class   string
		// tokenCalls is how many token requests the row makes, when it is not one.
		tokenCalls int
	}{
		{name: "the answer it starts on"},
		{name: "the refusal", answer: GitHubTokensRefused, class: "narrowing"},
		{name: "the token wider than asked", answer: GitHubTokensWider, class: "upstream"},
		{name: "the ordinary answer again", answer: GitHubTokensOrdinary},
		{name: "the outage, to a minter that makes one attempt", answer: GitHubTokensFailOnce, class: "upstream"},
		{name: "the answer after the outage"},
		{name: "the outage, to a minter that retries", answer: GitHubTokensFailOnce, retried: true, tokenCalls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.answer != "" {
				stand.Answers(GitHubAnswer{Mode: tc.answer})
			}
			before := len(service.Requests())
			minted, err := mint(tc.retried)
			if want, asked := max(tc.tokenCalls, 1), tokenRequests(service.Requests()[before:]); asked != want {
				t.Errorf("the mint against the %s made %d token requests; want %d", tc.name, asked, want)
			}
			if tc.class == "" {
				if err != nil {
					t.Fatalf("mint against the %s: %v", tc.name, err)
				}
				if token := mintedGitHubToken(t, minted.Value, "acme-org"); token == "" {
					t.Error("the release holds no token for acme-org")
				}
				return
			}
			if minted.Value != "" || secrets.MintErrorClass(err) != tc.class {
				t.Fatalf("mint against the %s = %q, %v (class %s); want nothing released and class %s",
					tc.name, minted.Value, err, secrets.MintErrorClass(err), tc.class)
			}
		})
	}
}

// tokenRequests is how many of seen are access_tokens requests, the call the stand's outage
// answers.
func tokenRequests(seen []Request) int {
	count := 0
	for _, request := range seen {
		if request.Method == http.MethodPost && strings.HasSuffix(request.Path, "/access_tokens") {
			count++
		}
	}
	return count
}

// TestTheGitHubStandAnswersTheMintersOwnRevoke: the widening option is the one path that makes
// the broker's minter revoke a token, so it is what proves the revoke route serves that minter.
// The release is still refused with nothing released, the revoke is the last call the stand-in
// saw, and the run logs no revoke failure, which a route the stand-in did not serve would leave
// behind.
func TestTheGitHubStandAnswersTheMintersOwnRevoke(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewGitHubStand(GitHubOptions{
		Installations: map[string]int64{"acme-org": 7}, Answer: GitHubAnswer{Mode: GitHubTokensWider},
	}).Answer)

	minted, err := secrets.GitHubApp{Base: service.URL()}.Mint(t.Context(), secrets.MintRequest{
		Name: "legion-github-app", Value: gitHubAppValue(t), GitHub: acmeScope("proofs"),
	})
	if minted.Value != "" || secrets.MintErrorClass(err) != "upstream" {
		t.Fatalf("mint against the widened answer = %q, %v (class %s); want nothing released and class upstream",
			minted.Value, err, secrets.MintErrorClass(err))
	}
	seen := service.Requests()
	if last := seen[len(seen)-1]; last.Method != http.MethodDelete || last.Path != "/installation/token" {
		t.Fatalf("the stand-in was last asked %s %s; want the revoke of the token the minter refused", last.Method, last.Path)
	}
	if line := logged.Lines("revoke"); line != "" {
		t.Errorf("the run logged %q; want no revoke failure, since the stand-in answered the minter's revoke", line)
	}
}

// TestTheGitHubStandRoutesARequestByItsOneTable: route reads githubRoutes alone. A request is the
// route of the first row it is, with the account, repository, commit, job, id and permission its
// path and its row name. GET and HEAD /app are the one route, and another method of /app is none. A
// token request is the route of the owner whose installation id it names, and no route for an id
// no owner holds or one that is no number. An issue's comments are issues at read for GET and at
// write for POST, and no route for an issue number that is no number. One Event Streams
// subscription's GET and DELETE take its path with or without a trailing slash, and its events'
// GET without. git's smart HTTP is contents at read, and at write for a push (git-receive-pack,
// asked for by path or by its service query). A path of more or fewer segments than a row's, or an
// empty segment where the row names one, is no route, and a path of three segments under /repos/
// is a repository even where its name is keys. A change to what GitHubOperations answers changes
// no route.
func TestTheGitHubStandRoutesARequestByItsOneTable(t *testing.T) {
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme-org": 7, "zed-org": 9}})
	statuses := "/repos/acme-org/proofs/statuses/" + GitHubCommitSHA
	gitRead := githubRoute{name: "git", owner: "acme-org", repository: "proofs", permission: "contents", level: "read"}
	gitWrite := gitRead
	gitWrite.level = "write"
	for _, row := range []struct {
		method, path, query string
		want                githubRoute
	}{
		{http.MethodGet, "/app", "", githubRoute{name: "app"}},
		{http.MethodHead, "/app", "", githubRoute{name: "app"}},
		{http.MethodGet, "/repos/acme-org/proofs/issues/12/comments", "", githubRoute{name: "issue-comments", owner: "acme-org", repository: "proofs", id: "12", permission: "issues", level: "read"}},
		{http.MethodPost, "/repos/acme-org/proofs/issues/12/comments", "", githubRoute{name: "issue-comments", owner: "acme-org", repository: "proofs", id: "12", permission: "issues", level: "write"}},
		{http.MethodGet, "/repos/acme-org/proofs/issues/twelve/comments", "", githubRoute{}},
		{http.MethodGet, "/repos/acme-org/proofs/issues//comments", "", githubRoute{}},
		{http.MethodPatch, "/repos/acme-org/proofs/issues/12/comments", "", githubRoute{}},
		{http.MethodGet, "/event-subscriptions", "", githubRoute{name: "event-subscriptions"}},
		{http.MethodPost, "/event-subscriptions", "", githubRoute{name: "event-subscriptions"}},
		{http.MethodGet, "/event-subscriptions/", "", githubRoute{}},
		{http.MethodGet, "/event-subscriptions/es_1", "", githubRoute{name: "event-subscription", id: "es_1"}},
		{http.MethodDelete, "/event-subscriptions/es_1", "", githubRoute{name: "event-subscription", id: "es_1"}},
		{http.MethodGet, "/event-subscriptions/es_1/", "", githubRoute{name: "event-subscription", id: "es_1"}},
		{http.MethodDelete, "/event-subscriptions/es_1/", "", githubRoute{name: "event-subscription", id: "es_1"}},
		{http.MethodPost, "/event-subscriptions/es_1", "", githubRoute{}},
		{http.MethodGet, "/event-subscriptions/es_1/events", "", githubRoute{name: "event-stream", id: "es_1"}},
		{http.MethodGet, "/event-subscriptions/es_1/events/", "", githubRoute{}},
		{http.MethodGet, "/event-subscriptions/es_1/other", "", githubRoute{}},
		{http.MethodGet, "/repositories/41", "", githubRoute{name: "repository-id", id: "41"}},
		{http.MethodGet, "/repositories/", "", githubRoute{}},
		{http.MethodGet, "/repositories/41/x", "", githubRoute{}},
		{http.MethodPost, "/graphql", "", githubRoute{name: "graphql"}},
		{http.MethodGet, "/graphql", "", githubRoute{}},
		{http.MethodGet, "/rate_limit", "", githubRoute{name: "rate-limit"}},
		{http.MethodPost, "/rate_limit", "", githubRoute{}},
		{http.MethodPost, "/app", "", githubRoute{}},
		{http.MethodGet, "/app/", "", githubRoute{}},
		{http.MethodGet, "/app/installations", "", githubRoute{name: "installations"}},
		{http.MethodPost, "/app/installations/9/access_tokens", "", githubRoute{name: "token", owner: "zed-org"}},
		{http.MethodPost, "/app/installations/8/access_tokens", "", githubRoute{}},
		{http.MethodPost, "/app/installations/seven/access_tokens", "", githubRoute{}},
		{http.MethodPost, "/app/installations//access_tokens", "", githubRoute{}},
		{http.MethodGet, "/app/installations/7/access_tokens", "", githubRoute{}},
		{http.MethodGet, "/installation/repositories", "", githubRoute{name: "installation-repositories"}},
		{http.MethodDelete, "/installation/token", "", githubRoute{name: "revoke"}},
		{http.MethodGet, "/installation/token", "", githubRoute{}},
		{http.MethodGet, "/repos/acme-org/proofs", "", githubRoute{name: "repository", owner: "acme-org", repository: "proofs"}},
		{http.MethodGet, "/repos/acme-org/keys", "", githubRoute{name: "repository", owner: "acme-org", repository: "keys"}},
		{http.MethodGet, "/repos/acme-org/proofs/", "", githubRoute{}},
		{http.MethodGet, "/repos/acme-org", "", githubRoute{}},
		{http.MethodGet, "/repos//proofs", "", githubRoute{}},
		{http.MethodPost, "/repos/acme-org/proofs", "", githubRoute{}},
		{http.MethodGet, "/repos/acme-org/proofs/keys", "", githubRoute{name: "keys", owner: "acme-org", repository: "proofs", permission: "administration", level: "read"}},
		{http.MethodGet, "/repos/acme-org/proofs/keys/1", "", githubRoute{}},
		{http.MethodGet, "/orgs/acme-org/installations", "", githubRoute{name: "org-installations", owner: "acme-org", permission: "organization_administration", level: "read"}},
		{http.MethodGet, "/orgs//installations", "", githubRoute{}},
		{http.MethodPost, statuses, "", githubRoute{name: "statuses", owner: "acme-org", repository: "proofs", sha: GitHubCommitSHA, permission: "statuses", level: "write"}},
		{http.MethodPost, "/repos/acme-org/proofs/statuses/", "", githubRoute{}},
		{http.MethodGet, statuses, "", githubRoute{}},
		{http.MethodGet, "/repos/acme-org/proofs/actions/jobs/42/logs", "", githubRoute{name: "logs", owner: "acme-org", repository: "proofs", job: "42", permission: "actions", level: "read"}},
		{http.MethodGet, "/repos/acme-org/proofs/actions/jobs//logs", "", githubRoute{}},
		{http.MethodGet, "/acme-org/proofs.git/info/refs", "service=git-upload-pack", gitRead},
		{http.MethodPost, "/acme-org/proofs.git/git-upload-pack", "", gitRead},
		{http.MethodGet, "/acme-org/proofs.git/info/refs", "service=git-receive-pack", gitWrite},
		{http.MethodPost, "/acme-org/proofs.git/git-receive-pack", "", gitWrite},
		{http.MethodGet, "/acme-org/.git/info/refs", "", githubRoute{}},
		{http.MethodDelete, "/acme-org/proofs.git/info/refs", "", githubRoute{}},
	} {
		if got := stand.route(Request{Method: row.method, Path: row.path, Query: row.query}); got != row.want {
			t.Errorf("%s %s?%s routes as %+v; want %+v", row.method, row.path, row.query, got, row.want)
		}
	}

	operations := GitHubOperations()
	operations[0] = GitHubOperation{Method: http.MethodPost, Path: "/app"}
	if got := stand.route(Request{Method: http.MethodPost, Path: "/app"}); got != (githubRoute{}) {
		t.Errorf("POST /app routes as %+v after a change to what GitHubOperations answered; want no route", got)
	}
	if again := GitHubOperations(); again[0] != (GitHubOperation{Method: http.MethodGet, Path: "/app"}) {
		t.Errorf("GitHubOperations answers %+v first after a change to its last answer; want GET /app", again[0])
	}
}

// TestTheGitHubStandRevalidatesAReadOnlyUnderTheTokenItGaveTheETag: GET /repos/{owner}/{repo}
// and GET /repos/{owner}/{repo}/commits each answer with an ETag, and 304 and no body to the next
// read under the same token that names that ETag in If-None-Match. A read under another token of
// the same scope that names it is answered whole again, under a new ETag, as GitHub answers a
// validator another credential was given; a token the stand never minted is refused 401.
func TestTheGitHubStandRevalidatesAReadOnlyUnderTheTokenItGaveTheETag(t *testing.T) {
	for _, route := range []struct{ path, holds string }{
		{"/repos/acme-org/widgets", `"full_name":"acme-org/widgets"`},
		{"/repos/acme-org/widgets/commits", GitHubCommitSHA},
	} {
		t.Run(route.path, func(t *testing.T) {
			service := newService(t, ServiceOptions{Plain: true})
			service.AnswerWith(NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme-org": 7}, DistinctTokens: true}).Answer)
			scope := acmeScope("widgets")
			scope.Value = githubname.ValueToken
			mint := func() string {
				t.Helper()
				minted, err := secrets.GitHubApp{Base: service.URL()}.Mint(t.Context(), secrets.MintRequest{Value: gitHubAppValue(t), GitHub: scope})
				if err != nil || minted.Value == "" {
					t.Fatalf("mint a token of acme-org/widgets: %q, %v", minted.Value, err)
				}
				return minted.Value
			}
			first, second := mint(), mint()
			read := func(token, etag string) (int, string, string) {
				t.Helper()
				request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.URL()+route.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Authorization", "Bearer "+token)
				if etag != "" {
					request.Header.Set("If-None-Match", etag)
				}
				answer, err := http.DefaultClient.Do(request)
				if err != nil {
					t.Fatalf("read %s: %v", route.path, err)
				}
				defer answer.Body.Close()
				body := new(strings.Builder)
				if _, err := io.Copy(body, answer.Body); err != nil {
					t.Fatalf("read the answer: %v", err)
				}
				return answer.StatusCode, answer.Header.Get("ETag"), body.String()
			}
			status, etag, body := read(first, "")
			if status != http.StatusOK || etag == "" || !strings.Contains(body, route.holds) {
				t.Fatalf("the first read = %d, ETag %q, %s; want 200, an ETag and %s", status, etag, body, route.holds)
			}
			if status, again, body := read(first, etag); status != http.StatusNotModified || again != etag || body != "" {
				t.Errorf("the same token's revalidation = %d, ETag %q, %q; want 304, the same ETag and no body", status, again, body)
			}
			if status, other, body := read(second, etag); status != http.StatusOK || other == "" || other == etag || !strings.Contains(body, route.holds) {
				t.Errorf("another token's revalidation of that ETag = %d, ETag %q, %s; want 200, a new ETag and %s", status, other, body, route.holds)
			}
			if status, _, body := read("ghs_minted_by_nobody", etag); status != http.StatusUnauthorized {
				t.Errorf("a credential the stand never minted read %s: %d %s; want 401", route.path, status, body)
			}
		})
	}
}
