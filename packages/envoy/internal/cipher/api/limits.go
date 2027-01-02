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

// LauncherLimits bounds a machine's logins: PerAddress per source address, and PerLogin per login.
// A person's device login spends the bucket of the person its login_hint names. A token login
// spends the bucket of the pod its token is bound to, or of its ServiceAccount for a token bound to
// no pod, and then its ServiceAccount's ceiling, PerAccount, which the account's pods share. A login
// its own bucket refuses spends nothing of the ceiling, and one the ceiling refuses gives its own
// bucket's request back. Each bucket is one broker process's own.
type LauncherLimits struct {
	PerAddress ratelimit.Limit
	PerLogin   ratelimit.Limit
	PerAccount ratelimit.Limit
}

// DefaultLauncherLimits are the broker's launcher limits, per process. PerAccount holds a roll of a
// fleet of pods that share one ServiceAccount: about 30 session pods share one account, each logs in
// twice as it starts, and the burst of 120 is two such rolls; the refill of one every 2 seconds fills
// it again in four minutes. Each process keeps its own buckets: a deployment of two processes sums
// two independent ceilings, and one process can refuse its 121st login while the other has its whole
// burst.
var DefaultLauncherLimits = LauncherLimits{
	PerAddress: ratelimit.Limit{Every: 30 * time.Second, Burst: 10},
	PerLogin:   ratelimit.Limit{Every: time.Minute, Burst: 5},
	PerAccount: ratelimit.Limit{Every: 2 * time.Second, Burst: 120},
}

var DefaultTokenLimit = ratelimit.Limit{Every: 500 * time.Millisecond, Burst: 60}

// DefaultAccountLimit bounds the account routes without a bucket of their own, the service, operator and
// edge-listener classes, the approval page's routes and public GET /signin/status.
// They share one bucket per source address and process: burst 200, refilled at fifty a second.
// The spend precedes token verification or a page's first read, so refused requests cause
// neither verification nor issuer-key fetches.
//
// Each caller refuses in its own shape: RATE_LIMITED JSON for bearer traffic, the page's
// own HTML for browser traffic, and RATE_LIMITED JSON naming the address on /signin/status.
// The trusted proxy header selects the source address for this bucket, introspection's and the one of a
// session's mail path.
var DefaultAccountLimit = ratelimit.Limit{Every: 20 * time.Millisecond, Burst: 200}

// DefaultIntrospectionLimit bounds routes declaring readsTokensBack, independently of
// DefaultAccountLimit: 2,800 requests a second, burst 22,400, per source address and process.
// A request spends once before caller verification, even with a forged token.
// The burst is eight seconds of refill. The rate covers one and a half times the projected
// per-process demand when 21,700 live tokens are checked once every six seconds across two
// processes, which is how often readers ask.
var DefaultIntrospectionLimit = ratelimit.PerSecond(2800, 22400)

// DefaultServiceEndLimit bounds GET /v1/service-ends, independently of the two buckets above: 400
// requests a second, burst 3,200, per source address and process. A service asks about each pod that calls
// it once every six seconds at most, so one address can ask about 2,400 pods. A request spends once before
// caller verification, even with a forged token.
var DefaultServiceEndLimit = ratelimit.PerSecond(400, 3200)

// DefaultSessionPathLimit bounds the routes of a session's mail path, independently of
// DefaultAccountLimit: 500 requests a second, burst 1,000, per source address and process.
// A request spends once before caller verification, even with a forged token.
// After the loss of the paths' database one command sets the path of each session that a record names,
// and until then no session signs in. At this rate a read and a change for each of 21,700 sessions are
// let through in a minute and a half.
var DefaultSessionPathLimit = ratelimit.PerSecond(500, 1000)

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
	budget ratelimit.Limit
	log    *slog.Logger
	// perAddress and shared are the two live buckets POST /v1/secrets/{name}/reread is served
	// from, built here at MinReplicas and handed to Register (Buckets). Nothing replaces either
	// of them, so they are read without the lock; what changes under it is the rates they run
	// at.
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
	perAddress, perLogin, perAccount *ratelimit.Keyed
	// address is the source address perAddress keys on: the server's own (server.address), so
	// that every per-address bucket of one listener keys on the one rule that listener reads a
	// caller's address by (clientAddress on the broker's own address, edgeClientAddress at its
	// edge).
	address func(*http.Request) string
	// overall is the one bucket every caller of a device authorization shares beside its own
	// address's (DefaultEdgeDeviceLimit), at the edge alone, under the one key overallKey; nil on
	// the broker's own address. Who spends it, and when, is deviceAuthorization's.
	overall *ratelimit.Keyed
	now     func() time.Time
	loginMu sync.Mutex
}

