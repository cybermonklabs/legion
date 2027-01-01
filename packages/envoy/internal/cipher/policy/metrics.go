package policy

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// The read label of broker_policy_store_reads_total: what one call the policy made to the store
// was.
var (
	// readList is one Store.List, the whole-namespace listing a Load takes.
	readList = [2]string{"read", "list"}
	// readDescribe is one Store.Describe, the single-name read a LoadOne takes.
	readDescribe = [2]string{"read", "describe"}
	// readValue is one Store.Read of a type secret's value, which Current makes once for each
	// version and type it lists, to decode it.
	readValue = [2]string{"read", "value"}
)

// NewStoreReads registers broker_policy_store_reads_total on r and answers it, for the Loader's
// StoreReads. It is the one observable for "this pod read the secret store": the broker logs no
// line for a read whose secrets it serves, and every read spends the store's quota, which on
// Secret Manager the whole project shares. It is built before the Loader's first load, which
// NewCurrent takes before any *Current exists, so the boot's own reads, its value reads included,
// are counted too. NewUnservableSecrets is the other half, registered once that Current exists.
func NewStoreReads(r *metrics.Registry) *metrics.Counter {
	return r.NewCounter("broker_policy_store_reads_total",
		"Calls the policy made to the secret store, by read: list for a whole-namespace load, describe for one secret's reread, value for a typed value read to validate the payload or confirm its version.")
}

// NewUnservableSecrets registers broker_unservable_secrets on r, read from c's live policy
// (Current.Get) at each scrape: one series of value 1 for each secret it refuses to serve
// (Set.Refused), labelled secret (the store's whole name of the secret, or "profile:" and a
// refused profile's name, the name its RefusedMessage line carries), reason and owner
// (Refusal.Owner). So the gauge holds the standing
// state the state-change lines only mark the edges of: a secret that becomes servable or leaves
// the store leaves the scrape at the next one, with no call to remove it, and a reread of a name
// the store does not hold adds none. It takes the Current NewCurrent answered, so it is
// registered once NewCurrent has, after NewStoreReads, whose counter the first load already
// counts through. The labels are store metadata the owners write, never a caller's text, and
// never a value. A store id in private is the broker's own credential, which the policy never
// serves to a caller (the ordinary grades' GitHub App secret). Its expected shape carries no
// owner tag and no tier tag (BrokerCredentialFault), so the policy refuses it ReasonOwnerTagMissing
// at its owner check and weighs nothing after it. The gauge leaves it out while it is refused so
// and the load's observation of it has that shape, so the expected refusal does not read as a
// fault to fix. It counts it, under that same reason and its RefusedMessage line's labels, when
// the observation shows anything else wrong: a tier tag, a type that is no GitHub App type, or no
// current value. It counts it under its own reason, as it counts every secret, when the policy
// refuses it for anything before the owner check (a malformed name, a name two secrets hold) or
// for an owner tag that names nobody. Two faults it cannot see: the load asks the store whether
// a secret is on the agent-secrets key only after the owner and tier checks, so it never asks for
// this one, and the policy reads and decodes the values of served secrets alone, never a refused
// one's. A refusal with no observation of its secret is counted.
func NewUnservableSecrets(r *metrics.Registry, c *Current, private ...string) {
	r.NewGaugeSetFunc("broker_unservable_secrets",
		"Secrets under the namespace the policy refuses to serve, one series of value 1 each, by the secret's store id, the reason and its owner tag (empty when that tag is missing or malformed). The broker's own credentials are left out while they carry no owner or tier tag, a GitHub App type and a current value, the shape the broker reads them in.",
		func() []metrics.GaugeSample {
			set := c.Get()
			samples := make([]metrics.GaugeSample, 0, len(set.Refused))
			for id, refusal := range set.Refused {
				if refusal.Reason == ReasonOwnerTagMissing && slices.Contains(private, id) && brokerCredentialShaped(set.observed[id]) {
					continue
				}
				samples = append(samples, metrics.GaugeSample{
					Labels: [][2]string{{"secret", id}, {"reason", refusal.Reason}, {"owner", refusal.Owner}},
					Value:  1,
				})
			}
			return samples
		})
}

// brokerCredentialShaped reports whether the load's observation o of a secret has the shape of
// the broker's own credential (BrokerCredentialFault), from the metadata the load observed and no
// call to the store, and is false where the set holds no observation of the secret.
func brokerCredentialShaped(o *sourceMetadata) bool {
	return o != nil && BrokerCredentialFault(secretstore.Listing{Source: o.Source, Tags: o.Tags, HasCurrentValue: o.HasCurrentValue, Duplicates: o.Duplicates}) == ""
}

// NewPolicyGauges registers the two policy gauges on r, read from c at each scrape:
// broker_policy_revision, the revision c has adopted, and broker_policy_age_seconds, the age of
// the shared full-validation observation of that revision while it is the head's (policyAge). It
// is registered beside NewUnservableSecrets, on the Current NewCurrent answered.
func NewPolicyGauges(r *metrics.Registry, c *Current) {
	r.NewGaugeFunc("broker_policy_revision", "The complete policy revision this process has adopted; zero means none.", func() int64 {
		return c.Get().Head.Revision
	})
	r.NewFloatGaugeFunc("broker_policy_age_seconds",
		"Seconds since the listing start of the shared full-validation observation of the policy revision this process has adopted, while that revision is the head's; NaN when the head is another revision, when no observation of the head's revision exists, or when the head could not be read.",
		c.policyAge)
}

// policyAgeRead bounds the scrape's read of the head (policyAge), so a database that does not
// answer holds a scrape no longer.
const policyAgeRead = 2 * time.Second

// policyAge is broker_policy_age_seconds at one scrape: how long ago, by c's clock, the shared
// full-validation observation began its listing (policyrev.Head.ValidatedAt), read from the head
// at the scrape within policyAgeRead, where the head is the revision c has adopted (Set.Head) and
// that observation is of it. NaN, never a fresh zero, where freshness is unknown: an unbound
// Current, a process that has adopted no revision, a head of another revision (one this process
// has not caught up with, whatever revision its observation is of), an observation of another
// revision than the head's (a partial reread's new revision before its first full validation),
// and a read that failed. Approvals and releases refuse at 600 seconds of this age (requests'
// PolicyAgeLimit), read on their own clock in their own fence.
func (c *Current) policyAge() float64 {
	adopted := c.Get().Head.Revision
	if c.loader.Revisions == nil || adopted == 0 {
		return math.NaN()
	}
	ctx, cancel := context.WithTimeout(context.Background(), policyAgeRead)
	defer cancel()
	head, err := c.loader.Revisions.PolicyIdentity(ctx)
	if err != nil || head.Revision != adopted || head.ValidatedRevision != adopted {
		return math.NaN()
	}
	return c.now().Sub(head.ValidatedAt).Seconds()
}
