package e2e

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/approval"
	"github.com/sjawhar/envoy/internal/cipher/cedarboot"
	"github.com/sjawhar/envoy/internal/cipher/cedarsource"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/policywrite"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The fixture of the request decisions: GitHub App credentials on one account, A's profiles, B's
// one, and the two repositories the stand serves.
//
// A profile whose allow rows narrow its source is served only from a source tagged
// proxy-narrowed=true (policy.ReasonProfileAllowNotNarrowed, profileset.go:625-627), and such a
// source is served through exactly one profile (policy.TagProxyNarrowed, policy.go:231-238). A
// carries four profiles, so P3's allow rows cannot be served from it: appNarrow and appToken are
// dedicated test sources of A's own App identity, account and installation, each with one profile.
// P3 is no fourth profile of A: with the allow on the profile this build does not load it
// (TestNarrowedProfileOnItsOwnSource), and with the allow in the profile's own proxy block it does
// (TestOneAppsProfilesDifferInTheirGraphQLRule).
const (
	appA      = "WIDGETS_APP"
	appB      = "GADGETS_APP"
	appNarrow = "WIDGETS_GRAPHQL_APP"
	appToken  = "WIDGETS_TOKEN_APP"

	profileP  = "WIDGETS_READ"
	profileP2 = "WIDGETS_READ_SECOND"
	profileP3 = "WIDGETS_GRAPHQL"
	profileQ  = "GADGETS_READ"

	standAccount = "acme"
	widgets      = "acme/widgets"
	gadgets      = "acme/gadgets"

	gitHubAPIHost = "api.github.com"
	gitHubGitHost = "github.com"

	// The owner of both credentials, who writes their policies, and a person who owns neither.
	policyOwner  = "ada@example.com"
	policyMember = "ben@example.com"

	// The caller of the App-operations route, and the account its token names.
	appOperationsCaller  = "dispatch"
	appOperationsAccount = dispatchAccount

	// A second caller, whose operation table holds the reads alone, so an operation outside a
	// caller's table has one to be outside of.
	appOperationsDaemonCaller  = "legion-daemond"
	appOperationsDaemonAccount = "system:serviceaccount:legion-system:example-daemond"

	// The addresses the proxy resolves GitHub's hosts to: public, so the proxy's own address
	// rules admit them, and answered by the stand its Dial reaches.
	gitHubAPIAddress = "93.184.216.34"
	gitHubGitAddress = "93.184.216.38"
)

// The routes of the GitHub stand these scenarios drive. The stand serves a fixed table of
// operations, so each scenario reads a repository, writes a commit status, or sends a document to
// the GraphQL route; a request on a route the stand does not serve is still recorded as a call it
// answered, which is how a scenario reads that Cipher forwarded it.
const (
	readWidgets   = "/repos/" + widgets
	readGadgets   = "/repos/" + gadgets
	writeWidgets  = "/repos/" + widgets + "/statuses/" + standCommit
	writeGadgets  = "/repos/" + gadgets + "/statuses/" + standCommit
	keysOfWidgets = "/repos/" + widgets + "/keys"
	pullOfWidgets = "/repos/" + widgets + "/pulls/1"
	graphQLPath   = "/graphql"
	runnersOfAcme = "/orgs/" + standAccount + "/actions/runners"

	standCommit = proxyrulestest.GitHubCommitSHA
	statusBody  = `{"state": "success", "context": "the policy scenarios"}`
)

// policyKinds is the one proxy kind the fixture's credentials sit behind: GitHub's three hosts,
// the credential in Authorization, and both ways a GitHub App name is served.
const policyKinds = `[{"name": "github", "hosts": ["api.github.com", "github.com", "uploads.github.com"], ` +
	`"headers": ["Authorization"], "variables": ["GH_TOKEN", "GITHUB_TOKEN"], "ways": ["swap", "mint"]}]`

// policyBlock is the inline proxy block that stands in for policyKinds where a rig is built with
// inline: the same hosts and header, in a file that declares no kinds, which the broker serves
// behind a kind of the profile's own (policy.ParseProfiles, blockWays[""]: swap and mint) and the
// conversion moves into the profile's row.
const policyBlock = `{"hosts": ["api.github.com", "github.com", "uploads.github.com"], "headers": ["Authorization"]}`

// inlineProfilesFile is entries in a file that declares no kinds: each profile carries policyBlock
// as its own proxy block.
func inlineProfilesFile(t *testing.T, entries ...string) string {
	t.Helper()
	written := make([]string, 0, len(entries))
	for _, entry := range entries {
		var profile map[string]json.RawMessage
		if err := json.Unmarshal([]byte(entry), &profile); err != nil {
			t.Fatalf("a fixture profile entry is no JSON object: %v (%s)", err, entry)
		}
		if _, named := profile["proxy"]; named {
			t.Fatalf("the fixture profile entry %s names a proxy of its own; inline gives every entry policyBlock", entry)
		}
		profile["proxy"] = json.RawMessage(policyBlock)
		encoded, err := json.Marshal(profile)
		if err != nil {
			t.Fatal(err)
		}
		written = append(written, string(encoded))
	}
	return `{"profiles": [` + strings.Join(written, ", ") + `]}`
}

// The profiles file the conversion reads: P, P2 and Q each hold the value installations with no
// allow rows of their own, so each admits every request of these scenarios, and P3 holds the allow
// rows that restrict GraphQL to a query, which the proxy enforces before Cedar.
const (
	profilePEntry = `{"name": "` + profileP + `", "source": "` + appA + `", "github": {"value": "installations", ` +
		`"accounts": ["` + standAccount + `"], "permissions": {"administration": "read", "contents": "read", "issues": "read", "metadata": "read", "pull_requests": "write", "statuses": "write"}}}`
	profileP2Entry = `{"name": "` + profileP2 + `", "source": "` + appA + `", "github": {"value": "installations", ` +
		`"accounts": ["` + standAccount + `"], "permissions": {"contents": "read", "metadata": "read", "statuses": "write"}}}`
	profileP3Entry = `{"name": "` + profileP3 + `", "source": "` + appNarrow + `", "github": {"value": "installations", ` +
		`"accounts": ["` + standAccount + `"], "permissions": {"contents": "read", "metadata": "read"}}, ` +
		`"allow": [{"method": "POST", "pathPrefix": "/graphql", "operation": "query"}]}`
	// profileP3OfA is P3 as a fourth profile of A, which this build refuses: the same profile on A,
	// whose other profiles make it no narrowed source.
	profileP3OfA = `{"name": "` + profileP3 + `", "source": "` + appA + `", "github": {"value": "installations", ` +
		`"accounts": ["` + standAccount + `"], "permissions": {"contents": "read", "metadata": "read"}}, ` +
		`"allow": [{"method": "POST", "pathPrefix": "/graphql", "operation": "query"}]}`
	profileQEntry = `{"name": "` + profileQ + `", "source": "` + appB + `", "github": {"value": "installations", ` +
		`"accounts": ["` + standAccount + `"], "permissions": {"contents": "read", "metadata": "read", "statuses": "write"}}}`
)

// requestDecider is the seam the proxy asks for every GitHub request it binds to an installation;
// requests.Machine is the one production uses.
type requestDecider = proxy.RequestDecider

// control is one build a check requires to fail it, written as a wrapper of the production
// decider: before reaches the decision the inputs that build would read, and after reaches the
// answer that build would give. Every other part of the request, the binder and the transport
// included, is the production one, so a control that serves a request the check requires to be
// refused shows the check can fail.
type control struct {
	next   requestDecider
	before func(conn *requests.AirlockConnection, req *ghrequest.Request)
	after  func(req ghrequest.Request, out ghrequest.Outcome) ghrequest.Outcome
}

func (c control) DecideGitHubRequest(ctx context.Context, conn requests.AirlockConnection, name string, req ghrequest.Request) (ghrequest.Outcome, error) {
	if c.before != nil {
		c.before(&conn, &req)
	}
	out, err := c.next.DecideGitHubRequest(ctx, conn, name, req)
	if err != nil || c.after == nil {
		return out, err
	}
	return c.after(req, out), nil
}

// allowed is the answer a control gives a request the shipped build refuses.
func allowed(out ghrequest.Outcome) ghrequest.Outcome {
	return ghrequest.Outcome{Allowed: true, RequestType: out.RequestType, Revision: out.Revision}
}

// firstRepositoryOnly asks Cedar for the first repository of a request alone, the control of (f).
func firstRepositoryOnly(next requestDecider) requestDecider {
	return control{next: next, before: func(_ *requests.AirlockConnection, req *ghrequest.Request) {
		if len(req.Repositories) > 1 {
			req.Repositories = req.Repositories[:1]
		}
	}}
}

// aliasRootFields reads a GraphQL root field's alias in place of its name, the control of (h).
func aliasRootFields(aliases ...string) func(requestDecider) requestDecider {
	return func(next requestDecider) requestDecider {
		return control{next: next, before: func(_ *requests.AirlockConnection, req *ghrequest.Request) {
			if req.GraphQL != nil {
				req.GraphQL.RootFields = aliases
			}
		}}
	}
}

// noRequestType derives no request type, the control of TestRequestTypeForbid: the table is read
// for the API host alone, so a request this build decides carries none.
func noRequestType(next requestDecider) requestDecider {
	return control{next: next, before: func(_ *requests.AirlockConnection, req *ghrequest.Request) {
		req.APIHost = false
	}}
}

// skipEvaluationErrors forwards a request whose decision failed to evaluate, the control of (c).
func skipEvaluationErrors(next requestDecider) requestDecider {
	return control{next: next, after: func(_ ghrequest.Request, out ghrequest.Outcome) ghrequest.Outcome {
		if out.Refusal != nil && out.Refusal.Reason == "error" {
			return allowed(out)
		}
		return out
	}}
}

// accountAsRepository makes a repository under the account from the organization a request names,
// the first control of the requests that name no repository.
func accountAsRepository(next requestDecider) requestDecider {
	return control{next: next, before: func(_ *requests.AirlockConnection, req *ghrequest.Request) {
		if len(req.Repositories) == 0 {
			req.Repositories = []string{widgets}
		}
	}}
}

// refuseWithoutRepository refuses every request that names no repository, the second control of
// those requests.
func refuseWithoutRepository(next requestDecider) requestDecider {
	return control{next: next, after: func(req ghrequest.Request, out ghrequest.Outcome) ghrequest.Outcome {
		if len(req.Repositories) != 0 {
			return out
		}
		return ghrequest.Outcome{Revision: out.Revision, Refusal: &ghrequest.Refusal{
			Code: "GITHUB_REQUEST_NOT_ALLOWED", Reason: "invalid-request",
			Policies: []string{}, Repositories: []string{}, RequestType: []string{}, Revision: out.Revision,
		}}
	}}
}

// skipWithoutRepository asks Cedar nothing for a request that names no repository, the third
// control of those requests.
func skipWithoutRepository(next requestDecider) requestDecider {
	return control{next: next, after: func(req ghrequest.Request, out ghrequest.Outcome) ghrequest.Outcome {
		if len(req.Repositories) == 0 {
			return allowed(out)
		}
		return out
	}}
}

// apiHostOnly decides the API host's requests alone, the control of the git host's decision.
func apiHostOnly(next requestDecider) requestDecider {
	return control{next: next, after: func(req ghrequest.Request, out ghrequest.Outcome) ghrequest.Outcome {
		if !req.APIHost {
			return allowed(out)
		}
		return out
	}}
}

// policyRig is the broker every scenario of this package runs against: the wiring cmd/cipherd
// boots, in this process, over a real Postgres, with Cipher's proxy in front of the GitHub stand
// and the Cedar policy store serving the credentials the conversion moved. Each scenario drives
// the real binder and the real transport: its request goes through the proxy under the grant's
// placeholder, and nothing in the test derives a repository or a request type itself.
type policyRig struct {
	URL     string
	Store   *store.Store
	Secrets *memory.Store
	Policy  *policy.Current
	Machine *requests.Machine
	Writes  *policywrite.Service
	Stand   *proxyrulestest.GitHubStand
	Page    *approval.Page
	Auth    *ciphertest.AuthCounts
	Log     fmt.Stringer
	// Groups is the directory every reader of membership in this broker reads, nil for a rig built
	// with no o.groups. A test that changes a membership in the middle changes it here.
	Groups *groupstest.Directory

	// api and git are the stand-in services behind GitHub's hosts, and mint is the plain service
	// the broker's own minter asks for installation tokens.
	api, git, mint *proxyrulestest.Service
	// other is the stand-in service behind the hosts of an Azure sign-in and of a capability, nil for a rig
	// built with neither.
	other *proxyrulestest.Service

	dispatch    *projectaccesstest.Server
	issuer      *oidctest.Issuer
	issuerKey   *oidctest.Key
	uiToken     string
	daemonToken string
	proxyAddr   string
	roots       *x509.CertPool
	writer      *requests.RequestDecisionWriter

	// proxyCAs are the certificates of the proxy's own authority, which roots holds: what a leaf
	// the proxy terminated a connection with is issued by.
	proxyCAs []*x509.Certificate
	// source is the policy source the broker converts through, nil before convert installs one.
	source *cedarsource.Source
	// convert installs the conversion on a rig built with convertLater (newPolicyRig).
	convert func(t *testing.T)
	// reads is every store source a load, a release or an App operation read a value at, in order.
	reads *valueReads
	// configuration is the loader's configuration, which a scenario that writes a head as another
	// build leaves it reads its descriptor from (policy.Configuration.DescriptorOf).
	configuration policy.Configuration

	// signIn makes ref the session the write path reads, as a person's sign-in on the page does.
	signIn func(ref store.BrowserSessionRef)
}

type policyRigOptions struct {
	// control wraps the production decider with one control build's behaviour.
	control func(requestDecider) requestDecider
	// afterAnswer runs after each repository's answer, the hook TestRequestDecisionUsesOneRevision
	// commits a revision from.
	afterAnswer func(repository string)
	// appDecide wraps the App-operation decision with one control build's behaviour.
	appDecide func(appops.Decision) appops.Decision
	// appOperations and appRepositories are BROKER_GITHUB_APP_OPERATIONS and
	// BROKER_GITHUB_APP_REPOSITORIES as the conversion reads them.
	appOperations   map[string]config.AppOperationBinding
	appRepositories map[string][]string
	// fieldSecrets and fieldRequesters are BROKER_GITHUB_APP_FIELD_SECRETS and
	// BROKER_GITHUB_APP_FIELD_REQUESTERS, which the github_app field reads while the served set is
	// unconverted and the conversion reads to write the field's permits.
	fieldSecrets, fieldRequesters []string
	// profiles replaces the four fixture entries where a scenario needs another file.
	profiles []string
	// secrets are stored beside the two fixture credentials.
	secrets []memory.Secret
	// members are the member kinds Dispatch answers, which a restricted member's scenario sets;
	// with none, no scenario asks Dispatch and the broker has none to ask.
	members map[string]string
	// groups are the memberships the write path reads live, by the group's bare address, which a
	// hand-over to a group needs.
	groups map[string][]string
	// narrowA tags A proxy-narrowed=true while it still serves P and P2, the second shape of P3 on A
	// that this build refuses.
	narrowA bool
	// The three control builds the proxy and the request machine carry themselves: a retry of a
	// refused request on another profile of the same grant, a proxy that drops its own check of
	// GraphQL operations, and a decision that reads the head again for each repository.
	retryRefused              func(refused string) string
	skipOperationCheck        bool
	readRevisionPerRepository bool
	// noApps stores no GitHub App credential at all, so the conversion moves nothing and commits an
	// empty revision, which a deployment of plain proxied tokens alone does.
	noApps bool
	// kinds replaces the kinds of the profiles file; profiles set to an empty, non-nil list with
	// it gives a file of kinds alone.
	kinds string
	// personalTokens are the tokens the stand knows by value, each with the repositories it
	// reads, so a plain token swapped in by the proxy is answered rather than refused.
	personalTokens map[string][]string
	// convertLater boots the policy as the build before the conversion does, with no policy
	// source; policyRig.convert installs the conversion afterwards.
	convertLater bool
	// store is the database of a broker that already ran, for a cold restart over it: the new
	// rig opens no database of its own, and its first load reads the revisions already committed.
	store *store.Store
	// withoutPolicyStore boots the policy source over a file with no policy_store field, as a
	// deployment that has not opted in raises its generation: such a load converts nothing, and
	// on a store that has converted the field is not read at all.
	withoutPolicyStore bool
	// policyStoreApps states the field's list by hand, in place of the Apps the rig's own store
	// holds (storedApps), for a scenario that writes it wrong; nil derives it.
	policyStoreApps []string
	// refused takes the error of a first load the scenario wants refused: newPolicyRig then
	// answers nil, and the scenario reads what was written from the store it passed in.
	refused *error
	// profilesFile is the whole profiles file, in place of the one kinds and profiles make, for a
	// file that declares no kinds or one at the next generation (policytest.NextGeneration).
	profilesFile string
	// owners are owner-table entries beside the fixture's, for credentials a scenario stores
	// itself.
	owners map[string]string
	// inline builds the profiles file with no kinds, each profile with its own proxy block
	// (policyBlock), and no fixture credential tagged with a proxy kind, since in a file that
	// declares no kinds a tag names none.
	inline bool
	// kms signs the App JSON Web Token of each github-app-kms credential a scenario stores, by the
	// key version its value names, and kmsKeyVersions binds each such secret's name to its one
	// version (BROKER_KMS_APP_SECRETS), so the rig's minter mints for a KMS App as the boot's does.
	kms            secrets.KMSSigners
	kmsKeyVersions map[string]string
	// appKeys are the public keys of the Apps a scenario stores, by App id, which the stand's GET
	// /app answers that id for (answerAppByKey): the call a KMS App's first signature is checked by.
	appKeys map[string]*rsa.PublicKey
	// prefix is the store prefix the broker reads its secrets under, "" for policytest.Prefix: a
	// store moved to another prefix holds the same credentials under it.
	prefix string
	// services are the deployment's registered services (BROKER_SERVICES): an owner tag may name
	// one, and the write path refuses one as a row's owner by that name. A name in no list is a
	// malformed owner tag, which the load refuses before any owner rule reads it.
	services []string
	// passGate converts with a comparison that finds no difference, for a scenario about what a
	// converted store answers for a row the comparison would refuse.
	passGate bool
	// signsHost is whether the broker's proxy certificate names a host (policy.Loader.SignsHost), and nil
	// signs every one.
	signsHost func(host string) bool
	// azure stores azureKey beside the scenario's secrets, behind a kind of its own, and answers its
	// exchanges.
	azure *proxyrulestest.MicrosoftStand
	// capability is a capability the broker mints, bound by a dpop block of the profiles file.
	capability *capabilityStand
}

