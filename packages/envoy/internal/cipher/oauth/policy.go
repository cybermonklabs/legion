package oauth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// MintedEntry is the dpop entry one policy set serves a minted capability under: the digest each
// grant of it is stamped with, which the proxy holds the grant to, and the hosts its placeholder is
// spent at.
type MintedEntry struct {
	Digest string
	Hosts  []string
}

// pinnedPolicy is the policy set one request is decided under, captured at the first use and the
// same at every later one: the exchange decides in several steps, some of them called back by the
// OAuth library, and all of them share the request's context (pinIssuer).
type pinnedPolicy struct {
	mu    sync.Mutex
	set   *policy.Set
	taken bool
}

type pinnedPolicyKey struct{}

// pinPolicy is ctx carrying a place for the request's set, for a provider with a policy.
func (p *Provider) pinPolicy(ctx context.Context) context.Context {
	if p.policy == nil || ctx.Value(pinnedPolicyKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, pinnedPolicyKey{}, &pinnedPolicy{})
}

// policySet is the set the request of ctx is decided under, held to the committed head's profile
// generation, profile file and configuration (policy.Current.AtHeadGeneration): what the exchange
// reads of it, whether projects are checked and the minted capabilities' entries, belongs to the
// generation and to no revision. It is nil for a provider with no policy.
func (p *Provider) policySet(ctx context.Context) (*policy.Set, error) {
	pinned, _ := ctx.Value(pinnedPolicyKey{}).(*pinnedPolicy)
	if pinned == nil {
		return p.capturePolicy(ctx)
	}
	pinned.mu.Lock()
	defer pinned.mu.Unlock()
	if !pinned.taken {
		set, err := p.capturePolicy(ctx)
		if err != nil {
			return nil, err
		}
		pinned.set, pinned.taken = set, true
	}
	return pinned.set, nil
}

func (p *Provider) capturePolicy(ctx context.Context) (*policy.Set, error) {
	if p.policy == nil {
		return nil, nil
	}
	set, err := p.policy.AtHeadGeneration(ctx)
	if err != nil {
		return nil, policyUnusable(err)
	}
	return set, nil
}

// repinPolicy captures the request's set again, once the committed head has moved past the one it
// held.
func (p *Provider) repinPolicy(ctx context.Context) (*policy.Set, error) {
	set, err := p.capturePolicy(ctx)
	if err != nil {
		return nil, err
	}
	if pinned, _ := ctx.Value(pinnedPolicyKey{}).(*pinnedPolicy); pinned != nil {
		pinned.mu.Lock()
		defer pinned.mu.Unlock()
		pinned.set, pinned.taken = set, true
	}
	return set, nil
}

func policyUnusable(err error) error {
	return oauth2.ErrTemporarilyUnavailable.WithHint("This broker could not decide the request under its committed policy; try again.").WithWrap(err).WithDebugError(err)
}

// dispatchUnder is the client of Dispatch and the hold gate a decision under set asks: neither
// where set's configuration checks no project, though this process can hold both for its other
// policy generation (ExchangeConfig.ProjectsUnder).
func (p *Provider) dispatchUnder(set *policy.Set) (projectaccess.Access, *hold.Gate) {
	if p.exchange.ProjectsUnder == nil {
		return p.exchange.Projects, p.exchange.Hold
	}
	access := p.exchange.ProjectsUnder(set, p.exchange.Projects)
	if access == nil {
		return nil, nil
	}
	return access, p.exchange.Hold
}

// dispatch is dispatchUnder of the request's set.
func (p *Provider) dispatch(ctx context.Context) (projectaccess.Access, *hold.Gate, error) {
	set, err := p.policySet(ctx)
	if err != nil {
		return nil, nil, err
	}
	access, gate := p.dispatchUnder(set)
	return access, gate, nil
}

// holdOf is the hold gate's verdict on person under the request's set. A process that cannot read
// which policy is committed asks the gate it has, as the API's own hold step does: that can only
// hold more.
func (p *Provider) holdOf(ctx context.Context, person string) hold.Verdict {
	_, gate, err := p.dispatch(ctx)
	if err != nil {
		gate = p.exchange.Hold
	}
	return gate.Decide(ctx, person)
}

// machineAccount is the account a machine's principal names (google.Principal): what follows its
// kind.
func machineAccount(principal string) string {
	_, account, _ := strings.Cut(principal, ":")
	return account
}

