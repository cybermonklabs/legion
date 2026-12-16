// packages/envoy/internal/cipher/proxy/github_gateway.go
// The GitHub gateway (BROKER_GITHUB_GATEWAY_URL, BROKER_GITHUB_GATEWAY_SOURCES,
// BROKER_GITHUB_GATEWAY_TOKEN_FILE): the one service inside the broker's cluster that holds an
// installation token of a served GitHub App and decides what each grant may read with it. A GET
// or a HEAD to the GitHub API host that carries the placeholder of a name minted, one token per
// installation, from a source the gateway serves goes there in place of GitHub: the airlock has
// decided and swapped it as it decides and swaps every request (serveBound), then takes the minted
// token out, presents the broker's own projected token, and states the grant the call is made for
// (gatewaywire.Delegation). What here is all of it: which request goes (gitHubGatewayFor), what it
// leaves with (stateDelegation), and the answer's source its call line names (gatewaySource).
// Every other request goes where it was bound, as with no gateway.
package proxy

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// GitHubGateway is the GitHub gateway as the broker's settings name it. The broker's start holds
// the URL to the private destinations' rule (config.Load): a scheme and a host with no user, path
// or query, at an address inside the broker's own cluster.
type GitHubGateway struct {
	// URL is where a served App's reads go: its scheme, which says whether they go in TLS, and
	// its host and port, which every dial to it resolves and checks (upstreamAddresses).
	URL *url.URL
	// Sources are the stored github-app secrets whose names' reads go to the gateway.
	Sources []string
	// TokenFile holds the broker's projected ServiceAccount token for the gateway's audience,
	// read at each call sent there, so the token the kubelet rotates in is the next call's.
	TokenFile string
}

// gitHubGateway is the gateway as the proxy holds it: its destination, whose transport every call
// sent there goes out on and nothing else does, the sources it serves, and the token file.
type gitHubGateway struct {
	destination *destination
	sources     []string
	tokenFile   string
}

// gitHubGatewaySetting names the gateway in what a command is told when it cannot be reached.
const gitHubGatewaySetting = "BROKER_GITHUB_GATEWAY_URL"

// setGitHubGateway gives the proxy the gateway's own destination, keyed by the GitHub API host it
// stands in for, with no CONNECT checked against it: a CONNECT to that host is checked against the
// host's own addresses, since every request but a served App's read goes there. A gateway with no
// URL is none. New calls it once the upstream transport is built.
func (s *Server) setGitHubGateway(g *GitHubGateway) {
	if g == nil || g.URL == nil {
		return
	}
	s.gitHubGateway = &gitHubGateway{
		destination: s.newDestination(PrivateUpstream{Host: s.gitHubAPIHost, URL: g.URL}, gitHubGatewaySetting, "the GitHub gateway"),
		sources:     slices.Clone(g.Sources),
		tokenFile:   g.TokenFile,
	}
}

// gitHubGatewayFor is the gateway request r goes to in place of GitHub, and nil for a request that
// goes where it was bound: a GET or a HEAD to the GitHub API host that carries the placeholder of a
// name whose value is one installation token per account (github.value installations), minted from
// a source the gateway serves. A write keeps GitHub, so its minted token stays the grant's own,
// narrowed to its scope by GitHub itself, and so does a request that carries no placeholder of
// the name, which asks for no credential.
func (s *Server) gitHubGatewayFor(r *http.Request, host string, secret requests.AirlockSecret, holdsPlaceholder bool) *gitHubGateway {
	g := s.gitHubGateway
	switch {
	case g == nil, !holdsPlaceholder, host != s.gitHubAPIHost:
		return nil
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		return nil
	case secret.GitHubValue != githubname.ValueInstallations || secret.GitHubDelegation == nil:
		return nil
	case !slices.Contains(g.sources, secret.GitHubDelegation.Source):
		return nil
	}
	return g
}

// errGatewayToken is why a call bound for the gateway was sent nowhere: the broker could not read
// the token it presents there. Its text is what the command is told, which names the setting and
// not the file or the error, which the broker's log holds.
var errGatewayToken = errors.New("the broker cannot read its credential for the GitHub gateway (BROKER_GITHUB_GATEWAY_TOKEN_FILE); the broker's log names the error")

// gatewayMessage is the message of the line a call bound for the gateway logs when it is sent
// nowhere, which holds the error the command's answer leaves out.
const gatewayMessage = "airlock proxy: a call the GitHub gateway was not sent"