func newPolicyRig(t *testing.T, o policyRigOptions) *policyRig {
	t.Helper()
	st := o.store
	if st == nil {
		st = storetest.Open(t)
	}
	logged := policytest.CaptureLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{standAccount: 7},
		Repositories:  map[string][]string{standAccount: {"gadgets", "widgets"}},
		Permissions: map[string]map[string]string{standAccount: {
			"administration": "read", "contents": "read", "issues": "write", "metadata": "read",
			"pull_requests": "write", "statuses": "write",
		}},
		RepositoryIDs:  map[string]int64{widgets: 101, gadgets: 102},
		DistinctTokens: true,
		// Without the App's own key the stand refuses every read the App's own token carries, so
		// GET /app answers 401 and a scenario of the App form proves nothing.
		AppKey:         fixtureAppPublicKey(t),
		PersonalTokens: o.personalTokens,
	})
	mint, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("the GitHub stand the minter asks: %v", err)
	}
	t.Cleanup(mint.Close)
	mint.AnswerWith(stand.Answer)
	if len(o.appKeys) != 0 {
		mint.AnswerWith(answerAppByKey(stand.Answer, o.appKeys))
	}
	apiStand, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{gitHubAPIHost, "uploads.github.com"}})
	if err != nil {
		t.Fatalf("the stand-in %s: %v", gitHubAPIHost, err)
	}
	t.Cleanup(apiStand.Close)
	apiStand.AnswerWith(stand.Answer)
	gitStand, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{gitHubGitHost}, Authority: apiStand.Authority()})
	if err != nil {
		t.Fatalf("the stand-in %s: %v", gitHubGitHost, err)
	}
	t.Cleanup(gitStand.Close)
	gitStand.AnswerWith(stand.Answer)
	var otherStand *proxyrulestest.Service
	if o.azure != nil || o.capability != nil {
		otherStand, err = proxyrulestest.NewService(proxyrulestest.ServiceOptions{
			Hosts: []string{azureAuthorityHost, azureAPIHost, capabilityHost}, Authority: apiStand.Authority(),
		})
		if err != nil {
			t.Fatalf("the stand-in for the hosts beside GitHub's: %v", err)
		}
		t.Cleanup(otherStand.Close)
		if o.azure != nil {
			otherStand.AnswerWith(o.azure.Answer)
		}
	}

	entries := o.profiles
	if entries == nil {
		entries = []string{profilePEntry, profileP2Entry, profileP3Entry, profileQEntry}
	}
	kinds := o.kinds
	if kinds == "" {
		kinds = policyKinds
	}
	if o.azure != nil {
		kinds = strings.TrimSuffix(kinds, "]") + ", " + azureKind + "]"
		o.secrets = append(slices.Clone(o.secrets), azureSecret())
	}
	if o.capability != nil {
		entries = append(slices.Clone(entries), capabilityBlock)
	}
	file := policytest.KindsFileOf(kinds, entries...)
	if o.inline {
		file = inlineProfilesFile(t, entries...)
	}
	if o.profilesFile != "" {
		file = o.profilesFile
	}
	// A fixture App no profile of the file serves is not stored: an opted-in conversion refuses a
	// stored App that nothing serves, and the owner table names the stored Apps alone.
	var fixtures []memory.Secret
	owners := map[string]string{}
	if !o.noApps {
		served := policytest.Profiles(t, file)
		for i, secret := range policyFixtureSecrets(t, o.narrowA, o.inline) {
			if name := policyFixtureNames[i]; len(served.Of(name)) > 0 {
				fixtures = append(fixtures, secret)
				owners[name] = policyOwner
			}
		}
	}
	local := memory.New(append(fixtures, o.secrets...)...)
	reads := &valueReads{Reader: local}
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	enr, err := enroll.New(&enroll.Service{Store: st, Lease: time.Hour}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	enr.Chain = enroll.NewChainVerifier(st, srv.URL, time.Minute)

	// One group source for every reader of membership, as the boot has one: the load and the
	// conversion's gate, the request machine and its chain, and the write path, which reads the
	// live set's groups. With o.groups it is a directory of this run's own, which a test changes
	// in the middle (an approver who leaves); without, the boot's reader with no Directory behind
	// it, which admits nobody to a group.
	var groupSource cedarsource.GroupReader
	var directory *groupstest.Directory
	readGroup := func(context.Context, string) error {
		return errors.New("this rig reads no Directory")
	}
	if o.groups != nil {
		directory = groupstest.New()
		for group, members := range o.groups {
			directory.Set(group, members...)
		}
		groupSource = rigDirectory{directory}
		// A directory of this run's own holds every group a test named and nothing else, so
		// reading one is reading what it holds, and a group it does not hold is one nobody can
		// read.
		readGroup = func(_ context.Context, address string) error {
			if _, fresh := directory.Membership(address, ""); !fresh {
				return fmt.Errorf("the directory of this run holds no group %s", address)
			}
			return nil
		}
	} else {
		reader := &groups.Reader{Source: groups.NewTokenSource(groups.TokenOptions{
			Default: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: podOwnBearer}),
		})}
		reader.Start(ctx)
		groupSource, readGroup = reader, reader.ReadNamed
	}

	var dispatch *projectaccesstest.Server
	var access *projectaccess.Client
	if o.members != nil {
		dispatch = projectaccesstest.NewServer(t, nil, o.members)
		access = projectaccess.New(dispatch.URL, dispatch.Account, nil)
		access.Keep(st, slog.Default(), metrics.New())
	}

	// A deployment opts its conversion in by naming every GitHub App it moves (policy_store), and a
	// file with the field on a broker that reads no policy store is refused. So a rig that boots
	// its policy source names the Apps of its own store, here and in convert alone; a rig with no
	// source yet (convertLater) and one withoutPolicyStore keep the file as it is.
	prefix := cmp.Or(o.prefix, policytest.Prefix)
	optIn := func(file string) string {
		apps := o.policyStoreApps
		if apps == nil {
			apps = storedApps(t, local, prefix)
		}
		return policytest.PolicyStore(file, apps...)
	}
	if !o.convertLater && !o.withoutPolicyStore {
		file = optIn(file)
	}
	maps.Copy(owners, o.owners)
	app := secrets.GitHubApp{Base: mint.URL()}
	if o.kms != nil {
		app.KMS, app.KMSKeyVersions = &secrets.KMS{Signers: o.kms}, o.kmsKeyVersions
	}
	loader := policytest.Loader(recordedStore{Store: local, reads: reads}, o.services...)
	// The field's two settings are members of the version-2 descriptor the boot computes from
	// config.Load's configuration, so a head an unconverted build left digests them too.
	loader.Configuration.GitHubAppFieldRequesters, loader.Configuration.GitHubAppFieldSecrets = o.fieldRequesters, o.fieldSecrets
	if o.prefix != "" {
		loader.Configuration.Prefix = o.prefix
	}
	if o.kms != nil {
		// The boot checks each github-app-kms value as it loads it (secrets.GitHubApp.CheckValue),
		// so a KMS App's first signature is checked against the App its value names.
		loader.CheckValue = app.CheckValue
	}
	loader.Groups = groupSource
	loader.Profiles = policytest.Profiles(t, file)
	loader.SignsHost = o.signsHost
	loader = policytest.Bind(loader, st)
	gate := policygate.Run
	if o.passGate {
		gate = func(context.Context, policygate.Inputs, bool) (policygate.Report, error) {
			return policygate.Report{}, nil
		}
	}
	sourceOf := func(l policy.Loader) *cedarsource.Source {
		return &cedarsource.Source{
			DB: st.Pool, Secrets: local, Configuration: l.Configuration, Profiles: l.Profiles,
			Owners:      func() (map[string]string, error) { return owners, nil },
			Legacy:      config.LegacyGitHubInputs{AppOperations: o.appOperations, Repositories: o.appRepositories, FieldRequesters: o.fieldRequesters, FieldSecrets: o.fieldSecrets},
			APIAccounts: map[string][]string{appOperationsCaller: {appOperationsAccount}},
			Groups:      groupSource,
			Persons:     []string{policyOwner, policyMember},
			// The gate's two readers are the boot's own, so this rig's conversion reads what a
			// broker's reads: the recorded decisions and live grants of this database, and the
			// repositories an installation of each credential holds, sampled through the stand.
			// The rig registers no service, so the zero gate inputs are its three service settings.
			Repositories: cedarboot.Repositories(l, local, app),
			Evidence: func(ctx context.Context) (cedarsource.Evidence, error) {
				found, err := cedarboot.ReadEvidence(ctx, st, config.GateInputs{})
				if err != nil {
					return cedarsource.Evidence{}, err
				}
				return found.Gate(), nil
			},
			Gate: gate,
		}
	}
	// Converted is wired as the boot wires it (cmd/cipherd policyLoader): without it a revision an
	// empty conversion left reads as one before any conversion, and is served by the tag rules.
	var source *cedarsource.Source
	if !o.convertLater {
		source = sourceOf(loader)
		loader.Policies, loader.Converted = source, source.Converted
	}
	// The side this rig stands on: an opted-in load converts, and a load with no source or without
	// the field stands where its store already stood (a converted store does not read the field).
	wantConverted := (!o.convertLater && !o.withoutPolicyStore) || conversionIn(t, st)
	reloads := clocktest.New(time.Now())
	// boot is a broker's policy on l over this store. A generation above the head's is activated first, since no load
	// raises it.
	boot := func(l policy.Loader) (*policy.Current, error) {
		if err := policytest.ActivateLoader(ctx, l, st, reloads); err != nil {
			return nil, err
		}
		return policy.NewCurrentOn(ctx, l, reloadInterval, reloads)
	}
	current, err := boot(loader)
	if o.refused != nil {
		if err == nil {
			t.Fatalf("the rig's first load succeeded where the scenario wants it refused:\n%s", logged)
		}
		*o.refused = err
		return nil
	}
	if err != nil {
		t.Fatalf("the rig's first load: %v", err)
	}

	reqMachine := &requests.Machine{
		Store: st, Policy: current, Secrets: reads,
		PendingTTL: 12 * time.Hour,
		Clock:      reloads,
		Audience:   srv.URL, Skew: time.Minute, Replay: enr.Replay,
		Groups:     groupSource,
		ProxyRoots: func() string { return "" },
		Minters: map[string]requests.TypeMinter{
			policy.TypeGitHubApp:    {Mint: app.Mint, Metadata: app.Metadata},
			policy.TypeGitHubAppKMS: {Mint: app.MintKMS, Metadata: app.MetadataKMS},
		},
	}
	if o.azure != nil {
		reqMachine.Minters[policy.TypeAzureLogin] = azureMinter()
	}
	if access != nil {
		reqMachine.Projects = access
	}
	reqMachine.Chain = requests.NewChainVerifier(st, srv.URL, time.Minute, reqMachine.Policy)
	reqMachine.Chain.Groups = groupSource
	// The writer batches on its own clock, which this rig never advances, so the only batches are
	// the ones a scenario asks for through Flush: a test reads a record it drove and no other.
	writer := requests.NewRequestDecisionWriter(st, nil, slog.Default(), clocktest.New(time.Now()))
	t.Cleanup(func() { _ = writer.Close() })
	reqMachine.Decisions = writer
	if o.afterAnswer != nil {
		reqMachine.AfterRequestAnswer(o.afterAnswer)
	}
	if o.readRevisionPerRepository {
		reqMachine.ReadRevisionPerRepository(true)
	}

	var decider requestDecider = reqMachine
	if o.control != nil {
		decider = o.control(decider)
	}
	proxyAddr, roots, proxyCAs := startPolicyProxy(t, reqMachine, decider, apiStand, gitStand, otherStand, o)

	issuer := oidctest.New(t)
	issuerKey := issuer.PublishKey(t, "signing-key")
	provider := ciphertest.NewOAuthProvider(t, st, issuer)
	mach, err := machine.New(machine.Service{
		Store: st, Enroll: enr, Policy: current,
		Audience: srv.URL, Skew: time.Minute, PendingTTL: 15 * time.Minute, CredentialLifetime: 7 * 24 * time.Hour,
		OAuth: provider, Replay: enr.Replay,
	}, requests.RecordWriter{})
	if err != nil {
		t.Fatalf("machine.New: %v", err)
	}

	counts := &ciphertest.AuthCounts{}
	var signedIn struct {
		sync.Mutex
		ref store.BrowserSessionRef
	}
	writes := &policywrite.Service{
		Store: st,
		// The dry run asks whom each case's enrollment is decided as through the function every
		// release is built by, as the boot wires it.
		RequesterOf: reqMachine.RequesterOf,
		// The revision a confirmed change commits is computed by the live policy, as the boot
		// wires it; current follows a conversion's swap (convert), so it is read at each call.
		Candidate: func(ctx context.Context, head policyrev.Head, policies policy.CredentialPolicies) (policyrev.Candidate, error) {
			return current.PolicyChangeCandidate(ctx, head, policies)
		},
		ReadGroup: readGroup,
		// The page puts its own sign-in into the context it calls with, as the boot's reader takes
		// it; a scenario that drives the service straight carries no context and is answered the
		// session it signed in last.
		BrowserSession: func(ctx context.Context) (store.BrowserSessionRef, bool) {
			if ref, ok := approval.PolicyBrowserSession(ctx); ok {
				return ref, true
			}
			signedIn.Lock()
			defer signedIn.Unlock()
			return signedIn.ref, signedIn.ref.Login != ""
		},
		Kinds:    func() policy.Profiles { return loader.Profiles },
		Services: func() []string { return o.services },
		Groups: func(context.Context) (record.Groups, error) {
			return current.Get().Groups(), nil
		},
		StoredSecret: policywrite.StoredSecretOf(loader, local),
		// Read at the head, from current, which follows a conversion's swap (convert): a rig built
		// with convertLater has converted nothing until then, and changes nothing either.
		Unconverted: func(ctx context.Context) (bool, error) {
			set, err := current.AtHeadRevision(ctx)
			if err != nil {
				return false, err
			}
			return set.Unconverted(), nil
		},
	}
	page, err := approval.New(approval.Config{
		SignIn: ciphertest.SignIn(issuer, issuerKey), PublicURL: srv.URL, MachineLoginURL: ciphertest.MachineLoginURL,
		Store: st, Machine: reqMachine, PolicyChanges: writes,
	})
	if err != nil {
		t.Fatalf("approval.New: %v", err)
	}
	api.Register(mux, api.Deps{
		PublicURL: srv.URL,
		APIAccounts: map[identity.Account]api.Account{
			ciphertest.ClusterAccount(t, appOperationsAccount):       apiCaller(t, appOperationsCaller, appOperationsAccount),
			ciphertest.ClusterAccount(t, appOperationsDaemonAccount): apiCaller(t, appOperationsDaemonCaller, appOperationsDaemonAccount),
		},
		Callers: counts.Callers(ciphertest.ClusterCallers(t, issuer.URL(), dispatchAudience)),
		Enroll:  enr, Machine: reqMachine, MachineLogin: mach,
		OAuth: provider, DeviceLogin: mach.LoginDevice, TokenHooks: mach.TokenHooks(),
		Proof: &proof.Verifier{Skew: time.Minute, Lookup: enr.Lookup,
			LookupLauncher: counts.Launcher(enr.AuthenticateLauncher), Replay: enr.Replay},
		Policy: current, SecretsStore: memory.Name, SecretsPrefix: loader.Configuration.Prefix,
		AppOperations: appOperationsRoute(current, writer, app, o.appDecide, appops.Legacy{AppOperations: o.appOperations, Repositories: o.appRepositories}),
		Policies:      writes,
		Approval:      page,
	})
	callerClaims := accountClaims(issuer, appOperationsAccount)
	r := &policyRig{
		URL: srv.URL, Store: st, Secrets: local, Policy: current, Machine: reqMachine, Writes: writes,
		Stand: stand, Page: page, Auth: counts, Log: logged, Groups: directory,
		api: apiStand, git: gitStand, mint: mint, other: otherStand, dispatch: dispatch,
		issuer: issuer, issuerKey: issuerKey,
		uiToken:     issuer.Mint(t, issuerKey, callerClaims),
		daemonToken: issuer.Mint(t, issuerKey, accountClaims(issuer, appOperationsDaemonAccount)),
		proxyAddr:   proxyAddr, roots: roots, proxyCAs: proxyCAs, writer: writer, source: source, reads: reads, configuration: loader.Configuration,
		signIn: func(ref store.BrowserSessionRef) {
			signedIn.Lock()
			defer signedIn.Unlock()
			signedIn.ref = ref
		},
	}
	if head := r.head(t); head.Revision == 0 {
		t.Fatalf("the rig's first load committed no revision:\n%s", logged)
	}
	r.requireSide(t, "the rig's first load", wantConverted)
	// A conversion commits only at a raised profiles generation (store.ActivatePolicy), and a
	// Current reads its profiles file, so its generation, once at boot: no Current crosses a
	// conversion it did not boot into. convert therefore boots the next generation's Current, with
	// the policy source and Converted, over this store, and puts it in the same request machine,
	// so the machine, the proxy, the API server and every grant and enrolment are the ones the
	// scenario began with. Only the policy is the converting build's.
	r.convert = func(t *testing.T) {
		t.Helper()
		if r.source != nil {
			t.Fatal("this rig converted at its first load; convertLater builds one that has not")
		}
		next := loader
		next.Profiles = policytest.Profiles(t, optIn(policytest.NextGeneration(t, current, file)))
		r.source = sourceOf(next)
		next.Policies, next.Converted = r.source, r.source.Converted
		converted, err := boot(next)
		if err != nil {
			t.Fatalf("the converting build's first load: %v\n%s", err, logged)
		}
		reqMachine.Policy = converted
		reqMachine.Chain = requests.NewChainVerifier(st, srv.URL, time.Minute, converted)
		reqMachine.Chain.Groups = groupSource
		r.Policy = converted
		current = converted
		r.requireSide(t, "the conversion", true)
	}
	return r
}

// apiCaller is one caller entry as config.Load writes it: its name's powers, and the account as
// BROKER_API_ACCOUNTS writes it, which is the Workload a converted app-operation permit names. A
// caller with no Workload is decided as Workload::"", which no permit admits.
func apiCaller(t *testing.T, name, account string) api.Account {
	t.Helper()
	caller := ciphertest.Caller(t, name)
	caller.Workload = account
	return caller
}

// accountClaims are the claims of one API account's own token, issued a moment ago so the broker's
// skew admits it.
func accountClaims(issuer *oidctest.Issuer, account string) map[string]any {
	claims := issuer.Claims(account, dispatchAudience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	return claims
}

// recordedStore is the store the rig's policy loads from, with each value read through reads: an
// App operation reads its credential from the store of the set it is decided under
// (policy.Set.Store), so this is where its read is seen. The load reads each value once too, before
// a scenario begins, so a scenario counts from a mark of its own (valueReads.count, since).
type recordedStore struct {
	secretstore.Store
	reads *valueReads
}

func (s recordedStore) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	return s.reads.Read(ctx, source, opts)
}

// appOperationsRoute is the App-operations route the rig serves: the production one, with its own
// decision replaced where a control build names one, and the settings the route reads while the
// served set is unconverted, as the boot passes them.
func appOperationsRoute(current *policy.Current, decisions *requests.RequestDecisionWriter,
	app secrets.GitHubApp, wrap func(appops.Decision) appops.Decision, legacy appops.Legacy) *appops.Route {
	route := &appops.Route{Policy: current, Decisions: decisions, Executor: &appops.Executor{GitHub: app}, Legacy: legacy}
	if wrap != nil {
		route.Decide = wrap(ghrequest.DecideAppOperation)
	}
	return route
}

// policyFixtureNames are the fixture's GitHub App credentials, in the order policyFixtureSecrets
// answers them.
var policyFixtureNames = []string{appA, appB, appNarrow, appToken}

// policyFixtureSecrets are the GitHub App credentials the scenarios decide on: each behind the
// github kind, each on the stand's account, all owned by one person. appNarrow and appToken carry
// A's own App identity, account and installation — the same stored value, so the same App id and
// key — and each is tagged proxy-narrowed because each serves exactly one profile, whose allow
// rows narrow it.
func policyFixtureSecrets(t *testing.T, narrowA, inline bool) []memory.Secret {
	t.Helper()
	fixtures := make([]memory.Secret, 0, len(policyFixtureNames))
	for _, name := range policyFixtureNames {
		secret := policytest.TypeSecret(name, policyOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		if !inline {
			secret = policytest.Proxied(secret, "github")
		}
		secret.Tags[policy.TagGitHubOwners] = standAccount
		if name == appNarrow || name == appToken || (name == appA && narrowA) {
			secret = policytest.Narrowed(secret)
		}
		fixtures = append(fixtures, secret)
	}
	return fixtures
}

// storedApps is the agent-secret name of every GitHub App credential st lists under prefix, sorted:
// the population an opted-in conversion must name exactly. It is read from the store a scenario
// filled, at the load that opts in, so a scenario that stores another App needs no list of its own.
func storedApps(t *testing.T, st *memory.Store, prefix string) []string {
	t.Helper()
	listed, err := st.List(testwait.Context(t), prefix, secretstore.ReadOptions{})
	if err != nil {
		t.Fatalf("list the rig's store for its GitHub Apps: %v", err)
	}
	var apps []string
	for _, listing := range listed {
		if !policy.ActsAsGitHubApp(listing.Tags[policy.TagType]) {
			continue
		}
		if name, ok := policy.NameOfSlug(strings.TrimPrefix(listing.ID, prefix)); ok {
			apps = append(apps, name)
		}
	}
	slices.Sort(apps)
	return apps
}

// fixtureAppPublicKey is the public half of the key the fixture github-app value carries, which the
// stand verifies the App's own token against. It is read from that value rather than written here,
// so a fixture whose key changes cannot leave the stand verifying against another.
func fixtureAppPublicKey(t *testing.T) *rsa.PublicKey {
	t.Helper()
	var value struct {
		PrivateKey string `json:"private_key"`
	}
	if err := json.Unmarshal([]byte(policytest.TypeValue(policy.TypeGitHubApp)), &value); err != nil || value.PrivateKey == "" {
		t.Fatalf("the fixture github-app value carries no private_key: %v", err)
	}
	block, _ := pem.Decode([]byte(value.PrivateKey))
	if block == nil {
		t.Fatalf("the fixture github-app key is no PEM block")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return &key.PublicKey
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatalf("the fixture github-app key parses as neither PKCS#1 nor PKCS#8: %v", err)
	}
	key, isRSA := parsed.(*rsa.PrivateKey)
	if !isRSA {
		t.Fatalf("the fixture github-app key is %T, want an RSA key", parsed)
	}
	return &key.PublicKey
}

// startPolicyProxy serves Cipher's proxy in front of the stands and points the machine's releases at it,
// so every request of a scenario crosses the real proxy: its connection checks, its GitHub binding block,
// its decision and its transport. otherStand is nil for a rig with no host beside GitHub's.
func startPolicyProxy(t *testing.T, machine *requests.Machine, decider requestDecider, apiStand, gitStand, otherStand *proxyrulestest.Service,
	o policyRigOptions) (addr string, roots *x509.CertPool, authorities []*x509.Certificate) {
	t.Helper()
	authority, err := proxyrulestest.NewAuthority("test broker CA")
	if err != nil {
		t.Fatalf("the proxy's certificate authority: %v", err)
	}
	certFile, keyFile, err := authority.WriteFiles(t.TempDir())
	if err != nil {
		t.Fatalf("write the authority's files: %v", err)
	}
	addresses := map[string]string{
		gitHubAPIHost:        gitHubAPIAddress,
		"uploads.github.com": gitHubAPIAddress,
		gitHubGitHost:        gitHubGitAddress,
	}
	if otherStand != nil {
		for _, host := range []string{azureAuthorityHost, azureAPIHost, capabilityHost} {
			addresses[host] = otherAddress
		}
	}
	// An authority signs for one policy generation, and only for the hosts it is given. This proxy has one for the
	// generation the rig starts at and one for the next, which convert puts behind the same proxy.
	mounted, hosts := proxy.MountedPair{CertFile: certFile, KeyFile: keyFile}, slices.Sorted(maps.Keys(addresses))
	generation := machine.Policy.Get().Head.ProfileGeneration
	ca, err := proxy.NewAuthorities(map[int64]proxy.MountedPair{generation: mounted, generation + 1: mounted},
		proxy.AuthorityOptions{}, map[int64][]string{generation: hosts, generation + 1: hosts})
	if err != nil {
		t.Fatalf("proxy.NewAuthorities: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("bind the proxy port: %v", err)
	}
	machine.AirlockProxyURL, machine.ProxyRoots = "http://"+listener.Addr().String(), ca.ReleaseRoots
	var dpopKey *ecdsa.PrivateKey
	if o.capability != nil {
		if dpopKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			t.Fatalf("make the proxy's DPoP key: %v", err)
		}
		machine.Minted = []requests.MintedKind{o.capability.kind()}
		machine.MintedTokens, machine.MintedKey = o.capability, "the thumbprint of the proxy's DPoP key"
	}
	server := proxy.New(proxy.Options{
		Grants: machine, Decider: decider, CA: ca, GitHubAPIHost: gitHubAPIHost, AzureAuthority: azureAuthorityHost, DPoPKey: dpopKey,
		RetryRefused: o.retryRefused, SkipOperationCheck: o.skipOperationCheck,
		UpstreamRoots: apiStand.Authority().Pool(),
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			address, served := addresses[host]
			if !served {
				return nil, &net.DNSError{Err: "not in the test stand", Name: host}
			}
			return []netip.Addr{netip.MustParseAddr(address)}, nil
		},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			to := apiStand.Addr()
			switch {
			case strings.HasPrefix(addr, gitHubGitAddress+":"):
				to = gitStand.Addr()
			case otherStand != nil && strings.HasPrefix(addr, otherAddress+":"):
				to = otherStand.Addr()
			}
			return (&net.Dialer{}).DialContext(ctx, network, to)
		},
	})
	// The boot gives the machine its own pod's proxy, so a release that had to ask GitHub for a
	// token to check a profile hands that token over (requests.AirlockPod). Without it the proxy
	// asks for a second one, which this deployment never does.
	machine.AirlockPod = server
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	pool := x509.NewCertPool()
	for rest := []byte(ca.ReleaseRoots()); ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		root, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatalf("the proxy's release roots hold a certificate that does not parse: %v", err)
		}
		pool.AddCert(root)
		authorities = append(authorities, root)
	}
	if len(authorities) == 0 {
		t.Fatal("the proxy's release roots hold no certificate")
	}
	return listener.Addr().String(), pool, authorities
}