// machineUnder gives a trade that a machine stands behind the service the machine's account proves
// under set (policy.Attribution.MachineService). The exchange's entries are of the machines of every
// policy generation this process was given, so an entry says who the machine is and what its token
// may name, and set says whether the account is a service's at all, and whose. The machine is the
// trade's own principal or, for a person's sign-in, the account actor it is made on. fleet is the
// service its entry gives it, "" for a trade no machine stands behind, which is left as it is.
// service is the one its token names: the same one for a machine whose entry names neither a person
// nor a job, "" beside a person, and a job's own account, which no policy moves. A machine set
// lists for no service is refused as a process that started on set refuses it, an account no entry
// lists (exchange.ErrNoEntry).
func machineUnder(set *policy.Set, principal, actor string, fleet, service *string) error {
	if *fleet == "" {
		return nil
	}
	account := actor
	if account == "" {
		account = machineAccount(principal)
	}
	proved := set.Attribution().MachineService(account, *fleet)
	if proved == "" {
		return fmt.Errorf("%w: the broker's policy lists the machine account %s for no service", exchange.ErrNoEntry, account)
	}
	if *service == *fleet {
		*service = proved
	}
	*fleet = proved
	return nil
}

// machineListed reports whether set lists the machine whose exchange entry is listing, for whichever
// service: what a pane's trade needs of it, since its token names none. An entry that gives no
// service is a pod's, which no policy lists as a machine, and is true here.
func machineListed(set *policy.Set, listing exchange.Listing) bool {
	return listing.Service == "" || set.Attribution().MachineService(machineAccount(listing.Principal), listing.Service) != ""
}

// subjectRefused is the answer of a trade whose subject the exchange's own decision refuses for err.
func subjectRefused(err error) error {
	return oauth2.ErrInvalidRequest.WithHintf("The subject token was refused: %s.", err).WithWrap(err).WithDebugError(err)
}

var errPolicyMoved = fmt.Errorf("%w: it moved again each time the request was decided", policy.ErrPolicyStale)

// beginUnder begins the transaction a trade mints in, holding the committed head's row until it
// ends, so no activation commits between the decision and the mint. Where the head has moved past
// the request's set, it captures the policy again, which the minted entry is then read from too, and
// has ask decide again whatever of the trade a policy decides, which is what it asks of Dispatch and
// which service its machine is, before it begins again; ask's error is the new policy's own
// refusal. ask runs outside any transaction, and more than once where more than one policy
// activates. It answers an OAuth error or ask's.
//
// person is whose sign-in the trade records, "" for a trade that records none. Recording it takes
// that person's lock, so the transaction takes it first and the head's share second, in each try. A
// trade that shared the head while it waited for its person would hold an activation up for as long.
func (p *Provider) beginUnder(ctx context.Context, person string, ask func(context.Context) error) (context.Context, error) {
	set, err := p.policySet(ctx)
	if err != nil {
		return nil, err
	}
	for tries := (policy.Tries{}); tries.Under(set); {
		tx, err := p.store.BeginTX(ctx)
		if err != nil {
			return nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
		}
		holds := false
		if err = lockPerson(tx, person); err == nil {
			holds, err = headHolds(tx, set)
		}
		if err == nil && holds {
			return tx, nil
		}
		// The head's share is given up before the policy is captured again, since a switch can
		// commit a revision, which waits for every share of the head.
		_ = p.store.Rollback(tx)
		if err != nil {
			return nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
		}
		if set, err = p.repinPolicy(ctx); err != nil {
			return nil, err
		}
		if err := ask(ctx); err != nil {
			return nil, err
		}
	}
	return nil, policyUnusable(errPolicyMoved)
}

// lockPerson takes person's lock (store.LockPerson) in tx's transaction, and none for "".
func lockPerson(tx context.Context, person string) error {
	if person == "" {
		return nil
	}
	held, ok := oauthstore.TxFrom(tx)
	if !ok {
		return errors.New("oauth: a person is locked in the store's transaction")
	}
	return store.LockPerson(tx, held, person)
}

// headHolds shares the committed head's row in tx's transaction and reports whether the head is of
// set's profile generation, profile file and configuration.
func headHolds(tx context.Context, set *policy.Set) (bool, error) {
	if set == nil || set.Head.Revision == 0 {
		return true, nil
	}
	held, ok := oauthstore.TxFrom(tx)
	if !ok {
		return false, errors.New("oauth: the policy is held in the store's transaction")
	}
	head, err := store.SharePolicyHead(tx, held)
	return err == nil && head.Exactly(set.Head.ProfileGeneration, set.Head.ProfileFileDigest, set.Head.ConfigurationDigest), err
}

// ErrRegistrationOvertaken is a registration whose registrar was checked under a policy that is no
// longer the committed one. It wrote nothing, and its registrar is to be checked again.
var ErrRegistrationOvertaken = fmt.Errorf("%w: it moved after the registrar was checked", policy.ErrPolicyStale)

// registerUnder runs write, a registration, in a transaction that holds the committed head's row
// first. under is the policy its registrar was checked with, so no activation that takes the
// registrar out commits between that check and the registration.
func (p *Provider) registerUnder(ctx context.Context, under *policy.Set, write func(tx context.Context) error) error {
	tx, err := p.store.BeginTX(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = p.store.Rollback(tx) }()
	holds, err := headHolds(tx, under)
	if err != nil {
		return err
	}
	if !holds {
		return ErrRegistrationOvertaken
	}
	if err := write(tx); err != nil {
		return err
	}
	return p.store.Commit(tx)
}
