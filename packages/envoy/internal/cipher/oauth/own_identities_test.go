package oauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"authelia.com/provider/oauth2"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// The identities the gate's tests trade as, beside the exchange fixture's own. gatePlacements is
// BROKER_PRIVATE_PLACEMENT_NAMESPACES as the deployment sets it, so legion-acme and
// legion-acme-sessions are ACME's private placement; privatePodAccount and privateSessionsAccount
// are an account of each, listed for ACME and its person with no fixed session, as a private pod's
// account is; otherPlacementAccount is an account of OTHER's private placement whose entry names
// ACME, an account of another namespace than ACME's. The job entries are one of each setting: a
// pod account named for ACME alone, and for each of the three settings a public list that names
// ACME and one that names no project.
const (
	gatePlacements         = "legion-{key} legion-{key}-sessions"
	privatePodAccount      = "system:serviceaccount:legion-acme:legion-worker"
	privateSessionsAccount = "system:serviceaccount:legion-acme-sessions:legion-session"
	otherPlacementAccount  = "system:serviceaccount:legion-other:legion-worker"
	namedJobAccount        = "system:serviceaccount:example-ns:example-job-acme"
	namedJobSession        = "example-job-acme"
	sweeperAccount         = "system:serviceaccount:example-ns:example-sweeper-acme"
	sweeperSession         = "example-sweeper-acme"
	emptySweeperAccount    = "system:serviceaccount:example-ns:example-sweeper-none"
	emptySweeperSession    = "example-sweeper-none"
	sweepWorkflow          = ".github/workflows/sweep-acme.yaml"
	emptySweepWorkflow     = ".github/workflows/sweep-none.yaml"
	sweepMachine           = "example-sweep-acme@example-project.iam.gserviceaccount.com"
	emptySweepMachine      = "example-sweep-none@example-project.iam.gserviceaccount.com"
)