// head is the policy head as the store holds it.
func (r *policyRig) head(t *testing.T) policyrev.Head {
	t.Helper()
	head, err := store.ReadPolicyHead(testwait.Context(t), r.Store.Pool)
	if err != nil {
		t.Fatalf("read the policy head: %v", err)
	}
	return head
}

// session is one enrolled session of a person, as the daemon enrols one.
type session struct {
	enrollmentID string
	key          *ecdsa.PrivateKey
	person       string
}

func (r *policyRig) enrol(t *testing.T, person string) session {
	t.Helper()
	id, key := ciphertest.InsertSession(t, r.Store.Pool, person)
	return session{enrollmentID: id, key: key, person: person}
}

// grant takes one grant of every name and answers its id. A name the policy refuses fails here,
// since every scenario starts from a grant that was given.
func (r *policyRig) grant(t *testing.T, s session, names ...string) string {
	t.Helper()
	compact := signAgentSecretRequest(t, s.key, r.URL, "the end-to-end policy scenarios", names...)
	status, body := r.call(t, s, http.MethodPost, "/v1/requests", map[string]any{"request": compact, "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "granted" || created.GrantID == nil {
		t.Fatalf("POST /v1/requests %v = %d %s; want granted at once", names, status, body)
	}
	return *created.GrantID
}

// requestAnswer is the broker's answer to one request for names, whatever it decided.
type requestAnswer struct {
	State   string `json:"state"`
	Detail  string `json:"detail"`
	Secrets []struct {
		Name     string `json:"name"`
		Decision string `json:"decision"`
	} `json:"secrets"`
}

// decisionOf is the decision the answer gives name, and "" for a name it does not list.
func (a requestAnswer) decisionOf(name string) string {
	for _, secret := range a.Secrets {
		if secret.Name == name {
			return secret.Decision
		}
	}
	return ""
}

// ask requests names as the session does and answers what the broker decided, for a scenario
// whose request must be refused.
func (r *policyRig) ask(t *testing.T, s session, names ...string) requestAnswer {
	t.Helper()
	compact := signAgentSecretRequest(t, s.key, r.URL, "the end-to-end policy scenarios", names...)
	status, body := r.call(t, s, http.MethodPost, "/v1/requests", map[string]any{"request": compact, "session_id": nil})
	if status != http.StatusOK {
		t.Fatalf("POST /v1/requests %v = %d %s; want the broker's decision", names, status, body)
	}
	return decode[requestAnswer](t, body)
}

// call is one signed call of this session to the broker's API.
func (r *policyRig) call(t *testing.T, s session, method, path string, body any) (int, []byte) {
	t.Helper()
	signed, err := proof.Sign(s.key, s.enrollmentID, method, r.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return r.send(t, method, path, map[string]string{"Proof": signed}, body)
}

// send is one call to the broker's API with the headers given.
func (r *policyRig) send(t *testing.T, method, path string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal the request body: %v", err)
		}
		reader = strings.NewReader(string(encoded))
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, r.URL+path, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, path, err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer answer.Body.Close()
	read, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the answer of %s %s: %v", method, path, err)
	}
	return answer.StatusCode, read
}

