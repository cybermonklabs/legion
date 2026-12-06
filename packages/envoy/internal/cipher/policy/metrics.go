package policy

import "github.com/prometheus/client_golang/prometheus"

// The read label of broker_policy_store_reads_total: what one call the policy made to the store
// was.
const (
	// readList is one Store.List, the whole-namespace listing a Load takes.
	readList = "list"
	// readDescribe is one Store.Describe, the single-name read a LoadOne takes.
	readDescribe = "describe"
	// readValue is one Store.Read of a type secret's value, which Current makes once for each
	// version and type it lists, to decode it.
	readValue = "value"
)

// NewStoreReads registers broker_policy_store_reads_total on r and answers it, for the Loader's
// StoreReads. It is the one observable for "this pod read the secret store": the broker logs no
// line for a read whose secrets it serves, and every read spends the store's quota, which on
// Secret Manager the whole project shares. It is built before the Loader's first load, which
// NewCurrent takes before any *Current exists, so the boot's own reads, its value reads included,
// are counted too. NewUnservableSecrets is the other half, registered once that Current exists.
func NewStoreReads(r prometheus.Registerer) *prometheus.CounterVec {
	reads := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "broker_policy_store_reads_total",
		Help: "Calls the policy made to the secret store, by read: list for a whole-namespace load, describe for one secret's reread, value for one type secret's value read at a version or type the pod had not decoded.",
	}, []string{"read"})
	r.MustRegister(reads)
	return reads
}

func (l Loader) countRead(read string) {
	if l.StoreReads != nil {
		l.StoreReads.WithLabelValues(read).Inc()
	}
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
func NewUnservableSecrets(r prometheus.Registerer, c *Current) {
	r.MustRegister(&unservableSecrets{
		current: c,
		desc: prometheus.NewDesc("broker_unservable_secrets",
			"Secrets under the namespace the policy refuses to serve, one series of value 1 each, by the secret's store id, the reason and its owner tag (empty when that tag is missing or malformed).",
			[]string{"secret", "reason", "owner"}, nil),
	})
}

// unservableSecrets reads the live policy on every collection. A refused secret that becomes
// servable leaves the next scrape, and a policy with no refusals emits no sample.
type unservableSecrets struct {
	current *Current
	desc    *prometheus.Desc
}

func (c *unservableSecrets) Describe(descs chan<- *prometheus.Desc) {
	descs <- c.desc
}

func (c *unservableSecrets) Collect(samples chan<- prometheus.Metric) {
	for id, refusal := range c.current.Get().Refused {
		sample, err := prometheus.NewConstMetric(c.desc, prometheus.GaugeValue, 1, id, refusal.Reason, refusal.Owner)
		if err != nil {
			samples <- prometheus.NewInvalidMetric(c.desc, err)
			continue
		}
		samples <- sample
	}
}
