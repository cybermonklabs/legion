package api

import (
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/netaddr"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

type LauncherLimits struct {
	PerAddress ratelimit.Limit
	PerLogin   ratelimit.Limit
}

var DefaultLauncherLimits = LauncherLimits{
	PerAddress: ratelimit.Limit{Every: 30 * time.Second, Burst: 10},
	PerLogin:   ratelimit.Limit{Every: time.Minute, Burst: 5},
}

var DefaultTokenLimit = ratelimit.Limit{Every: 500 * time.Millisecond, Burst: 60}

var DefaultAccountLimit = ratelimit.Limit{Every: 20 * time.Millisecond, Burst: 200}

const DefaultRereadBurst = 30

const perAddressFactor = 2

func RereadLimitFor(overall ratelimit.Limit) ratelimit.Limit {
	return ratelimit.Limit{Every: perAddressFactor * overall.Every, Burst: DefaultRereadBurst}
}

const MinReplicas = 2

const MaxSupportedReplicas = 4

func RereadOverallFor(budget ratelimit.Limit, replicas int) ratelimit.Limit {
	n := max(replicas, MinReplicas)
	return ratelimit.Limit{Every: budget.Every * time.Duration(n*n), Burst: budget.Burst}
}

var DefaultRereadOverallLimit = RereadOverallFor(secretstore.DefaultRereadBudget, MinReplicas)

type RereadRate struct {
	budget     ratelimit.Limit
	log        *slog.Logger
	perAddress *ratelimit.Keyed
	shared     *ratelimit.Bucket

	mu       sync.Mutex
	replicas int
}

func NewRereadRate(budget ratelimit.Limit, log *slog.Logger) *RereadRate {
	overall := RereadOverallFor(budget, MinReplicas)
	return &RereadRate{
		budget:     budget,
		log:        log,
		perAddress: ratelimit.NewKeyed(RereadLimitFor(overall)),
		shared:     ratelimit.NewBucket(overall),
	}
}

func (r *RereadRate) Buckets() (perAddress *ratelimit.Keyed, shared *ratelimit.Bucket) {
	return r.perAddress, r.shared
}

func (r *RereadRate) SetReplicas(n int) {
	n = max(n, MinReplicas)
	r.mu.Lock()
	defer r.mu.Unlock()
	if n == r.replicas {
		return
	}
	r.replicas = n
	overall := RereadOverallFor(r.budget, n)
	r.perAddress.SetRatesAt(time.Now(), RereadLimitFor(overall), r.shared, overall)
	r.log.Info("broker reread rate", "replicas", n, "every", overall.Every, "burst", overall.Burst)
	if n > MaxSupportedReplicas {
		r.log.Warn("broker reread rate above the replica count this sizing supports",
			"replicas", n, "every", overall.Every, "store_reads_at_burst", n*n*overall.Burst)
	}
}

type launcherLimiter struct {
	perAddress, perLogin *ratelimit.Keyed
	address              func(*http.Request) string
	overall              *ratelimit.Keyed
}

func newLauncherLimiter(limits LauncherLimits, address func(*http.Request) string) *launcherLimiter {
	return &launcherLimiter{
		perAddress: ratelimit.NewKeyed(limits.PerAddress),
		perLogin:   ratelimit.NewKeyed(limits.PerLogin),
		address:    address,
	}
}

const overallKey = "edge"

var DefaultEdgeDeviceLimit = ratelimit.Limit{Every: 2 * time.Second, Burst: 30}

func clientAddress(r *http.Request, trustedProxyHeader string) string {
	if trustedProxyHeader != "" {
		if lines := r.Header.Values(trustedProxyHeader); len(lines) > 0 {
			hops := strings.Split(lines[len(lines)-1], ",")
			if candidate := strings.TrimSpace(hops[len(hops)-1]); candidate != "" {
				return candidate
			}
		}
	}
	address, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return address
}

const edgeForwardedFor = "X-Forwarded-For"

func edgeClientAddress(r *http.Request) (string, bool) {
	lines := r.Header.Values(edgeForwardedFor)
	if len(lines) != 1 {
		return "", false
	}
	hops := strings.Split(lines[0], ",")
	if len(hops) < 2 {
		return "", false
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(hops[len(hops)-2]))
	if err != nil {
		return "", false
	}
	return edgeAddressKey(addr), true
}

func edgeAddressKey(addr netip.Addr) string {
	addr = netaddr.Canonical(addr)
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}
	return addr.String()
}

func (l *launcherLimiter) refuseAddress(w http.ResponseWriter, r *http.Request) (giveBack func(), refused bool) {
	giveBackAt, ok := l.perAddress.TakeAt(l.address(r), time.Now())
	if ok {
		return func() { giveBackAt(time.Now()) }, false
	}
	refuseWithRetryAfter(w, l.perAddress.Every(), "too many launcher credential requests; try again later")
	return nil, true
}

func (l *launcherLimiter) refuseAccount(w http.ResponseWriter, subject string) (giveBack func(), refused bool) {
	giveBackAt, ok := l.perLogin.TakeAt("account:"+subject, time.Now())
	if ok {
		return func() { giveBackAt(time.Now()) }, false
	}
	refuseWithRetryAfter(w, l.perLogin.Every(), "too many token logins for this ServiceAccount; try again later")
	return nil, true
}

func (l *launcherLimiter) addressAllows(r *http.Request) bool {
	return l.perAddress.AllowAt(l.address(r), time.Now())
}

func (l *launcherLimiter) overallAllows() bool {
	return l.overall == nil || l.overall.AllowAt(overallKey, time.Now())
}

func (s *server) tokenAllows(r *http.Request) bool {
	return s.tokenLimiter.AllowAt(s.address(r), time.Now())
}

func (s *server) accountAddressAllows(r *http.Request) bool {
	return s.accountLimiter.AllowAt(s.address(r), time.Now())
}

func (s *server) refuseAccountAddress(w http.ResponseWriter, r *http.Request) bool {
	if s.accountAddressAllows(r) {
		return false
	}
	refuseWithRetryAfter(w, s.accountLimiter.Every(), "too many requests with a ServiceAccount token; try again later")
	return true
}

func (s *server) refuseReread(w http.ResponseWriter, r *http.Request) bool {
	refused, ok := s.rereadLimiter.AllowBothAt(s.address(r), s.rereadOverall, time.Now())
	if ok {
		return false
	}
	refuseWithRetryAfter(w, refused.Every, "too many secret rereads; try again later")
	return true
}

func refuseWithRetryAfter(w http.ResponseWriter, every time.Duration, msg string) {
	w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(every)))
	writeError(w, http.StatusTooManyRequests, "RATE_LIMITED", msg)
}