// release reads the grant's values and answers the proxy password and each name's slots, whose
// placeholders a command carries in Authorization.
func (r *policyRig) release(t *testing.T, s session, grantID string) (password string, slots map[string]map[string]string) {
	t.Helper()
	status, body := r.call(t, s, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusOK {
		t.Fatalf("POST /v1/grants/%s/values = %d, code %q; its body is not printed, since a release can hold a credential", grantID, status, cipherCode(body))
	}
	var answer struct {
		Airlock *struct {
			ProxyPassword string `json:"proxy_password"`
			Names         map[string]struct {
				Slots map[string]string `json:"slots"`
			} `json:"names"`
		} `json:"airlock"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.Airlock == nil || answer.Airlock.ProxyPassword == "" {
		t.Fatalf("the release of %s carries no airlock (%v); it holds a token of the stand: %t", grantID, err, holdsStandToken(body))
	}
	slots = map[string]map[string]string{}
	for name, held := range answer.Airlock.Names {
		slots[name] = held.Slots
	}
	return answer.Airlock.ProxyPassword, slots
}

// holder is the placeholder the grant holds for name on the stand's account: what a request
// carries, and what the proxy swaps for that installation's token.
func holder(t *testing.T, slots map[string]map[string]string, name string) string {
	t.Helper()
	held := slots[name][requests.GitHubSlot(standAccount)]
	if held == "" {
		t.Fatalf("the release holds no %s slot of %s: %v", requests.GitHubSlot(standAccount), name, slots[name])
	}
	return held
}

// under is the grant of names, its password and the placeholder of the first name: what every
// scenario opens with.
func (r *policyRig) under(t *testing.T, s session, names ...string) (grantID, password, held string, slots map[string]map[string]string) {
	t.Helper()
	grantID = r.grant(t, s, names...)
	password, slots = r.release(t, s, grantID)
	return grantID, password, placeholder(t, slots, names[0]), slots
}

// tunnelRefused is the proxy's refusal of a CONNECT. A client gets it as an error, since it answers the
// tunnel and not the request the client sent.
type tunnelRefused struct {
	status          int
	code, forwarded string
}

func (r *tunnelRefused) Error() string {
	return fmt.Sprintf("the proxy refused the CONNECT: %d %s", r.status, r.code)
}

// client speaks to GitHub's hosts through Cipher's proxy, with password opening each CONNECT, as
// agent-secrets builds its client from a release. A CONNECT the proxy refuses is a *tunnelRefused.
func (r *policyRig) client(password string) *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", Host: r.proxyAddr}),
		TLSClientConfig: &tls.Config{RootCAs: r.roots, MinVersion: tls.VersionTLS12},
		GetProxyConnectHeader: func(context.Context, *url.URL, string) (http.Header, error) {
			basic := base64.StdEncoding.EncodeToString([]byte("agent-secrets:" + password))
			return http.Header{"Proxy-Authorization": {"Basic " + basic}}, nil
		},
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, answer *http.Response) error {
			if answer.StatusCode == http.StatusOK {
				return nil
			}
			return &tunnelRefused{answer.StatusCode, answer.Header.Get("Cipher-Proxy-Code"), answer.Header.Get("Cipher-Proxy-Forwarded")}
		},
	}}
}

// proxyCall is one request a scenario sends through the proxy.
type proxyCall struct {
	method, host, path, body string
	headers                  map[string]string
}

// through sends call under the grant's placeholder and answers what Cipher or GitHub answered. The
// placeholder travels in the request's own Authorization, as gh sends it; the proxy's password
// opens the tunnel.
func (r *policyRig) through(t *testing.T, password, held string, call proxyCall) (int, []byte) {
	t.Helper()
	host := call.host
	if host == "" {
		host = gitHubAPIHost
	}
	method := call.method
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if call.body != "" {
		body = strings.NewReader(call.body)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, "https://"+host+call.path, body)
	if err != nil {
		t.Fatalf("build %s https://%s%s: %v", method, host, call.path, err)
	}
	request.Header.Set("Authorization", "Bearer "+held)
	if call.body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, value := range call.headers {
		request.Header.Set(name, value)
	}
	answer, err := r.client(password).Do(request)
	if err != nil {
		t.Fatalf("%s https://%s%s through the proxy: %v", method, host, call.path, err)
	}
	defer answer.Body.Close()
	read, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the answer of %s https://%s%s: %v", method, host, call.path, err)
	}
	return answer.StatusCode, read
}

// authCalls is how often the account and launcher authenticators have been called.
type authCalls struct{ account, launcher int }

func (r *policyRig) authCalls() authCalls {
	account, launcher := r.Auth.Calls()
	return authCalls{account: account, launcher: launcher}
}

// requireAuthenticatedOnce requires that the call since before authenticated exactly as its route
// authenticates, and no more: a request through the proxy authenticates through neither API
// authenticator, since the proxy reads the grant behind its own password; an App operation
// authenticates its account once; a policy write authenticates its launcher once.
func (r *policyRig) requireAuthenticatedOnce(t *testing.T, what string, before authCalls, account, launcher int) {
	t.Helper()
	now := r.authCalls()
	if now.account-before.account != account || now.launcher-before.launcher != launcher {
		t.Fatalf("%s authenticated %d account and %d launcher times, want %d and %d: one request authenticates once and no more",
			what, now.account-before.account, now.launcher-before.launcher, account, launcher)
	}
}

// refusal is the body of a refusal by the decision.
type refusal struct {
	Code         string   `json:"code"`
	Reason       string   `json:"reason"`
	Policies     []string `json:"policies"`
	Repositories []string `json:"repositories"`
	RequestType  []string `json:"request_type"`
	Revision     int64    `json:"revision,string"`
}

// requireRefused requires 403 GITHUB_REQUEST_NOT_ALLOWED with reason and exactly the fields of
// refusal, and answers the body, which each scenario reads further.
func requireRefused(t *testing.T, what string, status int, body []byte, reason string) refusal {
	t.Helper()
	if status != http.StatusForbidden {
		t.Fatalf("%s = %d, want 403: %s", what, status, body)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("%s answered no JSON object: %v (%s)", what, err, body)
	}
	want := []string{"code", "policies", "reason", "repositories", "request_type", "revision"}
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, want) {
		t.Fatalf("%s answered the fields %v, want exactly %v", what, got, want)
	}
	read := decode[refusal](t, body)
	if read.Code != "GITHUB_REQUEST_NOT_ALLOWED" || read.Reason != reason {
		t.Fatalf("%s = %s/%s, want GITHUB_REQUEST_NOT_ALLOWED/%s: %s", what, read.Code, read.Reason, reason, body)
	}
	return read
}

// cipherCode and cipherReason are the code and the reason of a refusal Cipher wrote itself, and
// "" for an answer that is none: the GitHub stand answers a route it does not serve with a line of
// its own, which is GitHub's answer and no refusal of Cipher's.
func cipherCode(body []byte) string {
	var read refusal
	if json.Unmarshal(body, &read) != nil {
		return ""
	}
	return read.Code
}

func cipherReason(body []byte) string {
	var read refusal
	if json.Unmarshal(body, &read) != nil {
		return ""
	}
	return read.Reason
}

// requireForwarded requires that Cipher forwarded the request: the stand recorded the call, and it
// carried a token the broker minted. The client already holds its answer, so a call the stand has
// not recorded by now will never come (standCall).
func (r *policyRig) requireForwarded(t *testing.T, what string, status int, body []byte, method, path string) proxyrulestest.GitHubCall {
	t.Helper()
	call, seen := r.standCall(method, path)
	if !seen {
		t.Fatalf("%s was answered %d %s and the stand has no call of %s %s; Cipher answered before any forward, so this scenario's request reached GitHub never",
			what, status, body, method, path)
	}
	if !call.Minted {
		t.Fatalf("%s reached the stand as %+v; want a token the broker minted for the grant's installation", what, call)
	}
	return call
}

// standCall is the stand's call of this method and path. It does not wait. The stand records a call
// before its handler returns (GitHubStand.Answer), and an answer this small leaves the server only
// after that, so a forwarded request's call is recorded before its client holds the answer.
func (r *policyRig) standCall(method, path string) (proxyrulestest.GitHubCall, bool) {
	for _, call := range r.Stand.Calls() {
		if call.Method == method && call.Path == path {
			return call, true
		}
	}
	return proxyrulestest.GitHubCall{}, false
}

// standMark is how many calls and requests the stand and each of its services had recorded at one
// moment, so a check reads what one operation alone put there.
type standMark struct{ calls, api, git, mint int }

func (r *policyRig) mark() standMark {
	return standMark{calls: len(r.Stand.Calls()), api: len(r.api.Requests()), git: len(r.git.Requests()), mint: len(r.mint.Requests())}
}

// requireReachedWithAppToken requires that a call carrying the App's own JSON Web Token reached
// the stand after from: Cipher did not refuse it, the stand recorded the call as carrying no token
// it minted for an installation, and the token on the wire is one the fixture App's key signs,
// issued for that App. The token is read from the request the stand-in service received, and tied
// to the stand's record by its digest, so neither a minted token nor a token of another key passes.
func (r *policyRig) requireReachedWithAppToken(t *testing.T, what string, from standMark, status int, body []byte, method, path string) proxyrulestest.GitHubCall {
	t.Helper()
	if (status == http.StatusForbidden || status == http.StatusBadRequest) && (cipherCode(body) != "" || proxyRefusal(body)) {
		t.Fatalf("%s = %d %s; Cipher refused it, and this scenario requires it forwarded", what, status, body)
	}
	var call proxyrulestest.GitHubCall
	found := false
	for _, seen := range r.Stand.Calls()[from.calls:] {
		if seen.Method == method && seen.Path == path {
			call, found = seen, true
			break
		}
	}
	if !found {
		t.Fatalf("%s was answered %d %s and the stand has no call of %s %s since the operation began", what, status, body, method, path)
	}
	if call.Minted || call.Installation != 0 || call.TokenSHA256 == "" {
		t.Fatalf("%s reached the stand as %+v; want the App's own token, which no installation minted", what, call)
	}
	var requests []proxyrulestest.Request
	requests = append(requests, r.api.Requests()[from.api:]...)
	requests = append(requests, r.git.Requests()[from.git:]...)
	requests = append(requests, r.mint.Requests()[from.mint:]...)
	for _, seen := range requests {
		token, bearer := strings.CutPrefix(seen.Header.Get("Authorization"), "Bearer ")
		if seen.Method != method || seen.Path != path || !bearer {
			continue
		}
		if sum := sha256.Sum256([]byte(token)); fmt.Sprintf("%x", sum) != call.TokenSHA256 {
			continue
		}
		issuer, signedFor, err := proxyrulestest.AppJWTClaims(fixtureAppPublicKey(t), token)
		if err != nil {
			t.Fatalf("%s carried a token the fixture App's key does not verify as its own: %v", what, err)
		}
		if want := fixtureAppID(t); issuer != want || signedFor <= 0 || signedFor > 10*time.Minute {
			t.Fatalf("%s carried an App token issued by %q for %s; want one issued by the App %s, for at most ten minutes", what, issuer, signedFor, want)
		}
		return call
	}
	t.Fatalf("%s: no request the stand-in services received carries the bearer token the stand recorded for %s %s", what, method, path)
	return call
}

// decisionRow is one row of github_request_decisions, the record of one decided request.
type decisionRow struct {
	Revision        int64
	Route           string
	Principal       string
	Profile         string
	Kind            string
	LifetimeSeconds int
	Session         bool
	Project, Issue  string
	Repositories    []string
	RequestType     []string
	Host            string
	Method          string
	Path            string
	GraphQL         string
	APIHost         bool
	Allowed         bool
	Reason          string
	Policies        []string
}

// decisions is every decision recorded so far. Rows of one batch share their time, so the list's
// order says nothing between them: a check finds a row by what it says (oneDecision).
func (r *policyRig) decisions(t *testing.T) []decisionRow {
	t.Helper()
	if err := r.writer.Flush(testwait.Context(t)); err != nil {
		t.Fatalf("write the queued decision records: %v", err)
	}
	rows, err := r.Store.Pool.Query(testwait.Context(t), `select revision, route, principal, profile, kind,
		lifetime_seconds, session, coalesce(project, ''), coalesce(issue, ''), repositories, request_type,
		host, method, path, coalesce(graphql::text, ''), api_host, allowed, coalesce(reason, ''), policies
		from github_request_decisions order by at, id`)
	if err != nil {
		t.Fatalf("read the decision records: %v", err)
	}
	defer rows.Close()
	var read []decisionRow
	for rows.Next() {
		var row decisionRow
		if err := rows.Scan(&row.Revision, &row.Route, &row.Principal, &row.Profile, &row.Kind,
			&row.LifetimeSeconds, &row.Session, &row.Project, &row.Issue, &row.Repositories, &row.RequestType,
			&row.Host, &row.Method, &row.Path, &row.GraphQL, &row.APIHost, &row.Allowed, &row.Reason, &row.Policies); err != nil {
			t.Fatalf("scan a decision record: %v", err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the decision records: %v", err)
	}
	return read
}

// decisionOf is the record of the one request of this method and path.
// A request that records none fails here and not in a later assertion, and so does a scenario
// that has sent two such requests, which must find each by more than its method and path
// (oneDecision).
func (r *policyRig) decisionOf(t *testing.T, method, path string) decisionRow {
	t.Helper()
	return r.oneDecision(t, fmt.Sprintf("the decision record of %s %s", method, path), func(row decisionRow) bool {
		return row.Method == method && row.Path == path
	})
}

// oneDecision is the one record that match finds, and it fails where none or several do. It does not
// wait: a decision queues its record before the request is answered, and decisions writes the queue
// out before it reads. So a record that is not there once the answer is will never be, and waiting
// for it would only spend this test binary's whole deadline on a wrong expectation.
func (r *policyRig) oneDecision(t *testing.T, what string, match func(decisionRow) bool) decisionRow {
	t.Helper()
	rows := r.decisions(t)
	var found []decisionRow
	for _, row := range rows {
		if match(row) {
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s: %d of %d records match, want exactly one: %+v", what, len(found), len(rows), rows)
	}
	return found[0]
}

// decisionsOf is how many decisions have been recorded for this method and path, for a request
// that shares them with an earlier, decided one.
func (r *policyRig) decisionsOf(t *testing.T, method, path string) int {
	t.Helper()
	recorded := 0
	for _, row := range r.decisions(t) {
		if row.Method == method && row.Path == path {
			recorded++
		}
	}
	return recorded
}

// requireNoDecision requires that nothing was recorded for a request. Its caller first waits for
// the record of a request it drove itself, so a record still in the writer's queue is not read as
// an absent one.
func (r *policyRig) requireNoDecision(t *testing.T, what, method, path string) {
	t.Helper()
	for _, row := range r.decisions(t) {
		if row.Method == method && row.Path == path {
			t.Fatalf("%s recorded the decision %+v; it must make none", what, row)
		}
	}
}

// standSaw reports whether the stand answered a request of this method and path, whatever
// credential it carried: a refused request must reach nothing.
func (r *policyRig) standSaw(method, path string) bool {
	for _, call := range r.Stand.Calls() {
		if call.Method == method && call.Path == path {
			return true
		}
	}
	return false
}

// requestsSince is the calls the stand recorded after the first before of them on GitHub's own
// hosts, leaving out the broker's own installation-token mints, which reach the same stand at the
// minter's address: the calls a request sent, which is what "reached GitHub" means.
func (r *policyRig) requestsSince(t *testing.T, before int) []proxyrulestest.GitHubCall {
	t.Helper()
	minter, err := url.Parse(r.mint.URL())
	if err != nil || minter.Host == "" {
		t.Fatalf("the minter's address %q does not parse: %v", r.mint.URL(), err)
	}
	var sent []proxyrulestest.GitHubCall
	for _, call := range r.Stand.Calls()[before:] {
		if call.Host != minter.Host {
			sent = append(sent, call)
		}
	}
	return sent
}

// requireStandNotSeen requires that no call of this method and path reached the stand. It first
// requires that the stand answered something, since a stand that answered nothing at all would
// read as a refusal that reached nothing.
func (r *policyRig) requireStandNotSeen(t *testing.T, what, method, path string) {
	t.Helper()
	calls := r.Stand.Calls()
	if len(calls) == 0 {
		t.Fatalf("%s: the stand answered nothing at all, so its silence proves nothing; a known call must reach it first", what)
	}
	for _, call := range calls {
		if call.Method == method && call.Path == path {
			t.Fatalf("%s reached the stand as %+v; a refused request reaches nothing", what, call)
		}
	}
}

// rigDirectory is a directory of this run's own as the conversion's gate reads groups
// (cedarsource.GroupReader): every group it holds is read whenever it is asked, so a read of them
// all has nothing to fetch and nothing to wait for.
type rigDirectory struct{ *groupstest.Directory }

func (rigDirectory) ReadAll(context.Context) {}

func (rigDirectory) WaitReads(context.Context) {}

// awaitStandCall is the stand's call of this method and path, read for the moment it takes the
// stand to record a call it has answered, and no longer: every caller of this holds its own answer
// already, and the proxy forwards before it answers, so a call that is not there now is one that
// will never come. Waiting for it to the test binary's budget starves every test after it.
func (r *policyRig) awaitStandCall(t *testing.T, method, path string) proxyrulestest.GitHubCall {
	t.Helper()
	call, seen := r.standCall(method, path)
	if !seen {
		t.Fatalf("the stand has no call of %s %s; it answered %d other calls, and the request this scenario sent was answered before it reached GitHub: %+v",
			method, path, len(r.Stand.Calls()), r.Stand.Calls())
	}
	return call
}

// putPolicy writes file as author, the way an owner writes a policy: proposed through the checked
// write path, approved by each owner the change waits for, and confirmed in the browser under a
// session signed in as the author. It answers the revision the change applied at.
func (r *policyRig) putPolicy(t *testing.T, author string, file policyfile.File) int64 {
	t.Helper()
	ctx := testwait.Context(t)
	r.signInAs(t, author)
	change, err := r.Writes.Propose(ctx, author, "command", file)
	if err != nil {
		t.Fatalf("propose a policy change as %s: %v", author, err)
	}
	for _, owner := range change.OwnersWaiting {
		approver := owner
		if _, group := strings.CutPrefix(owner, "group:"); group {
			approver = policyMember
		}
		r.signInAs(t, approver)
		if err := r.Writes.Approve(ctx, change.ID, approver, change.ReportHash); err != nil {
			t.Fatalf("approve the change as %s, for the owner %s it waits for: %v", approver, owner, err)
		}
	}
	r.signInAs(t, author)
	head, err := r.Writes.Confirm(ctx, change.ID, author, change.ReportHash)
	if err != nil {
		t.Fatalf("confirm the policy change as %s: %v", author, err)
	}
	return head.Revision
}

// addPolicies puts each policy by the credentials' owner and answers the revision they applied at:
// how a scenario adds the policies it names to the converted ones.
func (r *policyRig) addPolicies(t *testing.T, policies ...policyfile.Policy) int64 {
	t.Helper()
	return r.putPolicy(t, policyOwner, policyfile.File{Format: policyfile.Format, Policies: policies})
}

// signInAs signs login in to the page, as a person's sign-in there does, and makes that session
// the one the write path reads: Confirm and Approve act only under a session the store holds.
func (r *policyRig) signInAs(t *testing.T, login string) store.BrowserSessionRef {
	t.Helper()
	ref := store.BrowserSessionRef{Hash: sha256.Sum256([]byte(uuid.NewString())), Login: login}
	if err := r.Store.CreateBrowserSession(testwait.Context(t), store.BrowserSignIn{
		Hash: ref.Hash, Login: login, Expires: time.Now().Add(time.Hour),
		Account: store.IssuerSubject{Issuer: "https://accounts.google.com", Subject: "sub-" + login},
	}); err != nil {
		t.Fatalf("sign %s in to the page: %v", login, err)
	}
	r.signIn(ref)
	return ref
}

// The policies the scenarios below add to the converted ones. Every condition on an optional
// attribute is guarded by has in the same conjunction, as strict validation requires.
const (
	forbidWidgets = `forbid (principal, action == Action::"use", resource == Profile::"` + profileP + `") ` +
		`when { context.target has repository && context.target.repository == GitHubRepository::"` + widgets + `" };`
	forbidWidgetsOverflow = `forbid (principal, action == Action::"use", resource == Profile::"` + profileP + `") ` +
		`when { context.target has repository && context.target.repository == GitHubRepository::"` + widgets + `" && 9223372036854775807 + 1 > 0 };`
	forbidGadgets = `forbid (principal, action == Action::"use", resource == Profile::"` + profileP + `") ` +
		`when { context.target has repository && context.target.repository == GitHubRepository::"` + gadgets + `" };`
	forbidStatusWrite = `forbid (principal, action == Action::"use", resource == Profile::"` + profileP + `") ` +
		`when { context.target has requestType && context.target.requestType.contains("statuses:write") };`
	forbidCreateIssue = `forbid (principal, action == Action::"use", resource == Profile::"` + profileP + `") ` +
		`when { context.target has graphqlFields && context.target.graphqlFields.contains("createIssue") };`
	permitPersonWidgets = `@maxGrant("43200s")` + "\n" +
		`permit (principal, action == Action::"use", resource == Profile::"` + profileP + `") ` +
		`when { context.decision == "person" && (!context.session && context.lifetime <= duration("43200s")) } ` +
		`when { context.target has repository && context.target.repository == GitHubRepository::"` + widgets + `" };`

	// The two forbids of the requests that name no repository: one on every repository under the
	// account, which the owner-only route's target holds none of, and one on that route's path.
	forbidAccountRepositories = `forbid (principal, action == Action::"use", resource == Profile::"` + profileP + `") ` +
		`when { context.target has repository && context.target.repository in GitHubAccount::"` + standAccount + `" };`
	forbidOwnerPaths = `forbid (principal, action == Action::"use", resource == Profile::"` + profileP + `") ` +
		`when { !(context.target has repository) && context.target has path && context.target.path like "/orgs/*" };`
)

// The ids of the policies the scenarios add. They are a person's own, so none begins with the
// converter's prefix.
const (
	idForbidWidgets     = "widgets/no-writes"
	idForbidOverflow    = "widgets/overflow"
	idForbidGadgets     = "gadgets/none"
	idForbidType        = "widgets/no-status-writes"
	idForbidRootField   = "widgets/no-create-issue"
	idPersonWidgets     = "widgets/person-only"
	idForbidAccountRepo = "acme/no-repository-of-the-account"
	idForbidOwnerPaths  = "acme/no-owner-routes"
)

// convertedUseOf is the id of the converted use permit of a profile, which every allowed request of
// these scenarios is decided by.
func convertedUseOf(profile string) string {
	credential := appA
	if profile == profileQ {
		credential = appB
	}
	return "converted/" + credential + "/use/" + profile + "/1"
}

// policyText is the text of one policy of the head, without its closing semicolon, which a
// scenario puts back with a clause added.
func (r *policyRig) policyText(t *testing.T, id string) string {
	t.Helper()
	rows, err := store.ReadPolicyRows(testwait.Context(t), r.Store.Pool, r.head(t).Revision)
	if err != nil {
		t.Fatalf("read the head's rows: %v", err)
	}
	for _, row := range rows.Policies {
		if row.ID == id {
			return strings.TrimSuffix(strings.TrimSpace(row.Text), ";")
		}
	}
	t.Fatalf("the head holds no policy %s; it holds %d policies", id, len(rows.Policies))
	return ""
}

// excludeWidgetsFromAutomatic is P's converted permit with one clause more, which takes the
// repository out of the kind the grant was decided at while the person kind still admits it.
func (r *policyRig) excludeWidgetsFromAutomatic(t *testing.T) policyfile.Policy {
	t.Helper()
	return policyfile.Policy{ID: convertedUseOf(profileP), Text: r.policyText(t, convertedUseOf(profileP)) +
		"\n" + `unless { context.target has repository && context.target.repository == GitHubRepository::"` + widgets + `" };`}
}

// requireGrantReleases requires that the grant still releases its placeholder, in the slot its
// profile's form puts it: every scenario reads it before and after its request, since a refusal of
// one request ends no grant.
func (r *policyRig) requireGrantReleases(t *testing.T, s session, grantID, name string) {
	t.Helper()
	_, slots := r.release(t, s, grantID)
	slot := releaseSlot(name)
	if slots[name][slot] == "" {
		t.Fatalf("the grant %s of %s no longer releases its placeholder in the slot %s: %v", grantID, name, slot, slots)
	}
}

// releaseSlot is the slot a grant of name holds its placeholder in, by the form the fixture gives
// the profile: a profile whose value is installations holds one for each account, keyed by it,
// and one whose value is a bare token or the App's own token, and a plain token, holds the one
// value slot.
func releaseSlot(name string) string {
	switch name {
	case profileToken, profileApp, standToken, inlineUnmoved, inlineTagged:
		return requests.SlotValue
	default:
		return requests.GitHubSlot(standAccount)
	}
}

// TestRequestAllowedReachesStandWithRecord: a REST read the converted permit admits reaches the
// stand with P's token, and its record names the deciding permit and the revision Cipher read.
func TestRequestAllowedReachesStandWithRecord(t *testing.T) {
	t.Parallel()
	requestAllowedReachesStandWithRecord(t, policyRigOptions{})
}

// TestRequestAllowedReachesStandWithRecordInlineBlock is the same from a file that declares no
// kinds, whose profiles each carry their own proxy block, which the conversion moves into the row
// (ProfileRow.PrivateKind).
func TestRequestAllowedReachesStandWithRecordInlineBlock(t *testing.T) {
	t.Parallel()
	requestAllowedReachesStandWithRecord(t, policyRigOptions{inline: true})
}

func requestAllowedReachesStandWithRecord(t *testing.T, o policyRigOptions) {
	r := newPolicyRig(t, o)
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	r.requireGrantReleases(t, s, grantID, profileP)

	before := r.authCalls()
	status, body := r.through(t, password, held, proxyCall{path: readWidgets})
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200: %s", readWidgets, status, body)
	}
	r.requireAuthenticatedOnce(t, "an allowed request through the proxy", before, 0, 0)

	call := r.awaitStandCall(t, http.MethodGet, readWidgets)
	if !call.Minted || call.Installation != 7 {
		t.Fatalf("the stand answered %+v; want the token of the installation the grant names", call)
	}
	row := r.decisionOf(t, http.MethodGet, readWidgets)
	if !row.Allowed || row.Reason != "" || row.Profile != profileP || row.Kind != "automatic" {
		t.Fatalf("the record = %+v; want an allowed automatic decision on %s", row, profileP)
	}
	if !slices.Equal(row.Policies, []string{convertedUseOf(profileP)}) {
		t.Fatalf("the record names the policies %v, want the converted use permit alone", row.Policies)
	}
	if row.Revision != r.head(t).Revision || row.Route != "proxy" || !slices.Equal(row.Repositories, []string{widgets}) {
		t.Fatalf("the record = %+v; want route proxy at the head's revision on %s", row, widgets)
	}
	r.requireGrantReleases(t, s, grantID, profileP)
}

// TestRequestForbidOnOneRepository: with a forbid on P for acme/widgets, a write on that
// repository is refused with the body requireRefused reads and the same write on acme/gadgets
// reaches the stand.
func TestRequestForbidOnOneRepository(t *testing.T) {
	t.Parallel()
	requestForbidOnOneRepository(t, policyRigOptions{})
}

// TestRequestForbidOnOneRepositoryInlineBlock is the same from a file that declares no kinds.
func TestRequestForbidOnOneRepositoryInlineBlock(t *testing.T) {
	t.Parallel()
	requestForbidOnOneRepository(t, policyRigOptions{inline: true})
}

func requestForbidOnOneRepository(t *testing.T, o policyRigOptions) {
	r := newPolicyRig(t, o)
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	revision := r.addPolicies(t, policyfile.Policy{ID: idForbidWidgets, Text: forbidWidgets})

	status, body := r.through(t, password, held, proxyCall{method: http.MethodPost, path: writeWidgets, body: statusBody})
	read := requireRefused(t, "the write on "+widgets, status, body, "forbid")
	if !slices.Equal(read.Policies, []string{idForbidWidgets}) || !slices.Equal(read.Repositories, []string{widgets}) {
		t.Fatalf("the refusal = %+v; want the forbid and %s alone", read, widgets)
	}
	if !slices.Contains(read.RequestType, "statuses:write") {
		t.Fatalf("the refusal names the request type %v; want the row GitHub's table gives POST /repos/{owner}/{repo}/statuses/{sha}", read.RequestType)
	}
	if read.Revision != revision {
		t.Fatalf("the refusal names revision %d, want %d, the revision the test committed", read.Revision, revision)
	}
	if r.standSaw(http.MethodPost, writeWidgets) {
		t.Fatal("the refused write reached the stand; a refusal sends nothing to GitHub")
	}

	status, body = r.through(t, password, held, proxyCall{method: http.MethodPost, path: writeGadgets, body: statusBody})
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("POST %s = %d, want the stand's answer: the forbid names the other repository: %s", writeGadgets, status, body)
	}
	r.requireForwarded(t, "the write on "+gadgets, status, body, http.MethodPost, writeGadgets)
	r.requireGrantReleases(t, s, grantID, profileP)
}

// TestRequestEvaluationErrorRefuses: a forbid that saves under strict validation, does not apply
// to the grant's own check, and fails at evaluation for this request. The control forwards it.
func TestRequestEvaluationErrorRefuses(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	r.addPolicies(t, policyfile.Policy{ID: idForbidOverflow, Text: forbidWidgetsOverflow})
	r.requireGrantReleases(t, s, grantID, profileP)

	status, body := r.through(t, password, held, proxyCall{path: readWidgets})
	read := requireRefused(t, "the read under the overflowing forbid", status, body, "error")
	if !slices.Equal(read.Policies, []string{idForbidOverflow}) {
		t.Fatalf("the refusal names %v, want the policy whose evaluation failed", read.Policies)
	}
	if r.standSaw(http.MethodGet, readWidgets) {
		t.Fatal("the request reached the stand although its decision failed to evaluate")
	}
	row := r.decisionOf(t, http.MethodGet, readWidgets)
	if row.Allowed || row.Reason != "error" {
		t.Fatalf("the record = %+v; want a refusal recorded with the reason error", row)
	}
	r.requireGrantReleases(t, s, grantID, profileP)

	c := newPolicyRig(t, policyRigOptions{control: skipEvaluationErrors})
	cs := c.enrol(t, policyOwner)
	_, controlPassword, controlHeld, _ := c.under(t, cs, profileP)
	c.addPolicies(t, policyfile.Policy{ID: idForbidOverflow, Text: forbidWidgetsOverflow})
	if status, body := c.through(t, controlPassword, controlHeld, proxyCall{path: readWidgets}); status != http.StatusOK {
		t.Fatalf("the control that skips evaluation errors answered %d, want 200: it must forward the request this check requires to be refused: %s", status, body)
	}
}

// TestRequestDecidedAtGrantKind: the automatic permit no longer admits the repository and a person
// permit does, so a request under an automatic grant is refused naming no policy.
//
// Its control is the source mutant e2e-decided-at-every-kind.patch, which asks Cedar every kind
// and takes whichever admits. It cannot be a wrapper of the decision: the decider refuses a grant
// of no kind as an error before it asks Cedar anything (ghrequest/decide.go, Decide), so emptying
// the grant's kind from outside tests that refusal and not the kind check, and the kind check
// itself (authorize, a.Kind against req.Decision) is reached only from inside the package.
func TestRequestDecidedAtGrantKind(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	r.addPolicies(t, r.excludeWidgetsFromAutomatic(t), policyfile.Policy{ID: idPersonWidgets, Text: permitPersonWidgets})

	status, body := r.through(t, password, held, proxyCall{path: readWidgets})
	// The whole body on a difference: a refusal whose reason is error rather than none names the
	// policy whose evaluation failed, which is the one thing that says which of the two policies
	// this test adds is at fault.
	if reason := cipherReason(body); reason != "none" {
		t.Fatalf("the read whose person permit alone admits it = %d %s; want the reason none, and this body names the policy of the reason %q",
			status, body, reason)
	}
	read := requireRefused(t, "the read whose person permit alone admits it", status, body, "none")
	if len(read.Policies) != 0 {
		t.Fatalf("the refusal names %v; a none names no policy", read.Policies)
	}
	if r.standSaw(http.MethodGet, readWidgets) {
		t.Fatal("the request reached the stand under a permit of another kind than its grant's")
	}
	r.requireGrantReleases(t, s, grantID, profileP)
}

// TestRequestNoPermitIsNone: the automatic permit excludes every repository but acme/gadgets, so a
// read of acme/widgets is refused naming no policy.
func TestRequestNoPermitIsNone(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	r.addPolicies(t, policyfile.Policy{ID: convertedUseOf(profileP), Text: r.policyText(t, convertedUseOf(profileP)) +
		"\n" + `unless { context.target has repository && context.target.repository != GitHubRepository::"` + gadgets + `" };`})

	status, body := r.through(t, password, held, proxyCall{path: readWidgets})
	read := requireRefused(t, "the read the automatic permit excludes", status, body, "none")
	if len(read.Policies) != 0 {
		t.Fatalf("the refusal names %v; a none names no policy", read.Policies)
	}
	if r.standSaw(http.MethodGet, readWidgets) {
		t.Fatal("the request reached the stand with no permit admitting it")
	}
	r.requireGrantReleases(t, s, grantID, profileP)
}

// twoRepositoryQuery names acme/widgets and acme/gadgets in one operation, so the binder
// recognizes both.
const twoRepositoryQuery = `{"query": "query { widgets: repository(owner: \"acme\", name: \"widgets\") { id } ` +
	`gadgets: repository(owner: \"acme\", name: \"gadgets\") { id } }"}`

// TestRequestGraphQLEachRepository: a query naming both repositories is refused by a forbid naming
// only acme/gadgets, so every repository of one document is decided. The control asks for the first
// repository alone and forwards it.
func TestRequestGraphQLEachRepository(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	r.addPolicies(t, policyfile.Policy{ID: idForbidGadgets, Text: forbidGadgets})

	status, body := r.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: twoRepositoryQuery,
		headers: map[string]string{"Cipher-Repository": widgets},
	})
	read := requireRefused(t, "the query naming both repositories", status, body, "forbid")
	if !slices.Equal(read.Policies, []string{idForbidGadgets}) {
		t.Fatalf("the refusal names %v, want the forbid on %s", read.Policies, gadgets)
	}
	if !slices.Equal(read.Repositories, []string{gadgets, widgets}) {
		t.Fatalf("the refusal names the repositories %v, want both the document names", read.Repositories)
	}
	if r.standSaw(http.MethodPost, graphQLPath) {
		t.Fatal("the refused query reached the stand")
	}
	r.requireGrantReleases(t, s, grantID, profileP)

	c := newPolicyRig(t, policyRigOptions{control: firstRepositoryOnly})
	cs := c.enrol(t, policyOwner)
	_, controlPassword, controlHeld, _ := c.under(t, cs, profileP)
	c.addPolicies(t, policyfile.Policy{ID: idForbidGadgets, Text: forbidGadgets})
	if status, body := c.through(t, controlPassword, controlHeld, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: twoRepositoryQuery,
		headers: map[string]string{"Cipher-Repository": widgets},
	}); status != http.StatusOK {
		t.Fatalf("the control that asks for the first repository alone answered %d, want 200: it must forward the query this check requires to be refused: %s", status, body)
	}
}

// The document of two operations, and the same document naming the one GitHub runs.
const (
	twoOperationDocument   = `{"query": "query Read { repository(owner: \"acme\", name: \"widgets\") { id } } query Other { repository(owner: \"acme\", name: \"gadgets\") { id } }"}`
	namedOperationDocument = `{"query": "query Read { repository(owner: \"acme\", name: \"widgets\") { id } } query Other { repository(owner: \"acme\", name: \"gadgets\") { id } }", "operationName": "Read"}`
	aliasedMutation        = `{"query": "mutation { made: createIssue(input: {repositoryId: \"R_kgDOAAAAZQ\", title: \"t\"}) { clientMutationId } }"}`
	// singleQueryDocument holds one operation, a query, which is the one document a profile whose
	// allow admits GraphQL queries alone admits: the proxy refuses a document of two operations
	// under such a rule, whichever one it runs.
	singleQueryDocument = `{"query": "query Read { repository(owner: \"acme\", name: \"widgets\") { id } }"}`
)

// TestRequestUnreadableIsInvalid: a document Cipher cannot tell one operation of, and a path
// holding an encoded backslash, are invalid-request; the same document with an operationName is
// forwarded; and the document under P3, whose allow rows restrict GraphQL operations, is refused
// by the proxy itself and makes no decision.
func TestRequestUnreadableIsInvalid(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, slots := r.under(t, s, profileP, profileP3)
	heldP3 := holder(t, slots, profileP3)
	repository := map[string]string{"Cipher-Repository": widgets}

	status, body := r.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: twoOperationDocument, headers: repository,
	})
	read := requireRefused(t, "the document of two operations with no operationName", status, body, "invalid-request")
	if len(read.Policies) != 0 || len(read.Repositories) != 0 || len(read.RequestType) != 0 {
		t.Fatalf("the refusal = %+v; an invalid-request names no policy and carries empty repositories and request type", read)
	}

	status, body = r.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: namedOperationDocument, headers: repository,
	})
	if status != http.StatusOK {
		t.Fatalf("the same document with an operationName = %d, want 200: %s", status, body)
	}

	status, body = r.through(t, password, held, proxyCall{path: readWidgets + "/pulls%5C1"})
	requireRefused(t, "the path holding an encoded backslash", status, body, "invalid-request")
	if r.standSaw(http.MethodGet, readWidgets+"/pulls%5C1") {
		t.Fatal("the non-canonical path reached the stand")
	}

	status, body = r.through(t, password, heldP3, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: aliasedMutation, headers: repository,
	})
	if status != http.StatusForbidden {
		t.Fatalf("the mutation under %s = %d, want today's 403 by the proxy: %s", profileP3, status, body)
	}
	if cipherCode(body) == "GITHUB_REQUEST_NOT_ALLOWED" {
		t.Fatalf("the mutation under %s was refused by the decision; the proxy's own check of GraphQL operations answers first: %s", profileP3, body)
	}
	r.requireGrantReleases(t, s, grantID, profileP)

	// The control: a build that drops the proxy's own check of GraphQL operations, which forwards
	// the document P3's allow rows refuse.
	c := newPolicyRig(t, policyRigOptions{skipOperationCheck: true})
	cs := c.enrol(t, policyOwner)
	_, controlPassword, _, controlSlots := c.under(t, cs, profileP, profileP3)
	if status, body := c.through(t, controlPassword, placeholder(t, controlSlots, profileP3), proxyCall{
		method: http.MethodPost, path: graphQLPath, body: aliasedMutation, headers: repository,
	}); status == http.StatusForbidden {
		t.Fatalf("the control that drops the proxy's check of GraphQL operations refused the mutation (%s); it must forward what this check requires to be refused", body)
	}
}

