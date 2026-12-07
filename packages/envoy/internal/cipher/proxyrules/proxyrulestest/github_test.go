// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_test.go
//
// The GitHub stand-in (github.go) does what it says it does, driven through the broker's own
// GitHub App minter, and counts and answers GitHub's rate limits as GitHub does, read back
// through githubrate and the stand's window route. The other stand-ins' rows, and the service
// helpers both files use, are in airlocktest_test.go.
package proxyrulestest

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/githubappjwt"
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

// TestTheGitHubStandAnswersWhatATokenRequestAsked: the access_tokens answer is what the minter
// checks its request against (its heldBy), so the stand-in has to say what the body it was sent
// asked for - a selection of the repositories it named, and the permissions it named, with
// metadata at read beside them, which GitHub grants with every installation token whatever the
// body named - and "all" for a body that named no repositories at all. Against a stand-in that
// answered the token alone, the minter would refuse every profile's token, since it refuses a
// token that names no permissions.
func TestTheGitHubStandAnswersWhatATokenRequestAsked(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme-org": 7}}).Answer)
	client := clientOf(service)

	for _, tc := range []struct {
		name, body, selection string
		repositories          []string
		permissions           map[string]string
	}{
		{
			name:         "a body naming repositories and permissions",
			body:         `{"repositories":["proofs","widgets"],"permissions":{"contents":"read","metadata":"read"}}`,
			selection:    "selected",
			repositories: []string{"proofs", "widgets"},
			permissions:  map[string]string{"contents": "read", "metadata": "read"},
		},
		{
			name:        "a body naming permissions but not metadata, which the token holds at read all the same",
			body:        `{"permissions":{"contents":"read"}}`,
			selection:   "all",
			permissions: map[string]string{"contents": "read", "metadata": "read"},
		},
		{
			name:        "a body naming neither, which GitHub answers with all the installation holds",
			selection:   "all",
			permissions: standInGitHubPermissions,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.URL()+"/app/installations/7/access_tokens", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			status, body := answerOf(t, client, request)
			if status != http.StatusCreated {
				t.Fatalf("the token request answered %d: %s; want 201", status, body)
			}
			var answer struct {
				Token               string `json:"token"`
				RepositorySelection string `json:"repository_selection"`
				Repositories        []struct {
					Name string `json:"name"`
				} `json:"repositories"`
				Permissions map[string]string `json:"permissions"`
			}
			if err := json.Unmarshal([]byte(body), &answer); err != nil {
				t.Fatalf("the answer is no installation token: %v", err)
			}
			names := make([]string, 0, len(answer.Repositories))
			for _, repository := range answer.Repositories {
				names = append(names, repository.Name)
			}
			if answer.RepositorySelection != tc.selection || !slices.Equal(names, tc.repositories) {
				t.Errorf("the answer is a %q selection of %v; want %q of %v", answer.RepositorySelection, names, tc.selection, tc.repositories)
			}
			if !maps.Equal(answer.Permissions, tc.permissions) {
				t.Errorf("the answer holds %v; want %v", answer.Permissions, tc.permissions)
			}
			if answer.Token == "" {
				t.Error("the answer carries no token")
			}
		})
	}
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

// TestTheGitHubStandAnswersARepositoryOnlyToATokenThatReachesIt: a check spends a token of named
// repositories at GitHub, so the stand-in has to answer the repository that token reaches and
// refuse every other one - another repository of the same account, and a repository of another
// account - and refuse a credential it never minted at all. A token of a scope that named no
// repository reaches every repository of its own account and none of anyone else's, which is
// the other scope it mints.
func TestTheGitHubStandAnswersARepositoryOnlyToATokenThatReachesIt(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme-org": 7, "zed-org": 9}}).Answer)
	app := secrets.GitHubApp{Base: service.URL()}
	value := gitHubAppValue(t)

	named, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: acmeScope("proofs")})
	if err != nil {
		t.Fatalf("mint a token of one repository: %v", err)
	}
	// The record a check reads the scope back from: the token request named that one repository
	// and nothing else.
	asked := service.Requests()
	if last := asked[len(asked)-1]; last.Path != "/app/installations/7/access_tokens" || !strings.Contains(last.Body, `"repositories":["proofs"]`) {
		t.Fatalf("the stand-in was last asked %s %s with %s; want the token request for proofs alone", last.Method, last.Path, last.Body)
	}
	wide, err := app.Mint(t.Context(), secrets.MintRequest{Value: value, GitHub: acmeScope()})
	if err != nil {
		t.Fatalf("mint a token of every repository: %v", err)
	}
	namedToken := mintedGitHubToken(t, named.Value, "acme-org")
	wideToken := mintedGitHubToken(t, wide.Value, "acme-org")

	client := clientOf(service)
	for _, tc := range []struct {
		name, path, credential, full string
		want                         int
	}{
		{"the repository the scope names", "/repos/acme-org/proofs", "Bearer " + namedToken, "acme-org/proofs", http.StatusOK},
		{"that repository under GitHub's other scheme", "/repos/acme-org/proofs", "token " + namedToken, "acme-org/proofs", http.StatusOK},
		{"another repository of the same account", "/repos/acme-org/widgets", "Bearer " + namedToken, "", http.StatusNotFound},
		{"a repository of another account", "/repos/zed-org/proofs", "Bearer " + namedToken, "", http.StatusNotFound},
		{"a credential this stand-in never minted", "/repos/acme-org/proofs", "Bea" + "rer ghs_no_token_of_this_runs", "", http.StatusUnauthorized},
		{"any repository of the account, for a token that named none", "/repos/acme-org/widgets", "Bearer " + wideToken, "acme-org/widgets", http.StatusOK},
		{"another account's repository, for that same token", "/repos/zed-org/proofs", "Bearer " + wideToken, "", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.URL()+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", tc.credential)
			status, body := answerOf(t, client, request)
			if status != tc.want {
				t.Fatalf("the read of %s answered %d: %s; want %d", tc.path, status, body, tc.want)
			}
			if tc.full != "" && !strings.Contains(body, `"full_name":"`+tc.full+`"`) {
				t.Errorf("the repository answered %s; want the one named %s", body, tc.full)
			}
		})
	}
}

