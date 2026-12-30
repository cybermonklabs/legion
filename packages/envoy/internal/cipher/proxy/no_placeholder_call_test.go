// packages/envoy/internal/cipher/proxy/no_placeholder_call_test.go
//
// A call to a GitHub host that carries no placeholder of the grant it is handled for needs no value
// of that grant: it mints nothing, and GitHub's refusal of the grant's token refuses it nothing. The
// grant's other rules bind it as they bind every call, from its start until its answer ends.
package proxy

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// unboundName is a secret behind a kind that binds no GitHub host, so its grant's proxy password
	// opens the proxy to a command whose GitHub calls another grant of the session handles.
	unboundName = "CHAT_KEY"
	// heldRepository is the path the stand-in service holds open until the call ends.
	heldRepository = "/repos/ada/held"
	// commandCredential is a credential of the command's own.
	commandCredential = "Bearer the-commands-own-credential"
)

// sessionGrant is one grant of the rig's session: its id, its proxy password, and the placeholder of
// its GitHub token, "" for a grant that binds no GitHub host.
type sessionGrant struct{ id, password, placeholder string }

// refusedSession is a session that holds a grant of unboundName, a GitHub grant whose repository the
// App's installation does not reach, and, with working, a GitHub grant of one that it does. No call
// of any of them has been made.
type refusedSession struct {
	*profileRig
	registry                  *metrics.Registry
	unbound, refused, working sessionGrant
}

func newRefusedSession(t *testing.T, working bool) *refusedSession {
	t.Helper()
	const missing = "missing"
	kinds := strings.TrimSuffix(profileKindsJSON, "]") + `, {"name": "chat", "hosts": ["chat.example.test"], "ways": ["swap"]}]`
	file := policytest.KindsFileOf(kinds, `{"name": "`+profileName+`", "source": "`+profileSource+`", "github": {"accounts": ["acme", "ada"], "permissions": `+readOnly+`}, "allow": `+scopeAllow+`}`)
	world := readWorld()
	world.stored = append(world.stored, policytest.Proxied(policytest.Secret(unboundName, profileOperator, policy.TierAgent, "the-real-chat-token"), "chat"))
	world.github.Answer = proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefusedRepository, Repository: missing}
	registry := metrics.New()
	s := &refusedSession{registry: registry, profileRig: newProfileRig(t, file, world, Options{
		Clock: clocktest.New(time.Now()), GitHubAPIHost: boundHost,
		CarriedCalls: NewCarriedCalls(registry), CarriedGrants: NewCarriedGrants(registry),
	})}
	s.answerWith(func(w http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
		if seen.Path == heldRepository {
			<-request.Context().Done()
			return true
		}
		return s.stand.Answer(w, request, seen)
	})
	id, released := s.grant(t, unboundName, "")
	s.unbound = sessionGrant{id: id, password: released.ProxyPassword}
	github := func(target string) sessionGrant {
		id, released := s.grant(t, profileName, target)
		return sessionGrant{id, released.ProxyPassword, placeholderOf(t, released, profileName, requests.GitHubSlot("ada"))}
	}
	s.refused = github("https://github.com/ada/" + missing)
	if working {
		s.working = github(profileTarget)
	}
	return s
}

// handling is the grant that handles a GitHub call made with the password of with and no
// placeholder: with itself where it binds GitHub, and else the first other grant that does, in
// grant id order.
func (s *refusedSession) handling(with sessionGrant) sessionGrant {
	switch {
	case with.placeholder != "":
		return with
	case s.working.id != "" && s.working.id < s.refused.id:
		return s.working
	default:
		return s.refused
	}
}

