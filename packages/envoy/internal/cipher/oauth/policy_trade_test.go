package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// activatingClock is an exchange's clock at whose first read an activation lands. A trade reads it
// once it is decided, and before the transaction it mints in begins.
type activatingClock struct {
	clock.Clock
	once     sync.Once
	activate func()
}

func (c *activatingClock) Now() time.Time {
	c.once.Do(c.activate)
	return c.Clock.Now()
}

// TestAnOvertakenTradeIsDecidedUnderTheNewPolicy: a policy that checks projects activates once a
// trade was decided under one that checks none. The trade is not refused for that: the broker asks
// Dispatch what the new policy has it ask, and mints or refuses as it does for a trade that comes
// after the activation, the approver's member kind of a machine login's trade included.
//
// Control: begin the trade's transaction without asking again, and the two that Dispatch does not
// allow are minted.
func TestAnOvertakenTradeIsDecidedUnderTheNewPolicy(t *testing.T) {
	t.Parallel()
	pod := func(t *testing.T, f *exchangeFixture) (int, map[string]any) {
		f.registers(t, account, issuePod, roleA)
		return f.exchange(t, f.podTrade(t, roleA), newKey(t))
	}
	machine := func(t *testing.T, f *exchangeFixture) (int, map[string]any) {
		key := newKey(t)
		return f.machineTrade(t, f.devBoxToken(t, key, person), "", key)
	}
	for _, row := range []struct {
		name     string
		dispatch func(*fakeAccess)
		trade    func(*testing.T, *exchangeFixture) (int, map[string]any)
		// refused is what the new policy's own refusal says, "" for a trade it allows, whose token
		// has scope and names projects.
		refused  string
		scope    string
		projects []string
	}{
		{name: "a pod whose person sees its project", dispatch: func(*fakeAccess) {}, trade: pod,
			scope: oauthwire.ProjectScopeNamed, projects: []string{project}},
		{name: "a pod whose person cannot see its project", dispatch: func(a *fakeAccess) { a.sees[person] = nil }, trade: pod,
			refused: "which its person " + person + " cannot see"},
		{name: "a full member's machine", dispatch: func(a *fakeAccess) { a.kinds[person] = projectaccess.MemberFull }, trade: machine,
			scope: oauthwire.ProjectScopePerson},
		{name: "a restricted member's machine, naming no project", dispatch: func(a *fakeAccess) { a.kinds[person] = projectaccess.MemberRestricted }, trade: machine,
			refused: oneProjectRule},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			access, clk := newFakeAccess(), &activatingClock{Clock: clock.Real()}
			row.dispatch(access)
			f := newExchangeFixture(t, func(c *oauth.Config) {
				c.Exchange.Projects, c.Exchange.ProjectsUnder, c.Exchange.Clock = access, requests.ProjectsByPolicy, clk
			})
			st := &store.Store{Pool: f.pool}
			secrets := memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "v"))
			loader := func(generation int, checks bool) policy.Loader {
				loader := policytest.Loader(secrets)
				loader.Configuration.ProjectChecks = checks
				loader.Profiles = policytest.Profiles(t, fmt.Sprintf(`{"generation":%d,"profiles":[]}`, generation))
				return policytest.Bind(loader, st)
			}
			serving, err := policy.NewCurrentOn(t.Context(), loader(1, false), 24*time.Hour, nil)
			if err != nil {
				t.Fatalf("load the served policy: %v", err)
			}
			second := loader(2, true)
			next, err := policy.NewCandidateOn(t.Context(), second, nil)
			if err != nil {
				t.Fatalf("load the candidate policy: %v", err)
			}
			serving.HoldCandidate(t.Context(), next, nil)
			oauth.SetPolicy(f.provider, serving)
			var before []string
			clk.activate = func() {
				before = access.questions()
				if err := policytest.ActivateGeneration(context.Background(), second, st, nil); err != nil {
					t.Errorf("activate generation 2: %v", err)
				}
			}

			status, body := row.trade(t, f)
			if asked := access.questions(); len(before) != 0 || len(asked) == 0 || serving.Get().Head.ProfileGeneration != 2 {
				t.Fatalf("Dispatch was asked %v before the activation and %v after it, and the broker serves generation %d; want none, some and 2", before, asked, serving.Get().Head.ProfileGeneration)
			}
			if row.refused != "" {
				refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", row.refused)
				return
			}
			f.introspectsProjects(t, accessTokenOf(t, status, body), row.scope, row.projects)
		})
	}
}