// TestRequestGraphQLAliasedRootFieldForbid: a forbid on a root field matches the field's name, not
// the alias the document wrote it under. The control reads the alias and forwards the mutation.
func TestRequestGraphQLAliasedRootFieldForbid(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	r.addPolicies(t, policyfile.Policy{ID: idForbidRootField, Text: forbidCreateIssue})

	status, body := r.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: aliasedMutation,
		headers: map[string]string{"Cipher-Repository": widgets},
	})
	read := requireRefused(t, "the mutation whose root field a forbid names", status, body, "forbid")
	if !slices.Equal(read.Policies, []string{idForbidRootField}) {
		t.Fatalf("the refusal names %v, want the forbid on the root field", read.Policies)
	}
	r.requireGrantReleases(t, s, grantID, profileP)

	c := newPolicyRig(t, policyRigOptions{control: aliasRootFields("made")})
	cs := c.enrol(t, policyOwner)
	_, controlPassword, controlHeld, _ := c.under(t, cs, profileP)
	c.addPolicies(t, policyfile.Policy{ID: idForbidRootField, Text: forbidCreateIssue})
	status, body = c.through(t, controlPassword, controlHeld, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: aliasedMutation,
		headers: map[string]string{"Cipher-Repository": widgets},
	})
	if cipherReason(body) == "forbid" {
		t.Fatalf("the control that reads the alias refused the mutation %d %s with the reason forbid; it must not, since the forbid names the field and not the alias", status, body)
	}
	// And it must have served it: an answer that is no forbid refusal — a 500, a dropped tunnel —
	// would otherwise pass for the control this check needs.
	c.requireForwarded(t, "the mutation under the control that reads the alias", status, body, http.MethodPost, graphQLPath)
}

// TestRequestTypeForbid: a forbid on the request type refuses the write and leaves the read of the
// same repository alone. The control derives no request type and forwards the write.
func TestRequestTypeForbid(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	r.addPolicies(t, policyfile.Policy{ID: idForbidType, Text: forbidStatusWrite})

	status, body := r.through(t, password, held, proxyCall{method: http.MethodPost, path: writeWidgets, body: statusBody})
	read := requireRefused(t, "the commit-status write", status, body, "forbid")
	if !slices.Contains(read.RequestType, "statuses:write") {
		t.Fatalf("the refusal names the request type %v, want statuses:write", read.RequestType)
	}
	if r.standSaw(http.MethodPost, writeWidgets) {
		t.Fatal("the refused write reached the stand")
	}

	status, body = r.through(t, password, held, proxyCall{path: pullOfWidgets})
	r.requireForwarded(t, "the read of the same repository", status, body, http.MethodGet, pullOfWidgets)
	r.requireGrantReleases(t, s, grantID, profileP)

	c := newPolicyRig(t, policyRigOptions{control: noRequestType})
	cs := c.enrol(t, policyOwner)
	_, controlPassword, controlHeld, _ := c.under(t, cs, profileP)
	c.addPolicies(t, policyfile.Policy{ID: idForbidType, Text: forbidStatusWrite})
	if status, body := c.through(t, controlPassword, controlHeld, proxyCall{
		method: http.MethodPost, path: writeWidgets, body: statusBody,
	}); status == http.StatusForbidden && cipherReason(body) == "forbid" {
		t.Fatalf("the control that derives no request type refused the write: %s; it must forward the request this check requires to be refused", body)
	}
}

// TestRequestErrorBeforeForbid: a request that both the failing forbid of
// TestRequestEvaluationErrorRefuses and the forbid of TestRequestForbidOnOneRepository match is
// refused with the reason error, which comes first.
func TestRequestErrorBeforeForbid(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	r.addPolicies(t,
		policyfile.Policy{ID: idForbidOverflow, Text: forbidWidgetsOverflow},
		policyfile.Policy{ID: idForbidWidgets, Text: forbidWidgets})

	status, body := r.through(t, password, held, proxyCall{method: http.MethodPost, path: writeWidgets, body: statusBody})
	read := requireRefused(t, "the write both forbids match", status, body, "error")
	if !slices.Equal(read.Policies, []string{idForbidOverflow}) {
		t.Fatalf("the refusal names %v, want the failing policy alone: a refusal names the policies of its own reason", read.Policies)
	}
	r.requireGrantReleases(t, s, grantID, profileP)
}

// TestRequestDecisionUsesOneRevision: a revision committed between the answers for the two
// repositories of one document does not reach that document's decision.
func TestRequestDecisionUsesOneRevision(t *testing.T) {
	t.Parallel()
	var r *policyRig
	committing := make(chan string, 4)
	r = newPolicyRig(t, policyRigOptions{afterAnswer: func(repository string) {
		if repository != widgets {
			return
		}
		select {
		case committing <- repository:
			r.addPolicies(t, policyfile.Policy{ID: idForbidGadgets, Text: forbidGadgets})
		default:
		}
	}})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	first := r.head(t).Revision

	status, body := r.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: twoRepositoryQuery,
		headers: map[string]string{"Cipher-Repository": widgets},
	})
	if status != http.StatusOK {
		t.Fatalf("the query = %d, want 200: a revision committed while it is decided does not reach it: %s", status, body)
	}
	if len(committing) == 0 {
		t.Fatal("the hook committed no revision between the two answers; the scenario proves nothing without it")
	}
	r.awaitStandCall(t, http.MethodPost, graphQLPath)
	row := r.decisionOf(t, http.MethodPost, graphQLPath)
	if row.Revision != first {
		t.Fatalf("the record names revision %d, want %d, the one revision the decision read", row.Revision, first)
	}
	if r.head(t).Revision == first {
		t.Fatal("the test's own hook committed nothing; the head must have moved for this scenario to mean anything")
	}
	r.requireGrantReleases(t, s, grantID, profileP)

	// The control: a build that reads the head again for each repository, so the revision this
	// test's hook commits between the two answers reaches the second one and refuses it.
	var c *policyRig
	controlCommitting := make(chan string, 4)
	c = newPolicyRig(t, policyRigOptions{readRevisionPerRepository: true, afterAnswer: func(repository string) {
		if repository != widgets {
			return
		}
		select {
		case controlCommitting <- repository:
			c.addPolicies(t, policyfile.Policy{ID: idForbidGadgets, Text: forbidGadgets})
		default:
		}
	}})
	cs := c.enrol(t, policyOwner)
	_, controlPassword, controlHeld, _ := c.under(t, cs, profileP)
	controlFirst := c.head(t).Revision
	if status, body := c.through(t, controlPassword, controlHeld, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: twoRepositoryQuery,
		headers: map[string]string{"Cipher-Repository": widgets},
	}); status == http.StatusOK {
		t.Fatalf("the control that reads the revision again for each repository served the query (%s); it must refuse what this check requires to be served", body)
	}
	if len(controlCommitting) == 0 || c.head(t).Revision == controlFirst {
		t.Fatal("the control committed no revision between the two answers, so its refusal is of something else")
	}
}

// TestRequestNeverServedThroughOtherProfile: a refused request is tried under no other profile.
// After the forbid on P for acme/widgets, no request reaches the stand with the token of P2 or Q,
// which the session holds grants of as well.
func TestRequestNeverServedThroughOtherProfile(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, slots := r.under(t, s, profileP, profileP2, profileQ)
	for _, name := range []string{profileP2, profileQ} {
		if slots[name][requests.GitHubSlot(standAccount)] == "" {
			t.Fatalf("the release holds no %s slot of %s; the scenario needs a grant of it", requests.GitHubSlot(standAccount), name)
		}
	}
	r.addPolicies(t, policyfile.Policy{ID: idForbidWidgets, Text: forbidWidgets})

	status, body := r.through(t, password, held, proxyCall{method: http.MethodPost, path: writeWidgets, body: statusBody})
	requireRefused(t, "the write on "+widgets, status, body, "forbid")
	for _, call := range r.Stand.Calls() {
		if call.Method == http.MethodPost && call.Path == writeWidgets {
			t.Fatalf("the refused write reached the stand as %+v; after a refusal nothing is tried through another profile or App", call)
		}
	}
	r.requireGrantReleases(t, s, grantID, profileP)

	// The control: a build that tries another held profile of the same App after a refusal. It
	// serves the write through P2, whose token the stand then records.
	c := newPolicyRig(t, policyRigOptions{retryRefused: func(string) string { return profileP2 }})
	cs := c.enrol(t, policyOwner)
	_, controlPassword, controlHeld, _ := c.under(t, cs, profileP, profileP2, profileQ)
	c.addPolicies(t, policyfile.Policy{ID: idForbidWidgets, Text: forbidWidgets})
	if status, body := c.through(t, controlPassword, controlHeld, proxyCall{
		method: http.MethodPost, path: writeWidgets, body: statusBody,
	}); cipherCode(body) == "GITHUB_REQUEST_NOT_ALLOWED" {
		t.Fatalf("the control that retries on another held profile refused the write (%d %s); it must serve what this check requires to be refused", status, body)
	}
	if !c.standSaw(http.MethodPost, writeWidgets) {
		t.Fatal("the control that retries on another held profile sent nothing to the stand; without that call it shows nothing")
	}
}

// TestRefusalKeepsTheGrant requires that a refused request leaves the grant live: the same grant
// carries an allowed request after it.
func TestRefusalKeepsTheGrant(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	r.addPolicies(t, policyfile.Policy{ID: idForbidWidgets, Text: forbidWidgets})

	status, body := r.through(t, password, held, proxyCall{method: http.MethodPost, path: writeWidgets, body: statusBody})
	requireRefused(t, "the write on "+widgets, status, body, "forbid")
	if status, body := r.through(t, password, held, proxyCall{path: readGadgets}); status != http.StatusOK {
		t.Fatalf("the read after the refusal = %d, want 200: a refusal ends no grant: %s", status, body)
	}
	r.requireGrantReleases(t, s, grantID, profileP)
}

// TestNoRepositoryRequestsKeepTodaysAnswers: the three requests that name no repository keep the
// answers they have before the conversion, a forbid on the account's repositories leaves the
// owner-only route alone, and a forbid on the path refuses it. Each of the three controls fails the
// check.
func TestNoRepositoryRequestsKeepTodaysAnswers(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)

	status, body := r.through(t, password, held, proxyCall{path: runnersOfAcme})
	r.requireForwarded(t, "GET "+runnersOfAcme, status, body, http.MethodGet, runnersOfAcme)
	for _, path := range []string{"/user", "/search/issues?q=is:open"} {
		status, body := r.through(t, password, held, proxyCall{path: path})
		// The proxy's own refusal of a request that names no account is plain text, not the JSON
		// body a decision writes, so this reads the words it answers rather than a code.
		if status != http.StatusBadRequest || !strings.Contains(string(body), "names no repository") {
			t.Fatalf("GET %s = %d %s, want the proxy's own 400 naming no repository, as today", path, status, body)
		}
	}

	r.addPolicies(t, policyfile.Policy{ID: idForbidAccountRepo, Text: forbidAccountRepositories})
	before := len(r.Stand.Calls())
	status, body = r.through(t, password, held, proxyCall{path: runnersOfAcme})
	r.requireForwarded(t, "GET "+runnersOfAcme+" under the forbid on the account's repositories",
		status, body, http.MethodGet, runnersOfAcme)
	if sent := r.requestsSince(t, before); len(sent) == 0 {
		t.Fatalf("GET %s under that forbid made no call of its own on the stand, so nothing here says it was served", runnersOfAcme)
	}

	revision := r.addPolicies(t, policyfile.Policy{ID: idForbidOwnerPaths, Text: forbidOwnerPaths})
	status, body = r.through(t, password, held, proxyCall{path: runnersOfAcme})
	read := requireRefused(t, "the owner-only route under the path forbid", status, body, "forbid")
	if !slices.Equal(read.Policies, []string{idForbidOwnerPaths}) || read.Revision != revision {
		t.Fatalf("the refusal = %+v; want the path forbid at revision %d", read, revision)
	}
	if len(read.Repositories) != 0 {
		t.Fatalf("the refusal names the repositories %v; the request names none", read.Repositories)
	}
	r.requireGrantReleases(t, s, grantID, profileP)

	for _, row := range []struct {
		what    string
		control func(requestDecider) requestDecider
		policy  policyfile.Policy
		refused bool
	}{
		{what: "a build that makes a repository under the account from the organization name",
			control: accountAsRepository, policy: policyfile.Policy{ID: idForbidAccountRepo, Text: forbidAccountRepositories}, refused: true},
		{what: "a build that refuses each request with no repository",
			control: refuseWithoutRepository, policy: policyfile.Policy{ID: idForbidAccountRepo, Text: forbidAccountRepositories}, refused: true},
		{what: "a build that skips Cedar for a request with no repository",
			control: skipWithoutRepository, policy: policyfile.Policy{ID: idForbidOwnerPaths, Text: forbidOwnerPaths}, refused: false},
	} {
		t.Run(row.what, func(t *testing.T) {
			c := newPolicyRig(t, policyRigOptions{control: row.control})
			cs := c.enrol(t, policyOwner)
			_, controlPassword, controlHeld, _ := c.under(t, cs, profileP)
			c.addPolicies(t, row.policy)
			status, body := c.through(t, controlPassword, controlHeld, proxyCall{path: runnersOfAcme})
			cipherRefused := status == http.StatusForbidden && cipherCode(body) == "GITHUB_REQUEST_NOT_ALLOWED"
			if cipherRefused != row.refused {
				t.Fatalf("%s answered %d %s; it must %s the request, which is how it fails this check",
					row.what, status, body, map[bool]string{true: "refuse", false: "forward"}[row.refused])
			}
		})
	}
}

// TestRestrictedMemberRefusedBeforeCedar requires that a restricted member's request is refused by
// the proxy's connection check, with no decision made and no record written. The refusal is the
// proxy's 407 to the CONNECT, which a proxy that is down or refusing every connection would also
// fail a request with, so the test then sends an unrestricted member's read through the same proxy
// and requires it to reach the stand.
func TestRestrictedMemberRefusedBeforeCedar(t *testing.T) {
	t.Parallel()
	const benToken, benTokenValue = "BEN_TOKEN", "a-personal-token-of-ben"
	r := newPolicyRig(t, policyRigOptions{
		members: map[string]string{policyOwner: projectaccess.MemberFull, policyMember: projectaccess.MemberFull},
		// Ben's own token, which his own session is granted at once, is the unrestricted member's
		// read after the refusal.
		secrets:        []memory.Secret{policytest.Proxied(policytest.Secret(benToken, policyMember, policy.TierAgent, benTokenValue), "github")},
		personalTokens: map[string][]string{benTokenValue: {widgets}},
	})
	// One session, of the person the credential's own permit admits at the automatic kind: a
	// grant of P to anyone else waits for approval, so a second person's session could not carry
	// the allowed request this check needs before the flip.
	s := r.enrol(t, policyOwner)
	_, password, held, _ := r.under(t, s, profileP)
	status, body := r.through(t, password, held, proxyCall{path: readWidgets})
	r.requireForwarded(t, "this session's read while its person is a full member", status, body, http.MethodGet, readWidgets)
	r.decisionOf(t, http.MethodGet, readWidgets)

	r.dispatch.SetMemberKind(policyOwner, projectaccess.MemberRestricted)
	// The connection read asks Dispatch whether the person is restricted on every connection, from
	// projectaccess's answer cached for CacheTTL, thirty seconds (projectaccess.MemberKind), and the
	// read above put her full answer in that cache. A demotion bites when that answer ages out, so
	// the broker is given a client whose cache holds nothing, as requests' own demotion tests do,
	// and the next connection asks Dispatch.
	asking := projectaccess.New(r.dispatch.URL, r.dispatch.Account, nil)
	asking.Keep(r.Store, slog.Default(), metrics.New())
	r.Machine.Projects = asking

	before := len(r.Stand.Calls())
	// A path no earlier request of this test recorded, so the absent record below is this
	// request's own. The CONNECT's own answer is read from the transport, since a refused CONNECT
	// reaches the client as an error and not as a response.
	connect := 0
	client := r.client(password)
	client.Transport.(*http.Transport).OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, answer *http.Response) error {
		connect = answer.StatusCode
		return nil
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "https://"+gitHubAPIHost+keysOfWidgets, nil)
	if err != nil {
		t.Fatalf("build the restricted member's read: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+held)
	if answer, err := client.Do(request); err == nil {
		_ = answer.Body.Close()
		t.Fatalf("the restricted member's read was answered %d; the connection check refuses its CONNECT", answer.StatusCode)
	}
	if connect != http.StatusProxyAuthRequired {
		t.Fatalf("the proxy answered the restricted member's CONNECT %d; want 407, the connection check's refusal of an ended grant", connect)
	}
	if sent := r.requestsSince(t, before); len(sent) != 0 {
		t.Fatalf("the restricted member's read reached the stand: %+v", sent)
	}
	r.requireNoDecision(t, "the restricted member's read", http.MethodGet, keysOfWidgets)

	// The same proxy carries an unrestricted member's read after it.
	ben := r.enrol(t, policyMember)
	benGrant := r.grant(t, ben, benToken)
	benPassword, benSlots := r.release(t, ben, benGrant)
	before = len(r.Stand.Calls())
	status, body = r.through(t, benPassword, placeholder(t, benSlots, benToken), proxyCall{path: readWidgets})
	if status != http.StatusOK {
		t.Fatalf("an unrestricted member's read after the refusal = %d %s; want the stand's 200 through the same proxy", status, body)
	}
	sent := r.requestsSince(t, before)
	if token := sha256.Sum256([]byte(benTokenValue)); len(sent) != 1 || sent[0].Path != readWidgets || sent[0].TokenSHA256 != fmt.Sprintf("%x", token) {
		t.Fatalf("an unrestricted member's read put %+v on the stand; want that read, under his own token", sent)
	}
}

// TestGitHostRequestDecided requires that a request to GitHub's git host is decided as one to the
// API host is: under the forbid on acme/widgets its push is refused and nothing reaches the stand,
// while the same request on acme/gadgets is served. The control decides the API host's requests
// alone and forwards the first.
func TestGitHostRequestDecided(t *testing.T) {
	t.Parallel()
	gitHostRequestDecided(t, policyRigOptions{})
}

// TestGitHostRequestDecidedInlineBlock is the same from a file that declares no kinds, whose
// profiles each carry their own proxy block, which the conversion moves into the row
// (ProfileRow.PrivateKind).
func TestGitHostRequestDecidedInlineBlock(t *testing.T) {
	t.Parallel()
	gitHostRequestDecided(t, policyRigOptions{inline: true})
}

func gitHostRequestDecided(t *testing.T, o policyRigOptions) {
	const refs = "/acme/widgets.git/info/refs?service=git-receive-pack"
	const otherRefs = "/acme/gadgets.git/info/refs?service=git-receive-pack"
	r := newPolicyRig(t, o)
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	r.addPolicies(t, policyfile.Policy{ID: idForbidWidgets, Text: forbidWidgets})

	status, body := r.through(t, password, held, proxyCall{host: gitHubGitHost, path: refs})
	requireRefused(t, "the push on "+widgets, status, body, "forbid")
	if r.standSaw(http.MethodGet, "/acme/widgets.git/info/refs") {
		t.Fatal("the refused git request reached the stand, which serves that route")
	}
	status, body = r.through(t, password, held, proxyCall{host: gitHubGitHost, path: otherRefs})
	r.requireForwarded(t, "the same request on "+gadgets, status, body, http.MethodGet, "/acme/gadgets.git/info/refs")
	if row := r.decisionOf(t, http.MethodGet, "/acme/gadgets.git/info/refs"); row.APIHost || row.Host != gitHubGitHost {
		t.Fatalf("the git host's record = %+v; want its own host and api_host false", row)
	}
	r.requireGrantReleases(t, s, grantID, profileP)

	control := o
	control.control = apiHostOnly
	c := newPolicyRig(t, control)
	cs := c.enrol(t, policyOwner)
	_, controlPassword, controlHeld, _ := c.under(t, cs, profileP)
	c.addPolicies(t, policyfile.Policy{ID: idForbidWidgets, Text: forbidWidgets})
	if status, body := c.through(t, controlPassword, controlHeld, proxyCall{host: gitHubGitHost, path: refs}); status == http.StatusForbidden &&
		cipherCode(body) == "GITHUB_REQUEST_NOT_ALLOWED" {
		t.Fatalf("the control that decides the API host's requests alone refused the push: %s; it must forward what this check requires to be refused", body)
	}
}

// TestRecordHoldsEveryInput requires that a decided request's row holds every input the decision
// read, and that the store answers it as a replayable case.
func TestRecordHoldsEveryInput(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	_, password, held, _ := r.under(t, s, profileP)

	if status, body := r.through(t, password, held, proxyCall{path: keysOfWidgets}); status != http.StatusOK {
		t.Fatalf("the read = %d, want 200: %s", status, body)
	}
	row := r.decisionOf(t, http.MethodGet, keysOfWidgets)
	if row.Host != gitHubAPIHost || !row.APIHost || row.Kind != "automatic" || row.Profile != profileP || row.Principal == "" {
		t.Fatalf("the record = %+v; want the API host, the kind, the profile and the principal the request was decided with", row)
	}
	if !slices.Contains(row.RequestType, "administration:read") {
		t.Fatalf("the record names the request type %v; want the row GitHub's table gives the endpoint", row.RequestType)
	}
	cases, err := r.Store.RequestDecisionCases(testwait.Context(t), time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("read the decision cases: %v", err)
	}
	if len(cases) == 0 {
		t.Fatal("the store answers no replayable case for a decided request")
	}
}

// profileApp is a profile of credential A whose value is app: the App's own token, which the proxy
// binds to no installation, so no request under it is decided of its own.
const (
	profileApp      = "WIDGETS_APP_TOKEN"
	profileAppEntry = `{"name": "` + profileApp + `", "source": "` + appA + `", ` +
		`"github": {"value": "app", "accounts": ["` + standAccount + `"], "permissions": {"metadata": "read"}}}`
)

// placeholder is the placeholder the grant holds for name, read from the slots the release
// actually carries rather than from a slot name written here: a profile whose value is
// installations holds one slot for each account, and one whose value is a token or the App's own
// holds the single value slot.
func placeholder(t *testing.T, slots map[string]map[string]string, name string) string {
	t.Helper()
	held := slots[name]
	if account := held[requests.GitHubSlot(standAccount)]; account != "" {
		return account
	}
	if value := held[requests.SlotValue]; value != "" {
		return value
	}
	t.Fatalf("the release of %s carries no placeholder this check can send: %v", name, held)
	return ""
}

// TestAppValueProfileGetsNoRequestDecision requires that a request under a profile whose value is
// app gets today's answer and writes no decision record: its grant decides it, as today. It is the
// one form the decision leaves alone, and TestEachBoundProfileFormIsDecided holds the two it does
// not, so a grant-only case and a per-request decision are never read as one.
func TestAppValueProfileGetsNoRequestDecision(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{profiles: []string{
		profilePEntry, profileP2Entry, profileP3Entry, profileQEntry, profileAppEntry,
	}})
	s := r.enrol(t, policyOwner)
	grantID, password, _, slots := r.under(t, s, profileP, profileApp)

	// A decided request first, so an absent record is told apart from a writer that wrote nothing.
	if status, body := r.through(t, password, placeholder(t, slots, profileP), proxyCall{path: readWidgets}); status != http.StatusOK {
		t.Fatalf("the read under %s = %d, want 200: %s", profileP, status, body)
	}
	r.decisionOf(t, http.MethodGet, readWidgets)

	from := r.mark()
	status, body := r.through(t, password, placeholder(t, slots, profileApp), proxyCall{path: "/app"})
	if status != http.StatusOK {
		t.Fatalf("GET /app under %s = %d, want today's answer: %s", profileApp, status, body)
	}
	r.requireReachedWithAppToken(t, "the App's own read", from, status, body, http.MethodGet, "/app")
	r.requireNoDecision(t, "a request under a profile whose value is app", http.MethodGet, "/app")
	r.requireGrantReleases(t, s, grantID, profileApp)
}

