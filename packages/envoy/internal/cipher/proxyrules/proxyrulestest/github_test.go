// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_test.go
//
// The GitHub stand-in (github.go) does what it says it does, driven through the broker's own
// GitHub App minter. The other stand-ins' rows, and the service helpers both files use, are in
// airlocktest_test.go.
package proxyrulestest

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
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

// standToken mints one token of the stand's installation 7 for the repositories named, as the
// broker's minter asks for a narrowed scope, and answers it.
func standToken(t *testing.T, service *Service, repositories ...string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"repositories": repositories, "permissions": map[string]string{"contents": "read"}})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := http.Post(service.URL()+"/app/installations/7/access_tokens", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	defer answer.Body.Close()
	var minted struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(answer.Body).Decode(&minted); err != nil || answer.StatusCode != http.StatusCreated || minted.Token == "" {
		t.Fatalf("the token request answered %d, %q, %v; want 201 and a token", answer.StatusCode, minted.Token, err)
	}
	return minted.Token
}

// TestGitHubStandServesGitOnlyToAMintedToken: git's smart HTTP under /{owner}/{repo}.git/ serves
// a bare repository of GitRoot through git's own http-backend to Basic x-access-token:<token> of a
// token the stand minted whose scope reaches the repository, and refuses every other credential,
// none among them, so git's ls-remote of that repository fails. Each call is recorded with the
// credential's SHA-256, whether the stand minted it, and the status it was answered.
func TestGitHubStandServesGitOnlyToAMintedToken(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
			"GIT_ASKPASS=", "SSH_ASKPASS=", "GIT_AUTHOR_NAME=stand", "GIT_AUTHOR_EMAIL=stand@example.test",
			"GIT_COMMITTER_NAME=stand", "GIT_COMMITTER_EMAIL=stand@example.test")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	seed, root := t.TempDir(), t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "first"}} {
		if out, err := runGit(seed, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if out, err := runGit(root, "clone", "-q", "--bare", seed, filepath.Join(root, "acme", "widget.git")); err != nil {
		t.Fatalf("make the bare repository: %v\n%s", err, out)
	}
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme": 7}, GitRoot: root, Git: git, DistinctTokens: true})
	service.AnswerWith(stand.Answer)
	widget, other := standToken(t, service, "widget"), standToken(t, service, "other")
	address := strings.TrimPrefix(service.URL(), "http://")

	for _, c := range []struct {
		name, userinfo string
		served         bool
	}{
		{"a token the stand minted for the repository", "x-access-token:" + widget + "@", true},
		{"no credential", "", false},
		{"a token the stand never minted", "x-access-token:ghs_minted_by_nobody@", false},
		{"a minted token of another repository", "x-access-token:" + other + "@", false},
		{"a minted token under another user name", "someone:" + widget + "@", false},
	} {
		out, err := runGit(root, "-c", "credential.helper=", "ls-remote", "http://"+c.userinfo+address+"/acme/widget.git")
		if served := err == nil && strings.Contains(out, "refs/heads/main"); served != c.served {
			t.Errorf("%s: ls-remote served %v (%v)\n%s; want %v", c.name, served, err, out, c.served)
		}
	}
	sum := sha256.Sum256([]byte(widget))
	var recorded bool
	for _, call := range stand.Calls() {
		if call.TokenSHA256 == hex.EncodeToString(sum[:]) && call.Minted && call.Status == http.StatusOK && strings.HasPrefix(call.Path, "/acme/widget.git/") {
			recorded = true
		}
	}
	if !recorded {
		t.Errorf("the stand recorded %+v; want a 200 under the minted token's SHA-256, marked minted", stand.Calls())
	}
}

// TestGitHubStandRedirectsALogToTheSStand: GET /repos/{owner}/{repo}/actions/jobs/{id}/logs
// answers a token that reaches the repository 302 to the log under LogsURL, an address by IP
// literal, as GitHub sends a log to storage on another host; it refuses a credential the stand
// never minted 401 and a token of another repository 404, and is recorded with the status it was
// answered.
func TestGitHubStandRedirectsALogToTheSStand(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme": 7}, LogsURL: "https://127.0.0.2:443", DistinctTokens: true})
	service.AnswerWith(stand.Answer)
	widget, other := standToken(t, service, "widget"), standToken(t, service, "other")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, c := range []struct {
		name, token, location string
		status                int
	}{
		{"a token that reaches the repository", widget, "https://127.0.0.2:443/logs/acme/widget/42", http.StatusFound},
		{"a credential the stand never minted", "ghs_minted_by_nobody", "", http.StatusUnauthorized},
		{"a token of another repository", other, "", http.StatusNotFound},
	} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.URL()+"/repos/acme/widget/actions/jobs/42/logs", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+c.token)
		answer, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		answer.Body.Close()
		if answer.StatusCode != c.status || answer.Header.Get("Location") != c.location {
			t.Errorf("%s: answered %d to %q; want %d to %q", c.name, answer.StatusCode, answer.Header.Get("Location"), c.status, c.location)
		}
	}
	calls := stand.Calls()
	if len(calls) < 3 || calls[len(calls)-3].Status != http.StatusFound || calls[len(calls)-3].Path != "/repos/acme/widget/actions/jobs/42/logs" {
		t.Errorf("the stand recorded %+v; want the redirect recorded as 302", calls)
	}
}