// newGateFixture is a sign-in fixture whose exchange lists every kind of identity the gate's
// inventory trades as (gateKinds): the exchange fixture's pod, daemon, workflow and result entries,
// ACME's private placement and OTHER's, the job entries above, the sign-in fixture's fleet and
// pinnedMachine's, which names ACME and its person; with the gate's settings (gateSettings).
// adjust is applied to the configuration last, so a test gives it its reader of Dispatch.
func newGateFixture(t *testing.T, adjust func(*oauth.Config)) *signInFixture {
	t.Helper()
	return newSignInFixtureWith(t, func(c *oauth.Config) {
		gateSettings(t, c)
		adjust(c)
	}, func(id *identities) {
		id.accounts = []kubernetes.AccountEntry{
			{Account: account, Project: project, Person: person},
			{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
			{Account: privatePodAccount, Project: project, Person: person},
			{Account: privateSessionsAccount, Project: project, Person: person},
			{Account: otherPlacementAccount, Project: project, Person: person},
			{Account: namedJobAccount, Job: jobList(t, project), Session: namedJobSession},
			{Account: sweeperAccount, Job: jobList(t, "public,"+project), Session: sweeperSession},
			{Account: emptySweeperAccount, Job: jobList(t, "public"), Session: emptySweeperSession},
		}
		id.reads = nil
		id.workflows = []github.WorkflowEntry{
			{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person},
			{Repository: repository, Workflow: sweepWorkflow, Ref: ref, Job: jobList(t, "public,"+project)},
			{Repository: repository, Workflow: emptySweepWorkflow, Ref: ref, Job: jobList(t, "public")},
		}
		id.results = []github.ResultEntry{{Repository: repository, Workflow: resultsWorkflow, WorkflowRef: resultsWorkflowRef, RefPattern: "refs/heads/*", Project: project, Person: person}}
		id.machines = append(id.machines,
			google.GoogleEntry{Account: pinnedMachine, Service: pinnedFleet, Project: project, Person: person},
			google.GoogleEntry{Account: sweepMachine, Service: signInFleet, Job: jobList(t, "public,"+project)},
			google.GoogleEntry{Account: emptySweepMachine, Service: signInFleet, Job: jobList(t, "public")},
		)
	})
}

// gateSettings are the settings every gate fixture's broker runs with, a replica's too: ACME's
// private placement read from gatePlacements, the Dispatch sign-in served and the airlock a result
// entry's run is granted a placeholder for.
func gateSettings(t *testing.T, c *oauth.Config) {
	t.Helper()
	placements, err := exchange.ParsePrivatePlacements(gatePlacements)
	if err != nil {
		t.Fatal(err)
	}
	c.DispatchSignIn = true
	c.Airlock = &oauth.AirlockSettings{
		ProxyURL: airlockProxyURL, ProxyRoots: func() string { return airlockRoots },
		ResultHosts: []string{resultsHost}, EntryDigest: resultsEntryDigest,
	}
	c.Exchange.PrivatePlacements = placements
}

// gateAnswer is what one trade of the gate's inventory was answered: the token it minted, or the
// OAuth error and the description of its refusal.
type gateAnswer struct {
	token, code, description string
}

// minted reports whether the trade minted a token.
func (a gateAnswer) minted() bool { return a.token != "" && a.code == "" }

// answerOf is the token endpoint's answer as a gateAnswer.
func answerOf(status int, body map[string]any) gateAnswer {
	if status == http.StatusOK {
		token, _ := body["access_token"].(string)
		return gateAnswer{token: token}
	}
	code, _ := body["error"].(string)
	description, _ := body["error_description"].(string)
	return gateAnswer{code: code, description: description}
}

// mintedAnswer is a minted grant's token or its refusal as a gateAnswer.
func mintedAnswer(token string, err error) gateAnswer {
	if err == nil {
		return gateAnswer{token: token}
	}
	var refused *oauth2.RFC6749Error
	if !errors.As(err, &refused) {
		return gateAnswer{code: "error", description: err.Error()}
	}
	return gateAnswer{code: refused.ErrorField, description: refused.GetDescription()}
}

// gateKind is one kind of identity of the inventory: its name, the kind of tradeKinds
// (narrowing_test.go) or the job or result setting it is a trade of, whether it is one of ACME's
// own identities, and how to trade as it.
type gateKind struct {
	name   string
	stands string
	own    bool
	// start makes whatever the kind needs once, a registration, a login or a box key, and
	// answers its trade, a token listing ACME as the kind lists it: each call trades again as the
	// same identity, so a second call is that identity's renewal.
	start func(t *testing.T, f *signInFixture) func(t *testing.T) gateAnswer
}

// podKind is a kind that trades a pod of account, registered for session where its entry fixes no
// session ("" for one whose entry fixes one), with one key and one pod token.
func podKind(name, stands string, own bool, of, session string) gateKind {
	return gateKind{name: name, stands: stands, own: own, start: func(t *testing.T, f *signInFixture) func(t *testing.T) gateAnswer {
		uid := "pod-uid-" + name
		if session != "" {
			f.registers(t, of, uid, session)
		}
		key, token := newKey(t), f.podTokenOf(t, of, uid)
		return func(t *testing.T) gateAnswer {
			return answerOf(f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, session), key))
		}
	}}
}

// gateRuns numbers the results workflow's runs: a run's run_id is a positive decimal number.
var gateRuns atomic.Int64

