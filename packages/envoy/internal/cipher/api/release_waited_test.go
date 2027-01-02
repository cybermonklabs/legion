package api_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

// mintedValue is the one value a slowMinter mints.
const mintedValue = `{"installations":{"acme":{"installation_id":42,"token":"ghs_minted_while_waiting","expires_at":"2100-01-01T00:00:00Z"}}}`

// slowMinter mints mintedValue at each call, once the test closes goOn, and tells of each value that it
// takes back.
type slowMinter struct {
	minting, goOn chan struct{}
	gaveBack      chan string
}

func (m *slowMinter) mint(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
	m.minting <- struct{}{}
	select {
	case <-m.goOn:
		return secrets.Minted{Value: mintedValue}, nil
	case <-ctx.Done():
		return secrets.Minted{}, ctx.Err()
	}
}

func (m *slowMinter) giveBack(_ context.Context, _, value, _ string) { m.gaveBack <- value }

// waitingRelease is a broker with one client of Dispatch on a clock that stands still, and a grant
// of the minted PRIV_TOKEN.
type waitingRelease struct {
	*testServer
	clock    *clocktest.Fake
	dispatch *projectaccesstest.Server
	minter   *slowMinter
	session  enrolled
	grant    string
}

func newWaitingRelease(t *testing.T, projectChecks bool) *waitingRelease {
	t.Helper()
	r := &waitingRelease{
		clock: clocktest.New(time.Now()),
		dispatch: projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{"PRIV": privateTo(testApprover, hiddenInsider)},
			map[string]string{testApprover: projectaccess.MemberFull, hiddenInsider: projectaccess.MemberFull}),
		minter: &slowMinter{minting: make(chan struct{}, 2), goOn: make(chan struct{}), gaveBack: make(chan string, 2)},
	}
	r.testServer = newTestServerOf(t, "", heldReadsOnFake{r.clock}, testwait.BoundArm(t), func(d *api.Deps) {
		client := projectaccess.New(r.dispatch.URL, r.dispatch.Account, nil)
		client.UseClock(r.clock.Now)
		client.Keep(d.Machine.Store, nil, nil)
		token := policytest.TypeSecret("PRIV_TOKEN", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		if projectChecks {
			token.Tags[policy.TagProject] = "PRIV"
		}
		local := memory.New(token)
		loader := policytest.Loader(local)
		loader.Configuration.ProjectChecks = projectChecks
		loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, d.Machine.Policy, policytest.ProfilesFile(policytest.AppProfile("PRIV_TOKEN"))))
		current := policytest.Bound(t, loader, d.Machine.Store, nil)
		d.Policy, d.Machine.Policy, d.Machine.Secrets, d.Machine.Projects = current, current, local, client
		d.Machine.ProjectsUnder = requests.ProjectsByPolicy
		d.Machine.Clock = r.clock
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: r.minter.mint}}
		d.Machine.GiveBacks = map[string]requests.GiveBack{policy.TypeGitHubApp: r.minter.giveBack}
		d.Hold = hold.New(hold.Config{Access: client, Now: r.clock.Now})
	})
	r.session = r.sessionAs(t, "waits", testApprover, "PRIV")
	r.grant = *r.askWith(t, r.session, privReason, "PRIV_TOKEN", "granted").GrantID
	return r
}

// loses stores loss as the copy of the broker does that Dispatch tells of it.
func (r *waitingRelease) loses(t *testing.T, loss wire.AccessLoss) {
	t.Helper()
	if err := oauthstore.New(r.Store.Pool).EndLost(testwait.Context(t), []wire.AccessLoss{loss}); err != nil {
		t.Fatal(err)
	}
}