// machineLoader answers the loader of a policy of generation over secrets that lists machines, each with
// its service, on st's head.
func machineLoader(t *testing.T, secrets *memory.Store, st *store.Store) func(generation int, machines map[string]string) policy.Loader {
	return func(generation int, machines map[string]string) policy.Loader {
		t.Helper()
		loader := policytest.Loader(secrets)
		loader.Attribution.Machines = machines
		loader.Profiles = policytest.Profiles(t, fmt.Sprintf(`{"generation":%d,"profiles":[]}`, generation))
		return policytest.Bind(loader, st)
	}
}

// besidePolicy is a process's policy of serving, holding one of next beside it, as a rollout has it.
func besidePolicy(t *testing.T, serving, next policy.Loader) *policy.Current {
	t.Helper()
	current, err := policy.NewCurrentOn(t.Context(), serving, 24*time.Hour, nil)
	if err != nil {
		t.Fatalf("load the served policy: %v", err)
	}
	candidate, err := policy.NewCandidateOn(t.Context(), next, nil)
	if err != nil {
		t.Fatalf("load the candidate policy: %v", err)
	}
	current.HoldCandidate(t.Context(), candidate, nil)
	return current
}

// machineSwitch gives f's broker a policy of generation 1 that lists the machine accounts of serving,
// each with its service, and holds beside it one of generation 2 that lists those of next, as a
// process of a rollout does. It answers what activates generation 2, which fails nothing itself, for
// a hook that runs off the test's goroutine.
func machineSwitch(t *testing.T, f *signInFixture, serving, next map[string]string) (activate func()) {
	t.Helper()
	st := &store.Store{Pool: f.pool}
	loader := machineLoader(t, memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "v")), st)
	second := loader(2, next)
	oauth.SetPolicy(f.provider, besidePolicy(t, loader(1, serving), second))
	return func() {
		if err := policytest.ActivateGeneration(context.Background(), second, st, nil); err != nil {
			t.Errorf("activate generation 2: %v", err)
		}
	}
}

// TestAnOutageTradesAsASwitchedProcessDoes: the secret store is down, one process serves the new generation
// already, and another holds it prepared while the head is a later revision whose record does not make its
// digest there. A machine's trade gets the same answer at both: the service that the new generation gives the
// machine, and a refusal where it lists the machine no longer.
//
// Control: testdata/mutants/policy-switch-waits-for-the-description.patch (package policy) keeps the second
// from switching, and it refuses the machine that the new generation lists.
func TestAnOutageTradesAsASwitchedProcessDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		next    map[string]string
		refused string
	}{
		{"a machine it moves", map[string]string{signInMachine: secondFleet}, ""},
		{"a machine it drops", map[string]string{jobMachine: signInFleet}, "lists the machine account " + signInMachine + " for no service"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newSignInFixtureWith(t, func(*oauth.Config) {}, listing(nil, nil, google.GoogleEntry{Account: signInMachine, Service: signInFleet}))
			st := &store.Store{Pool: f.pool}
			secrets := memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "v"))
			loader := machineLoader(t, secrets, st)
			below := besidePolicy(t, loader(1, map[string]string{signInMachine: signInFleet}), loader(2, row.next))
			switched := policytest.Bound(t, loader(2, row.next), st, nil)
			head, err := policytest.CommitThrough(t.Context(), st, switched, func() {
				secrets.Put(policytest.Secret("KEY", policy.OwnerShared, policy.TierHuman, "v"))
			})
			if err != nil {
				t.Fatalf("another process's load of the changed secret: %v", err)
			}
			if _, err := f.pool.Exec(t.Context(), `update policy_revisions set snapshot_digest='sha256:counted-by-another-image' where revision=$1`, head.Revision); err != nil {
				t.Fatalf("record the head as another image counts it: %v", err)
			}
			for _, call := range []string{"list", "describe", "read"} {
				secrets.Fail(call, errors.New("the secret store is down"))
			}

			for _, process := range []*policy.Current{switched, below} {
				oauth.SetPolicy(f.provider, process)
				status, body := f.exchange(t, exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, "example-box-session"), newKey(t))
				if row.refused != "" {
					refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", row.refused)
				} else if answer := f.introspected(t, accessTokenOf(t, status, body)); answer.Service != secondFleet {
					t.Fatalf("the token names the service %q; want %q, which the new generation gives the machine", answer.Service, secondFleet)
				}
			}
			if got := below.Get().Head; got.ProfileGeneration != 2 || got.Revision >= head.Revision {
				t.Fatalf("the second process publishes generation %d at revision %d; want 2 below the head's %d, or this proves nothing of it", got.ProfileGeneration, got.Revision, head.Revision)
			}
		})
	}
}