// TestRequestRepositoriesOfWholeDocument requires that the repositories of a document's other
// operation are decided too: with a forbid on acme/gadgets, a document whose run operation names
// only acme/widgets is refused.
func TestRequestRepositoriesOfWholeDocument(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	repository := map[string]string{"Cipher-Repository": widgets}

	status, body := r.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: namedOperationDocument, headers: repository,
	})
	if status != http.StatusOK {
		t.Fatalf("the document before the forbid = %d, want 200: %s", status, body)
	}
	r.addPolicies(t, policyfile.Policy{ID: idForbidGadgets, Text: forbidGadgets})

	status, body = r.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: namedOperationDocument, headers: repository,
	})
	read := requireRefused(t, "the document whose other operation names "+gadgets, status, body, "forbid")
	if !slices.Equal(read.Policies, []string{idForbidGadgets}) {
		t.Fatalf("the refusal names %v, want the forbid on %s", read.Policies, gadgets)
	}
	if !slices.Contains(read.Repositories, gadgets) {
		t.Fatalf("the refusal names the repositories %v; the document's other operation names %s", read.Repositories, gadgets)
	}
	r.requireGrantReleases(t, s, grantID, profileP)
}

// TestEventSubscriptionDecided requires that an event-subscription create is decided on the
// repository its resource_url names: the create on the repository no forbid covers arrives at the
// subscriptions route of the stand and at no other, and the create on the forbidden one is refused
// with nothing arriving at all.
//
// The resource_url is a pull request's, which is the one form the binder reads
// (proxy.resourceURLName and pullRequestOf): a resource_url of any other shape is refused 400
// GITHUB_ACCOUNT_UNNAMED before any forward, which is a refusal of the body and says nothing about
// the decision.
func TestEventSubscriptionDecided(t *testing.T) {
	t.Parallel()
	const subscriptions = "/event-subscriptions"
	create := func(repository string) string {
		return `{"resource_url": "https://` + gitHubGitHost + `/` + repository + `/pull/1", "events": ["push"]}`
	}
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)

	before := len(r.Stand.Calls())
	status, body := r.through(t, password, held, proxyCall{method: http.MethodPost, path: subscriptions, body: create(gadgets)})
	r.requireForwarded(t, "a subscription create on "+gadgets, status, body, http.MethodPost, subscriptions)
	// The control of the arrival itself: a build that forwarded the create to another route would
	// put a call on the stand that is not this one, and this requires the one call it sent to be
	// the subscriptions create, answered as made, so no other call can satisfy it. The broker's own
	// mint of the installation token reaches the stand too, at the minter's address, and is not a
	// call the create sent.
	made := r.requestsSince(t, before)
	if len(made) != 1 || made[0].Host != gitHubAPIHost || made[0].Method != http.MethodPost || made[0].Path != subscriptions {
		t.Fatalf("the create on %s put %+v on the stand; want exactly one call, POST %s on %s", gadgets, made, subscriptions, gitHubAPIHost)
	}
	if made[0].Status != http.StatusCreated || made[0].EventSubscription == "" || !made[0].Minted {
		t.Fatalf("the stand answered the create as %+v; want it made, 201 with a subscription id, under a token the broker minted", made[0])
	}
	r.addPolicies(t, policyfile.Policy{ID: idForbidWidgets, Text: forbidWidgets})

	before = len(r.Stand.Calls())
	status, body = r.through(t, password, held, proxyCall{method: http.MethodPost, path: subscriptions, body: create(widgets)})
	requireRefused(t, "a subscription create on "+widgets, status, body, "forbid")
	if made := r.requestsSince(t, before); len(made) != 0 {
		t.Fatalf("the refused subscription create reached the stand: %+v", made)
	}
	r.requireGrantReleases(t, s, grantID, profileP)
}

// TestGraphQLSubscriptionAndOversizeInvalid requires that an operation Cipher cannot decide, a
// subscription or a body it did not read, is refused invalid-request.
func TestGraphQLSubscriptionAndOversizeInvalid(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	grantID, password, held, _ := r.under(t, s, profileP)
	repository := map[string]string{"Cipher-Repository": widgets}

	// The readable query first: the two refusals below are of the operation and the body, not of
	// every document.
	if status, body := r.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: twoRepositoryQuery, headers: repository,
	}); status != http.StatusOK {
		t.Fatalf("the readable query = %d, want 200: %s", status, body)
	}

	subscription := `{"query": "subscription { repository(owner: \"acme\", name: \"widgets\") { id } }"}`
	status, body := r.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: subscription, headers: repository,
	})
	requireRefused(t, "a subscription operation", status, body, "invalid-request")

	// A body the proxy does not read: past any bound it holds a document under.
	oversize := `{"query": "query { repository(owner: \"acme\", name: \"widgets\") { id } }", "variables": {"padding": "` +
		strings.Repeat("p", 8<<20) + `"}}`
	status, body = r.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: oversize, headers: repository,
	})
	requireRefused(t, "a document over the body the proxy reads", status, body, "invalid-request")
	r.requireGrantReleases(t, s, grantID, profileP)
}

// profileToken is a profile of credential A whose value is a bare installation token. Its release
// is already bound: the installation is fixed when the grant is released and recorded at the value
// slot, so the proxy chooses nothing for each request and gives it no decision of its own. It is
// the middle of the three forms these tests hold apart, between the installations form, which the
// proxy binds for each request and which is decided, and the App's own JSON Web Token, which its
// grant carries alone (TestAppValueProfileGetsNoRequestDecision).
const (
	profileToken      = "WIDGETS_TOKEN"
	profileTokenEntry = `{"name": "` + profileToken + `", "source": "` + appToken + `", ` +
		`"github": {"value": "token", "accounts": ["` + standAccount + `"], ` +
		`"permissions": {"contents": "read", "metadata": "read"}}, ` +
		`"allow": [{"method": "GET", "pathPrefix": "/repos/"}]}`

	idForbidTokenProfile = "widgets/no-token-reads"
	forbidTokenProfile   = `forbid (principal, action == Action::"use", resource == Profile::"` + profileToken + `") ` +
		`when { context.target has repository && context.target.repository == GitHubRepository::"` + widgets + `" };`
)

// allProfileForms is the profiles file of the three forms, so each test of one of them is run with
// the other two loaded and none of the three can be read as the others.
var allProfileForms = []string{
	profilePEntry, profileP2Entry, profileP3Entry, profileQEntry, profileTokenEntry, profileAppEntry,
}

// TestEachBoundProfileFormObserved observes each of the two forms a release carries an
// installation in, with the other forms loaded beside it. The installations form, which the proxy
// binds for each request, is decided: its read is recorded, and a forbid on it refuses the same
// read with nothing reaching the stand. The bare installation token is a release already bound
// before any request, so it is not decided: its read reaches the stand, no decision record is
// written, and a forbid on that profile changes nothing, which is the assertion that pins the
// boundary and would catch the decision widened onto pre-bound releases.
//
// The third form, the App's own JSON Web Token, is carried by its grant alone and is held by
// TestAppValueProfileGetsNoRequestDecision. The three are written apart so that no two of them are
// read as one case.
func TestEachBoundProfileFormObserved(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		what, profile, policy, text, slot string
		decided                           bool
	}{
		{
			what: "a profile whose value is installations, which is decided", profile: profileP,
			policy: idForbidWidgets, text: forbidWidgets, slot: requests.GitHubSlot(standAccount), decided: true,
		},
		{
			what: "a profile whose value is a bare installation token, which is not decided", profile: profileToken,
			policy: idForbidTokenProfile, text: forbidTokenProfile, slot: requests.SlotValue, decided: false,
		},
	} {
		t.Run(row.what, func(t *testing.T) {
			t.Parallel()
			r := newPolicyRig(t, policyRigOptions{profiles: allProfileForms})
			s := r.enrol(t, policyOwner)
			names := []string{row.profile}
			if row.profile != profileP {
				names = append(names, profileP)
			}
			grantID, password, _, slots := r.under(t, s, names...)
			if slots[row.profile][row.slot] == "" || len(slots[row.profile]) != 1 {
				t.Fatalf("%s releases the slots %v, want its placeholder in %s alone, and nothing moves a bare token to a slot of an account",
					row.profile, slots[row.profile], row.slot)
			}
			held := placeholder(t, slots, row.profile)

			if !row.decided {
				// A decided request of the installations form first, so an absent record below is
				// told apart from a writer that wrote nothing at all.
				if status, body := r.through(t, password, placeholder(t, slots, profileP), proxyCall{path: readGadgets}); status != http.StatusOK {
					t.Fatalf("the read under %s = %d, want 200: %s", profileP, status, body)
				}
				r.decisionOf(t, http.MethodGet, readGadgets)
			}

			status, body := r.through(t, password, held, proxyCall{path: readWidgets})
			if status != http.StatusOK {
				t.Fatalf("the read under %s = %d, want 200 before any forbid: %s", row.profile, status, body)
			}
			call := r.requireReached(t, "the read under "+row.profile, gitHubAPIHost, http.MethodGet, readWidgets)
			if !call.Minted || call.Installation != 7 {
				t.Fatalf("the read under %s reached the stand as %+v; want the token of the installation its release names", row.profile, call)
			}
			if row.decided {
				if decided := r.decisionOf(t, http.MethodGet, readWidgets); !decided.Allowed || decided.Profile != row.profile {
					t.Fatalf("the record = %+v; the proxy binds this profile for each request, so each is decided on it", decided)
				}
			} else {
				r.requireNoDecision(t, "a read under a pre-bound token profile", http.MethodGet, readWidgets)
			}
			r.requireGrantReleases(t, s, grantID, row.profile)

			revision := r.addPolicies(t, policyfile.Policy{ID: row.policy, Text: row.text})
			before := len(r.Stand.Calls())
			status, body = r.through(t, password, held, proxyCall{path: readWidgets})
			if !row.decided {
				r.requireForwarded(t, "the same read under "+row.profile+" with a forbid on it", status, body, http.MethodGet, readWidgets)
				if sent := r.requestsSince(t, before); len(sent) == 0 {
					t.Fatal("the read after the forbid made no call of its own on the stand, so this observation cannot say what the forbid did")
				}
				r.requireNoDecision(t, "a read under a pre-bound token profile with a forbid on it", http.MethodGet, readWidgets)
				r.requireGrantReleases(t, s, grantID, row.profile)
				return
			}
			read := requireRefused(t, "the read under "+row.profile+" with its forbid", status, body, "forbid")
			if !slices.Equal(read.Policies, []string{row.policy}) || read.Revision != revision {
				t.Fatalf("the refusal = %+v; want the forbid on %s at revision %d", read, row.profile, revision)
			}
			if sent := r.requestsSince(t, before); len(sent) != 0 {
				t.Fatalf("the refused read reached the stand: %+v; on a denial nothing is sent to GitHub, which the status alone cannot show", sent)
			}
			r.requireRefusalBesideAllowed(t, row.profile, row.policy, revision, http.MethodGet, readWidgets)
			r.requireGrantReleases(t, s, grantID, row.profile)
		})
	}
}

// requireRefusalBesideAllowed requires the record of a refused request and of the allowed one of
// the same method, path and profile before it, each found by what it says and each the only one
// of its kind: the refusal names the forbid and the revision it was decided at.
func (r *policyRig) requireRefusalBesideAllowed(t *testing.T, profile, forbid string, revision int64, method, path string) {
	t.Helper()
	r.oneDecision(t, fmt.Sprintf("the refusal of %s %s under %s", method, path, profile), func(row decisionRow) bool {
		return !row.Allowed && row.Reason == "forbid" && row.Profile == profile && row.Method == method && row.Path == path &&
			row.Revision == revision && slices.Equal(row.Policies, []string{forbid})
	})
	r.oneDecision(t, fmt.Sprintf("the allowed %s %s under %s before the forbid", method, path, profile), func(row decisionRow) bool {
		return row.Allowed && row.Profile == profile && row.Method == method && row.Path == path && row.Revision < revision
	})
}

// requireReached requires that the allowed request went where it was meant to go: the host and the
// path the stand recorded, which is the destination the record of an allowed request stands for.
// A request answered 200 by something other than the stand would pass a status check and fail
// here.
func (r *policyRig) requireReached(t *testing.T, what, host, method, path string) proxyrulestest.GitHubCall {
	t.Helper()
	call, seen := r.standCall(method, path)
	if !seen {
		t.Fatalf("%s: the stand has no call of %s %s; its client already holds an answer, so the call will never come", what, method, path)
	}
	if call.Host != host || call.Path != path {
		t.Fatalf("%s reached %s %s, want %s %s: an allowed request is only as good as where it went", what, call.Host, call.Path, host, path)
	}
	return call
}

// requireRefusedBeforeTheDecision requires that Cipher refused the request itself, by its grant or
// by the proxy's own rules and not by the per-request decision, that nothing was forwarded, and
// that no decision was recorded for it.
func (r *policyRig) requireRefusedBeforeTheDecision(t *testing.T, what string, status int, body []byte, method, path string, standBefore int) {
	t.Helper()
	code := cipherCode(body)
	// The proxy answers its own refusals as text beginning "airlock: " (internal/cipher/proxy,
	// record.go and bound.go's http.Error calls), the API as JSON with a code: either is Cipher's,
	// and the stand's own answers are neither.
	if status == http.StatusOK || code == "" && !proxyRefusal(body) {
		t.Fatalf("%s = %d %s; want a refusal of Cipher's own", what, status, body)
	}
	if code == "GITHUB_REQUEST_NOT_ALLOWED" {
		t.Fatalf("%s was refused by the per-request decision (%s); this form has none, and its grant and the proxy are what must refuse it", what, body)
	}
	if sent := r.requestsSince(t, standBefore); len(sent) != 0 {
		t.Fatalf("%s reached the stand: %+v; a refused request is forwarded nowhere", what, sent)
	}
	r.requireNoDecision(t, what, method, path)
}

// proxyRefusal reports whether body is a refusal the proxy wrote itself.
func proxyRefusal(body []byte) bool {
	return strings.HasPrefix(string(body), "airlock: ")
}

// TestGrantOnlyFormsAreStillGoverned requires that the two forms with no per-request decision are
// held by their grant and by the proxy's own rules, so that "no decision" is a boundary and not an
// absence of every check.
//
// Each case runs the authorized request of its form first and reads the destination the stand
// recorded for it, then the requests its form must not carry. A refusal must be Cipher's own, with
// nothing forwarded and no decision recorded. The one request Cipher forwards on purpose is the
// bare token's read of an owner it holds no installation of: the proxy's owner check reads
// installations slots alone (internal/cipher/proxy, bound.go), so what holds that read is the
// token's own scope, which the stand reads.
func TestGrantOnlyFormsAreStillGoverned(t *testing.T) {
	t.Parallel()

	t.Run("a profile whose value is a bare installation token", func(t *testing.T) {
		t.Parallel()
		const otherOwner = "/repos/other/thing"
		r := newPolicyRig(t, policyRigOptions{profiles: allProfileForms})
		s := r.enrol(t, policyOwner)
		grantID, password, held, _ := r.under(t, s, profileToken)

		status, body := r.through(t, password, held, proxyCall{path: readWidgets})
		if status != http.StatusOK {
			t.Fatalf("the read its allow and its account admit = %d, want 200: %s", status, body)
		}
		authorized := r.requireReached(t, "the read under "+profileToken, gitHubAPIHost, http.MethodGet, readWidgets)

		before := len(r.Stand.Calls())
		status, body = r.through(t, password, held, proxyCall{path: otherOwner})
		sent := r.requestsSince(t, before)
		if len(sent) != 1 || sent[0].Method != http.MethodGet || sent[0].Path != otherOwner {
			t.Fatalf("a read of an owner this grant holds no installation of put %+v on the stand; want exactly that read", sent)
		}
		if !sent[0].Minted || sent[0].Installation != 7 || sent[0].TokenSHA256 != authorized.TokenSHA256 {
			t.Fatalf("a read of another owner reached the stand as %+v; want the token of %s's installation, the one the authorized read carried, and no other",
				sent[0], standAccount)
		}
		if status != http.StatusNotFound || sent[0].Status != http.StatusNotFound {
			t.Fatalf("a read of an owner this token does not reach = %d %s (the stand answered %d); want GitHub's 404, which the token's own scope answers",
				status, body, sent[0].Status)
		}
		r.requireNoDecision(t, "a read under a pre-bound token of another owner", http.MethodGet, otherOwner)

		before = len(r.Stand.Calls())
		status, body = r.through(t, password, held, proxyCall{method: http.MethodPost, path: writeWidgets, body: statusBody})
		r.requireRefusedBeforeTheDecision(t, "a write the profile's own allow rows refuse",
			status, body, http.MethodPost, writeWidgets, before)

		// The authorized request again, after the read the token's scope answers and the refused write.
		status, body = r.through(t, password, held, proxyCall{path: readWidgets})
		if status != http.StatusOK {
			t.Fatalf("the read after those two = %d, want 200: neither ends the grant: %s", status, body)
		}
		r.requireGrantReleases(t, s, grantID, profileToken)
	})

	t.Run("a profile whose value is the App's own token", func(t *testing.T) {
		t.Parallel()
		const mintPath = "/app/installations/7/access_tokens"
		r := newPolicyRig(t, policyRigOptions{profiles: allProfileForms})
		s := r.enrol(t, policyOwner)
		grantID, password, _, slots := r.under(t, s, profileApp)
		held := placeholder(t, slots, profileApp)

		status, body := r.through(t, password, held, proxyCall{path: "/app"})
		if status != http.StatusOK {
			t.Fatalf("the App's own read = %d, want 200: %s", status, body)
		}
		call := r.requireReached(t, "the App's own read", gitHubAPIHost, http.MethodGet, "/app")
		if call.Minted {
			t.Fatalf("the stand answered %+v; the App's own token is no token the broker minted for an installation", call)
		}

		before := len(r.Stand.Calls())
		status, body = r.through(t, password, held, proxyCall{method: http.MethodPost, path: mintPath})
		r.requireRefusedBeforeTheDecision(t, "a mint under the App's own token, which is no GET or HEAD of /app",
			status, body, http.MethodPost, mintPath, before)

		before = len(r.Stand.Calls())
		status, body = r.through(t, password, held, proxyCall{path: readWidgets})
		r.requireRefusedBeforeTheDecision(t, "a repository read under the App's own token, which its grant does not cover",
			status, body, http.MethodGet, readWidgets, before)

		status, body = r.through(t, password, held, proxyCall{path: "/app"})
		if status != http.StatusOK {
			t.Fatalf("the App's own read after the two refusals = %d, want 200: neither ends the grant: %s", status, body)
		}
		r.requireGrantReleases(t, s, grantID, profileApp)
	})
}