// toGitHubGateway is the gateway request r goes to in place of GitHub (gitHubGatewayFor), header
// rewritten for it (stateDelegation), and nil for a request that goes where it was bound. It
// answers false where it refused the request, 503 GITHUB_GATEWAY_UNAVAILABLE, which is then sent
// nowhere: never to GitHub with the minted token, which the gateway's absence would otherwise make
// the call's credential.
func (s *Server) toGitHubGateway(w http.ResponseWriter, r *http.Request, info connInfo, chosen pair, secret requests.AirlockSecret, holdsPlaceholder bool, rules proxyrules.Rules, header http.Header) (*gitHubGateway, bool) {
	g := s.gitHubGatewayFor(r, info.host, secret, holdsPlaceholder)
	if g == nil {
		return nil, true
	}
	if err := g.stateDelegation(header, credentialHeadersOf(rules, chosen.name), info.grant, chosen, secret.GitHubDelegation); err != nil {
		s.log.Warn(gatewayMessage, answer.ClipFields([]any{"host", info.host, "path", r.URL.Path, "error", err.Error()})...)
		reason := errGatewayToken.Error()
		if !errors.Is(err, errGatewayToken) {
			reason = "the airlock cannot state this call to the GitHub gateway: " + err.Error()
		}
		s.refuse(w, r, info.callFor(chosen), http.StatusServiceUnavailable, codeGitHubGateway, reason)
		return nil, false
	}
	return g, true
}

// stateDelegation rewrites header, what a call bound for the gateway leaves with after the swap,
// into what the gateway reads: every header whose name begins Legion-Gateway- is the command's and
// leaves, since the delegation and the account are the airlock's to state; every header the swap
// put the minted token in (credentialHeaders, the kind's) leaves too, since no token of the grant
// goes to the gateway; and Authorization is the broker's own token, the token file's text read
// now, beside the delegation of the grant, the name and the account the call is handled for. The
// account is the one of the slot chosen (accountSlot), and its repositories are those of the
// minted scope that are the account's: some, none (an empty list, never every repository), or
// every repository where the scope names none at all. An error leaves header as it was, and
// nothing is sent.
func (g *gitHubGateway) stateDelegation(header http.Header, credentialHeaders []string, grant requests.AirlockConnection, chosen pair, delegation *requests.GitHubDelegation) error {
	token, err := os.ReadFile(g.tokenFile)
	if err != nil {
		return fmt.Errorf("%w: %w", errGatewayToken, err)
	}
	credential := strings.TrimSpace(string(token))
	if credential == "" {
		return fmt.Errorf("%w: the file is empty", errGatewayToken)
	}
	account := strings.TrimPrefix(chosen.slot, requests.SlotGitHubPrefix)
	encoded, err := gatewaywire.Encode(gatewaywire.Delegation{
		Grant: grant.GrantID, Enrollment: grant.EnrollmentID, Issue: grant.Issue, Session: grant.SessionID, Runtime: grant.RuntimeID,
		Profile: chosen.name, Source: delegation.Source, Account: account,
		Repositories: repositoriesOf(account, delegation.Repositories), Permissions: delegation.Permissions,
	})
	if err != nil {
		return err
	}
	for name := range header {
		if len(name) >= len(gatewaywire.HeaderPrefix) && strings.EqualFold(name[:len(gatewaywire.HeaderPrefix)], gatewaywire.HeaderPrefix) {
			delete(header, name)
		}
	}
	for _, name := range credentialHeaders {
		header.Del(name)
	}
	header.Set("Authorization", "Bearer "+credential)
	header.Set(gatewaywire.DelegationHeader, encoded)
	return nil
}

// repositoriesOf is the repositories of scope, lowercase "owner/name" entries, that are account's:
// nil for a nil scope, every repository, and otherwise a list, empty where the scope names none of
// account's, so a scope of another account's repositories never reads as every repository.
func repositoriesOf(account string, scope []string) []string {
	if scope == nil {
		return nil
	}
	of := []string{}
	for _, repository := range scope {
		if owner, _, _ := strings.Cut(repository, "/"); owner == account {
			of = append(of, repository)
		}
	}
	return of
}

// credentialHeadersOf is the headers the swap puts name's value in under rules: its kind's.
func credentialHeadersOf(rules proxyrules.Rules, name string) []string {
	if kind := rules.KindOf(rules.Lookup(name)); kind != nil {
		return kind.HeaderNames()
	}
	return nil
}

// gatewaySource records the source the gateway's answer names (gatewaywire.SourceHeader), which
// the call's line names as gateway_source.
type gatewaySource struct {
	base   http.RoundTripper
	result *boundResult
}

func (t *gatewaySource) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := t.base.RoundTrip(r)
	if answer != nil {
		t.result.gatewaySource = answer.Header.Get(gatewaywire.SourceHeader)
	}
	return answer, err
}