// TestAMachineIsTheServiceTheDecidingPolicyGivesIt: the exchange's entries are of the machines of both
// generations, and which service a machine proves is the committed policy's to say. A machine the next
// policy moves gets the new service from the switch on, in its token and in its launcher credential,
// also where the switch lands between the trade's decision and its transaction. A person's sign-in on
// it names no service, and a job names its own account, and the credential of each is the new
// service's. One the next policy drops is refused as a machine no entry lists is, and one it gives the
// judge's service is refused as every machine asking for that service is.
//
// Control: testdata/mutants/oauth-machine-keeps-its-entrys-service.patch has decide take the entry's
// service, and testdata/mutants/oauth-overtaken-trade-keeps-its-service.patch has the overtaken trade
// keep the one it was decided with: each fails its half of the rows. With
// testdata/mutants/oauth-overtaken-trade-takes-the-judges-service.patch the overtaken trade mints
// under the judge's service.
func TestAMachineIsTheServiceTheDecidingPolicyGivesIt(t *testing.T) {
	t.Parallel()
	const session = "example-box-session"
	type trade struct {
		form func(*testing.T, *signInFixture) url.Values
		// names is the service the token names where the machine is the service fleet.
		names func(fleet string) string
	}
	machine := trade{
		form: func(t *testing.T, f *signInFixture) url.Values {
			return exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, session)
		},
		names: func(fleet string) string { return fleet },
	}
	signIn := trade{
		form:  func(t *testing.T, f *signInFixture) url.Values { return f.personTrade(t, session) },
		names: func(string) string { return "" },
	}
	job := trade{
		form: func(t *testing.T, f *signInFixture) url.Values {
			return exchangeForm(f.machineToken(t, jobMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, session)
		},
		names: func(string) string { return jobMachine },
	}
	const reserved = "reserved for the broker's Kubernetes read account"
	unlisted := func(account string) string { return "lists the machine account " + account + " for no service" }
	for _, row := range []struct {
		name  string
		trade trade
		// next is the machines generation 2 lists. Generation 1 lists both as signInFleet.
		next map[string]string
		// fleet is the service the trade proves under generation 2, "" for a trade that policy refuses,
		// saying refused.
		fleet, refused string
	}{
		{name: "a machine it moves", trade: machine, next: map[string]string{signInMachine: secondFleet}, fleet: secondFleet},
		{name: "a sign-in on a machine it moves", trade: signIn, next: map[string]string{signInMachine: secondFleet}, fleet: secondFleet},
		{name: "a job's machine it moves", trade: job, next: map[string]string{jobMachine: secondFleet}, fleet: secondFleet},
		{name: "a machine it drops", trade: machine, next: map[string]string{jobMachine: signInFleet}, refused: unlisted(signInMachine)},
		{name: "a sign-in on a machine it drops", trade: signIn, next: map[string]string{jobMachine: signInFleet}, refused: unlisted(signInMachine)},
		{name: "a job's machine it drops", trade: job, next: map[string]string{signInMachine: signInFleet}, refused: unlisted(jobMachine)},
		{name: "a machine it gives the judge's service", trade: machine, next: map[string]string{signInMachine: oauthwire.DispatchJudge}, refused: reserved},
	} {
		for _, overtaken := range []bool{false, true} {
			when := "after the switch"
			if overtaken {
				when = "between its decision and its transaction"
			}
			t.Run(row.name+", "+when, func(t *testing.T) {
				t.Parallel()
				clk := &activatingClock{Clock: clock.Real()}
				f := newSignInFixtureWith(t, func(c *oauth.Config) {
					if overtaken {
						c.Exchange.Clock = clk
					}
				}, listing(nil, nil,
					google.GoogleEntry{Account: signInMachine, Service: signInFleet},
					google.GoogleEntry{Account: jobMachine, Service: signInFleet, Job: jobList(t, project)}))
				activate := machineSwitch(t, f, map[string]string{signInMachine: signInFleet, jobMachine: signInFleet}, row.next)
				clk.activate = activate
				proves := func(status int, body map[string]any, fleet string) {
					t.Helper()
					answer := f.introspected(t, accessTokenOf(t, status, body))
					credential, _ := body[oauthwire.ExtraCredentialID].(string)
					var service string
					if err := f.pool.QueryRow(t.Context(), `select coalesce(service, '') from launcher_credentials where id = $1`, credential).Scan(&service); err != nil {
						t.Fatalf("read the trade's launcher credential %q: %v", credential, err)
					}
					if answer.Service != row.trade.names(fleet) || service != fleet {
						t.Fatalf("the token names the service %q and its credential is of %q; want %q and %q", answer.Service, service, row.trade.names(fleet), fleet)
					}
				}
				if !overtaken {
					status, body := f.exchange(t, row.trade.form(t, f), newKey(t))
					proves(status, body, signInFleet)
					activate()
				}
				status, body := f.exchange(t, row.trade.form(t, f), newKey(t))
				if row.refused != "" {
					refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", row.refused)
					return
				}
				proves(status, body, row.fleet)
			})
		}
	}
}