// gateKinds is the inventory of R1: every kind of identity the exchange mints a token for that
// can list ACME, each own identity of ACME's and each outside one, and for every job setting the
// public list that names ACME. TestTheBrokerIssuesAClosingProjectsTokenToItsOwnIdentitiesAlone's
// guard row ties it to tradeKinds, which TestEveryTradeKindNarrowsOnRequest ties to the subject
// token types the exchange client accepts, so a kind added there fails the guard until it is
// written here or in gateListsNoProject.
var gateKinds = []gateKind{
	podKind("daemon", "pod-entry", true, daemonAccount, ""),
	podKind("privatePlacement", "pod-entry", true, privatePodAccount, "acme-private-worker"),
	podKind("privateSessions", "pod-entry", true, privateSessionsAccount, "acme-private-session"),
	{name: "resultsWorkflow", stands: "result", own: true, start: func(t *testing.T, f *signInFixture) func(t *testing.T) gateAnswer {
		key := newKey(t)
		return func(t *testing.T) gateAnswer {
			answer := answerOf(f.exchange(t, askingForThePlaceholder(f.resultRunForm(t, strconv.FormatInt(gateRuns.Add(1), 10))), key))
			if !answer.minted() {
				return answer
			}
			return mintedAnswer(f.provider.MintGrantToken(context.Background(), f.grantOf(t, answer.token), thumbprint(t, newKey(t))))
		}
	}},
	podKind("podEntry", "pod-entry", false, account, "acme-worker"),
	podKind("otherPlacement", "pod-entry", false, otherPlacementAccount, "other-placement-worker"),
	{name: "workflowEntry", stands: "workflow-entry", start: func(t *testing.T, f *signInFixture) func(t *testing.T) gateAnswer {
		key := newKey(t)
		return func(t *testing.T) gateAnswer {
			return answerOf(f.exchange(t, exchangeForm(f.workflowToken(t, uuid.NewString(), nil), oauthwire.SubjectTokenTypeGitHub, "ci-gate"), key))
		}
	}},
	{name: "vmEntry", stands: "google-identity-with-a-person", start: func(t *testing.T, f *signInFixture) func(t *testing.T) gateAnswer {
		key := newKey(t)
		return func(t *testing.T) gateAnswer {
			return answerOf(f.exchange(t, exchangeForm(f.machineToken(t, pinnedMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, "pinned-gate"), key))
		}
	}},
	{name: "personSignIn", stands: "person-sign-in", start: func(t *testing.T, f *signInFixture) func(t *testing.T) gateAnswer {
		box := newKey(t)
		return func(t *testing.T) gateAnswer {
			return answerOf(f.exchange(t, withProjects(f.personTrade(t, "ada-box-gate"), project), box))
		}
	}},
	{name: "machineLogin", stands: "machine-login", start: func(t *testing.T, f *signInFixture) func(t *testing.T) gateAnswer {
		key := newKey(t)
		machine := f.devBoxToken(t, key, person)
		return func(t *testing.T) gateAnswer {
			return answerOf(f.exchange(t, withProjects(exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox-gate"), project), key))
		}
	}},
	{name: "dispatchSignIn", stands: "machine-login", start: func(t *testing.T, f *signInFixture) func(t *testing.T) gateAnswer {
		key := newKey(t)
		signIn := f.signInToken(t, key, person, []string{oauthwire.ScopePerson})
		return func(t *testing.T) gateAnswer {
			return answerOf(f.exchange(t, withProjects(exchangeForm(signIn, oauthwire.SubjectTokenTypeAccessToken, "ada-signin-gate"), project), key))
		}
	}},
	podKind("kubernetesNamedJob", "job", false, namedJobAccount, ""),
	podKind("kubernetesPublicJobListingK", "job", false, sweeperAccount, ""),
	{name: "workflowPublicJobListingK", stands: "job", start: func(t *testing.T, f *signInFixture) func(t *testing.T) gateAnswer {
		key := newKey(t)
		return func(t *testing.T) gateAnswer {
			return answerOf(f.exchange(t, exchangeForm(f.workflowToken(t, uuid.NewString(), actionsRun(sweepWorkflow)), oauthwire.SubjectTokenTypeGitHub, "sweep-acme"), key))
		}
	}},
	{name: "vmPublicJobListingK", stands: "job", start: func(t *testing.T, f *signInFixture) func(t *testing.T) gateAnswer {
		key := newKey(t)
		return func(t *testing.T) gateAnswer {
			return answerOf(f.exchange(t, exchangeForm(f.machineToken(t, sweepMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, "sweep-machine-acme"), key))
		}
	}},
}

// gateEmptyJobKinds are the public lists that name no project, one of each job setting: their
// tokens list no project, so the gate asks nothing of them and the count counts none.
var gateEmptyJobKinds = []gateKind{
	podKind("kubernetesPublicJobEmpty", "job", false, emptySweeperAccount, ""),
	{name: "workflowPublicJobEmpty", stands: "job", start: func(t *testing.T, f *signInFixture) func(t *testing.T) gateAnswer {
		key := newKey(t)
		return func(t *testing.T) gateAnswer {
			return answerOf(f.exchange(t, exchangeForm(f.workflowToken(t, uuid.NewString(), actionsRun(emptySweepWorkflow)), oauthwire.SubjectTokenTypeGitHub, "sweep-none"), key))
		}
	}},
	{name: "vmPublicJobEmpty", stands: "job", start: func(t *testing.T, f *signInFixture) func(t *testing.T) gateAnswer {
		key := newKey(t)
		return func(t *testing.T) gateAnswer {
			return answerOf(f.exchange(t, exchangeForm(f.machineToken(t, emptySweepMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, "sweep-machine-none"), key))
		}
	}},
}

// gateListsNoProject is each kind of tradeKinds that no inventory row trades, with why: its token
// can list no project, so no project's state can refuse it and no count counts it.
var gateListsNoProject = map[string]string{
	"pod-entry-no-person":       "an account entry that names no person names no project (exchange.ErrProjectsFixed)",
	"read-entry":                "a read entry's token names no person and no project (exchange.ErrProjectsNoPerson)",
	"google-identity-no-person": "a fleet's machine whose entry names no person names no project (exchange.ErrProjectsNoPerson)",
}

// gateState is one state of ACME as Dispatch answers it.
type gateState struct {
	name            string
	closed, private bool
}

// gateStates are ACME's three states.
var gateStates = []gateState{{name: "public"}, {name: "closing", closed: true}, {name: "private", closed: true, private: true}}

// setState makes access answer ACME in state s.
func setState(access *fakeAccess, s gateState) {
	access.set(func(a *fakeAccess) { a.closed[project], a.private[project] = s.closed, s.private })
}

// requireMinted fails t unless answer minted a live token that lists exactly projects, and whose
// stored row names own as its own project ("" for none).
func requireMinted(t *testing.T, f *signInFixture, answer gateAnswer, projects []string, own, why string) {
	t.Helper()
	if !answer.minted() {
		t.Fatalf("%s: refused %s %q, want a token", why, answer.code, answer.description)
	}
	got := f.introspected(t, answer.token)
	if !got.Active || !slices.Equal(got.Projects, projects) {
		t.Fatalf("%s: minted %+v, want a live token listing %v", why, got, projects)
	}
	if stored := storedOwnProject(t, f, answer.token); stored != own {
		t.Fatalf("%s: the token's row names its own project %q, want %q", why, stored, own)
	}
}

// requireClosedRefusal fails t unless answer is the gate's refusal of ACME: invalid_target, no
// token, and a description that names ACME.
func requireClosedRefusal(t *testing.T, answer gateAnswer, why string) {
	t.Helper()
	if answer.code != "invalid_target" || answer.token != "" || !strings.Contains(answer.description, project) {
		t.Fatalf("%s: answered %q %q (token %t), want invalid_target naming %s and no token", why, answer.code, answer.description, answer.token != "", project)
	}
}

// storedOwnProject is the own_project claim token's stored row carries, "" for none, read from
// either table that keeps an access token.
func storedOwnProject(t *testing.T, f *signInFixture, token string) string {
	t.Helper()
	_, signature, _ := strings.Cut(token, ".")
	var own *string
	if err := f.pool.QueryRow(context.Background(), `select request #>> array['session', 'extra', $2::text] from oauth_access_tokens where signature = $1
		union all select request #>> array['session', 'extra', $2::text] from oauth_narrowed_access_tokens where signature = $1`,
		signature, oauthwire.ClaimOwnProject).Scan(&own); err != nil {
		t.Fatalf("read the token's own project: %v", err)
	}
	if own == nil {
		return ""
	}
	return *own
}

// TestTheBrokerIssuesAClosingProjectsTokenToItsOwnIdentitiesAlone holds R1 over the inventory
// (gateKinds): while Dispatch answers ACME public every kind mints a token that lists it, and each
// of ACME's own identities, its daemon, the two accounts of its private placement and its results
// workflow's token, mints one in each state and records ACME as its own project; while Dispatch
// answers ACME closing or private, each outside kind is refused invalid_target naming ACME and
// stores nothing. The public-scope job token that lists ACME, of the Kubernetes, workflow and VM
// job settings, is refused in closing and private, and so is its renewal once ACME closes; the
// public lists that name no project mint in every state, listing none. The guard row ties the
// inventory to every kind of trade the exchange makes (tradeKinds).
func TestTheBrokerIssuesAClosingProjectsTokenToItsOwnIdentitiesAlone(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newGateFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })

	t.Run("inventory", func(t *testing.T) {
		stood := map[string]bool{}
		for _, kind := range append(slices.Clone(gateKinds), gateEmptyJobKinds...) {
			stood[kind.stands] = true
		}
		for _, kinds := range tradeKinds {
			for _, kind := range kinds {
				if _, why := gateListsNoProject[kind]; !stood[kind] && !why {
					t.Errorf("the trade kind %s is in no row of the gate's inventory and lists a project: write its row in gateKinds, or say in gateListsNoProject why its token lists none", kind)
				}
				if _, why := gateListsNoProject[kind]; stood[kind] && why {
					t.Errorf("the trade kind %s has a row and a reason it lists no project: one of them is wrong", kind)
				}
			}
		}
		for _, setting := range []string{"job", "result"} {
			if !stood[setting] {
				t.Errorf("no row of the inventory trades as a %s entry", setting)
			}
		}
		var own []string
		for _, kind := range gateKinds {
			if kind.own {
				own = append(own, kind.name)
			}
		}
		if want := []string{"daemon", "privatePlacement", "privateSessions", "resultsWorkflow"}; !slices.Equal(own, want) {
			t.Errorf("the inventory's own identities are %v, want %v: R1's daemon, the accounts of the private placement and, for results alone, the results workflow", own, want)
		}
	})

	for _, kind := range gateKinds {
		if strings.HasSuffix(kind.name, "PublicJobListingK") {
			continue
		}
		t.Run(kind.name, func(t *testing.T) {
			setState(access, gateStates[0])
			trade := kind.start(t, f)
			for _, state := range gateStates {
				t.Run(state.name, func(t *testing.T) {
					setState(access, state)
					defer setState(access, gateStates[0])
					before := f.tokenRows(t)
					answer := trade(t)
					switch {
					case kind.own:
						requireMinted(t, f, answer, []string{project}, project, kind.name+" while "+project+" is "+state.name)
					case !state.closed:
						requireMinted(t, f, answer, []string{project}, "", kind.name+" while "+project+" is public")
					default:
						requireClosedRefusal(t, answer, kind.name+" while "+project+" is "+state.name)
						if after := f.tokenRows(t); after != before {
							t.Fatalf("the refused trade left %d token rows beside the %d before it", after, before)
						}
					}
				})
			}
		})
	}

	for _, kind := range gateKinds {
		if !strings.HasSuffix(kind.name, "PublicJobListingK") {
			continue
		}
		t.Run(kind.name, func(t *testing.T) {
			setState(access, gateStates[0])
			trade := kind.start(t, f)
			for _, state := range gateStates[1:] {
				t.Run(state.name, func(t *testing.T) {
					setState(access, state)
					defer setState(access, gateStates[0])
					requireClosedRefusal(t, trade(t), kind.name+" while "+project+" is "+state.name)
				})
			}
			t.Run("renewal", func(t *testing.T) {
				setState(access, gateStates[0])
				requireMinted(t, f, trade(t), []string{project}, "", kind.name+" while "+project+" is public")
				setState(access, gateStates[1])
				defer setState(access, gateStates[0])
				requireClosedRefusal(t, trade(t), kind.name+"'s renewal once "+project+" closes")
			})
		})
	}

	for _, kind := range gateEmptyJobKinds {
		t.Run(kind.name, func(t *testing.T) {
			setState(access, gateStates[0])
			trade := kind.start(t, f)
			for _, state := range gateStates {
				t.Run(state.name, func(t *testing.T) {
					setState(access, state)
					defer setState(access, gateStates[0])
					answer := trade(t)
					if !answer.minted() {
						t.Fatalf("%s while %s is %s refused %s %q, want a token as on main: its list names no project", kind.name, project, state.name, answer.code, answer.description)
					}
					if got := f.introspected(t, answer.token); !got.Active || got.ProjectScope != oauthwire.ProjectScopePublic || len(got.Projects) != 0 {
						t.Fatalf("%s minted %+v, want a live public token listing no project", kind.name, got)
					}
				})
			}
		})
	}
}

// TestTheBrokerRenewsNoClosingProjectsTokenForAnOutsideIdentity holds R1's renewal: each outside
// kind of the inventory mints a token that lists ACME while Dispatch answers it public, and its
// next trade, as the same identity, is refused invalid_target naming ACME once ACME is closing,
// and once it is private.
func TestTheBrokerRenewsNoClosingProjectsTokenForAnOutsideIdentity(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newGateFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	for _, kind := range gateKinds {
		if kind.own {
			continue
		}
		t.Run(kind.name, func(t *testing.T) {
			setState(access, gateStates[0])
			defer setState(access, gateStates[0])
			trade := kind.start(t, f)
			requireMinted(t, f, trade(t), []string{project}, "", kind.name+" while "+project+" is public")
			for _, state := range gateStates[1:] {
				setState(access, state)
				requireClosedRefusal(t, trade(t), kind.name+"'s renewal while "+project+" is "+state.name)
			}
		})
	}
}

// TestAFullWorkflowTokenOfAClosingProjectIsRefused holds R1's last paragraph: while ACME is
// closing, and while it is private, a full token of a workflow BROKER_EXCHANGE_WORKFLOWS lists for
// ACME is refused invalid_target naming ACME, while the results token of its results workflow
// mints, recording ACME as its own project.
func TestAFullWorkflowTokenOfAClosingProjectIsRefused(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newGateFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	full, results := kindNamed(t, "workflowEntry").start(t, f), kindNamed(t, "resultsWorkflow").start(t, f)
	for _, state := range gateStates[1:] {
		t.Run(state.name, func(t *testing.T) {
			setState(access, state)
			requireClosedRefusal(t, full(t), "a full workflow token while "+project+" is "+state.name)
			requireMinted(t, f, results(t), []string{project}, project, "the results workflow's token while "+project+" is "+state.name)
		})
	}
}

// kindNamed is the inventory's kind of name.
func kindNamed(t *testing.T, name string) gateKind {
	t.Helper()
	for _, kind := range append(slices.Clone(gateKinds), gateEmptyJobKinds...) {
		if kind.name == name {
			return kind
		}
	}
	t.Fatalf("no kind of the inventory is named %s", name)
	return gateKind{}
}

// TestTheCountReadsEveryKindOfToken holds R2's count over the inventory: while ACME is public each
// kind mints a token that lists it, and the broker's count of ACME's live outside tokens
// (store.Store.LiveOutsideTokens) counts it for each outside kind, a public-scope job token that
// lists ACME among them, and not for any of ACME's own identities; a public list that names no
// project mints a token the count does not count.
func TestTheCountReadsEveryKindOfToken(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newGateFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	broker := &store.Store{Pool: f.pool}
	count := func(t *testing.T) int {
		t.Helper()
		live, err := broker.LiveOutsideTokens(context.Background(), project)
		if err != nil {
			t.Fatalf("count %s's live outside tokens: %v", project, err)
		}
		return live.Live
	}
	for _, kind := range append(slices.Clone(gateKinds), gateEmptyJobKinds...) {
		t.Run(kind.name, func(t *testing.T) {
			before := count(t)
			if answer := kind.start(t, f)(t); !answer.minted() {
				t.Fatalf("%s while %s is public refused %s %q, want a token", kind.name, project, answer.code, answer.description)
			}
			want := before + 1
			if kind.own || slices.ContainsFunc(gateEmptyJobKinds, func(k gateKind) bool { return k.name == kind.name }) {
				want = before
			}
			if got := count(t); got != want {
				t.Fatalf("after %s's token the count of %s is %d, want %d (%d before it)", kind.name, project, got, want, before)
			}
		})
	}
}

// TestTheIntrospectionAnswerCarriesNoOwnProject: the token of ACME's daemon and its results token
// each store ACME as their own project, and the introspection answer of neither carries the
// claim, in its fields or in its JSON, so it reaches no resource server.
func TestTheIntrospectionAnswerCarriesNoOwnProject(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newGateFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	for field := range reflect.TypeFor[oauthwire.Introspection]().Fields() {
		if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); name == oauthwire.ClaimOwnProject {
			t.Fatalf("oauthwire.Introspection's field %s answers %s", field.Name, oauthwire.ClaimOwnProject)
		}
	}
	for _, name := range []string{"daemon", "resultsWorkflow"} {
		t.Run(name, func(t *testing.T) {
			answer := kindNamed(t, name).start(t, f)(t)
			requireMinted(t, f, answer, []string{project}, project, name)
			raw, err := json.Marshal(f.introspected(t, answer.token))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), oauthwire.ClaimOwnProject) {
				t.Fatalf("the introspection answer of %s's token is %s, which carries %s", name, raw, oauthwire.ClaimOwnProject)
			}
		})
	}
}