// standCall makes one request of the stand with credential as its Authorization ("" for none) and
// answers its status, its body and the GitHubCall the stand recorded of it.
func standCall(t *testing.T, service *Service, stand *GitHubStand, method, path, credential, body string) (int, string, GitHubCall) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, service.URL()+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if credential != "" {
		request.Header.Set("Authorization", credential)
	}
	before := len(stand.Calls())
	status, answered := answerOf(t, clientOf(service), request)
	calls := stand.Calls()
	if len(calls) != before+1 || calls[before].Method != method || calls[before].Path != path || calls[before].Status != status {
		t.Fatalf("%s %s answered %d; the stand recorded %+v, want the one call with that status", method, path, status, calls[before:])
	}
	return status, answered, calls[before]
}

// TestGitHubStandAnswersAnInstallationToTheAppsKey: GET /app/installations/{id} answers the App's
// JSON Web Token with the installation as GitHub does, its id, its account and the permissions it
// holds, and suspended_at null, which is what a key-mode mint reads before every exchange
// (packages/daemon's appauth, grantedPermissions); it refuses every other credential 401 and an id
// no owner's installation is 404, and records each call.
func TestGitHubStandAnswersAnInstallationToTheAppsKey(t *testing.T) {
	appKey, _ := githubtest.Key(t)
	held := map[string]string{"contents": "write", "metadata": "read", "pull_requests": "write"}
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme": 7, "zed-org": 9}, AppKey: &appKey.PublicKey,
		Permissions: map[string]map[string]string{"acme": held}, DistinctTokens: true})
	service.AnswerWith(stand.Answer)
	signed, err := githubappjwt.Sign("123456", appKey, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body, _ := standCall(t, service, stand, http.MethodGet, "/app/installations/7", "Bearer "+signed, "")
	var installation struct {
		ID          int64             `json:"id"`
		Account     map[string]string `json:"account"`
		Permissions map[string]string `json:"permissions"`
		SuspendedAt *string           `json:"suspended_at"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &installation) != nil || installation.ID != 7 ||
		installation.Account["login"] != "acme" || !maps.Equal(installation.Permissions, held) || installation.SuspendedAt != nil ||
		!strings.Contains(body, `"suspended_at":null`) {
		t.Fatalf("GET /app/installations/7 answered %d %s; want 200, installation 7 of acme holding %v, suspended_at null", status, body, held)
	}
	minted := standToken(t, service)
	for _, row := range []struct {
		name, path, credential string
		want                   int
	}{
		{"an id no installation is", "/app/installations/10", "Bearer " + signed, http.StatusNotFound},
		{"an installation token", "/app/installations/7", "Bearer " + minted, http.StatusUnauthorized},
		{"no credential", "/app/installations/7", "", http.StatusUnauthorized},
	} {
		if status, body, _ := standCall(t, service, stand, http.MethodGet, row.path, row.credential, ""); status != row.want {
			t.Errorf("%s: GET %s answered %d %s; want %d", row.name, row.path, status, body, row.want)
		}
	}
}

// TestGitHubStandAnswersTheAPIRootToAMintedToken: GET /, the API's root, where `gh auth status`
// reads a token's OAuth scopes before it shows the token, answers a token the stand minted 200 with
// no X-OAuth-Scopes, as GitHub answers an installation token, which has none, and refuses a
// credential it never minted 401; each call is recorded under the credential's SHA-256.
func TestGitHubStandAnswersTheAPIRootToAMintedToken(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme": 7}, DistinctTokens: true})
	service.AnswerWith(stand.Answer)
	minted := standToken(t, service, "widget")
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.URL()+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "token "+minted)
	answer, err := clientOf(service).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	answer.Body.Close()
	if answer.StatusCode != http.StatusOK || answer.Header.Values("X-OAuth-Scopes") != nil {
		t.Errorf("GET / with a minted token answered %d with X-OAuth-Scopes %q; want 200 and no such header", answer.StatusCode, answer.Header.Values("X-OAuth-Scopes"))
	}
	sum := sha256.Sum256([]byte(minted))
	if calls := stand.Calls(); calls[len(calls)-1].Path != "/" || calls[len(calls)-1].TokenSHA256 != hex.EncodeToString(sum[:]) || !calls[len(calls)-1].Minted {
		t.Errorf("the stand recorded %+v; want GET / under the minted token's SHA-256", calls[len(calls)-1])
	}
	for _, credential := range []string{"token ghs_minted_by_nobody", ""} {
		if status, body, _ := standCall(t, service, stand, http.MethodGet, "/", credential, ""); status != http.StatusUnauthorized {
			t.Errorf("GET / with [%s] answered %d %s; want 401", credential, status, body)
		}
	}
}

// TestGitHubStandAnswersGhsRepositoryQuery: POST /graphql with the query gh makes of a repository
// before it clones it (gh repo clone's RepositoryInfo, repository(owner: $owner, name: $name))
// answers a minted token whose scope reaches the repository with the repository's id, names,
// default branch and no parent; a token of another repository with data.repository null and a
// NOT_FOUND error, as GitHub answers a repository a token cannot see; a credential the stand never
// minted 401; and any other query 400. Each call is recorded.
func TestGitHubStandAnswersGhsRepositoryQuery(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme": 7}, DistinctTokens: true})
	service.AnswerWith(stand.Answer)
	widget, other := standToken(t, service, "widget"), standToken(t, service, "other")
	const query = `query RepositoryInfo($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { ...repo parent { ...repo } } }`
	asked, err := json.Marshal(map[string]any{"query": query, "variables": map[string]string{"owner": "acme", "name": "widget"}})
	if err != nil {
		t.Fatal(err)
	}
	status, body, _ := standCall(t, service, stand, http.MethodPost, "/graphql", "bearer "+widget, string(asked))
	var answer struct {
		Data struct {
			Repository *struct {
				ID               string            `json:"id"`
				Name             string            `json:"name"`
				Owner            map[string]string `json:"owner"`
				DefaultBranchRef map[string]string `json:"defaultBranchRef"`
				Parent           *json.RawMessage  `json:"parent"`
			} `json:"repository"`
		} `json:"data"`
		Errors []map[string]any `json:"errors"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &answer) != nil || answer.Data.Repository == nil ||
		answer.Data.Repository.Name != "widget" || answer.Data.Repository.Owner["login"] != "acme" || answer.Data.Repository.ID == "" ||
		answer.Data.Repository.DefaultBranchRef["name"] != "main" || answer.Data.Repository.Parent != nil || len(answer.Errors) != 0 {
		t.Fatalf("the repository query answered %d %s; want 200 and acme/widget with its default branch main and no parent", status, body)
	}
	status, body, _ = standCall(t, service, stand, http.MethodPost, "/graphql", "bearer "+other, string(asked))
	answer.Data.Repository, answer.Errors = nil, nil
	if status != http.StatusOK || json.Unmarshal([]byte(body), &answer) != nil || answer.Data.Repository != nil ||
		len(answer.Errors) != 1 || answer.Errors[0]["type"] != "NOT_FOUND" {
		t.Errorf("the repository query with a token of another repository answered %d %s; want 200, repository null and one NOT_FOUND error", status, body)
	}
	if status, body, _ := standCall(t, service, stand, http.MethodPost, "/graphql", "bearer ghs_minted_by_nobody", string(asked)); status != http.StatusUnauthorized {
		t.Errorf("the repository query with a credential the stand never minted answered %d %s; want 401", status, body)
	}
	if status, body, _ := standCall(t, service, stand, http.MethodPost, "/graphql", "bearer "+widget, `{"query":"{ viewer { login } }"}`); status != http.StatusBadRequest {
		t.Errorf("another query answered %d %s; want 400", status, body)
	}
}