// TestTheGitHubStandRevokesATokenItMinted: a caller gives a token back as the token itself, which
// is what the broker's minter does with a token it will not release, so the stand-in has to
// answer that route as GitHub does: 204 with no body for a token it minted, which reaches
// nothing afterwards, and 401 for a credential it never minted, as its repository route answers
// one.
func TestTheGitHubStandRevokesATokenItMinted(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme-org": 7}}).Answer)
	minted, err := secrets.GitHubApp{Base: service.URL()}.Mint(t.Context(), secrets.MintRequest{
		Name: "legion-github-app", Value: gitHubAppValue(t), GitHub: acmeScope(),
	})
	if err != nil {
		t.Fatalf("mint a github-app secret against the stand-in: %v", err)
	}
	token := mintedGitHubToken(t, minted.Value, "acme-org")
	client := clientOf(service)
	// ask is one call to the stand-in with credential, which is the whole of what the two routes
	// below decide on.
	ask := func(method, path, credential string) (int, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, service.URL()+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+credential)
		return answerOf(t, client, request)
	}

	if status, body := ask(http.MethodGet, "/repos/acme-org/proofs", token); status != http.StatusOK {
		t.Fatalf("the read with the minted token answered %d: %s; want 200 before the revoke", status, body)
	}
	if status, body := ask(http.MethodDelete, "/installation/token", token); status != http.StatusNoContent || strings.TrimSpace(body) != "" {
		t.Fatalf("the revoke answered %d: %q; want 204 and no body", status, body)
	}
	if status, body := ask(http.MethodGet, "/repos/acme-org/proofs", token); status != http.StatusUnauthorized {
		t.Fatalf("the read with the revoked token answered %d: %s; want 401, as a credential this stand-in never minted reads", status, body)
	}
	if status, body := ask(http.MethodDelete, "/installation/token", "ghs_no_token_of_this_runs"); status != http.StatusUnauthorized {
		t.Fatalf("the revoke of a credential this stand-in never minted answered %d: %s; want 401", status, body)
	}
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

// TestTheGitHubStandsRoutesAnswerByWhatATokenHolds: the three routes a GitHub profile's reach is
// read at answer by the permissions the token holds, as GitHub does: a deploy-key list needs
// administration, an organization's installations need organization_administration, and a
// commit status needs statuses at write, with 422 for a commit other than GitHubCommitSHA, the one
// every repository holds. A token of another account, or of other repositories, finds nothing
// there; a credential the stand never minted, and one the minter gave back, are refused as GitHub
// refuses bad credentials. What a token holds is what the token route answered it holds.
func TestTheGitHubStandsRoutesAnswerByWhatATokenHolds(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewGitHubStand(GitHubOptions{
		Installations: map[string]int64{"acme-org": 7, "ada": 8},
		Permissions: map[string]map[string]string{
			"acme-org": {"metadata": "read", "administration": "read", "organization_administration": "read", "statuses": "write"},
		},
		DistinctTokens: true,
	}).Answer)
	client := clientOf(service)
	// call is one request of the stand-in with token as its bearer, none for "", made for t.
	call := func(t *testing.T, method, path, token, body string) (int, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, service.URL()+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		return answerOf(t, client, request)
	}
	mint := func(asked string) string {
		t.Helper()
		status, body := call(t, http.MethodPost, "/app/installations/7/access_tokens", "", asked)
		var answer struct {
			Token string `json:"token"`
		}
		if status != http.StatusCreated || json.Unmarshal([]byte(body), &answer) != nil || answer.Token == "" {
			t.Fatalf("the token request %s answered %d %s; want 201 and a token", asked, status, body)
		}
		return answer.Token
	}
	administrator := mint(`{"repositories":["proofs"],"permissions":{"administration":"read"}}`)
	reader := mint(`{"repositories":["proofs"],"permissions":{"metadata":"read"}}`)
	organization := mint(`{"permissions":{"organization_administration":"read"}}`)
	statusWriter := mint(`{"repositories":["proofs"],"permissions":{"statuses":"write"}}`)
	statusReader := mint(`{"repositories":["proofs"],"permissions":{"statuses":"read"}}`)
	givenBack := mint(`{"repositories":["proofs"],"permissions":{"administration":"read"}}`)
	if status, body := call(t, http.MethodDelete, "/installation/token", givenBack, ""); status != http.StatusNoContent {
		t.Fatalf("the revoke answered %d %s; want 204", status, body)
	}

	const state = `{"state":"success","context":"stand-in"}`
	commit := "/repos/acme-org/proofs/statuses/" + GitHubCommitSHA
	for _, tc := range []struct {
		name, token, method, path, body string
		want                            int
	}{
		{"a deploy-key list, to a token holding administration", administrator, http.MethodGet, "/repos/acme-org/proofs/keys", "", http.StatusOK},
		{"a deploy-key list, to a token without it", reader, http.MethodGet, "/repos/acme-org/proofs/keys", "", http.StatusForbidden},
		{"a deploy-key list of a repository outside the token", administrator, http.MethodGet, "/repos/acme-org/widgets/keys", "", http.StatusNotFound},
		{"a deploy-key list of another account's repository", administrator, http.MethodGet, "/repos/ada/proofs/keys", "", http.StatusNotFound},
		{"an organization's installations, to a token holding organization_administration", organization, http.MethodGet, "/orgs/acme-org/installations", "", http.StatusOK},
		{"an organization's installations, to a token without it", administrator, http.MethodGet, "/orgs/acme-org/installations", "", http.StatusForbidden},
		{"another organization's installations", organization, http.MethodGet, "/orgs/ada/installations", "", http.StatusNotFound},
		{"a commit status, to a token holding statuses at write", statusWriter, http.MethodPost, commit, state, http.StatusCreated},
		{"a commit status for a commit the repository does not hold", statusWriter, http.MethodPost, "/repos/acme-org/proofs/statuses/" + strings.Repeat("0", 40), state, http.StatusUnprocessableEntity},
		{"a commit status, to a token holding statuses at read", statusReader, http.MethodPost, commit, state, http.StatusForbidden},
		{"a credential the stand never minted", "ghs_minted_by_nobody", http.MethodGet, "/repos/acme-org/proofs/keys", "", http.StatusUnauthorized},
		{"a token the minter gave back", givenBack, http.MethodGet, "/repos/acme-org/proofs/keys", "", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, body := call(t, tc.method, tc.path, tc.token, tc.body); status != tc.want {
				t.Errorf("%s %s answered %d %s; want %d", tc.method, tc.path, status, body, tc.want)
			}
		})
	}
}