// TestACallWithNoPlaceholderReachesGitHubBesideARefusedGrant: while a GitHub grant of the session is
// live whose token GitHub refuses, a call that carries none of its placeholders reaches GitHub once,
// with the command's own credential or with none, and asks for no token. That holds with the
// password of a grant that binds no GitHub host, of the refused grant itself and of a working GitHub
// grant beside it, and the call's line names the grant that handled it. The profile's rules bind
// such a call: a method or a path outside them, and a placeholder left in the request, are refused
// before GitHub.
func TestACallWithNoPlaceholderReachesGitHubBesideARefusedGrant(t *testing.T) {
	for _, working := range []bool{false, true} {
		t.Run(fmt.Sprintf("a working GitHub grant beside it: %t", working), func(t *testing.T) {
			s := newRefusedSession(t, working)
			grants := map[string]sessionGrant{"a grant that binds no GitHub host": s.unbound, "the refused grant": s.refused}
			if working {
				grants["the working grant"] = s.working
			}
			lines := 0
			for whose, grant := range grants {
				client := s.client(grant.password)
				for _, credential := range []string{commandCredential, ""} {
					from := len(s.requests())
					var headers []string
					if credential != "" {
						headers = []string{"Authorization", credential}
					}
					answer, body := s.get(client, "https://"+boundHost+profileRepository, headers...)
					sent := s.upstream(from)
					if answer.Header.Get(forwardedHeader) != "true" || len(sent) != 1 || sent[0].Header.Get("Authorization") != credential {
						t.Fatalf("with the password of %s and the credential %q, the call = %d %s, and GitHub was sent %+v; want it once, its credential as the command sent it", whose, credential, answer.StatusCode, body, sent)
					}
					lines++
					if handled, want := s.logs.callsAtLeast(t, lines)[lines-1].fields["grant"], s.handling(grant).id; handled != want {
						t.Errorf("with the password of %s the call's line names the grant %v; want %s", whose, handled, want)
					}
				}

				from := len(s.requests())
				for _, forbidden := range []struct{ what, method, path, code string }{
					{"a method the profile does not allow", http.MethodPost, profileRepository, codeNotAllowed},
					{"a path the profile does not allow", http.MethodGet, "/user", codeNotAllowed},
					{"a placeholder in the query", http.MethodGet, profileRepository + "?q=" + s.refused.placeholder, codePlaceholderLeft},
					{"an unknown placeholder", http.MethodGet, profileRepository + "?q=" + placeholder.Prefix + strings.Repeat("a", placeholder.Length), codePlaceholderLeft},
				} {
					request, err := newRequest(t.Context(), forbidden.method, "https://"+boundHost+forbidden.path, "", "Authorization", commandCredential)
					if err != nil {
						t.Fatal(err)
					}
					answer, err := client.Do(request)
					if err != nil {
						t.Fatalf("with the password of %s, %s: %v", whose, forbidden.what, err)
					}
					answer.Body.Close()
					if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != forbidden.code {
						t.Errorf("with the password of %s, %s = %d %s; want 403 %s", whose, forbidden.what, answer.StatusCode, answer.Header.Get(codeHeader), forbidden.code)
					}
				}
				if sent := s.upstream(from); len(sent) != 0 {
					t.Errorf("with the password of %s GitHub was sent %+v of the forbidden calls; want none", whose, sent)
				}
			}
			if minted := s.mintsAsked(t); len(minted) != 0 {
				t.Errorf("the calls asked GitHub for %d tokens: %+v; want none", len(minted), minted)
			}
		})
	}
}

// TestACallWithNoPlaceholderReachesGitHubsOtherHosts: a git read of github.com and a read of GitHub's
// upload host, each with no placeholder, reach their host while the grant that handles them is refused
// its token, and ask for none.
func TestACallWithNoPlaceholderReachesGitHubsOtherHosts(t *testing.T) {
	const missing = "missing"
	file := policytest.KindsFileOf(`[{"name": "`+profileKind+`", "hosts": ["`+gitHubGitHost+`", "`+gitHubUploadsHost+`"], "ways": ["mint"]}]`,
		`{"name": "`+profileName+`", "source": "`+profileSource+`", "github": {"accounts": ["ada"], "permissions": `+readOnly+`}, "allow": [{"method": "GET", "pathPrefix": "/"}]}`)
	world := readWorld()
	world.hosts = []string{gitHubGitHost, gitHubUploadsHost}
	world.github.Answer = proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefusedRepository, Repository: missing}
	pr := newProfileRig(t, file, world, Options{})
	pr.answerWith(func(http.ResponseWriter, *http.Request, proxyrulestest.Request) bool { return false })
	_, released := pr.grant(t, profileName, "https://github.com/ada/"+missing)
	client := pr.client(released.ProxyPassword)
	for _, target := range []string{
		"https://" + gitHubGitHost + "/ada/proofs.git/info/refs?service=git-upload-pack",
		"https://" + gitHubUploadsHost + profileRepository + "/releases/1/assets",
	} {
		from := len(pr.requests())
		answer, body := pr.get(client, target, "Authorization", commandCredential)
		if sent := pr.upstream(from); answer.StatusCode != http.StatusOK || len(sent) != 1 || sent[0].Header.Get("Authorization") != commandCredential {
			t.Errorf("GET %s = %d %s, and the host was sent %+v; want it once, its credential as the command sent it", target, answer.StatusCode, body, sent)
		}
	}
	if minted := pr.mintsAsked(t); len(minted) != 0 {
		t.Errorf("the calls asked GitHub for %d tokens: %+v; want none", len(minted), minted)
	}
}