// TestASignInWaitsForItsPersonBeforeItSharesTheHead: a trade that records a person's sign-in waits for a
// transaction that has the person's lock. It has no share of the head meanwhile, so an activation can
// lock the head, and it mints once the transaction has ended. The test's one transaction stands for both.
//
// Control: testdata/mutants/oauth-sign-in-shares-the-head-first.patch has the trade lock its person
// where it records the sign-in, and the transaction cannot lock the head.
func TestASignInWaitsForItsPersonBeforeItSharesTheHead(t *testing.T) {
	t.Parallel()
	f := newApproveSignInFixture(t)
	machines := map[string]string{signInMachine: signInFleet}
	machineSwitch(t, f, machines, machines)
	ctx := context.Background()
	change, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer change.Rollback(ctx)
	if err := store.LockPerson(ctx, change, person); err != nil {
		t.Fatalf("lock %s: %v", person, err)
	}
	key := newKey(t)
	form, proof := f.personTrade(t, "example-box-session"), dpopProof(t, key, f.url+"/token")
	traded := make(chan tokenAnswer, 1)
	go func() { traded <- postToken(f.url+"/token", form, proof) }()
	waitForBlocked(t, f.pool, change.Conn().PgConn().PID(), "%person-subject:%")

	if _, err := change.Exec(ctx, `select from policy_head where singleton for update nowait`); err != nil {
		t.Fatalf("lock the head while the trade waits for its person: %v", err)
	}
	if err := change.Rollback(ctx); err != nil {
		t.Fatalf("end the change: %v", err)
	}
	answer := <-traded
	if answer.err != nil {
		t.Fatalf("the trade: %v", answer.err)
	}
	if got := f.introspected(t, accessTokenOf(t, answer.status, answer.body)); got.Person != person {
		t.Fatalf("the token names the person %q, want %s", got.Person, person)
	}
}