func newLauncherLimiter(limits LauncherLimits, address func(*http.Request) string, now func() time.Time) *launcherLimiter {
	return &launcherLimiter{
		perAddress: ratelimit.NewKeyed(limits.PerAddress),
		perLogin:   ratelimit.NewKeyed(limits.PerLogin),
		perAccount: ratelimit.NewKeyed(limits.PerAccount),
		address:    address,
		now:        now,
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
	giveBackAt, ok := l.perAddress.TakeAt(l.address(r), l.now())
	if ok {
		return func() { giveBackAt(l.now()) }, false
	}
	refuseWithRetryAfter(w, l.perAddress.Every(), "too many launcher credential requests; try again later")
	return nil, true
}

func (l *launcherLimiter) refuseLogin(w http.ResponseWriter, account, podUID string) (giveBack func(), refused bool) {
	key, whose := "account:"+account, "ServiceAccount"
	if podUID != "" {
		key, whose = podLoginKey(account, podUID), "pod"
	}
	giveBackOwn, giveBackCeiling, ownOK, ceilingOK := l.takeLogin(key, account)
	switch {
	case !ownOK:
		refuseWithRetryAfter(w, l.perLogin.Every(), "too many token logins for this "+whose+"; try again later")
		return nil, true
	case !ceilingOK:
		refuseWithRetryAfter(w, l.perAccount.Every(), "too many token logins for this ServiceAccount; try again later")
		return nil, true
	}
	return func() {
		at := l.now()
		giveBackOwn(at)
		giveBackCeiling(at)
	}, false
}

func (l *launcherLimiter) takeLogin(key, account string) (giveBackOwn, giveBackCeiling func(time.Time), ownOK, ceilingOK bool) {
	l.loginMu.Lock()
	defer l.loginMu.Unlock()
	now := l.now()
	if giveBackOwn, ownOK = l.perLogin.TakeAt(key, now); !ownOK {
		return nil, nil, false, false
	}
	if giveBackCeiling, ceilingOK = l.perAccount.TakeAt(account, now); !ceilingOK {
		giveBackOwn(now)
		return nil, nil, true, false
	}
	return giveBackOwn, giveBackCeiling, true, true
}

func podLoginKey(account, uid string) string {
	return "pod:" + strconv.Itoa(len(account)) + ":" + account + ":" + uid
}

func (l *launcherLimiter) addressAllows(r *http.Request) bool {
	return l.perAddress.AllowAt(l.address(r), l.now())
}

func (l *launcherLimiter) overallAllows() bool {
	return l.overall == nil || l.overall.AllowAt(overallKey, l.now())
}

func (s *server) tokenAllows(r *http.Request) bool {
	return s.tokenLimiter.AllowAt(s.address(r), time.Now())
}

// accountAddressAllows spends one request of the source address's DefaultAccountLimit bucket.
// Browser routes and public sign-in status use it and write their own refusal shapes.
func (s *server) accountAddressAllows(r *http.Request) bool {
	return s.accountLimiter.AllowAt(s.address(r), time.Now())
}

// refuseAccountAddress spends the pre-verification bucket selected by the route's declared
// power. Token-reading routes share introspection's bucket, and the question whether a pod or an account
// has ended has one of its own, so neither takes anything from the approval bucket. The routes of a
// session's mail path have sessionPathLimiter's (authenticate).
// Every bearer class answers the same JSON refusal. Browser routes use accountAddressAllows
// and write their own HTML refusal, while public sign-in status writes address-only JSON.
func (s *server) refuseAccountAddress(w http.ResponseWriter, r *http.Request, needs power) bool {
	limiter := s.accountLimiter
	switch needs {
	case readsTokensBack:
		limiter = s.introspectionLimiter
	case asksServiceEnds:
		limiter = s.serviceEndLimiter
	}
	return s.refuseBearer(w, r, limiter)
}

func (s *server) refuseBearer(w http.ResponseWriter, r *http.Request, limiter *ratelimit.Keyed) bool {
	if limiter.AllowAt(s.address(r), time.Now()) {
		return false
	}
	refuseWithRetryAfter(w, limiter.Every(), "too many requests with a ServiceAccount token; try again later")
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