// TestAnOpenCallWithNoPlaceholderOutlivesTheRefusedToken: a call with no placeholder whose answer
// stays open past a watch interval goes on, and the watch asks GitHub for no token. A call that
// carries the refused grant's placeholder meanwhile gets that grant's refusal and leaves the open
// call alone. The open call depends on the grant of its password and on the grant that handles it,
// and the end of either ends it. All of it holds also where a working GitHub grant of the session
// can be the one that handles the open call.
func TestAnOpenCallWithNoPlaceholderOutlivesTheRefusedToken(t *testing.T) {
	for _, end := range []struct {
		what string
		of   func(*refusedSession) sessionGrant
	}{
		{"the grant of its password", func(s *refusedSession) sessionGrant { return s.unbound }},
		{"the grant that handles it", func(s *refusedSession) sessionGrant { return s.handling(s.unbound) }},
	} {
		for _, working := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s ends, a working GitHub grant beside it: %t", end.what, working), func(t *testing.T) {
				s := newRefusedSession(t, working)
				client, handling := s.client(s.unbound.password), s.handling(s.unbound).id
				open := []*heldCall{startHeld(s.rig, client, heldRepository, "Authorization", commandCredential)}
				awaitCalls(t, s.registry, 1)
				stillCarried(t, s.rig, s.registry, "a call with no placeholder", handling, open)
				if minted := s.mintsAsked(t); len(minted) != 0 {
					t.Fatalf("the open call and its watch asked GitHub for %d tokens: %+v; want none", len(minted), minted)
				}

				answer, body := s.get(client, "https://"+boundHost+profileRepository, "Authorization", "Bearer "+s.refused.placeholder)
				if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != codeProfileMintRefused {
					t.Fatalf("a call that carries the refused grant's placeholder = %d %s %s; want 403 %s", answer.StatusCode, answer.Header.Get(codeHeader), body, codeProfileMintRefused)
				}
				stillCarried(t, s.rig, s.registry, "after the refused grant's own call", handling, open)
				if minted := s.mintsAsked(t); len(minted) != 1 {
					t.Fatalf("GitHub was asked for %d tokens; want one, for the call that carried the placeholder", len(minted))
				}

				if err := s.grants.machine.Load().RevokeGrant(t.Context(), end.of(s).id, s.enrollmentID, nil); err != nil {
					t.Fatalf("RevokeGrant: %v", err)
				}
				s.watchTick(t)
				endedWith(t, "the open call once "+end.what+" has ended", open, http.StatusProxyAuthRequired, codeGrantNotLive, "")
			})
		}
	}
}

// TestAValuesReadForAnotherCallEndsNoCallWithNoPlaceholder: two open calls of one grant share its
// watch, one that carries its value and one that carries no placeholder. GitHub then stops serving
// the grant's repository and the name is reread, so the watch asks for a token for the first call and
// ends it with GitHub's refusal. The second goes on, and the watch asks for no token once it is alone.
func TestAValuesReadForAnotherCallEndsNoCallWithNoPlaceholder(t *testing.T) {
	s := newRefusedSession(t, true)
	client := s.client(s.working.password)
	carrying := []*heldCall{startHeld(s.rig, client, heldRepository, "Authorization", "Bearer "+s.working.placeholder)}
	awaitCalls(t, s.registry, 1)
	open := []*heldCall{startHeld(s.rig, client, heldRepository, "Authorization", commandCredential)}
	awaitCalls(t, s.registry, 2)
	stillCarried(t, s.rig, s.registry, "while GitHub serves the repository", s.working.id, append(carrying, open...))
	served := len(s.mintsAsked(t))

	_, repository, _ := strings.Cut(profileTarget, "/ada/")
	s.stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefusedRepository, Repository: repository})
	s.proxy.DropName(profileName)
	s.watchTick(t)
	endedWith(t, "the call that carries the grant's value", carrying, http.StatusForbidden, codeProfileMintRefused, "("+repository+")")
	awaitCalls(t, s.registry, 1)
	refused := len(s.mintsAsked(t))
	if refused == served {
		t.Fatal("the watch ended the call that carries the grant's value with no token request")
	}
	stillCarried(t, s.rig, s.registry, "the call with no placeholder", s.working.id, open)
	if asked := len(s.mintsAsked(t)); asked != refused {
		t.Errorf("the watch asked GitHub for %d tokens for a call that needs none", asked-refused)
	}
}

