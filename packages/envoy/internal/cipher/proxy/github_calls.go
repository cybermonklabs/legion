// packages/envoy/internal/cipher/proxy/github_calls.go
// broker_airlock_github_calls_total: each call this pod sends to the GitHub API host and GitHub
// answers, that is each call it forwards and each repository owner lookup it sends to forward one
// (githubOwnerLookup), counted by the installation whose token the call carries, the configured
// profile it is handled for (for a lookup, that of the call it was sent for), and whether it is a
// repeat. A repeat is a GITHUB_READ REST GET that GitHub answered 304, or one of the exact URL that
// GitHub already answered a GITHUB_READ REST GET of the same grant for on this pod in the same UTC
// hour, the hour each answer arrived in: only such a GET records the identity a repeat is read
// against. A lookup for a GITHUB_READ call is such a GET, of /repositories/{id}. The proxy is the
// one producer of this series: no log line is counted into it.
package proxy

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// gitHubReadProfile is the configured profile whose calls can be repeats: only a REST GET handled
// for a profile of this name counts as one (githubCalls.count). A call of every other profile or
// secret counts with repeat false, whatever URL it repeats.
const gitHubReadProfile = "GITHUB_READ"

// NewGitHubCalls registers broker_airlock_github_calls_total on r, the counter Options.GitHubCalls
// takes.
func NewGitHubCalls(r *metrics.Registry) *metrics.Counter {
	return r.NewCounter("broker_airlock_github_calls_total",
		"Calls that the airlock's proxy on this pod sent to the GitHub API host and that GitHub answered, a 304 among them: each call it forwarded, and each repository owner lookup it sent to forward one. installation is the GitHub App installation whose token the call carried, as the value generation the proxy selected names it, and empty for a credential of no installation. profile is the configured profile or secret name the call was handled for, and for an owner lookup that of the call it was sent for. repeat is true for a GITHUB_READ REST GET, an owner lookup for a GITHUB_READ call among them, that GitHub answered 304 or of a URL that GitHub already answered a GITHUB_READ REST GET of the same grant for on this pod in the same UTC hour, the hour each answer arrived in, and false for every other call.")
}

// githubCall is what one call counts under. Each field comes from the grant and the value
// generation the proxy selected for the call, and none from the call's own text: grant is the
// grant the call is handled for, which with the URL is the call's repeat identity; profile is the
// configured name it is handled for (pair.name); and installation is the installation of the slot
// whose token it carries (requests.AirlockSecret.Installations), zero for a credential of no
// installation, which no label then asserts. An owner lookup counts under the grant and the name
// of the call it was sent for.
type githubCall struct {
	grant, profile string
	installation   int64
}

// githubCalls is broker_airlock_github_calls_total on this pod, with the repeat identities of the
// current UTC hour: the hash of each grant and exact URL (githubHash) that a GITHUB_READ REST GET
// was sent for from this pod in that hour, and never the grant id or the URL itself. The first such
// GET of an hour starts a new set and arms a timer on the proxy's clock at the hour's end, which
// discards the set, so a completed hour's identities leave memory at that hour's end whether or not
// a call comes after it. A Server given no counter has no githubCalls (newGitHubCalls), and counts
// and keeps nothing; one that has shut down (close) still counts a call GitHub answers after it, as
// no repeat unless GitHub answered it 304, and keeps nothing.
type githubCalls struct {
	counter *metrics.Counter
	clock   clock.Clock

	mu sync.Mutex
	// hour is the UTC hour whose identities seen holds. seen is nil before the first GET of an
	// hour and after that hour's end (discard).
	hour time.Time
	seen map[githubDigest]struct{}
	// ends is the timer armed at the end of hour, nil before the first GET.
	ends clock.Timer
	// closed is whether the proxy has shut down (close): no set is made and no timer armed after it.
	closed bool
}

// newGitHubCalls is the count of counter on the proxy's clock, nil for a nil counter.
func newGitHubCalls(counter *metrics.Counter, c clock.Clock) *githubCalls {
	if counter == nil {
		return nil
	}
	return &githubCalls{counter: counter, clock: c}
}

// count counts one call GitHub answered with status, sent as r. Only a GET handled for
// gitHubReadProfile, to a path that is not GraphQL (underGitHubGraphQL), can be a repeat. It is
// one when GitHub answered it 304, which revalidates a body the cache stored, whatever hour stored
// it, or when this hour's set already holds its identity: the hash of its grant, its escaped path
// and its raw query, which the set then holds either way.
func (c *githubCalls) count(call githubCall, r *http.Request, status int) {
	repeat := false
	if r.Method == http.MethodGet && call.profile == gitHubReadProfile && !underGitHubGraphQL(r.URL.Path) {
		repeat = c.repeated(githubHash(call.grant, r.URL.EscapedPath(), r.URL.RawQuery)) || status == http.StatusNotModified
	}
	installation := ""
	if call.installation > 0 {
		installation = strconv.FormatInt(call.installation, 10)
	}
	c.counter.Inc([2]string{"installation", installation}, [2]string{"profile", call.profile}, [2]string{"repeat", strconv.FormatBool(repeat)})
}

// repeated reports whether this hour's set already held identity, and adds it. The hour is the
// UTC hour of the proxy's clock now: a set of another hour, which its timer has not discarded yet,
// is replaced, and the timer of the new hour is armed. After the proxy has shut down it reports
// false and holds nothing, so a call GitHub answers then arms no timer and leaves no set.
func (c *githubCalls) repeated(identity githubDigest) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	now := c.clock.Now()
	hour := now.UTC().Truncate(time.Hour)
	if c.seen == nil || !hour.Equal(c.hour) {
		if c.ends != nil {
			c.ends.Stop()
		}
		c.hour, c.seen = hour, map[githubDigest]struct{}{}
		c.ends = c.clock.AfterFunc(hour.Add(time.Hour).Sub(now), func() { c.discard(hour) })
	}
	_, held := c.seen[identity]
	c.seen[identity] = struct{}{}
	return held
}

// discard drops the set of hour at that hour's end, unless the set of a later hour has replaced it.
func (c *githubCalls) discard(hour time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hour.Equal(hour) {
		c.seen = nil
	}
}

// close stops the hour's timer and drops its set, for a proxy that has shut down (Server.Shutdown),
// and makes the count hold nothing from here on (repeated). The nil githubCalls of a Server given
// no counter has nothing to close.
func (c *githubCalls) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.ends != nil {
		c.ends.Stop()
	}
	c.seen, c.ends = nil, nil
}

// githubCallTransport counts each forwarded call of one request that GitHub answers on
// broker_airlock_github_calls_total (githubCalls.count). serveBound puts it below the conditional
// cache (githubConditionalTransport), so it counts what went to GitHub: a GITHUB_READ revalidation
// that GitHub answered 304 counts as a call and as a repeat, though the caller gets the stored 200;
// a body the cache replays is no call of its own. A call GitHub did not answer, a dial or a read
// that failed, counts nothing and adds no repeat identity. The owner lookups sent for the request
// go through no such transport, and are counted by the same rule where they are sent
// (askRepositoryOwner).
type githubCallTransport struct {
	base  http.RoundTripper
	calls *githubCalls
	call  githubCall
}

func (t *githubCallTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := t.base.RoundTrip(r)
	if err == nil {
		t.calls.count(t.call, r, answer.StatusCode)
	}
	return answer, err
}