// TestAHeldTokenIsSpentAtTheCommittedPolicy holds those two forms to the committed policy at each
// call, while the proxy spends a token it already holds. The change is committed at the store, and
// this process is told nothing of it: the rig listens for no notice and its reload clock stands
// still, so every change here is one whose notice was lost. Every call travels on the connection
// the first one opened.
//
// The third row reaches its grant through another one of the session: the connection is opened with a
// grant of a stored token, which the policy store does not decide, so the read of the session's other
// grants is the only one that can find the change.
//
// The fourth row is a pod whose proxy certificate does not name the host of another profile. It serves
// that profile to nobody, and the change must reach the held token there as on any other pod.
//
// The allow controls come first: a call at the head spends the held token with no new release, and
// a call after a change that leaves the grant alone is carried. The same change while the secret store
// answers nothing takes the held token out of use, though the policy was validated a moment ago: each
// call tries the read of the grant's own value once and is refused as unreadable, with nothing sent and
// nothing recorded, and the grant stays live. Once the store answers, the same grant is served again
// from one read. Then a forbid of the whole profile commits, and the next call is refused, with the
// store away, sends GitHub nothing and ends the grant.
//
// Its controls are the source mutants e2e-held-token-ignores-the-head and
// e2e-failed-read-ends-the-call-as-refused.
func TestAHeldTokenIsSpentAtTheCommittedPolicy(t *testing.T) {
	t.Parallel()
	const storedToken, storedTokenValue = "ADA_STORED_TOKEN", "a-personal-token-of-ada"
	const elsewhereToken, elsewhereHost = "ADA_ELSEWHERE_TOKEN", "elsewhere.example.com"
	signsEvery := func(string) bool { return true }
	for _, form := range []struct {
		name, opens, profile, credential, path, forbid string
		signs                                          func(host string) bool
	}{
		{"a token of an installation", profileToken, profileToken, appToken, readWidgets, "widgets/none-of-the-token", signsEvery},
		{"the App's own token", profileApp, profileApp, appA, "/app", "widgets/none-of-the-app-token", signsEvery},
		{"a token of an installation, on the connection of a stored token's grant", storedToken, profileToken, appToken, readWidgets, "widgets/none-of-the-token", signsEvery},
		{"a token of an installation, where the certificate names no host of another profile", profileToken, profileToken, appToken, readWidgets, "widgets/none-of-the-token",
			func(host string) bool { return host != elsewhereHost }},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			r := newPolicyRig(t, policyRigOptions{
				profiles: allProfileForms,
				kinds: strings.TrimSuffix(policyKinds, "]") +
					`, {"name": "elsewhere", "hosts": ["` + elsewhereHost + `"], "headers": ["Authorization"], "ways": ["swap"]}]`,
				secrets: []memory.Secret{
					policytest.Proxied(policytest.Secret(storedToken, policyOwner, policy.TierAgent, storedTokenValue), "github"),
					policytest.Proxied(policytest.Secret(elsewhereToken, policyOwner, policy.TierAgent, "a-token-for-elsewhere"), "elsewhere"),
				},
				personalTokens: map[string][]string{storedTokenValue: {widgets}},
				signsHost:      form.signs,
			})
			if _, served := r.Policy.Get().Secrets[elsewhereToken]; served != form.signs(elsewhereHost) {
				t.Fatalf("%s is served: %t; want what the certificate says of its host, %t", elsewhereToken, served, form.signs(elsewhereHost))
			}
			s := r.enrol(t, policyOwner)
			grantID, password, held, _ := r.under(t, s, form.profile)
			if form.opens != form.profile {
				_, password, _, _ = r.under(t, s, form.opens)
			}
			client := r.client(password)
			t.Cleanup(client.CloseIdleConnections)
			// call sends one read on the client's one connection, and answers what it was told and how
			// many requests it put on the stand.
			call := func(what string, first bool) (got heldRead, sent int) {
				t.Helper()
				before, reused := len(r.Stand.Calls()), false
				ctx := httptrace.WithClientTrace(testwait.Context(t), &httptrace.ClientTrace{
					GotConn: func(got httptrace.GotConnInfo) { reused = got.Reused },
				})
				request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+gitHubAPIHost+form.path, nil)
				if err != nil {
					t.Fatalf("build %s: %v", what, err)
				}
				request.Header.Set("Authorization", "Bearer "+held)
				answer, err := client.Do(request)
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				defer answer.Body.Close()
				if _, err := io.Copy(io.Discard, answer.Body); err != nil {
					t.Fatalf("read the answer of %s: %v", what, err)
				}
				if reused == first {
					t.Fatalf("%s travelled on an open connection: %t; want %t", what, reused, !first)
				}
				return heldRead{status: answer.StatusCode, code: answer.Header.Get("Cipher-Proxy-Code"),
					forwarded: answer.Header.Get("Cipher-Proxy-Forwarded")}, len(r.requestsSince(t, before))
			}
			releases := func() (n int) {
				t.Helper()
				if err := r.Store.Pool.QueryRow(testwait.Context(t), `select count(*) from audit where kind='grant.used' and grant_id=$1`, grantID).Scan(&n); err != nil {
					t.Fatalf("count the grant's releases: %v", err)
				}
				return n
			}
			// commit is a change this process has not read when it returns.
			commit := func(policies ...policyfile.Policy) int64 {
				t.Helper()
				revision := r.addPolicies(t, policies...)
				if published := r.Policy.Get().Head.Revision; published == revision {
					t.Fatalf("the process publishes revision %d already; this test rests on a lost notice", published)
				}
				return revision
			}

			if got, sent := call("the first call", true); got.status != http.StatusOK || sent != 1 {
				t.Fatalf("the first call = %d %s with %d requests at the stand; want 200 and one", got.status, got.code, sent)
			}
			used := releases()
			if got, sent := call("a second call at the head", false); got.status != http.StatusOK || sent != 1 || releases() != used {
				t.Fatalf("a second call at the head = %d %s with %d requests at the stand and %d new releases; want 200, one and none: the proxy holds the token", got.status, got.code, sent, releases()-used)
			}

			kept := commit(policyfile.Policy{ID: idForbidWidgets, Text: forbidWidgets})
			if got, sent := call("a call after a change of another profile", false); got.status != http.StatusOK || sent != 1 {
				t.Fatalf("a call after a change of another profile = %d %s with %d requests at the stand; want 200 and one", got.status, got.code, sent)
			}
			if published := r.Policy.Get().Head.Revision; published != kept {
				t.Fatalf("the call was carried with revision %d published; want the committed %d", published, kept)
			}

			// away has the secret store answer every call with err, and answer again for nil.
			away := func(err error) {
				for _, asked := range []string{"list", "describe", "read"} {
					r.Secrets.Fail(asked, err)
				}
			}
			// triedSince is how many reads of the grant's own value were tried after the first n reads.
			source := policytest.Source(form.credential)
			triedSince := func(n int) (tried int) {
				for _, at := range r.reads.since(n) {
					if at == source {
						tried++
					}
				}
				return tried
			}
			storeDown := errors.New("fixture: the secret store does not answer")
			commit(policyfile.Policy{ID: "widgets/no-writes-again", Text: forbidWidgets})
			away(storeDown)
			// The policy's own validation is current, so what refuses the calls is the value alone.
			var validated bool
			if err := r.Store.Pool.QueryRow(testwait.Context(t),
				`select coalesce(validated_revision = revision and validated_at > now() - interval '600 seconds', false) from policy_head where singleton`).Scan(&validated); err != nil || !validated {
				t.Fatalf("the committed change is validated within the last 600 seconds: %t, %v; want it validated", validated, err)
			}
			used = releases()
			for _, what := range []string{"a call after a change, with the secret store away", "the call after it"} {
				reads := r.reads.count()
				got, sent := call(what, false)
				if want := (heldRead{status: http.StatusServiceUnavailable, code: "GRANT_UNREADABLE", forwarded: "false"}); got != want || sent != 0 {
					t.Fatalf("%s = %+v with %d requests at the stand; want %+v and none", what, got, sent, want)
				}
				if tried := triedSince(reads); tried != 1 || releases() != used {
					t.Fatalf("%s tried the read of the grant's value %d times and recorded %d releases; want one and none", what, tried, releases()-used)
				}
				r.requireGrantLive(t, what, grantID)
			}
			away(nil)
			reads := r.reads.count()
			if got, sent := call("the call once the store answered", false); got.status != http.StatusOK || sent != 1 {
				t.Fatalf("the call once the store answered = %d %s with %d requests at the stand; want 200 and one", got.status, got.code, sent)
			}
			if tried := triedSince(reads); tried != 1 || releases() != used+1 {
				t.Fatalf("the call once the store answered read the grant's value %d times and recorded %d releases; want one of each", tried, releases()-used)
			}

			commit(policyfile.Policy{ID: form.forbid,
				Text: `forbid (principal, action == Action::"use", resource == Profile::"` + form.profile + `");`})
			away(storeDown)
			got, sent := call("the call after the grant's profile was forbidden", false)
			if want := (heldRead{status: http.StatusProxyAuthRequired, code: "GRANT_NOT_LIVE", forwarded: "false"}); got != want || sent != 0 {
				t.Fatalf("the call after its profile was forbidden = %+v with %d requests at the stand; want %+v and none", got, sent, want)
			}
			r.requireEndedByPolicy(t, grantID)
		})
	}
}

// TestAWithdrawnReleasePermitEndsAWarmGrantWithNoRead: the proxy holds a live grant's token and spends it
// with no new release and no read. The owner then takes the one permit away that lets the grant be released,
// and nothing else, and this process is told nothing of it. The next call is refused by the release check,
// which ends the grant and says why, and neither the secret store nor GitHub is asked anything. It is the same
// while the secret store answers nothing.
//
// The profile's value is the App's own token, which has no per-request decision, so the release check is the
// only one that can refuse the call.
//
// Its control is the source mutant e2e-held-value-outlives-its-policy-version.
func TestAWithdrawnReleasePermitEndsAWarmGrantWithNoRead(t *testing.T) {
	t.Parallel()
	const added, permit = "WIDGETS_APP_TOKEN_ADDED", "widgets/added-app-token"
	for _, row := range []struct {
		name string
		away error
	}{
		{"the secret store answers", nil},
		{"the secret store answers nothing", errors.New("fixture: the secret store does not answer")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			r := newPolicyRig(t, policyRigOptions{profiles: allProfileForms})
			profile := r.repairRow(t, profileApp)
			profile.Name = added
			r.proposeAndConfirm(t, "a new profile and its permit", policyOwner, policyfile.File{
				Format: policyfile.Format, Profiles: []policyrev.ProfileRow{profile},
				Policies: []policyfile.Policy{permitUse(permit, policyMember, added, "")},
			})
			grant := r.hold(t, r.enrol(t, policyMember), added)
			client := r.client(grant.password)
			t.Cleanup(client.CloseIdleConnections)
			releases := func() (n int) {
				t.Helper()
				if err := r.Store.Pool.QueryRow(ctx, `select count(*) from audit where kind='grant.used' and grant_id=$1`, grant.id).Scan(&n); err != nil {
					t.Fatalf("count the grant's releases: %v", err)
				}
				return n
			}
			for _, what := range []string{"the first call", "a call with the token held"} {
				from, used, reads := r.mark(), releases(), r.reads.count()
				got := readHeld(ctx, client, grant.placeholder, "/app")
				if sent := r.requestsSince(t, from.calls); got.err != nil || got.status != http.StatusOK || len(sent) != 1 {
					t.Fatalf("%s = %+v with %d requests at the stand; want 200 and one", what, got, len(sent))
				}
				if what != "the first call" && (releases() != used || r.reads.count() != reads) {
					t.Fatalf("%s recorded %d releases and read the values at %v; want none of either", what, releases()-used, r.reads.since(reads))
				}
			}

			version, used := r.Machine.PolicyVersion(), releases()
			withdrawn := r.putPolicy(t, policyOwner, policyfile.File{Format: policyfile.Format, Remove: policyfile.Remove{Policies: []string{permit}}})
			if published := r.Policy.Get().Head.Revision; published >= withdrawn {
				t.Fatalf("the process publishes revision %d and the withdrawal is %d; this test rests on a change it was not told of", published, withdrawn)
			}
			r.requireGrantLive(t, "the withdrawal", grant.id)
			for _, asked := range []string{"list", "describe", "read"} {
				r.Secrets.Fail(asked, row.away)
			}
			from, reads, listed := r.mark(), r.reads.count(), r.Secrets.Calls("list")

			got := readHeld(ctx, client, grant.placeholder, "/app")
			if want := (heldRead{status: http.StatusProxyAuthRequired, code: "GRANT_NOT_LIVE", forwarded: "false"}); got != want {
				t.Fatalf("the call after the permit was withdrawn = %+v; want %+v", got, want)
			}
			if now := r.Machine.PolicyVersion(); now == version {
				t.Fatalf("the values' policy version is %q before and after the withdrawal; want it moved", now)
			}
			r.requireEndedByPolicy(t, grant.id)
			var reason string
			if err := r.Store.Pool.QueryRow(ctx, `select detail->>'reason' from audit where kind='grant.revoked' and grant_id=$1`, grant.id).Scan(&reason); err != nil ||
				!strings.Contains(reason, "no policy of the current revision permits this requester "+added) {
				t.Fatalf("the grant's end records the reason %q, %v; want the release check's, that no policy permits this requester", reason, err)
			}
			if at := r.reads.since(reads); len(at) != 0 || r.Secrets.Calls("list") != listed || releases() != used {
				t.Fatalf("the refused call read the values at %v, listed the store %d times and recorded %d releases; want none of these", at, r.Secrets.Calls("list")-listed, releases()-used)
			}
			if now := r.mark(); now != from {
				t.Fatalf("the refused call moved what the stand-in services received from %+v to %+v; want nothing sent and no token asked for", from, now)
			}
		})
	}
}

// TestANewVersionOfAnUnrelatedKeyCostsNothing: one session holds a stored token, an Azure sign-in and a
// capability the broker mints, and the proxy holds the credential of each. The key of a GitHub App that none of
// them uses then gets a new version, and this process reads it. The policy's version stays as it was, so the next
// call of each grant is served with the credential it had, and none is minted, exchanged, read or released again.
// A grant of each kind to another session then raises the count of what it costs, which shows that each count
// can move.
//
// Its control is the source mutant e2e-key-version-moves-the-policy-version.
func TestANewVersionOfAnUnrelatedKeyCostsNothing(t *testing.T) {
	t.Parallel()
	const storedToken, storedTokenValue = "ADA_STORED_TOKEN", "a-personal-token-of-ada"
	ctx := testwait.Context(t)
	azure, capability := newAzureStand(0), &capabilityStand{}
	r := newPolicyRig(t, policyRigOptions{
		azure: azure, capability: capability,
		secrets:        []memory.Secret{policytest.Proxied(policytest.Secret(storedToken, policyOwner, policy.TierAgent, storedTokenValue), "github")},
		personalTokens: map[string][]string{storedTokenValue: {widgets}},
	})
	client := func(password string) *http.Client {
		c := r.client(password)
		t.Cleanup(c.CloseIdleConnections)
		return c
	}
	// costs is what the credentials of the three kinds have cost so far.
	type costs struct{ mints, exchanges, reads, releases int }
	spent := func() costs {
		t.Helper()
		now := costs{mints: capability.mints(), exchanges: len(azure.Exchanges()), reads: r.reads.count()}
		if err := r.Store.Pool.QueryRow(ctx, `select count(*) from audit where kind='grant.used'`).Scan(&now.releases); err != nil {
			t.Fatalf("count the releases: %v", err)
		}
		return now
	}
	// Each kind's take has the session given a grant of it, and answers one call with that grant, which must be
	// served and answers what the service was sent to know the caller by. cost is whether another session's
	// grant and its first call cost what they must. A session that asks again for a name it holds is given the
	// grant it has, so a grant that must cost something is another session's.
	kinds := []struct {
		name string
		take func(s session) func(what string) string
		cost func(before, after costs) bool
	}{
		{"a stored token", func(s session) func(string) string {
			grant := r.hold(t, s, storedToken)
			c := client(grant.password)
			return func(what string) string {
				t.Helper()
				sent := len(r.Stand.Calls())
				got := readHeld(ctx, c, grant.placeholder, readWidgets)
				reached := r.requestsSince(t, sent)
				if got.err != nil || got.status != http.StatusOK || len(reached) != 1 {
					t.Fatalf("%s = %+v with %d requests at the stand; want 200 and one", what, got, len(reached))
				}
				return reached[0].TokenSHA256
			}
		}, func(before, after costs) bool { return after.reads > before.reads && after.releases > before.releases }},
		{"an Azure sign-in", func(s session) func(string) string {
			grant := r.holdAzure(t, s)
			c := client(grant.password)
			access := grant.signIn(t, c)
			return func(what string) string {
				t.Helper()
				request := requestTo(t, http.MethodGet, "https://"+azureAPIHost+azureRead, "")
				request.Header.Set("Authorization", "Bearer "+access)
				return r.requireSentOnce(t, what, c, request)
			}
		}, func(before, after costs) bool {
			return after.exchanges == before.exchanges+1 && after.reads > before.reads && after.releases > before.releases
		}},
		{"a capability", func(session) func(string) string {
			held := capability.grant(t)
			c := client(held)
			return func(what string) string {
				t.Helper()
				return r.requireSentOnce(t, what, c, capabilityCall(t, held))
			}
		}, func(before, after costs) bool { return after.mints == before.mints+1 }},
	}

	holder, another := r.enrol(t, policyOwner), r.enrol(t, policyOwner)
	calls, first := make([]func(string) string, len(kinds)), make([]string, len(kinds))
	for i, kind := range kinds {
		calls[i] = kind.take(holder)
		first[i] = calls[i]("the first call of " + kind.name)
	}
	requireHeld := func(when string) {
		t.Helper()
		before := spent()
		for i, kind := range kinds {
			if again := calls[i](when + " of " + kind.name); again != first[i] {
				t.Fatalf("%s of %s carried another credential than its first call; want the one the proxy holds", when, kind.name)
			}
		}
		if after := spent(); after != before {
			t.Fatalf("%s of the three grants cost %+v, from %+v; want nothing", when, after, before)
		}
	}
	requireHeld("the second call")

	version, values, listed := r.Policy.Get().Version, r.Machine.PolicyVersion(), r.Policy.Get().ValueVersion(profileQ)
	unrelated, held := r.Secrets.Get(policytest.ID(appB))
	if !held || listed == "" {
		t.Fatalf("the store holds %s: %t, and the policy lists its value at the version %q; want both", appB, held, listed)
	}
	unrelated.Value += "\n"
	r.Secrets.Put(unrelated)
	if err := r.Policy.Refresh(ctx); err != nil {
		t.Fatalf("read the App's new value: %v", err)
	}
	if now := r.Policy.Get().ValueVersion(profileQ); now == listed {
		t.Fatalf("the policy lists the App's value at the version %q before and after its new one; this test rests on it being read", now)
	}
	if now := r.Policy.Get().Version; now != version || r.Machine.PolicyVersion() != values {
		t.Fatalf("the App's new value took the policy's version from %q to %q, and the version values are held under from %q to %q; want neither moved",
			version, now, values, r.Machine.PolicyVersion())
	}
	requireHeld("the call after the unrelated key's new version")

	for _, kind := range kinds {
		before := spent()
		kind.take(another)("the first call of another session's grant of " + kind.name)
		if after := spent(); !kind.cost(before, after) {
			t.Fatalf("another session's grant of %s took the counts from %+v to %+v; want its own costs counted", kind.name, before, after)
		}
	}
}

// requireGrantLive requires that nothing has ended the grant after what.
func (r *policyRig) requireGrantLive(t *testing.T, what, grantID string) {
	t.Helper()
	var live bool
	if err := r.Store.Pool.QueryRow(testwait.Context(t), `select revoked_at is null and coalesce(expires_at > now(), true) from grants where id=$1`, grantID).Scan(&live); err != nil || !live {
		t.Fatalf("after %s the grant is live: %t, %v; want it live", what, live, err)
	}
}

// requireEndedByPolicy requires that the release checks ended the grant for good, as they do where the
// policy no longer permits it.
func (r *policyRig) requireEndedByPolicy(t *testing.T, grantID string) {
	t.Helper()
	var by string
	if err := r.Store.Pool.QueryRow(testwait.Context(t), `select coalesce(revoked_by, '') from grants where id=$1`, grantID).Scan(&by); err != nil || by != requests.GrantEndedActor {
		t.Fatalf("the grant is ended by %q, %v; want %s", by, err, requests.GrantEndedActor)
	}
}