// TestARegistrationHoldsTheHeadItsCallerWasCheckedUnder: a pod's or an actor's registration whose
// registrar was checked under a policy that is no longer the committed one writes nothing. One whose
// registrar was checked under the committed policy keeps it committed until the registration is, here
// while it waits for another write of the same name.
//
// Controls, under testdata/mutants: with oauth-registration-holds-no-head.patch the first writes its
// row. With oauth-registration-shares-no-head.patch the head is compared and not shared, and an
// activation can lock it during the second.
func TestARegistrationHoldsTheHeadItsCallerWasCheckedUnder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, table string
		// registers is the registration of a caller checked under a set.
		registers func(*testing.T, *signInFixture) func(context.Context, *policy.Set) error
		// claims writes the same name in tx, which the registration then waits for.
		claims func(*testing.T, *signInFixture, pgx.Tx) error
	}{
		{"a pod", "pod_session_registrars", func(_ *testing.T, f *signInFixture) func(context.Context, *policy.Set) error {
			return func(ctx context.Context, under *policy.Set) error {
				_, err := f.provider.RegisterPodSession(ctx, under, registrar, oauthstore.PodEvidence{Account: account}, issuePod, roleA, "", 0)
				return err
			}
		}, func(t *testing.T, _ *signInFixture, tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `insert into pod_session_registrars (session_name, registrar) values ($1, $2)`, roleA, registrar)
			return err
		}},
		{"an actor", "oauth_actor_bindings", func(t *testing.T, f *signInFixture) func(context.Context, *policy.Set) error {
			binding := pilotBinding(t, newKey(t), 1)
			return func(ctx context.Context, under *policy.Set) error {
				_, err := f.provider.RegisterActorBinding(ctx, under, registrar, binding)
				return err
			}
		}, func(t *testing.T, f *signInFixture, tx pgx.Tx) error {
			other := pilotBinding(t, newKey(t), 1)
			other.Registrar, other.Owner = registrar, pilotOwner
			_, err := f.store.RegisterActorBinding(oauthstore.WithTx(t.Context(), tx), other)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := pilotFixtureWith(t, func(*oauth.Config) {}, []kubernetes.AccountEntry{{Account: account, Project: project, Person: person}})
			machines := map[string]string{signInMachine: signInFleet}
			activate := machineSwitch(t, f, machines, machines)
			register := row.registers(t, f)
			checkedUnder := func() *policy.Set {
				t.Helper()
				set, err := oauth.HeadPolicy(ctx, f.provider)
				if err != nil {
					t.Fatalf("read the committed policy: %v", err)
				}
				return set
			}
			holds := func(when string, want int) {
				t.Helper()
				var rows int
				if err := f.pool.QueryRow(ctx, `select count(*) from `+row.table).Scan(&rows); err != nil {
					t.Fatalf("count the rows of %s: %v", row.table, err)
				}
				if rows != want {
					t.Errorf("%s, %s holds %d rows; want %d", when, row.table, rows, want)
				}
			}

			before := checkedUnder()
			activate()
			if err := register(ctx, before); !errors.Is(err, oauth.ErrRegistrationOvertaken) {
				t.Fatalf("a registration whose registrar was checked before the activation: %v; want ErrRegistrationOvertaken", err)
			}
			holds("after the overtaken registration", 0)

			under := checkedUnder()
			claim, err := f.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer claim.Rollback(context.Background())
			if err := row.claims(t, f, claim); err != nil {
				t.Fatalf("write the same name in another transaction: %v", err)
			}
			registered := make(chan error, 1)
			go func() { registered <- register(ctx, under) }()
			waitForBlocked(t, f.pool, claim.Conn().PgConn().PID(), "insert into "+row.table+"%")
			if _, err := f.pool.Exec(ctx, `select from policy_head where singleton for update nowait`); err == nil || !strings.Contains(err.Error(), "SQLSTATE 55P03") {
				t.Errorf("lock the head while the registration is in progress: %v; want it held (SQLSTATE 55P03)", err)
			}
			if err := claim.Rollback(ctx); err != nil {
				t.Fatalf("end the other transaction: %v", err)
			}
			if err := <-registered; err != nil {
				t.Fatalf("the registration under the committed policy: %v", err)
			}
			holds("after the registration under the committed policy", 1)
		})
	}
}

// TestAMachineTheNextPolicyAddsLogsInFromTheSwitch: a process that holds the next policy ready refuses
// a machine only that policy lists until the switch, and takes its first login right after it, with no
// restart and before the process has published the new policy itself.
//
// Control: testdata/mutants/oauth-trade-reads-the-served-policy.patch has a trade read the set the
// process serves in place of the committed head's, and the login after the switch is refused.
func TestAMachineTheNextPolicyAddsLogsInFromTheSwitch(t *testing.T) {
	t.Parallel()
	f := newTwoMachineFixture(t)
	activate := machineSwitch(t, f, map[string]string{signInMachine: signInFleet},
		map[string]string{signInMachine: signInFleet, secondMachine: secondFleet})
	status, body := machineTrade(t, f, secondMachine, "added-box-session")
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "lists the machine account "+secondMachine+" for no service")

	activate()
	status, body = machineTrade(t, f, secondMachine, "added-box-session")
	if answer := f.introspected(t, accessTokenOf(t, status, body)); answer.Service != secondFleet {
		t.Fatalf("the added machine's first token names the service %q, want %s", answer.Service, secondFleet)
	}
}