// appJWT is an App's JSON Web Token as GitHub reads one, signed with key: RS256, issued at iat by
// the App 123456, ending at exp. githubappjwt.Sign writes one signed for ten minutes, the most
// GitHub takes; this writes any span, so a row can sign one for longer.
func appJWT(t *testing.T, key *rsa.PrivateKey, iat, exp time.Time) string {
	t.Helper()
	claims, err := json.Marshal(map[string]any{"iat": iat.Unix(), "exp": exp.Unix(), "iss": "123456"})
	if err != nil {
		t.Fatal(err)
	}
	signing := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// TestTheGitHubStandAnswersTheAppOnlyToItsKey: GET and HEAD /app are what a caller acting as the
// App itself calls, with the App's JSON Web Token as its bearer, so the stand answers 200 to a
// token the App's key (GitHubOptions.AppKey) verifies and that is signed for at most ten minutes,
// as GitHub takes one, and 401 to every other credential: a token of another key, one signed for
// eleven minutes, an installation token the stand minted, none at all, and any token at a stand
// given no key. It records every call either way, so a check reads what reached it.
func TestTheGitHubStandAnswersTheAppOnlyToItsKey(t *testing.T) {
	appKey, _ := githubtest.Key(t)
	// githubtest.Key answers one key for each test binary, so the other key is made here.
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyed := newService(t, ServiceOptions{Plain: true})
	keyed.AnswerWith(NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme-org": 7}, AppKey: &appKey.PublicKey}).Answer)
	keyless := newService(t, ServiceOptions{Plain: true})
	keyless.AnswerWith(NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme-org": 7}}).Answer)

	now := time.Now()
	signed, err := githubappjwt.Sign("123456", appKey, now)
	if err != nil {
		t.Fatal(err)
	}
	otherSigned, err := githubappjwt.Sign("123456", otherKey, now)
	if err != nil {
		t.Fatal(err)
	}
	status, body := answerOf(t, clientOf(keyed), func() *http.Request {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, keyed.URL()+"/app/installations/7/access_tokens", strings.NewReader(`{"permissions":{"metadata":"read"}}`))
		if err != nil {
			t.Fatal(err)
		}
		return request
	}())
	var minted struct {
		Token string `json:"token"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(body), &minted) != nil || minted.Token == "" {
		t.Fatalf("the token request answered %d %s; want 201 and a token", status, body)
	}

	for _, row := range []struct {
		name       string
		service    *Service
		method     string
		credential string
		want       int
	}{
		{"GET with a token of the App's key", keyed, http.MethodGet, "Bearer " + signed, http.StatusOK},
		{"HEAD with that token", keyed, http.MethodHead, "Bearer " + signed, http.StatusOK},
		{"a token of another key", keyed, http.MethodGet, "Bearer " + otherSigned, http.StatusUnauthorized},
		{"a token of the App's key signed for eleven minutes", keyed, http.MethodGet, "Bearer " + appJWT(t, appKey, now.Add(-time.Minute), now.Add(10*time.Minute)), http.StatusUnauthorized},
		{"an installation token the stand minted", keyed, http.MethodGet, "Bearer " + minted.Token, http.StatusUnauthorized},
		{"no credential", keyed, http.MethodGet, "", http.StatusUnauthorized},
		{"a token of the App's key at a stand given no key", keyless, http.MethodGet, "Bearer " + signed, http.StatusUnauthorized},
	} {
		t.Run(row.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), row.method, row.service.URL()+"/app", nil)
			if err != nil {
				t.Fatal(err)
			}
			if row.credential != "" {
				request.Header.Set("Authorization", row.credential)
			}
			before := len(row.service.Requests())
			if status, body := answerOf(t, clientOf(row.service), request); status != row.want {
				t.Errorf("%s /app answered %d %s; want %d", row.method, status, body, row.want)
			}
			seen := row.service.Requests()[before:]
			if len(seen) != 1 || seen[0].Method != row.method || seen[0].Path != "/app" {
				t.Errorf("the stand recorded %+v; want the one %s /app", seen, row.method)
			}
		})
	}
}

// TestTheGitHubStandListsATokensRepositories: GET /installation/repositories answers what a token
// reaches in the shape GitHub answers it, a total_count and each repository's full_name, name and
// owner's login: a token minted for named repositories lists those alone, and a token of every
// repository lists the repositories GitHubOptions.Repositories gives its account, sorted by name.
// A credential the stand never minted is refused 401.
func TestTheGitHubStandListsATokensRepositories(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewGitHubStand(GitHubOptions{
		Installations: map[string]int64{"acme-org": 7},
		Repositories:  map[string][]string{"acme-org": {"widgets", "gadgets"}},
	}).Answer)
	client := clientOf(service)
	call := func(t *testing.T, method, path, token, body string) (int, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, service.URL()+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		return answerOf(t, client, request)
	}
	mint := func(asked string) string {
		t.Helper()
		status, body := call(t, http.MethodPost, "/app/installations/7/access_tokens", "", asked)
		var answer struct {
			Token string `json:"token"`
		}
		if status != http.StatusCreated || json.Unmarshal([]byte(body), &answer) != nil || answer.Token == "" {
			t.Fatalf("the token request %s answered %d %s; want 201 and a token", asked, status, body)
		}
		return answer.Token
	}
	named := mint(`{"repositories":["widgets"],"permissions":{"metadata":"read"}}`)
	wide := mint(`{"permissions":{"metadata":"read"}}`)

	for _, row := range []struct {
		name, token string
		want        []string
	}{
		{"a token of one named repository", named, []string{"widgets"}},
		{"a token of every repository", wide, []string{"gadgets", "widgets"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, body := call(t, http.MethodGet, "/installation/repositories?per_page=100", row.token, "")
			var listed struct {
				TotalCount   int `json:"total_count"`
				Repositories []struct {
					FullName string `json:"full_name"`
					Name     string `json:"name"`
					Owner    struct {
						Login string `json:"login"`
					} `json:"owner"`
				} `json:"repositories"`
			}
			if status != http.StatusOK || json.Unmarshal([]byte(body), &listed) != nil {
				t.Fatalf("GET /installation/repositories answered %d %s; want 200 and a listing", status, body)
			}
			var names []string
			for _, repository := range listed.Repositories {
				if repository.FullName != "acme-org/"+repository.Name || repository.Owner.Login != "acme-org" {
					t.Errorf("the listing names %+v; want a repository of acme-org, its full_name acme-org/<name>", repository)
				}
				names = append(names, repository.Name)
			}
			if listed.TotalCount != len(row.want) || !slices.Equal(names, row.want) {
				t.Errorf("the listing is %d repositories, %v; want %d, %v", listed.TotalCount, names, len(row.want), row.want)
			}
		})
	}
	if status, body := call(t, http.MethodGet, "/installation/repositories", "ghs_minted_by_nobody", ""); status != http.StatusUnauthorized {
		t.Errorf("a credential the stand never minted read the listing: %d %s; want 401", status, body)
	}
}

// countingStart is the moment the rate-limit rows' fake clock starts at, and firstReset the reset
// of the first window a count at that moment begins.
var (
	countingStart = time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)
	firstReset    = countingStart.Add(time.Hour)
)

// countingRig is one GitHub stand on a fake clock that it shares with the row, served as
// cmd/dev-proxy-stands serves it: plain through AnswerCipherd, where the broker's minter reaches
// it, and over TLS through Answer, where a command behind the airlock reaches it; and its window
// route.
type countingRig struct {
	clock   *clocktest.Fake
	stand   *GitHubStand
	plain   *Service
	tls     *Service
	windows string
}

// newCountingRig starts one, with acme-org's installation 7 where o names no installation.
func newCountingRig(t *testing.T, o GitHubOptions) *countingRig {
	t.Helper()
	rig := &countingRig{clock: clocktest.New(countingStart)}
	o.Clock = rig.clock.Now
	if o.Installations == nil {
		o.Installations = map[string]int64{"acme-org": 7}
	}
	rig.stand = NewGitHubStand(o)
	rig.plain = newService(t, ServiceOptions{Plain: true})
	rig.plain.AnswerWith(rig.stand.AnswerCipherd)
	rig.tls = newService(t, ServiceOptions{})
	rig.tls.AnswerWith(rig.stand.Answer)
	windows := httptest.NewServer(rig.stand.WindowsHandler())
	t.Cleanup(windows.Close)
	rig.windows = windows.URL + GitHubWindowsPath
	return rig
}

// standAnswer is one answer of the stand: its status, its headers and its body.
type standAnswer struct {
	status int
	header http.Header
	body   string
}

// call makes one call of service with token as its bearer, none for "", and header beside it.
func (r *countingRig) call(t *testing.T, service *Service, method, path, token, body string, header http.Header) standAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, service.URL()+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(request.Header, header)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	answer, err := clientOf(service).Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer answer.Body.Close()
	read, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	return standAnswer{status: answer.StatusCode, header: answer.Header, body: string(read)}
}

// mint asks the plain stand for a token of installation with the body asked, as the minter does
// with the App's JWT, and answers the token.
func (r *countingRig) mint(t *testing.T, installation int64, asked string) string {
	t.Helper()
	answered := r.call(t, r.plain, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", installation), "", asked, nil)
	var minted struct {
		Token string `json:"token"`
	}
	if answered.status != http.StatusCreated || json.Unmarshal([]byte(answered.body), &minted) != nil || minted.Token == "" {
		t.Fatalf("the token request of installation %d answered %d %s; want 201 and a token", installation, answered.status, answered.body)
	}
	return minted.Token
}

// limitsOf reads the five limit headers of an answer as githubrate's names name them.
func limitsOf(header http.Header) string {
	return fmt.Sprintf("resource=%s limit=%s remaining=%s used=%s reset=%s",
		header.Get(githubrate.HeaderResource), header.Get(githubrate.HeaderLimit), header.Get(githubrate.HeaderRemaining),
		header.Get(githubrate.HeaderUsed), header.Get(githubrate.HeaderReset))
}

// wantLimits is limitsOf's reading of a counter of limit that has used used and resets at reset.
func wantLimits(resource string, limit, used int, reset time.Time) string {
	return fmt.Sprintf("resource=%s limit=%d remaining=%d used=%d reset=%d", resource, limit, limit-used, used, reset.Unix())
}

// TestTheGitHubStandCountsAndAnswersRateLimitsAsGitHubDoes: each answer to a call an installation
// token makes carries GitHub's five limit headers, by githubrate's names, with the used count
// rising by one for each answered call as GitHub's does, but for a 304 and GET /rate_limit, which
// GitHub charges nothing for; a write is a REST POST, PATCH, PUT or DELETE, or a GraphQL body whose
// operation is a mutation, by the meter's rule; GET /rate_limit answers both counters in the
// shape GitHub answered it (testdata/rate-limit.txt); the window starts anew at a reset of the
// stand's clock, which the row shares; an access_tokens request counts as a mint of its
// installation and no call; two Apps' JWTs each list and mint their own installations; and the
// secondary limit is answered as githubrate reads one.
func TestTheGitHubStandCountsAndAnswersRateLimitsAsGitHubDoes(t *testing.T) {
	coreLimit := capturedRateLimits.Resources[githubrate.Core].Limit
	graphqlLimit := capturedRateLimits.Resources[githubrate.GraphQL].Limit
	const proofs = "/repos/acme-org/proofs"

	t.Run("a GET carries the five headers, used 1 and then 2", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		for used := 1; used <= 2; used++ {
			answered := rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
			if answered.status != http.StatusOK {
				t.Fatalf("GET %s answered %d %s; want 200", proofs, answered.status, answered.body)
			}
			if got, want := limitsOf(answered.header), wantLimits(githubrate.Core, coreLimit, used, firstReset); got != want {
				t.Errorf("GET %s number %d carries %s; want %s", proofs, used, got, want)
			}
			if bucket, err := githubrate.CoreBucket(answered.header); err != nil || bucket.Used != used {
				t.Errorf("githubrate reads the answer's core counter as %+v, %v; want used %d", bucket, err, used)
			}
		}
		stranger := rig.call(t, rig.tls, http.MethodGet, proofs, "ghs_minted_by_nobody", "", nil)
		if stranger.status != http.StatusUnauthorized || stranger.header.Get(githubrate.HeaderUsed) != "" {
			t.Errorf("a credential the stand never minted was answered %d with %s; want 401 and no limit header, since it is no installation's", stranger.status, limitsOf(stranger.header))
		}
		if calls := rig.stand.Recorded()["7"].Calls; len(calls) != 2 {
			t.Errorf("the stand counted %d calls of installation 7; want the 2 GETs", len(calls))
		}
	})

	t.Run("a GET naming the answer's ETag is answered 304 and raises nothing", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{ETags: true})
		token := rig.mint(t, 7, "")
		first := rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		etag := first.header.Get("ETag")
		if first.status != http.StatusOK || etag == "" {
			t.Fatalf("GET %s answered %d with ETag %q; want 200 and an ETag", proofs, first.status, etag)
		}
		revalidated := rig.call(t, rig.tls, http.MethodGet, proofs, token, "", http.Header{"If-None-Match": {etag}})
		if revalidated.status != http.StatusNotModified || revalidated.body != "" || revalidated.header.Get("ETag") != etag {
			t.Errorf("the GET naming %s was answered %d %q with ETag %q; want 304, no body and the same ETag", etag, revalidated.status, revalidated.body, revalidated.header.Get("ETag"))
		}
		if got, want := limitsOf(revalidated.header), wantLimits(githubrate.Core, coreLimit, 1, firstReset); got != want {
			t.Errorf("the 304 carries %s; want %s, the count before it", got, want)
		}
		if got, want := limitsOf(rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil).header), wantLimits(githubrate.Core, coreLimit, 2, firstReset); got != want {
			t.Errorf("the GET after the 304 carries %s; want %s", got, want)
		}
		if calls := rig.stand.Recorded()["7"].Calls; len(calls) != 2 {
			t.Errorf("the stand counted %d calls; want the 2 answered 200", len(calls))
		}

		// Without the option the stand sends no validator and answers whole whatever a GET names,
		// so a client that stores answers by one stores none.
		bare := newCountingRig(t, GitHubOptions{})
		answered := bare.call(t, bare.tls, http.MethodGet, proofs, bare.mint(t, 7, ""), "", http.Header{"If-None-Match": {etag}})
		if answered.status != http.StatusOK || answered.header.Get("ETag") != "" {
			t.Errorf("a stand without ETags answered %d with ETag %q; want 200 and none", answered.status, answered.header.Get("ETag"))
		}
	})

	t.Run("a POST and a DELETE count as writes, and a GET does not", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{Permissions: map[string]map[string]string{"acme-org": {"metadata": "read", "statuses": "write"}}})
		token := rig.mint(t, 7, `{"permissions":{"statuses":"write"}}`)
		status := "/repos/acme-org/proofs/statuses/" + GitHubCommitSHA
		for _, c := range []struct {
			method, path, body string
			want               int
		}{
			{http.MethodGet, proofs, "", http.StatusOK},
			{http.MethodPost, status, `{"state":"success","context":"stand-in"}`, http.StatusCreated},
			{http.MethodDelete, "/installation/token", "", http.StatusNoContent},
		} {
			if answered := rig.call(t, rig.plain, c.method, c.path, token, c.body, nil); answered.status != c.want {
				t.Fatalf("%s %s answered %d %s; want %d", c.method, c.path, answered.status, answered.body, c.want)
			}
		}
		var got []string
		for _, call := range rig.stand.Recorded()["7"].Calls {
			got = append(got, fmt.Sprintf("%s %s %s write=%t cipherd=%t reset=%s", call.Method, call.Path, call.Resource, call.Write, call.Cipherd, call.Reset.Format(time.RFC3339)))
		}
		reset := firstReset.Format(time.RFC3339)
		want := []string{
			"GET " + proofs + " core write=false cipherd=true reset=" + reset,
			"POST " + status + " core write=true cipherd=true reset=" + reset,
			"DELETE /installation/token core write=true cipherd=true reset=" + reset,
		}
		if !slices.Equal(got, want) {
			t.Errorf("the stand recorded %q; want %q", got, want)
		}
	})

	t.Run("a GraphQL mutation counts as a GraphQL write, and a query does not", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		for i, c := range []struct {
			name, body string
			write      bool
		}{
			{"a mutation", `{"query":"mutation { __typename }"}`, true},
			{"a query", `{"query":"query { viewer { login } }"}`, false},
			{"a query in its shorthand", `{"query":"{ viewer { login } }"}`, false},
			{"a query whose string and comment say mutation", `{"query":"query Q($m: String = \"mutation\") { # mutation\n viewer { login } }"}`, false},
			{"a query beside a fragment", `{"query":"fragment F on User { login } query { viewer { ...F } }"}`, false},
			{"the mutation operationName names beside a query", `{"query":"query Q { viewer { login } } mutation M { __typename }","operationName":"M"}`, true},
			{"the query operationName names beside a mutation", `{"query":"query Q { viewer { login } } mutation M { __typename }","operationName":"Q"}`, false},
			{"two operations and no operationName", `{"query":"query Q { viewer { login } } mutation M { __typename }"}`, true},
			{"an operationName no operation has", `{"query":"query Q { viewer { login } }","operationName":"M"}`, true},
			{"a body that is no JSON", `mutation { __typename }`, true},
			{"a query whose body runs past 64 KiB", `{"query":"query { viewer { login } }","padding":"` + strings.Repeat("x", githubrate.GraphQLPeek) + `"}`, true},
		} {
			answered := rig.call(t, rig.tls, http.MethodPost, "/graphql", token, c.body, nil)
			if answered.status != http.StatusOK || strings.TrimSpace(answered.body) != `{"data":{}}` {
				t.Fatalf("%s: POST /graphql answered %d %s; want 200 and {\"data\":{}}", c.name, answered.status, answered.body)
			}
			if got, want := limitsOf(answered.header), wantLimits(githubrate.GraphQL, graphqlLimit, i+1, firstReset); got != want {
				t.Errorf("%s: the answer carries %s; want %s", c.name, got, want)
			}
			calls := rig.stand.Recorded()["7"].Calls
			if last := calls[len(calls)-1]; last.Resource != githubrate.GraphQL || last.Write != c.write {
				t.Errorf("%s: the stand counted it on %s, write %t; want graphql, write %t", c.name, last.Resource, last.Write, c.write)
			}
		}
		if got, want := limitsOf(rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil).header), wantLimits(githubrate.Core, coreLimit, 1, firstReset); got != want {
			t.Errorf("a REST GET after the GraphQL calls carries %s; want %s, the core counter's first", got, want)
		}
	})

	t.Run("GET /rate_limit answers both counters in GitHub's shape and raises neither", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{ETags: true})
		token := rig.mint(t, 7, "")
		rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		rig.call(t, rig.tls, http.MethodPost, "/graphql", token, `{"query":"query { viewer { login } }"}`, nil)
		type counter struct {
			Limit     int   `json:"limit"`
			Used      int   `json:"used"`
			Remaining int   `json:"remaining"`
			Reset     int64 `json:"reset"`
		}
		for read := 1; read <= 2; read++ {
			answered := rig.call(t, rig.tls, http.MethodGet, "/rate_limit", token, "", nil)
			if answered.status != http.StatusOK || answered.header.Get("ETag") != "" {
				t.Fatalf("GET /rate_limit number %d answered %d with ETag %q: %s; want 200 and no ETag", read, answered.status, answered.header.Get("ETag"), answered.body)
			}
			if got, want := limitsOf(answered.header), wantLimits(githubrate.Core, coreLimit, 1, firstReset); got != want {
				t.Errorf("GET /rate_limit number %d carries %s; want %s", read, got, want)
			}
			var limits struct {
				Resources map[string]counter `json:"resources"`
				Rate      counter            `json:"rate"`
			}
			if err := json.Unmarshal([]byte(answered.body), &limits); err != nil {
				t.Fatalf("GET /rate_limit answered no JSON: %v %s", err, answered.body)
			}
			if got, want := slices.Sorted(maps.Keys(limits.Resources)), slices.Sorted(maps.Keys(capturedRateLimits.Resources)); !slices.Equal(got, want) || len(got) != 15 {
				t.Errorf("GET /rate_limit names the resources %v; want the 15 GitHub answered, %v", got, want)
			}
			for name, held := range limits.Resources {
				used := 0
				if name == githubrate.Core || name == githubrate.GraphQL {
					used = 1
				}
				if want := (counter{capturedRateLimits.Resources[name].Limit, used, capturedRateLimits.Resources[name].Limit - used, firstReset.Unix()}); held != want {
					t.Errorf("GET /rate_limit holds %s as %+v; want %+v", name, held, want)
				}
			}
			if limits.Rate != limits.Resources[githubrate.Core] {
				t.Errorf("GET /rate_limit's rate is %+v; want the core counter, %+v", limits.Rate, limits.Resources[githubrate.Core])
			}
			if bucket, err := githubrate.GraphQLBucket([]byte(answered.body)); err != nil || bucket.Used != 1 || bucket.Limit != graphqlLimit || !bucket.Reset.Equal(firstReset) {
				t.Errorf("githubrate reads the GraphQL counter as %+v, %v; want used 1, limit %d, reset %s", bucket, err, graphqlLimit, firstReset)
			}
		}
		if calls := rig.stand.Recorded()["7"].Calls; len(calls) != 2 {
			t.Errorf("the stand counted %d calls; want the 2 before the reads", len(calls))
		}
		if stranger := rig.call(t, rig.tls, http.MethodGet, "/rate_limit", "ghs_minted_by_nobody", "", nil); stranger.status != http.StatusUnauthorized {
			t.Errorf("GET /rate_limit with a credential the stand never minted answered %d; want 401", stranger.status)
		}
	})

	t.Run("at the reset of the stand's clock, used is 0 and the next reset an hour later", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		rig.clock.Advance(30 * time.Minute)
		if got, want := limitsOf(rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil).header), wantLimits(githubrate.Core, coreLimit, 2, firstReset); got != want {
			t.Errorf("a GET half an hour on carries %s; want %s, the same window", got, want)
		}
		rig.clock.Set(firstReset)
		next := firstReset.Add(time.Hour)
		if got, want := limitsOf(rig.call(t, rig.tls, http.MethodGet, "/rate_limit", token, "", nil).header), wantLimits(githubrate.Core, coreLimit, 0, next); got != want {
			t.Errorf("GET /rate_limit at the reset carries %s; want %s", got, want)
		}
		if got, want := limitsOf(rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil).header), wantLimits(githubrate.Core, coreLimit, 1, next); got != want {
			t.Errorf("the GET after the reset carries %s; want %s", got, want)
		}
		want := []GitHubWindow{
			{Installation: "7", Reset: firstReset, Calls: 2, Mints: 1},
			{Installation: "7", Reset: next, Calls: 1, Open: true},
		}
		if got := rig.stand.Windows(); !slices.EqualFunc(got, want, sameWindow) {
			t.Errorf("the stand's windows are %+v; want %+v", got, want)
		}
	})

	t.Run("an access_tokens request is recorded for its installation and is no call", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{Installations: map[string]int64{"acme-org": 7, "zed-org": 9}})
		rig.mint(t, 9, "")
		rig.stand.Answers(GitHubAnswer{Mode: GitHubTokensFailOnce})
		if answered := rig.call(t, rig.plain, http.MethodPost, "/app/installations/9/access_tokens", "", "", nil); answered.status != http.StatusServiceUnavailable || answered.header.Get(githubrate.HeaderUsed) != "" {
			t.Errorf("the token request during the outage answered %d with %s; want 503 and no limit header", answered.status, limitsOf(answered.header))
		}
		if answered := rig.call(t, rig.plain, http.MethodPost, "/app/installations/8/access_tokens", "", "", nil); answered.status != http.StatusNotFound {
			t.Errorf("a token request of an installation the App does not have answered %d; want 404", answered.status)
		}
		recorded := rig.stand.Recorded()
		if got := recorded["9"]; got.Mints != 2 || len(got.Calls) != 0 || len(recorded) != 1 {
			t.Errorf("the stand recorded %+v; want installation 9 alone, with 2 mints, the 503 among them, and no call", recorded)
		}
	})

	t.Run("two Apps' JWTs each list and mint their own installations", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{
			Installations:    map[string]int64{"acme-org": 7},
			AppInstallations: map[string]map[string]int64{"654321": {"zed-org": 9}},
		})
		key, _ := githubtest.Key(t)
		jwtOf := func(app string) string {
			t.Helper()
			signed, err := githubappjwt.Sign(app, key, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			return signed
		}
		for _, c := range []struct {
			name, credential string
			want             map[string]int64
		}{
			{"the App the stand was given as Installations", jwtOf("123456"), map[string]int64{"acme-org": 7}},
			{"the second App", jwtOf("654321"), map[string]int64{"zed-org": 9}},
			{"a call with no JWT", "", map[string]int64{"acme-org": 7}},
		} {
			answered := rig.call(t, rig.plain, http.MethodGet, "/app/installations", c.credential, "", nil)
			var listing []struct {
				ID      int64 `json:"id"`
				Account struct {
					Login string `json:"login"`
				} `json:"account"`
			}
			if answered.status != http.StatusOK || json.Unmarshal([]byte(answered.body), &listing) != nil {
				t.Fatalf("%s: GET /app/installations answered %d %s; want 200 and a listing", c.name, answered.status, answered.body)
			}
			got := map[string]int64{}
			for _, installation := range listing {
				got[installation.Account.Login] = installation.ID
			}
			if !maps.Equal(got, c.want) {
				t.Errorf("%s: GET /app/installations lists %v; want %v", c.name, got, c.want)
			}
		}
		for _, c := range []struct {
			name, app    string
			installation int64
			want         int
		}{
			{"the second App's own installation", "654321", 9, http.StatusCreated},
			{"the second App's installation, to the first App", "123456", 9, http.StatusNotFound},
			{"the first App's installation, to the second App", "654321", 7, http.StatusNotFound},
		} {
			if answered := rig.call(t, rig.plain, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", c.installation), jwtOf(c.app), "", nil); answered.status != c.want {
				t.Errorf("%s: the token request answered %d %s; want %d", c.name, answered.status, answered.body, c.want)
			}
		}
		recorded := rig.stand.Recorded()
		if recorded["9"].Mints != 1 || recorded["7"].Mints != 0 {
			t.Errorf("the stand recorded %+v; want one mint of installation 9, the one it answered", recorded)
		}
	})

	t.Run("under the secondary limit a call is answered 429 and githubrate notes the hold", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		rig.stand.Answers(GitHubAnswer{Mode: GitHubSecondaryLimit})
		counter := githubrate.NewCounterWithClock(rig.clock.Now)
		counter.Register(token, "7")
		base := &http.Transport{}
		t.Cleanup(base.CloseIdleConnections)
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rig.plain.URL()+proofs, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		answer, err := (&http.Client{Transport: counter.Transport(base), Timeout: 10 * time.Second}).Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(answer.Body)
		answer.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if answer.StatusCode != http.StatusTooManyRequests || answer.Header.Get("Retry-After") != "60" || strings.ContainsFunc(string(body), unicode.IsLetter) {
			t.Errorf("the held GET answered %d, Retry-After %q, %q; want 429, 60 and a body of no words", answer.StatusCode, answer.Header.Get("Retry-After"), body)
		}
		if got, want := limitsOf(answer.Header), wantLimits(githubrate.Core, coreLimit, 1, firstReset); got != want {
			t.Errorf("the held GET carries %s; want %s, requests remaining", got, want)
		}
		if until := counter.SecondaryUntil("7"); !until.Equal(countingStart.Add(time.Minute)) {
			t.Errorf("githubrate notes the secondary limit until %s; want %s, the minute Retry-After asked for", until, countingStart.Add(time.Minute))
		}
		rig.mint(t, 7, `{"repositories":["proofs"]}`)
		if calls := rig.stand.Recorded()["7"].Calls; len(calls) != 1 {
			t.Errorf("the stand counted %d calls; want the held GET alone", len(calls))
		}
	})
}

// sameWindow reports whether two windows hold the same fields, their resets as instants.
func sameWindow(a, b GitHubWindow) bool {
	resetA, resetB := a.Reset, b.Reset
	a.Reset, b.Reset = time.Time{}, time.Time{}
	return a == b && resetA.Equal(resetB)
}

// routeWindow is one window as the window route's JSON names it.
type routeWindow struct {
	Installation  string `json:"installation"`
	Reset         string `json:"reset"`
	Calls         int    `json:"calls"`
	Writes        int    `json:"writes"`
	CipherdCalls  int    `json:"cipherd_calls"`
	CipherdWrites int    `json:"cipherd_writes"`
	Mints         int    `json:"mints"`
	Open          bool   `json:"open"`
}

func (w routeWindow) String() string {
	return fmt.Sprintf("%s reset=%s calls=%d writes=%d cipherd_calls=%d cipherd_writes=%d mints=%d open=%t",
		w.Installation, w.Reset, w.Calls, w.Writes, w.CipherdCalls, w.CipherdWrites, w.Mints, w.Open)
}

// windowsOf reads a window route's answer: a JSON array of windows, each holding exactly the
// seven keys of a window, and open, true, beside them where it is open; its reset an RFC 3339
// time in UTC.
func windowsOf(t *testing.T, status int, body string) []string {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("the window route answered %d %s; want 200", status, body)
	}
	var objects []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &objects); err != nil {
		t.Fatalf("the window route answered no JSON array of objects: %v %s", err, body)
	}
	seven := []string{"calls", "cipherd_calls", "cipherd_writes", "installation", "mints", "reset", "writes"}
	windows := make([]string, 0, len(objects))
	for _, object := range objects {
		raw, _ := json.Marshal(object)
		var window routeWindow
		if err := json.Unmarshal(raw, &window); err != nil {
			t.Fatalf("the window %s is not of the route's shape: %v", raw, err)
		}
		want := seven
		if window.Open {
			want = slices.Sorted(slices.Values(append(slices.Clone(seven), "open")))
		}
		if keys := slices.Sorted(maps.Keys(object)); !slices.Equal(keys, want) {
			t.Errorf("the window %s holds the keys %v; want exactly %v", raw, keys, want)
		}
		if reset, err := time.Parse(time.RFC3339, window.Reset); err != nil || reset.Location() != time.UTC {
			t.Errorf("the window %s names the reset %q; want an RFC 3339 time in UTC", raw, window.Reset)
		}
		windows = append(windows, window.String())
	}
	return windows
}

// listWindows is GET of the window route; closeWindows POSTs body to it.
func (r *countingRig) listWindows(t *testing.T) []string {
	t.Helper()
	status, body := r.windowRoute(t, http.MethodGet, "")
	return windowsOf(t, status, body)
}

func (r *countingRig) closeWindows(t *testing.T, body string) []string {
	t.Helper()
	status, answered := r.windowRoute(t, http.MethodPost, body)
	return windowsOf(t, status, answered)
}

func (r *countingRig) windowRoute(t *testing.T, method, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, r.windows, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	answer, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, r.windows, err)
	}
	defer answer.Body.Close()
	read, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer.StatusCode, string(read)
}

// window is routeWindow's String of one window.
func window(installation string, reset time.Time, calls, writes, cipherdCalls, cipherdWrites, mints int, open bool) string {
	return routeWindow{
		Installation: installation, Reset: reset.UTC().Format(time.RFC3339), Calls: calls, Writes: writes,
		CipherdCalls: cipherdCalls, CipherdWrites: cipherdWrites, Mints: mints, Open: open,
	}.String()
}

// TestTheGitHubStandClosesAWindowOnRequest: the stand's window route, which cmd/dev-proxy-stands
// serves on its recording server, read as its JSON. POST /windows/github ends the named
// installations' windows and answers each with its seven fields, and GET /windows/github answers
// every window so far in the same form, the open ones with open true; a 304 and GET /rate_limit
// count no call; a window closed early answers the reset the stand sent for it, and the next
// window's reset is an hour after the close; a DELETE /installation/token sent to the stand
// through AnswerCipherd, as the minter's give-back reaches the plain stand, counts in calls,
// writes, cipherd_calls and cipherd_writes, and the same DELETE through Answer, as the proxy
// reaches github-tls, in calls and writes alone; and a call signed with the App's JWT counts in no
// calls, its access_tokens request in mints.
func TestTheGitHubStandClosesAWindowOnRequest(t *testing.T) {
	const proofs = "/repos/acme-org/proofs"

	t.Run("POST /windows/github ends the named installations' windows and answers each with its seven fields", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{Installations: map[string]int64{"acme-org": 7, "zed-org": 9}})
		acme, zed := rig.mint(t, 7, ""), rig.mint(t, 9, "")
		rig.call(t, rig.tls, http.MethodGet, proofs, acme, "", nil)
		rig.call(t, rig.tls, http.MethodGet, proofs, acme, "", nil)
		rig.call(t, rig.tls, http.MethodGet, "/repos/zed-org/proofs", zed, "", nil)
		rig.clock.Advance(10 * time.Minute)
		closedAt := rig.clock.Now()

		if got, want := rig.closeWindows(t, `{"installations": ["7"]}`), []string{window("7", firstReset, 2, 0, 0, 0, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("POST /windows/github answered %q; want %q", got, want)
		}
		want := []string{
			window("7", firstReset, 2, 0, 0, 0, 1, false),
			window("7", closedAt.Add(time.Hour), 0, 0, 0, 0, 0, true),
			window("9", firstReset, 1, 0, 0, 0, 1, true),
		}
		if got := rig.listWindows(t); !slices.Equal(got, want) {
			t.Errorf("GET /windows/github answered %q; want %q", got, want)
		}
	})

	t.Run("a close the route cannot read closes nothing", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		rig.call(t, rig.tls, http.MethodGet, proofs, rig.mint(t, 7, ""), "", nil)
		for _, body := range []string{`{"installation": ["7"]}`, `{"installations": ["8"]}`, `{"installations": [7]}`, ``} {
			if status, answered := rig.windowRoute(t, http.MethodPost, body); status != http.StatusBadRequest {
				t.Errorf("POST /windows/github of %q answered %d %s; want 400", body, status, answered)
			}
		}
		if got, want := rig.listWindows(t), []string{window("7", firstReset, 1, 0, 0, 0, 1, true)}; !slices.Equal(got, want) {
			t.Errorf("GET /windows/github answered %q after the refused closes; want %q, still open", got, want)
		}
	})

	t.Run("GET /windows/github answers a window its reset ended as ended", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		rig.clock.Set(firstReset)
		if got, want := rig.listWindows(t), []string{window("7", firstReset, 1, 0, 0, 0, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("GET /windows/github at the reset answered %q; want %q", got, want)
		}
		rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		want := []string{window("7", firstReset, 1, 0, 0, 0, 1, false), window("7", firstReset.Add(time.Hour), 1, 0, 0, 0, 0, true)}
		if got := rig.listWindows(t); !slices.Equal(got, want) {
			t.Errorf("GET /windows/github after the next call answered %q; want %q", got, want)
		}
	})

	t.Run("a 304 and GET /rate_limit count no call", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{ETags: true})
		token := rig.mint(t, 7, "")
		first := rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		if revalidated := rig.call(t, rig.tls, http.MethodGet, proofs, token, "", http.Header{"If-None-Match": {first.header.Get("ETag")}}); revalidated.status != http.StatusNotModified {
			t.Fatalf("the GET naming the ETag answered %d; want 304", revalidated.status)
		}
		if read := rig.call(t, rig.tls, http.MethodGet, "/rate_limit", token, "", nil); read.status != http.StatusOK {
			t.Fatalf("GET /rate_limit answered %d; want 200", read.status)
		}
		if got, want := rig.closeWindows(t, `{"installations": []}`), []string{window("7", firstReset, 1, 0, 0, 0, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("POST /windows/github of every window answered %q; want %q, the one 200", got, want)
		}
	})

	t.Run("a window closed early answers the reset the stand sent for it, and the next resets an hour after the close", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		sent, err := strconv.ParseInt(rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil).header.Get(githubrate.HeaderReset), 10, 64)
		if err != nil {
			t.Fatalf("the answer carries no reset: %v", err)
		}
		rig.clock.Advance(20 * time.Minute)
		closedAt := rig.clock.Now()
		if got, want := rig.closeWindows(t, `{"installations": ["7"]}`), []string{window("7", time.Unix(sent, 0), 1, 0, 0, 0, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("POST /windows/github answered %q; want %q, the reset the stand sent", got, want)
		}
		next := rig.call(t, rig.tls, http.MethodGet, proofs, token, "", nil)
		if got, want := limitsOf(next.header), wantLimits(githubrate.Core, capturedRateLimits.Resources[githubrate.Core].Limit, 1, closedAt.Add(time.Hour)); got != want {
			t.Errorf("the GET after the close carries %s; want %s, a new window reset an hour after the close", got, want)
		}
	})

	t.Run("a DELETE /installation/token to the stand served through AnswerCipherd counts in calls, writes, cipherd_calls and cipherd_writes", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		if revoked := rig.call(t, rig.plain, http.MethodDelete, "/installation/token", token, "", nil); revoked.status != http.StatusNoContent {
			t.Fatalf("the give-back to the plain stand answered %d %s; want 204", revoked.status, revoked.body)
		}
		if got, want := rig.closeWindows(t, `{"installations": ["7"]}`), []string{window("7", firstReset, 1, 1, 1, 1, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("POST /windows/github answered %q; want %q", got, want)
		}
	})

	t.Run("the same DELETE to the stand served through Answer counts in calls and writes alone", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		token := rig.mint(t, 7, "")
		if revoked := rig.call(t, rig.tls, http.MethodDelete, "/installation/token", token, "", nil); revoked.status != http.StatusNoContent {
			t.Fatalf("the DELETE to github-tls answered %d %s; want 204", revoked.status, revoked.body)
		}
		if got, want := rig.closeWindows(t, `{"installations": ["7"]}`), []string{window("7", firstReset, 1, 1, 0, 0, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("POST /windows/github answered %q; want %q", got, want)
		}
	})

	t.Run("GET /app/installations and an access_tokens request signed with the App's JWT count in no calls, the second in mints", func(t *testing.T) {
		rig := newCountingRig(t, GitHubOptions{})
		key, _ := githubtest.Key(t)
		jwt, err := githubappjwt.Sign("123456", key, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if listed := rig.call(t, rig.plain, http.MethodGet, "/app/installations", jwt, "", nil); listed.status != http.StatusOK || listed.header.Get(githubrate.HeaderUsed) != "" {
			t.Errorf("GET /app/installations answered %d with %s; want 200 and no limit header", listed.status, limitsOf(listed.header))
		}
		if minted := rig.call(t, rig.plain, http.MethodPost, "/app/installations/7/access_tokens", jwt, `{"permissions":{"metadata":"read"}}`, nil); minted.status != http.StatusCreated || minted.header.Get(githubrate.HeaderUsed) != "" {
			t.Errorf("the token request answered %d with %s; want 201 and no limit header", minted.status, limitsOf(minted.header))
		}
		if got, want := rig.closeWindows(t, `{"installations": ["7"]}`), []string{window("7", firstReset, 0, 0, 0, 0, 1, false)}; !slices.Equal(got, want) {
			t.Errorf("POST /windows/github answered %q; want %q", got, want)
		}
	})
}
