package policy

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/metrics"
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

// The cause and result labels of broker_policy_full_loads_total: why a full load ran, and how it
// ended. lost_claim belongs to the scheduled cause alone.
const (
	causeInitial   = "initial"
	causeScheduled = "scheduled"
	causeCatchUp   = "catch_up"

	resultSuccess   = "success"
	resultFailure   = "failure"
	resultLostClaim = "lost_claim"
)

// fullLoadSeries is every cause and result broker_policy_full_loads_total carries, the series
// NewFullLoads declares at zero.
var fullLoadSeries = [][2]string{
	{causeInitial, resultSuccess}, {causeInitial, resultFailure},
	{causeScheduled, resultSuccess}, {causeScheduled, resultFailure}, {causeScheduled, resultLostClaim},
	{causeCatchUp, resultSuccess}, {causeCatchUp, resultFailure},
}

// NewFullLoads registers broker_policy_full_loads_total on r, with each of its seven cause and
// result series declared at zero, and answers it, for the Loader's FullLoads. It is built before
// the Loader's first load, beside NewStoreReads, so the first loads count and a reader finds every
// series from the process's start: a series missing from a scrape is a scrape that missed it,
// never a zero. Its labels are the bounded cause and result alone; no attempt or claimant identity
// becomes a label.
func NewFullLoads(r *metrics.Registry) *metrics.Counter {
	loads := r.NewCounter("broker_policy_full_loads_total",
		"Full policy loads this process finished, by cause (initial, scheduled, catch_up) and result (success once its guarded commit committed, lost_claim for a scheduled load whose period claim was no longer its own, failure).")
	for _, series := range fullLoadSeries {
		loads.Declare([2]string{"cause", series[0]}, [2]string{"result", series[1]})
	}
	return loads
}

// countLoad counts one finished full load of cause that ended in err (Loader.FullLoads): success
// for nil, and for a scheduled commit that committed though its answer was lost (errServedUnadopted);
// lost_claim for a scheduled load whose claim was gone at its commit; failure otherwise.
func (c *Current) countLoad(cause string, err error) {
	result := resultFailure
	switch {
	case err == nil, cause == causeScheduled && errors.Is(err, errServedUnadopted):
		result = resultSuccess
	case cause == causeScheduled && errors.Is(err, policyrev.ErrClaimLost):
		result = resultLostClaim
	}
	c.loader.FullLoads.Inc([2]string{"cause", cause}, [2]string{"result", result})
}

// NewStoreReads registers broker_policy_store_reads_total on r and answers it, for the Loader's
// StoreReads. It is the one observable for "this pod read the secret store": the broker logs no
// line for a read whose secrets it serves, and every read spends the store's quota, which on
// Secret Manager the whole project shares. It is built before the Loader's first load, which
// NewCurrent takes before any *Current exists, so the boot's own reads, its value reads included,
// are counted too. NewUnservableSecrets is the other half, registered once that Current exists.
func NewStoreReads(r *metrics.Registry) *metrics.Counter {
	return r.NewCounter("broker_policy_store_reads_total",
		"Calls the policy made to the secret store, by read: list for a whole-namespace load, describe for one secret's reread, value for one type secret's value read at a version or type the pod had not decoded.")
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
// never a value.
func NewUnservableSecrets(r *metrics.Registry, c *Current) {
	r.NewGaugeSetFunc("broker_unservable_secrets",
		"Secrets under the namespace the policy refuses to serve, one series of value 1 each, by the secret's store id, the reason and its owner tag (empty when that tag is missing or malformed).",
		func() []metrics.GaugeSample {
			refused := c.Get().Refused
			samples := make([]metrics.GaugeSample, 0, len(refused))
			for id, refusal := range refused {
				samples = append(samples, metrics.GaugeSample{
					Labels: [][2]string{{"secret", id}, {"reason", refusal.Reason}, {"owner", refusal.Owner}},
					Value:  1,
				})
			}
			return samples
		})
}

// NewPolicyGauges registers the three policy gauges on r, read from c at each scrape:
// broker_policy_revision, the revision c has adopted; broker_policy_age_seconds, the age of the
// shared full-validation observation of that revision while it is the head's (policyAge); and
// broker_policy_loader_served_period_start_seconds, the start of the last scheduled period this
// process's own claimed load served (servedPeriodStart). It is registered beside
// NewUnservableSecrets, on the Current NewCurrent answered.
func NewPolicyGauges(r *metrics.Registry, c *Current) {
	r.NewGaugeFunc("broker_policy_revision", "The complete policy revision this process has adopted; zero means none.", func() int64 {
		return c.Get().Head.Revision
	})
	r.NewFloatGaugeFunc("broker_policy_age_seconds",
		"Seconds since the listing start of the shared full-validation observation of the policy revision this process has adopted, while that revision is the head's; NaN when the head is another revision, when no observation of the head's revision exists, or when the head could not be read.",
		c.policyAge)
	r.NewFloatGaugeFunc("broker_policy_loader_served_period_start_seconds",
		"Unix seconds of the UTC start of the last scheduled policy period this process's own claimed load served, once its commit confirmed it; NaN before its first. Never another process's period.",
		c.servedPeriodStart)
}

// servedPeriodStart is broker_policy_loader_served_period_start_seconds at one scrape: the Unix
// start of the latest period whose scheduled load this process claimed and confirmed served by its
// own commit (recordServed), and NaN until it has. Nothing copies another process's period into it.
func (c *Current) servedPeriodStart() float64 {
	return math.Float64frombits(c.served.Load())
}

// recordServed records a period this process's own scheduled load confirmed served. A load can
// confirm on its goroutine after a later period's load did, so this update never moves the gauge
// back. The initial NaN admits every period, including epoch zero and periods before it.
func (c *Current) recordServed(start time.Time) {
	period := float64(start.Unix())
	for {
		was := c.served.Load()
		if recorded := math.Float64frombits(was); recorded >= period {
			return
		}
		if c.served.CompareAndSwap(was, math.Float64bits(period)) {
			return
		}
	}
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