// TestAPaneTradesWhileThePolicyListsItsMachine: a pane's token names its entry's person and no service,
// so a machine the next policy moves to another service keeps its panes, and one it drops has none from
// the switch on, also where the switch lands between a trade's decision and its transaction.
//
// Control: testdata/mutants/oauth-pane-outlives-its-machine.patch leaves the policy unasked, and the
// dropped machine's panes trade on.
func TestAPaneTradesWhileThePolicyListsItsMachine(t *testing.T) {
	t.Parallel()
	const session = "example-pane"
	for _, row := range []struct {
		name   string
		next   map[string]string
		trades bool
	}{
		{"a machine it moves", map[string]string{signInMachine: secondFleet}, true},
		{"a machine it drops", map[string]string{secondMachine: secondFleet}, false},
	} {
		for _, overtaken := range []bool{false, true} {
			when := "after the switch"
			if overtaken {
				when = "between its decision and its transaction"
			}
			t.Run(row.name+", "+when, func(t *testing.T) {
				t.Parallel()
				clk := &activatingClock{Clock: clock.Real()}
				f := newSignInFixtureWith(t, func(c *oauth.Config) {
					c.Exchange.PaneRegistrars = []identity.Account{{Kind: google.Kind, Address: signInMachine}}
					if overtaken {
						c.Exchange.Clock = clk
					}
				}, listing(nil, nil, google.GoogleEntry{Account: signInMachine, Service: signInFleet, Person: person, Project: project}))
				activate := machineSwitch(t, f, map[string]string{signInMachine: signInFleet}, row.next)
				clk.activate = activate
				key, machine := newKey(t), google.Principal(signInMachine)
				if stored, err := f.provider.RegisterPaneSession(t.Context(), machine, session, thumbprint(t, key), 1); err != nil || !stored.Applied {
					t.Fatalf("register the pane = %+v, %v; want it applied", stored, err)
				}
				form := exchangeForm(machine, oauthwire.SubjectTokenTypePaneSession, session)
				if !overtaken {
					f.exchanged(t, form, key)
					activate()
				}
				status, body := f.exchange(t, form, key)
				if !row.trades {
					refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "No live pane session registration admits")
					return
				}
				if answer := f.introspected(t, accessTokenOf(t, status, body)); answer.Person != person || answer.Service != "" {
					t.Fatalf("the pane's token names the person %q and the service %q, want %s and none", answer.Person, answer.Service, person)
				}
			})
		}
	}
}

// TestAPilotRenewsWhileThePolicyListsItsAccount: a renewal presents the binding's key and no machine
// token, so it is held to the policy by a check of its own. Once the next policy drops the pilot's
// account, its binding renews nothing.
//
// Control: testdata/mutants/oauth-renewal-outlives-its-account.patch takes the check out, and the
// binding renews on.
func TestAPilotRenewsWhileThePolicyListsItsAccount(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	activate := machineSwitch(t, f, map[string]string{signInMachine: signInFleet}, map[string]string{secondMachine: secondFleet})
	key := newKey(t)
	b := registerPilot(t, f, key, 1)
	f.exchanged(t, exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key)
	renew := func() (int, map[string]any) {
		status, _, body := f.post(t, "/actor-bindings/"+b.ID+"/renew", nil, key)
		return status, body
	}
	status, body := renew()
	expectTrade(t, "the renewal while the policy lists the pilot's account", status, body, http.StatusOK, "", "")
	activate()
	status, body = renew()
	expectTrade(t, "the renewal once the policy drops the pilot's account", status, body, http.StatusBadRequest, "invalid_grant", "No live actor binding")
}

// TestAPilotNoEntryListsRenewsNothing: a broker that started on the policy without the pilot's account
// has no exchange entry of it, where one that switched to that policy still holds the old entry. The
// binding the account began before renews nothing at either, so a restart gives it nothing back.
//
// Control: testdata/mutants/oauth-renewal-needs-no-entry.patch reads a missing entry as one that names
// no service, as a pod's does, and the binding renews.
func TestAPilotNoEntryListsRenewsNothing(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	b := registerPilot(t, f, key, 1)
	f.exchanged(t, exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key)

	pilot, config, id := pilotSettings(), f.config, f.identities
	id.machines = []google.GoogleEntry{{Account: secondMachine, Service: secondFleet}}
	config.Registry, config.ActorPilot = id.registry(t), &pilot
	config.MachineCredentials, config.PersonSignIns = recordCredential, f.record
	started := newFixtureOn(t, f.dsn, func(c *oauth.Config) { c.Exchange = config })
	status, _, body := started.post(t, "/actor-bindings/"+b.ID+"/renew", nil, key)
	expectTrade(t, "the renewal at a broker with no entry of the pilot's account", status, body, http.StatusBadRequest, "invalid_grant", "No live actor binding")
}