// TestAReleaseThatWaitedIsCheckedAgain: a release waits eleven seconds, for its mint or for the lock
// of the grant's row. Whoever has lost the secret's project, has become limited or is held since gets
// no value: what was minted is given back and no grant.used row is written. The release of a person who
// lost nothing, while another one did, goes through with the value it had minted.
func TestAReleaseThatWaitedIsCheckedAgain(t *testing.T) {
	t.Parallel()
	waits := []struct {
		name string
		row  bool
	}{{"in the mint", false}, {"for the grant's row", true}}
	for _, happens := range []struct {
		name   string
		to     func(*testing.T, *waitingRelease)
		status int
		code   string
	}{
		{"the person loses the project", func(t *testing.T, r *waitingRelease) {
			r.dispatch.SetRow("PRIV", privateTo(hiddenInsider))
			r.loses(t, newLoss(testApprover, "PRIV"))
		}, http.StatusForbidden, "GRANT_NOT_LIVE"},
		{"the person becomes limited", func(t *testing.T, r *waitingRelease) {
			loss := newLoss(testApprover, "")
			loss.Limited = true
			r.dispatch.SetMemberKind(testApprover, projectaccess.MemberRestricted)
			r.loses(t, loss)
		}, http.StatusForbidden, "GRANT_NOT_LIVE"},
		{"the person is held", func(_ *testing.T, r *waitingRelease) {
			r.dispatch.SetHeld(testApprover, true)
		}, http.StatusForbidden, "MEMBERSHIP_HELD"},
		{"another person loses the project", func(t *testing.T, r *waitingRelease) {
			r.dispatch.SetRow("PRIV", privateTo(testApprover))
			r.loses(t, newLoss(hiddenInsider, "PRIV"))
		}, http.StatusOK, ""},
	} {
		for _, wait := range waits {
			t.Run(happens.name+" during a wait "+wait.name, func(t *testing.T) {
				t.Parallel()
				r := newWaitingRelease(t, true)
				answered := make(chan answerRead, 1)
				go func() {
					answered <- r.as(t, r.session, http.MethodPost, "/v1/grants/"+r.grant+"/values")
				}()
				testwait.Receive(t, "the release to reach its mint", r.minter.minting)
				goOn := func() { close(r.minter.goOn) }
				if wait.row {
					holder, err := r.Store.Pool.Begin(testwait.Context(t))
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = holder.Rollback(context.Background()) }()
					if _, err := holder.Exec(testwait.Context(t), `select 1 from grants where id = $1 for no key update`, r.grant); err != nil {
						t.Fatal(err)
					}
					goOn()
					storetest.AwaitLockWaiters(t, r.Store.Pool, holder, 1)
					goOn = func() { _ = holder.Rollback(context.Background()) }
				}
				happens.to(t, r)
				r.clock.Advance(11 * time.Second)
				goOn()
				got := testwait.Receive(t, "the release to answer", answered)

				used := len(r.column(t, `select id::text from audit where kind = 'grant.used' and grant_id = $1`, r.grant))
				if again := len(r.minter.minting); again != 0 {
					t.Errorf("the release minted %d more values after its wait; want none", again)
				}
				if happens.status != http.StatusOK {
					requireAnswered(t, "the release", got, happens.status, happens.code)
					if used != 0 {
						t.Errorf("the refused release wrote %d grant.used rows; want none", used)
					}
					if back := testwait.Receive(t, "the minted value to be given back", r.minter.gaveBack); back != mintedValue {
						t.Errorf("the refused release gave back %q; want what it minted", back)
					}
					return
				}
				values := decode[struct {
					Values map[string]string `json:"values"`
				}](t, []byte(got.body)).Values
				if got.status != http.StatusOK || values["PRIV_TOKEN"] != mintedValue || used != 1 {
					t.Fatalf("the release = %d %s, with %d grant.used rows; want 200 with the minted value, and one row", got.status, got.body, used)
				}
			})
		}
	}
}

func TestAReleaseChecksTheHoldWhenProjectChecksActivate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		held bool
	}{
		{"held", true},
		{"unheld", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWaitingRelease(t, false)
			current := r.deps.Policy
			first := current.Get()
			if first.Configuration().ProjectChecks {
				t.Fatal("the initial policy checks projects")
			}
			file := policytest.ProfilesFile(policytest.AppProfile("PRIV_TOKEN"))
			activate := r.holdNext(t, file, r.machine.Secrets.(*memory.Store), func(c *policy.Configuration) {
				c.ProjectChecks = true
			})
			r.dispatch.SetHeld(testApprover, row.held)

			goOn := sync.OnceFunc(func() { close(r.minter.goOn) })
			t.Cleanup(goOn)
			answered := make(chan answerRead, 1)
			go func() {
				answered <- r.as(t, r.session, http.MethodPost, "/v1/grants/"+r.grant+"/values")
			}()
			testwait.Receive(t, "the release to reach its mint under the initial policy", r.minter.minting)
			activate()
			goOn()
			got := testwait.Receive(t, "the release to answer under the new policy", answered)

			if set := current.Get(); set.Head.ProfileGeneration != first.Head.ProfileGeneration+1 || !set.Configuration().ProjectChecks {
				t.Fatalf("the release did not reach the activated policy that checks projects: generation %d, checks %t", set.Head.ProfileGeneration, set.Configuration().ProjectChecks)
			}
			used := len(r.column(t, `select id::text from audit where kind = 'grant.used' and grant_id = $1`, r.grant))
			values := decode[struct {
				Values map[string]string `json:"values"`
			}](t, []byte(got.body)).Values
			if row.held {
				if len(values) != 0 || used != 0 {
					t.Errorf("the held release returned %d values and wrote %d grant.used rows; want none", len(values), used)
				}
				requireAnswered(t, "the held release after activation", got, http.StatusForbidden, "MEMBERSHIP_HELD")
				return
			}
			if got.status != http.StatusOK || values["PRIV_TOKEN"] != mintedValue || used != 1 {
				t.Errorf("the unheld release = %d %s, with %d grant.used rows; want 200 with the minted value and one row", got.status, got.body, used)
			}
		})
	}
}