// TestNarrowedProfileOnItsOwnSource covers P3, the profile whose allow rows restrict GraphQL
// operations, on a dedicated test source that carries A's own App identity, test key, account and
// installation and serves that one profile. Because its Source differs, P3 has a different Cedar
// credential parent from A's: nothing here tests a policy on A's credential reaching A's profiles.
// This build cannot load P3 as a fourth profile of
// A, which the first case here asserts.
func TestNarrowedProfileOnItsOwnSource(t *testing.T) {
	t.Parallel()

	// Each refused shape is read on the policy before the conversion, where today's profile checks
	// decide it. The first then converts, since its source is served: the converter keeps a refused
	// profile's row and gives it no permit (cedarconvert's Convert), so after the conversion the
	// refusal is a denial. The second cannot convert, since its source itself is refused.
	t.Run("the literal shape, P3 of A, is refused by today's profile checks", func(t *testing.T) {
		t.Parallel()
		r := newPolicyRig(t, policyRigOptions{convertLater: true, profiles: []string{
			profilePEntry, profileP2Entry, profileP3OfA, profileQEntry,
		}})
		set := r.Policy.Get()
		if secret, served := set.Secrets[profileP3]; served {
			t.Fatalf("before the conversion %s is served from %s as %+v; its allow rows narrow a source of four profiles, which carries no %s tag",
				profileP3, appA, secret, policy.TagProxyNarrowed)
		}
		refusal, refused := set.Refused["profile:"+profileP3]
		if !refused || refusal.Reason != policy.ReasonProfileAllowNotNarrowed {
			t.Fatalf("before the conversion the refusal of %s is %+v (present %t); want %s, which is why the fixture moved it to its own source",
				profileP3, refusal, refused, policy.ReasonProfileAllowNotNarrowed)
		}
		if !strings.Contains(refusal.Detail, policy.TagProxyNarrowed) {
			t.Fatalf("the refusal's detail %q names no %s tag", refusal.Detail, policy.TagProxyNarrowed)
		}
		if _, served := set.Secrets[profileP]; !served {
			t.Fatalf("%s is not served when %s is refused; the refusal must take nothing from its neighbours", profileP, profileP3)
		}

		r.convert(t)
		s := r.enrol(t, policyOwner)
		asked := r.ask(t, s, profileP3)
		if asked.State != "denied" || asked.decisionOf(profileP3) != "deny" || !strings.Contains(asked.Detail, "no-policy-permits") {
			t.Fatalf("after the conversion a grant of %s is %+v; want it denied with no policy permitting it", profileP3, asked)
		}
		r.grant(t, s, profileP)
	})

	t.Run("the other literal shape, A tagged proxy-narrowed while it serves P and P2, is refused", func(t *testing.T) {
		t.Parallel()
		r := newPolicyRig(t, policyRigOptions{narrowA: true, convertLater: true, profiles: []string{
			profilePEntry, profileP2Entry, profileP3OfA, profileQEntry,
		}})
		set := r.Policy.Get()
		refusal, refused := set.Refused[policytest.ID(appA)]
		if !refused || refusal.Reason != policy.ReasonProxyNarrowedProfiles {
			t.Fatalf("before the conversion the refusal of %s is %+v (present %t); want %s: a narrowed source serves exactly one profile and %s serves %s and %s as well",
				appA, refusal, refused, policy.ReasonProxyNarrowedProfiles, appA, profileP, profileP2)
		}
		if profile, refused := set.Refused["profile:"+profileP3]; !refused || profile.Reason != policy.ReasonProxyNarrowedProfiles {
			t.Fatalf("before the conversion the refusal of %s is %+v (present %t); want %s, as every profile naming the source is",
				profileP3, profile, refused, policy.ReasonProxyNarrowedProfiles)
		}

		s := r.enrol(t, policyOwner)
		// The request is refused by the profiles file before any decision: the source and each
		// profile naming it are refused, so no grant of P3 is decided at all. That is a clearer
		// answer than a denial, and it names the reason and the profiles.
		compact := signAgentSecretRequest(t, s.key, r.URL, "the end-to-end policy scenarios", profileP3)
		status, body := r.call(t, s, http.MethodPost, "/v1/requests", map[string]any{"request": compact, "session_id": nil})
		if status != http.StatusForbidden || decode[wireError](t, body).Code != "PROFILE_REFUSED" {
			t.Fatalf("a request for %s = %d %s; want 403 PROFILE_REFUSED", profileP3, status, body)
		}
		answer := decode[wireError](t, body).Error
		if !strings.Contains(answer, policy.ReasonProxyNarrowedProfiles) {
			t.Fatalf("the refusal of %s is %q; want it to name %s", profileP3, answer, policy.ReasonProxyNarrowedProfiles)
		}
		for _, named := range []string{appA, profileP, profileP2, profileP3} {
			if !strings.Contains(answer, named) {
				t.Fatalf("the refusal of %s is %q; want it to name %s, the source and every profile the tag covers", profileP3, answer, named)
			}
		}

		// No conversion follows, so nothing is answered after one: the store holds A and the load
		// refuses it, and an opt-in moves only Apps that are served. The same store opted in with the
		// Apps it holds is refused, naming A and the reason, and writes nothing.
		base := r.head(t)
		var stopped error
		newPolicyRig(t, policyRigOptions{narrowA: true, store: r.Store, refused: &stopped, profilesFile: policytest.NextGeneration(t, r.Policy,
			policytest.KindsFileOf(policyKinds, profilePEntry, profileP2Entry, profileP3OfA, profileQEntry))})
		if want := appA + ": the store holds it, and this deployment does not serve it: " + policy.ReasonProxyNarrowedProfiles; !strings.Contains(stopped.Error(), want) {
			t.Fatalf("the opt-in with %s narrowed is refused with %q; want it to say %q", appA, stopped, want)
		}
		requireWritten(t, "after the refused opt-in", r.Store, int(base.Revision))
	})

	t.Run("the dedicated source loads and serves it", func(t *testing.T) {
		t.Parallel()
		narrowedSourceServes(t, policyRigOptions{})
	})

	t.Run("the excluded document reaches GitHub only when its restriction is removed", func(t *testing.T) {
		t.Parallel()
		narrowedRestrictionControl(t, policyRigOptions{})
	})
}

// TestNarrowedProfileOnItsOwnSourceInlineBlock is P3's served source and its isolated control from
// a file that declares no kinds, whose profiles each carry their own proxy block, P3 with its own
// GraphQL allow inside its block's, so the profile's list and its kind's are two lists. The
// converter writes that block as ProfileRow.PrivateKind. The shapes
// TestNarrowedProfileOnItsOwnSource sees refused are a declared kind's and its tags', and are not
// repeated here.
func TestNarrowedProfileOnItsOwnSourceInlineBlock(t *testing.T) {
	t.Parallel()
	t.Run("the dedicated source loads and serves it", func(t *testing.T) {
		t.Parallel()
		narrowedSourceServes(t, policyRigOptions{inline: true})
	})
	t.Run("the excluded document reaches GitHub only when its restriction is removed", func(t *testing.T) {
		t.Parallel()
		narrowedRestrictionControl(t, policyRigOptions{inline: true})
	})
}

// narrowedSourceServes is P3 served from its own source under the shape o gives the profiles file.
func narrowedSourceServes(t *testing.T, o policyRigOptions) {
	r := newPolicyRig(t, o)
	set := r.Policy.Get()
	secret, served := set.Secrets[profileP3]
	if !served || secret.Profile == nil || secret.Profile.Source != appNarrow {
		t.Fatalf("%s served = %t as %+v, refused %+v; want it served from %s",
			profileP3, served, secret, set.Refused["profile:"+profileP3], appNarrow)
	}
	s := r.enrol(t, policyOwner)
	grantID, password, held, slots := r.under(t, s, profileP3, profileP)

	// A permitted operation: the query its allow rows admit reaches the stand's GraphQL route.
	status, body := r.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: singleQueryDocument,
		headers: map[string]string{"Cipher-Repository": widgets},
	})
	if status != http.StatusOK {
		t.Fatalf("the query %s admits = %d, want 200: %s", profileP3, status, body)
	}
	call := r.requireForwarded(t, "the query under "+profileP3, status, body, http.MethodPost, graphQLPath)
	if call.Installation != 7 {
		t.Fatalf("the query reached the stand as %+v; want A's own installation, which this source shares", call)
	}
	// Which profile served it cannot be read from the App id: this source carries A's, so the
	// two are the same number. The decision record names the profile, and that is what says
	// P3 was the name selected rather than one of A's.
	if row := r.decisionOf(t, http.MethodPost, graphQLPath); row.Profile != profileP3 {
		t.Fatalf("the record names the profile %q; want %s, the profile this request was served under", row.Profile, profileP3)
	}
	// The excluded operation: a mutation, which the proxy refuses by this profile's own allow
	// rows, before any decision and with no call of its own on the stand.
	// The permitted query above is a POST /graphql too and was recorded, so what the mutation
	// must not add is read as a count of those records, not as their absence.
	before := len(r.Stand.Calls())
	recorded := r.decisionsOf(t, http.MethodPost, graphQLPath)
	status, body = r.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: aliasedMutation,
		headers: map[string]string{"Cipher-Repository": widgets},
	})
	if status != http.StatusForbidden {
		t.Fatalf("the mutation %s excludes = %d, want today's 403 by the proxy: %s", profileP3, status, body)
	}
	if cipherCode(body) == "GITHUB_REQUEST_NOT_ALLOWED" {
		t.Fatalf("the mutation was refused by the decision; the proxy's own check of GraphQL operations answers first: %s", body)
	}
	if made := r.requestsSince(t, before); len(made) != 0 {
		t.Fatalf("the refused mutation reached the stand: %+v; the proxy answers before it forwards", made)
	}
	if now := r.decisionsOf(t, http.MethodPost, graphQLPath); now != recorded {
		t.Fatalf("the mutation the proxy refused took the records of POST %s from %d to %d; it must make no decision", graphQLPath, recorded, now)
	}

	// P is still usable under the same grant, so the dedicated source took nothing from it.
	status, body = r.through(t, password, placeholder(t, slots, profileP), proxyCall{path: readWidgets})
	if status != http.StatusOK {
		t.Fatalf("the read under %s = %d, want 200 beside %s: %s", profileP, status, profileP3, body)
	}
	r.requireForwarded(t, "the read under "+profileP, status, body, http.MethodGet, readWidgets)
	r.requireGrantReleases(t, s, grantID, profileP3)
}

// narrowedRestrictionControl is the isolated control of P3's excluded document under the shape o
// gives the profiles file: the proxy's own check of GraphQL operations is skipped and nothing else
// changes, so the mutation P3's allow rows exclude is forwarded. Without it the refusal above could
// be of the document, the route or the stand rather than of the restriction.
func narrowedRestrictionControl(t *testing.T, o policyRigOptions) {
	o.skipOperationCheck = true
	c := newPolicyRig(t, o)
	cs := c.enrol(t, policyOwner)
	_, password, held, _ := c.under(t, cs, profileP3)
	status, body := c.through(t, password, held, proxyCall{
		method: http.MethodPost, path: graphQLPath, body: aliasedMutation,
		headers: map[string]string{"Cipher-Repository": widgets},
	})
	if status == http.StatusForbidden {
		t.Fatalf("the control that skips the proxy's check of GraphQL operations answered 403 %s; it must forward the document %s excludes", body, profileP3)
	}
	c.requireForwarded(t, "the mutation under the control", status, body, http.MethodPost, graphQLPath)
}

// The fixture of TestAirlockBindingSurvivesAnEmptyConversion: a deployment with no GitHub App, a
// profiles file of kinds alone, and one plain token behind a kind that binds GitHub's API host and
// not its git host, so the git host is one no kind binds.
const (
	standToken      = "STAND_TOKEN"
	standTokenValue = "stand-personal-token-of-ada"
	standKind       = "stand"
	standKinds      = `[{"name": "` + standKind + `", "hosts": ["` + gitHubAPIHost + `"], "headers": ["Authorization"], "ways": ["swap"]}]`
)

// conversionRecorded reads the policy_conversions record straight from the table: the durable
// fact an empty conversion leaves and no row of the policy store shows.
func (r *policyRig) conversionRecorded(t *testing.T) bool {
	t.Helper()
	return conversionIn(t, r.Store)
}

// conversionIn is conversionRecorded of st, which a rig reads before its first load to know the
// side a store that already ran stands on.
func conversionIn(t *testing.T, st *store.Store) bool {
	t.Helper()
	var recorded bool
	if err := st.Pool.QueryRow(testwait.Context(t), `select exists(select 1 from policy_conversions where name=$1)`,
		cedarsource.ConversionName).Scan(&recorded); err != nil {
		t.Fatalf("read the conversion record: %v", err)
	}
	return recorded
}

// requireSide requires the conversion record and the served set to agree with the side the rig
// stands on, converted or not. A refusal reads the same on both sides for many requests (a name
// nobody serves, a repository no permit names), so a scenario on the wrong side would pass for a
// reason it does not state.
func (r *policyRig) requireSide(t *testing.T, when string, converted bool) {
	t.Helper()
	recorded, served := r.conversionRecorded(t), !r.Policy.Get().Unconverted()
	if recorded != converted || served != converted {
		t.Fatalf("%s left the conversion recorded: %t and the served set converted: %t, where this rig stands on the converted side: %t\n%s",
			when, recorded, served, converted, r.Log)
	}
}

// releasedHosts is the hosts the grant's release says name is bound on, the field the defect left
// null.
func (r *policyRig) releasedHosts(t *testing.T, s session, grantID, name string) []string {
	t.Helper()
	status, body := r.call(t, s, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusOK {
		t.Fatalf("POST /v1/grants/%s/values = %d, code %q; its body is not printed, since a release can hold a credential", grantID, status, cipherCode(body))
	}
	var answer struct {
		Airlock *struct {
			Names map[string]struct {
				Hosts []string `json:"hosts"`
			} `json:"names"`
		} `json:"airlock"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.Airlock == nil {
		t.Fatalf("the release of %s carries no airlock (%v); it holds a token of the stand: %t", grantID, err, holdsStandToken(body))
	}
	return answer.Airlock.Names[name].Hosts
}

// issuedByProxy reports whether leaf was issued by the proxy's own authority, the one roots holds.
func (r *policyRig) issuedByProxy(leaf *x509.Certificate) bool {
	for _, authority := range r.proxyCAs {
		if string(leaf.RawIssuer) == string(authority.RawSubject) && leaf.CheckSignatureFrom(authority) == nil {
			return true
		}
	}
	return false
}

// verified sends GET path to host under held through the proxy, with verification on and the
// client trusting the proxy's own authority alone, and answers the status and the leaf the TLS
// handshake met, or the error a failed handshake gives.
func (r *policyRig) verified(t *testing.T, password, held, host, path string) (int, *x509.Certificate, error) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		t.Fatalf("build GET https://%s%s: %v", host, path, err)
	}
	request.Header.Set("Authorization", "Bearer "+held)
	answer, err := r.client(password).Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer answer.Body.Close()
	if _, err := io.Copy(io.Discard, answer.Body); err != nil {
		t.Fatalf("read the answer of GET https://%s%s: %v", host, path, err)
	}
	if answer.TLS == nil || len(answer.TLS.PeerCertificates) == 0 {
		t.Fatalf("GET https://%s%s answered with no TLS state", host, path)
	}
	return answer.StatusCode, answer.TLS.PeerCertificates[0], nil
}

// requireTerminatedByProxy requires that the proxy, and nothing else, handled the request to the
// bound host: the leaf the handshake met is one the proxy's own authority issued, and the stand
// received the token itself and not the placeholder the client sent. Neither alone is enough: a
// tunnelled request meets the stand's certificate, and a request the proxy read but did not swap
// carries the placeholder.
func (r *policyRig) requireTerminatedByProxy(t *testing.T, what, password, held string) {
	t.Helper()
	before := len(r.Stand.Calls())
	status, leaf, err := r.verified(t, password, held, gitHubAPIHost, readWidgets)
	if err != nil {
		t.Fatalf("%s: GET https://%s%s failed: %v; the client trusts the proxy's own authority alone, so a handshake that fails is one the proxy did not terminate",
			what, gitHubAPIHost, readWidgets, err)
	}
	if !r.issuedByProxy(leaf) {
		t.Fatalf("%s: the handshake met %q, issued by %q; want a leaf the proxy's own authority issued", what, leaf.Subject, leaf.Issuer)
	}
	if status != http.StatusOK {
		t.Fatalf("%s: GET https://%s%s = %d; want the stand's 200 for the token it knows", what, gitHubAPIHost, readWidgets, status)
	}
	var reached []proxyrulestest.GitHubCall
	for _, call := range r.Stand.Calls()[before:] {
		if call.Method == http.MethodGet && call.Path == readWidgets {
			reached = append(reached, call)
		}
	}
	if len(reached) != 1 {
		t.Fatalf("%s: the stand recorded %d calls of GET %s; want exactly this request's", what, len(reached), readWidgets)
	}
	token, sent := sha256.Sum256([]byte(standTokenValue)), sha256.Sum256([]byte(held))
	switch reached[0].TokenSHA256 {
	case fmt.Sprintf("%x", token):
	case fmt.Sprintf("%x", sent):
		t.Fatalf("%s: the stand received the placeholder; the proxy forwarded the request without swapping its credential", what)
	default:
		t.Fatalf("%s: the stand received a token whose SHA-256 is %s; want the stored token's %x", what, reached[0].TokenSHA256, token)
	}
}

// requireTunnelled is the control of requireTerminatedByProxy's signal: the same client, under
// the same grant, to a host no kind binds. The proxy tunnels such a host, so the client meets the
// stand's own certificate, which it does not trust, and no request reaches the stand.
func (r *policyRig) requireTunnelled(t *testing.T, what, password, held string) {
	t.Helper()
	const path = "/acme/widgets.git/info/refs"
	before := len(r.Stand.Calls())
	status, _, err := r.verified(t, password, held, gitHubGitHost, path)
	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) {
		t.Fatalf("%s: GET https://%s%s = %d, %v; want the handshake refused for an authority the client does not trust",
			what, gitHubGitHost, path, status, err)
	}
	// The leaf is read from the certificates the peer presented, in the order it presented them,
	// and not from UnknownAuthorityError.Cert: that names the certificate whose issuer the chain
	// could not reach, which is the stand's own authority when the stand sends it after its leaf.
	var verification *tls.CertificateVerificationError
	if !errors.As(err, &verification) || len(verification.UnverifiedCertificates) == 0 {
		t.Fatalf("%s: the refused handshake carries no certificates the peer presented: %v", what, err)
	}
	presented := verification.UnverifiedCertificates
	leaf := presented[0]
	if leaf.IsCA {
		t.Fatalf("%s: the first certificate the peer presented, %q, is an authority's; a server presents its leaf first", what, leaf.Subject)
	}
	if r.issuedByProxy(leaf) {
		t.Fatalf("%s: the leaf the client refused was issued by the proxy's own authority; a tunnel meets the stand's", what)
	}
	intermediates := x509.NewCertPool()
	for _, certificate := range presented[1:] {
		intermediates.AddCert(certificate)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: r.git.Authority().Pool(), Intermediates: intermediates, DNSName: gitHubGitHost}); err != nil {
		t.Fatalf("%s: the leaf the client refused, %q, is not the stand's own for %s: %v", what, leaf.Subject, gitHubGitHost, err)
	}
	if made := r.requestsSince(t, before); len(made) != 0 {
		t.Fatalf("%s: the stand recorded %+v; a handshake the client refused sends no request", what, made)
	}
}

// TestAirlockBindingSurvivesAnEmptyConversion requires that a deployment of plain proxied tokens
// alone keeps its airlock host bindings across the conversion, which moves no App: its revision
// holds no credential, no profile and no policy that permits anything. A grant issued before the
// conversion and one issued after it are each sent through the proxy once the converting build
// has loaded and refreshed, and each must be terminated by the proxy, read from the leaf the
// handshake met and from the token the stand received; the same client to a host no kind binds is
// tunnelled, which is what that signal looks like when the binding is gone. The source mutant
// e2e-kinds-dropped-by-conversion.patch, which stops setOf carrying the profiles file, fails it.
func TestAirlockBindingSurvivesAnEmptyConversion(t *testing.T) {
	t.Parallel()
	airlockBindingSurvivesAnEmptyConversion(t, policyRigOptions{
		kinds: standKinds, profiles: []string{},
		secrets: []memory.Secret{policytest.Proxied(
			policytest.Secret(standToken, policyOwner, policy.TierAgent, standTokenValue), standKind)},
	})
}

// TestAirlockBindingSurvivesAnEmptyConversionInlineBlock is the same deployment from a file that
// declares no kinds: the plain token is served through a proxy block of its own profile, and
// carries no proxy tag. A block of a stored token is no App's, so the empty conversion leaves it
// in the file.
func TestAirlockBindingSurvivesAnEmptyConversionInlineBlock(t *testing.T) {
	t.Parallel()
	airlockBindingSurvivesAnEmptyConversion(t, policyRigOptions{
		profilesFile: `{"profiles": [{"name": "` + standToken + `", "proxy": {"hosts": ["` + gitHubAPIHost + `"], "headers": ["Authorization"]}}]}`,
		secrets:      []memory.Secret{policytest.Secret(standToken, policyOwner, policy.TierAgent, standTokenValue)},
	})
}

func airlockBindingSurvivesAnEmptyConversion(t *testing.T, o policyRigOptions) {
	o.noApps, o.convertLater = true, true
	o.personalTokens = map[string][]string{standTokenValue: {widgets}}
	r := newPolicyRig(t, o)
	if r.conversionRecorded(t) {
		t.Fatal("the store records a conversion before the rig installed one, so nothing here comes before it")
	}
	s := r.enrol(t, policyOwner)
	early := r.grant(t, s, standToken)
	earlyPassword, earlySlots := r.release(t, s, early)
	earlyHeld := placeholder(t, earlySlots, standToken)
	if hosts := r.releasedHosts(t, s, early, standToken); !slices.Contains(hosts, gitHubAPIHost) {
		t.Fatalf("before the conversion %s is released with the hosts %v; want %s, which its kind binds", standToken, hosts, gitHubAPIHost)
	}
	r.requireTerminatedByProxy(t, "the grant issued before the conversion, before it", earlyPassword, earlyHeld)

	base := r.head(t)
	r.convert(t)
	if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
		t.Fatalf("refresh the converting build: %v", err)
	}
	head := r.head(t)
	if head.Revision <= base.Revision || head.ProfileGeneration <= base.ProfileGeneration {
		t.Fatalf("the head is revision %d at generation %d, was %d at %d; want the conversion committed at a raised generation",
			head.Revision, head.ProfileGeneration, base.Revision, base.ProfileGeneration)
	}
	if !r.conversionRecorded(t) {
		t.Fatal("the store records no conversion after the converting build loaded; nothing here comes after it")
	}
	rows, err := store.ReadPolicyRows(testwait.Context(t), r.Store.Pool, head.Revision)
	if err != nil {
		t.Fatalf("read the converted revision's rows: %v", err)
	}
	// What the conversion wrote does its one job, holding a withheld name back, and gives nobody
	// anything: no credential, no profile and no policy whose text permits. WITHHELD_APP is a
	// credential no conversion here wrote, which the check adds with a permit of its own.
	policytest.WithheldUseHolds(t, rows, "WITHHELD_APP", policyOwner, policy.Requester{Person: true, Operator: policyOwner})
	if served := r.Policy.Get().Head.Revision; served != head.Revision {
		t.Fatalf("the broker serves revision %d; want the converted head %d", served, head.Revision)
	}

	late := r.grant(t, s, standToken)
	latePassword, lateSlots := r.release(t, s, late)
	lateHeld := placeholder(t, lateSlots, standToken)

	for _, held := range []struct{ what, grantID, password, placeholder string }{
		{"the grant issued before the conversion", early, earlyPassword, earlyHeld},
		{"the grant issued after the conversion", late, latePassword, lateHeld},
	} {
		if hosts := r.releasedHosts(t, s, held.grantID, standToken); !slices.Contains(hosts, gitHubAPIHost) {
			t.Fatalf("after the conversion %s releases %s with the hosts %v; want %s, which its kind binds",
				held.what, standToken, hosts, gitHubAPIHost)
		}
		r.requireTerminatedByProxy(t, held.what+", after the conversion", held.password, held.placeholder)
		r.requireTunnelled(t, held.what+", to a host no kind binds", held.password, held.placeholder)
	}
}