// TestAValuesReadThatFindsTheGrantEndedEndsACallWithNoPlaceholder: two open calls of one grant share
// its watch, one that carries its value and one that carries no placeholder. The watch's connection
// read finds the grant live, the grant is revoked while GitHub answers the token request of the
// watch's values read, and that read finds the grant ended. It ends both calls: the clock stands
// still after it, so no later reading does.
func TestAValuesReadThatFindsTheGrantEndedEndsACallWithNoPlaceholder(t *testing.T) {
	s := newRefusedSession(t, true)
	client := s.client(s.working.password)
	carrying := startHeld(s.rig, client, heldRepository, "Authorization", "Bearer "+s.working.placeholder)
	awaitCalls(t, s.registry, 1)
	open := startHeld(s.rig, client, heldRepository, "Authorization", commandCredential)
	awaitCalls(t, s.registry, 2)

	asked, answer := make(chan struct{}, 1), make(chan struct{})
	s.minting.AnswerWith(func(w http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
		if strings.HasSuffix(seen.Path, "/access_tokens") {
			select {
			case asked <- struct{}{}:
			default:
			}
			<-answer
		}
		return s.stand.Answer(w, request, seen)
	})
	s.proxy.DropName(profileName)
	s.watchTick(t)
	testwait.Receive(t, "the token request of the watch's values read", asked)
	if err := s.grants.machine.Load().RevokeGrant(t.Context(), s.working.id, s.enrollmentID, nil); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
	close(answer)
	endedWith(t, "each open call once the values read found the grant ended", []*heldCall{carrying, open}, http.StatusProxyAuthRequired, codeGrantNotLive, "")
}

// TestTheWatchStillReadsTheValuesOnceACallWithNoPlaceholderLeft: the watch reads the grant's values
// while an open call carries one, also after a call with no placeholder has left it. So when GitHub
// stops serving the grant's repository and the name is reread, the call that carries the value ends.
func TestTheWatchStillReadsTheValuesOnceACallWithNoPlaceholderLeft(t *testing.T) {
	s := newRefusedSession(t, true)
	client := s.client(s.working.password)
	carrying := []*heldCall{startHeld(s.rig, client, heldRepository, "Authorization", "Bearer "+s.working.placeholder)}
	awaitCalls(t, s.registry, 1)
	leaving := startHeld(s.rig, client, heldRepository, "Authorization", commandCredential)
	awaitCalls(t, s.registry, 2)
	leaving.cancel()
	testwait.Receive(t, "the call with no placeholder to end", leaving.done)
	awaitCalls(t, s.registry, 1)

	_, repository, _ := strings.Cut(profileTarget, "/ada/")
	s.stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensRefusedRepository, Repository: repository})
	s.proxy.DropName(profileName)
	s.watchTick(t)
	endedWith(t, "the call that carries the grant's value", carrying, http.StatusForbidden, codeProfileMintRefused, "("+repository+")")
}

// TestAWithheldNameEndsACallWithNoPlaceholder: a call with no placeholder is decided under a name of
// its grant, so an operator who withholds that name ends it as it ends every call of the name.
func TestAWithheldNameEndsACallWithNoPlaceholder(t *testing.T) {
	watched, options, registry := carriedOptions()
	options.GitHubAPIHost = boundHost
	r := newServedRig(t, nil, testRules(), options)
	r.grants = watched.fakeGrants
	holdCalls(r)
	open := []*heldCall{startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", commandCredential)}
	awaitCalls(t, registry, 1)
	withheld := testConnection()
	withheld.Names = map[string]requests.AirlockGrantName{}
	watched.setConnection(workerPlaceholder, withheld)
	r.watchTick(t)
	endedWith(t, "the call with no placeholder once its name is withheld", open, http.StatusForbidden, codeNoBoundName, workerName)
}