// TestGitHubStandAnswersTheAppsIdentity: GET /app answers the App's JSON Web Token with the App's
// slug, GitHubAppSlug, and GET /users/{slug}[bot] answers a token the stand minted with that bot
// user's id: the two reads a key-mode mint makes for the git identity it writes beside a lease
// (packages/daemon's appauth, fetchIdentity). The bot user refuses a credential the stand never
// minted 401, and each call is recorded.
func TestGitHubStandAnswersTheAppsIdentity(t *testing.T) {
	appKey, _ := githubtest.Key(t)
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme": 7}, AppKey: &appKey.PublicKey, DistinctTokens: true})
	service.AnswerWith(stand.Answer)
	signed, err := githubappjwt.Sign("123456", appKey, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body, _ := standCall(t, service, stand, http.MethodGet, "/app", "Bearer "+signed, "")
	var app struct {
		Slug string `json:"slug"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &app) != nil || app.Slug != GitHubAppSlug {
		t.Fatalf("GET /app answered %d %s; want 200 and the slug %s", status, body, GitHubAppSlug)
	}
	minted := standToken(t, service)
	login := GitHubAppSlug + "[bot]"
	status, body, _ = standCall(t, service, stand, http.MethodGet, "/users/"+login, "token "+minted, "")
	var bot struct {
		ID    json.Number `json:"id"`
		Login string      `json:"login"`
		Type  string      `json:"type"`
	}
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.UseNumber()
	if status != http.StatusOK || decoder.Decode(&bot) != nil || bot.Login != login || bot.Type != "Bot" {
		t.Fatalf("GET /users/%s answered %d %s; want 200 and the bot user", login, status, body)
	}
	if id, err := bot.ID.Int64(); err != nil || id <= 0 {
		t.Errorf("the bot user's id is %q; want a whole number above 0", bot.ID)
	}
	for _, credential := range []string{"token ghs_minted_by_nobody", ""} {
		if status, body, _ := standCall(t, service, stand, http.MethodGet, "/users/"+login, credential, ""); status != http.StatusUnauthorized {
			t.Errorf("GET /users/%s with [%s] answered %d %s; want 401", login, credential, status, body)
		}
	}
}
