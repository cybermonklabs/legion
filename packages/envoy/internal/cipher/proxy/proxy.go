// Package proxy is the broker's proxy port: the airlock itself. A command the broker
// released a name behind the airlock to holds a placeholder where the secret would be and
// points its HTTPS_PROXY here; this port holds the real value and puts it into each request the
// rules allow, as that request leaves.
//
// One connection is one live grant. The proxy's password is a placeholder of that grant
// (requests.Machine.AirlockConnection), and the connection may carry every airlock name the
// grant holds that its operator has not withheld. A CONNECT to a host one of those names is
// bound to is answered with a certificate this proxy's own authority signs, so each request on
// it is read: the decision and the swap are internal/cipher/proxyrules's Decide and Rewrite, which
// a Lean model is proved against and a differential fuzz test ties to. Two checks outside the
// model only refuse: before rewriting, the proxy holds an App's JSON Web Token to GET and HEAD
// under /app on the GitHub API host; after rewriting, it holds a Limited name to posts to its
// private project's Slack channels (slack.go). A CONNECT to any other host is a plain tunnel:
// the proxy opens no TLS, reads nothing, and copies bytes.
//
// What this package adds to those two functions is everything around them: who the connection
// is (the grant), where it may dial (address.go), what the request looks like as a
// proxyrules.Request, which (name, slot) pair of a grant one request is handled for, where the
// real values come from, how long they are held and what ends them, and the line each call to a
// bound host logs.
package proxy

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/netaddr"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/metrics"
)

// readHeaderTimeout bounds how long a connection on this port may take to send the head of a
// request. It is the one deadline either server here carries: a request deadline or a write
// timeout would cut a streamed answer - a long poll, a large artifact, a server-sent event
// stream - in the middle, and what bounds a connection that has gone quiet instead is the idle
// limit (BROKER_AIRLOCK_IDLE_SECONDS), which a streamed answer keeps pushing out.
const readHeaderTimeout = 30 * time.Second

// upstreamIdleTimeout and upstreamIdleConns are how long an upstream connection is kept for the
// next request to a service and how many per host. The proxy speaks to a handful of API hosts
// for every grant, so keeping a connection is the difference between one TLS handshake per pod
// and one per call.
const (
	upstreamIdleTimeout = 90 * time.Second
	upstreamIdleConns   = 32
)

// watchInterval is how often the proxy reads again each grant a call it is carrying depends on
// (watchCarried): a WebSocket the proxy joined, a gRPC call whose answers stream, a server-sent
// event stream, a long poll. No request is read on such a call once it has started, so the watch
// is the whole of what ends one once its grant has ended. The next watch read begins at most
// thirteen seconds after a revocation commits, even one that commits just after a read, so the
// grant's open calls end within fifteen seconds while that read, its hold check, any values it
// reads and the cut finish within two seconds of the read's start. A slower read ends the calls
// when it finishes. A read that fails ends no call (readCarried), so a database failover cuts no
// stream the airlock carries, and the next interval's read decides. The fifteen-second bound
// therefore applies while the broker can complete those reads. Thirteen seconds is short
// beside the shortest grant the broker issues. A call that ends within the interval reads nothing
// more. While any call of a grant runs longer, the grant costs one connection read per interval,
// the three indexed reads AirlockConnection makes, whatever the count of its calls, and beside it
// a read of the policy version, which is a pointer: the values a pod holds are read again only
// once that version has moved.
const watchInterval = 13 * time.Second

// GrantSource is the reads of requests.Machine the proxy makes: one per connection, one per value
// generation of a grant on each pod, and the policy version that says whether what a pod holds was
// read under the policy in force now.
//
// The airlock remains a port of cipherd. The methods below are the current
// in-process grant source, not a remote API. Any future airlock process must
// satisfy this remote grant-source acceptance contract:
//
//   - Values(placeholder, jkt) requests must authenticate with a DPoP proof.
//   - Rules(revision) must provide revisioned airlock rules.
//   - Each airlock pod must use Check(placeholders) to check the grants it holds.
//   - Value generations must replace calls to Server.DropName for cache invalidation.
//
// Values, Rules and Check are future operation names, not methods of this
// interface. No remote grant-source RPC or push invalidation channel is
// implemented by this interface.
type GrantSource interface {
	// AirlockConnection is what one connection's password proves: the live grant behind it and
	// every name it may carry. Its own two refusals are this port's 407s, and every other
	// error of it is a read that did not happen (grantRefusal).
	AirlockConnection(ctx context.Context, placeholder string) (requests.AirlockConnection, error)
	// AirlockValues runs the full release checks and answers the real value of every slot of
	// every name, with when each name must be read or minted again, and the policy version it
	// ran under. The proxy calls it once for each value generation of a grant on this pod -
	// the grant's first request here, and each read after its held values stopped being usable -
	// and keeps what it answered, that version with it (valuesFor). A generation a session's
	// release on this pod handed a value it minted for its check is read through that hand-off
	// instead (requests.HandedValues.Read, Server.HandOff), which is the in-process memory of
	// this pod and no part of this interface.
	AirlockValues(ctx context.Context, grantID string) (map[string]requests.AirlockSecret, string, error)
	// PolicyVersion is the version of the policy the broker holds now. The values a pod holds
	// are the ones a read made under one version, and a version that has moved since is what
	// says they must be read again: the broker's periodic reload reaches this and reaches no
	// value a pod already holds any other way.
	PolicyVersion() string
	// AirlockAccessPlaceholder is the placeholder that stands for one access token the proxy
	// exchanged a grant's federated token for (azure.go): minted on the first exchange of that
	// name and slot and answered again after, so a command that asks for one scope twice - and
	// a second pod that exchanges that scope for itself - reads back the same string.
	AirlockAccessPlaceholder(ctx context.Context, grantID, name, slot string) (string, error)
	// ProxyGrantsOfEnrollment is the live grants of enrollment enrollmentID, but exceptGrantID,
	// that hold a placeholder of one of names - the secrets whose entries bind the host the proxy
	// decides for (boundEntries) - each as AirlockConnection answers a connection opened with one
	// of its placeholders, in grant id order. A grant that holds no placeholder of any of names
	// is left out before any check of it, its project check among them, and a read naming no
	// name answers none: so such a grant is never read for this host, and a check of it that
	// cannot be made fails no call to that host. A grant that does hold one is read and checked
	// whole, even where the name it holds is one its session's operator withheld. A command holds
	// the placeholders of every grant its session has, so a host such a grant binds is read
	// (sessionBinds), and a placeholder of such a grant is swapped on one connection (handledFor).
	// Every error of it is a read that did not happen, or a refusal of the whole enrollment
	// (grantRefusal).
	ProxyGrantsOfEnrollment(ctx context.Context, enrollmentID, exceptGrantID string, names []string) ([]requests.AirlockConnection, error)
	// ProxyPlaceholderGrant is the grant the broker minted a placeholder for, and "" where it
	// knows none: a release's placeholder live or ended, until the sweep deletes an ended grant's
	// rows, and a minted capability's while its grant lives. The refusal of a request that still
	// carries a placeholder after the swap names that grant (Server.placeholderGrant).
	ProxyPlaceholderGrant(ctx context.Context, placeholder string) (string, error)
	// AirlockRules is the airlock's rules as the live policy holds them: the profiles file's
	// kinds, and the binding of each name whose secret's proxy tag names one. A tag changes at
	// runtime, so the proxy reads them on each request and each CONNECT rather than once at
	// boot (requests.Machine.AirlockRules).
	AirlockRules() proxyrules.Rules
}

// Options is what a Server is built from.
type Options struct {
	// Grants is the broker's own reads, in production a *requests.Machine: the grant behind a
	// connection, its values, the policy version and the airlock's rules.
	Grants GrantSource
	// Hold is the check of whether Dispatch holds a person's credentials until they sign in
	// again (hold.Gate.Decide). Nil is a broker with no Dispatch to ask, which holds nobody.
	Hold *hold.Gate
	// CA signs the certificate of each bound host.
	CA *Authority
	// Idle is BROKER_AIRLOCK_IDLE_SECONDS: how long one connection may go with no byte in
	// either direction. Zero or less leaves a connection open for as long as the command holds
	// it.
	Idle time.Duration
	// Watch is how often the proxy reads again each grant a carried call depends on
	// (watchCarried); zero or less is watchInterval. The interval runs on Clock, so a test that
	// hands the proxy a clocktest.Fake moves it on rather than waiting the interval out, and a
	// test on the real clock sets a short one.
	Watch time.Duration
	// HashBudget is how many bytes of body the proxy holds at once across every connection
	// for the AWS calls it has to hash itself (aws.go); zero or less is hashedBodyBudget. A
	// test sets a small one and drives two requests at it, rather than sending the hundreds
	// of megabytes the real budget takes to fill.
	HashBudget int64
	// Log is where the line for each call to a bound host goes, and the line for each refusal of
	// this port. Nil is slog.Default(), which in the broker writes through the placeholder mask
	// (cmd/cipherd's setUpLogging, logmask.Writer): a line can name a placeholder a command wrote
	// into its own text, so a logger given here must write through that mask too.
	Log *slog.Logger
	// Answers is broker_answers_total (answer.NewAnswers), which each answer a handler of this
	// port writes is counted on under caller class airlock, beside the API port's answers; an
	// answer net/http writes itself before any handler runs is counted nowhere. Nil counts
	// nothing.
	Answers *metrics.Counter
	// ValueEntries is broker_airlock_value_entries (NewValueEntries), which the proxy sets to the
	// count of grant entries its value cache holds at each change of it (valueCache). Nil counts
	// nothing.
	ValueEntries *metrics.Gauge
	// CarriedCalls is broker_airlock_carried_calls (NewCarriedCalls), which the proxy sets to the
	// count of calls it carries at each join and each end of one (watchCarried), and CarriedGrants
	// is broker_airlock_carried_grants (NewCarriedGrants), which it sets to the count of grants
	// those calls depend on, each read once per watch interval. Nil counts nothing.
	CarriedCalls, CarriedGrants *metrics.Gauge
	// GitHubCalls is broker_airlock_github_calls_total (NewGitHubCalls), which counts each call the
	// proxy forwards to GitHubAPIHost and GitHub answers, by the installation whose token it
	// carries, the configured name it is handled for and whether it is a repeat (githubCalls). Nil
	// counts nothing and keeps no repeat identity.
	GitHubCalls *metrics.Counter
	// Dial is how every upstream connection is made; nil is a net.Dialer. It is handed the
	// address the proxy resolved and checked, never a host name, so a replacement of it
	// cannot reach a name's second answer (address.go). A test replaces it.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Clock is the time the proxy reads and arms its timers on: the idle limit (conn.go), the
	// watch of every grant a carried call depends on (watchCarried), the expiry index of the
	// grants' values this pod holds (valueCache), and every moment the proxy itself decides by -
	// whether a held value or an exchanged access token is about to stop working
	// (mintAgainBefore), whether a grant has expired, when a grant's held values leave, and the
	// time an AWS call is signed at; the hold gate keeps its own (hold.Config.Now), and the
	// certificate authority its own (AuthorityOptions.Clock), by which it signs leaves and renews
	// its intermediate. Nil is clock.Real. A test hands it a clocktest.Fake and moves it, rather
	// than waiting out a token's life, an idle window, the watch interval or an hour of a value
	// unused.
	Clock clock.Clock
	// Resolve answers the addresses a host has: the ones the refusal reads and the ones the
	// dial opens a socket to (checkedAddresses); nil is net.DefaultResolver's lookup. So a
	// host that resolves here reaches whatever this answers for it, and nothing below looks
	// the name up a second time. A test drives a public name at a stand-in service on
	// loopback with it, and BROKER_AIRLOCK_TEST_RESOLVE is it in the broker's local stack,
	// where a client that resolves a real name - az, the AWS client - has to reach a
	// stand-in.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// UpstreamRoots are the roots the proxy verifies a service's certificate against on its
	// own calls upstream; nil is the host's own roots, as any client uses. A test puts its
	// stand-in service's certificate in it, and BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE is it in
	// the broker's local stack, where the service behind a bound host is a stand-in with a
	// certificate of the run's own.
	UpstreamRoots *x509.CertPool
	// DialAllow is the host:port addresses the proxy may dial although the address they
	// resolve to is one it never dials - a loopback or private address. It is a list rather
	// than a switch because the broker's local stack needs both halves at once: the stand-in
	// services on loopback reachable, and the broker's own loopback port still refused.
	// BROKER_AIRLOCK_TEST_DIAL_ALLOW is it.
	DialAllow []string
	// ClusterRanges is BROKER_AIRLOCK_CLUSTER_RANGES: the broker cluster's own Service, pod and
	// node ranges. Such a range can be global unicast - a GKE Service range such as
	// 34.118.224.0/20 is - so none of netaddr.DialRefusal's fixed rules refuses an address in
	// it, and a tunnel there reaches a ClusterIP of the cluster the broker runs in. An address
	// inside any of them is refused as a private one is, after those fixed rules; DialAllow
	// still opens one it names. Nil refuses nothing beyond the fixed rules, which is a broker
	// outside a cluster.
	ClusterRanges []netip.Prefix
	// PrivateUpstreams is BROKER_PROXY_PRIVATE_UPSTREAM: the bound hosts whose requests go to an
	// address inside the broker's own cluster, in place of the host's own address, one entry per
	// host. A CONNECT to such a host is checked against its own destination's addresses
	// (upstreamAddresses) when the grant's names bind it, and each request on it goes out on its
	// destination's own transport to that URL's scheme and host, keeping the host as its Host
	// header. Nil, or an entry with no URL, is no destination: every other bound host's request
	// goes to that host's own address.
	PrivateUpstreams []PrivateUpstream
	// KeepValues keeps a grant's values across the reread of one of its names and past the
	// five-minute margin of a minted token's expiry, so a run can show what the airlock does
	// when neither happens. BROKER_AIRLOCK_TEST_KEEP_VALUES is it, the negative control of
	// the check that both halves belong to.
	KeepValues bool
	// NoKind turns off the exchange of a command's token request and the AWS signing, so a
	// binding whose way is exchange or sign takes the plain header swap instead, and a request
	// carrying the federated token's placeholder in a header is still refused (serveBound).
	// BROKER_AIRLOCK_TEST_NO_KIND is it, the negative control of the check the two ways belong
	// to.
	NoKind bool
	// AzureAuthority is the host of the token authority every exchange is made at (azure.go): a
	// host name in lower case with no port, which the host of a token request's connection,
	// ASCII lower-cased, must equal exactly, and "" for Microsoft's, login.microsoftonline.com. A
	// token request to any other host an azure-login name's kind binds is refused, and so is an
	// access slot that names one, since the exchange carries the broker's federated token.
	// BROKER_AIRLOCK_TEST_AZURE_AUTHORITY is it in the broker's local stack, whose token
	// authority is a stand-in.
	AzureAuthority string
	// GitHubAPIHost is the lower-case host name, with no port, for conditional GET caching,
	// broker_airlock_github_calls_total and the App's JSON Web Token. An empty value uses
	// api.github.com. A local stack can name its stand-in with BROKER_AIRLOCK_TEST_GITHUB_API_HOST.
	GitHubAPIHost string
	// DPoPKey is the pod's own key, which the proxy signs the DPoP proof of each request to a
	// host whose binding is a dpop block with (mintedTransport): made at the broker's start, held
	// in this process alone, and the key every token this pod mints for a minted capability's
	// grant is bound to. Nil refuses every request to such a host, since no proof can be made.
	DPoPKey *ecdsa.PrivateKey
}

// Server is the broker's proxy port: one HTTP CONNECT proxy whose password is a placeholder of a
// live grant.
type Server struct {
	grants GrantSource
	hold   *hold.Gate
	ca     *Authority
	idle   time.Duration
	watch  time.Duration
	log    *slog.Logger
	dial   func(ctx context.Context, network, addr string) (net.Conn, error)
	clock  clock.Clock
	// dpopKey is Options.DPoPKey.
	dpopKey *ecdsa.PrivateKey
	// grantReadBound is how long the grant reads and the hold check of one proxied request may
	// take from the moment its handler starts, those of one check of a carried call from the
	// check's start, and each of the two reads that come after a request's body or an upstream
	// call from that read's start (grantReads): wire.ReleaseDeadline, which New sets, since what
	// the proxy reads is the release that route bounds, and which grantReads reads for zero, so a
	// Server built without New does not end every read at once. A test sets a shorter one.
	grantReadBound time.Duration

	// answers is Options.Answers, which record counts each answer a handler of the port writes
	// on.
	answers *metrics.Counter
	// resolve answers the addresses a host has, the ones refuseLocalAddress reads. It is
	// Options.Resolve, and net.DefaultResolver's lookup for a proxy given none.
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// clusterRanges is Options.ClusterRanges, the broker cluster's own ranges, which
	// netaddr.DialRefusal refuses after its fixed rules and netaddr.DestinationRefusal takes.
	clusterRanges []netip.Prefix
	// destinations are Options.PrivateUpstreams by bound host, each with the transport every
	// request to its host goes out on: nil for a proxy given none (destinationOf).
	destinations map[string]*destination
	// hashBudget is the bytes of AWS body the proxy may hold at once to hash
	// (hashedBodyBudget, aws.go). One semaphore for the whole Server, because what it bounds
	// is the pod's memory, which every connection shares.
	hashBudget *semaphore.Weighted
	// dialAllow, keepValues and noKind are the three test-only settings of Options, each
	// refused on a production start of the broker (cmd/cipherd's
	// refuseAirlockTestSettingsInProduction).
	dialAllow  []string
	keepValues bool
	noKind     bool
	// azureAuthority is Options.AzureAuthority, and microsoftAuthority for a proxy given none.
	azureAuthority string
	// gitHubAPIHost is Options.GitHubAPIHost, or githubname.APIHost if none was given.
	gitHubAPIHost string

	// outer serves the bound listener: CONNECT and absolute-URL proxy requests. inner serves
	// what the outer one decrypted, through innerLn.
	outer   *http.Server
	inner   *http.Server
	innerLn *chanListener
	// upstream carries every request to a bound host's service, and the Azure token exchange.
	// Its TLSClientConfig trusts the host's roots as any client does, or Options.UpstreamRoots
	// when a caller named roots of its own. forward carries every plain-HTTP request the proxy
	// forwards, a socket of its own for each (New).
	upstream *http.Transport
	forward  *http.Transport
	// githubCache is shared by every connection and stream, after the credential swap.
	githubCache githubConditionalCache
	// githubCalls is Options.GitHubCalls with this pod's repeat identities of the current UTC
	// hour, and nil for a proxy given no counter.
	githubCalls *githubCalls
	// githubOwners caches repository ID lookups only for the tokens that read them.
	githubOwners githubOwnerCache
	// errorLog is the log.Logger both servers' ErrorLog and both ReverseProxies' (servePlain,
	// serveBound) are: the lines net/http's servers and httputil write of their own go through
	// log, so each is the airlock's own line, cut and with its peer bytes hidden (slogWriter), and
	// an error httputil logs can quote what a service sent, its trailers among it. net/http's
	// Transport has no ErrorLog: what it logs - what a service sent on an idle connection, which
	// it quotes - it writes with log.Printf to the standard logger, which cmd/cipherd writes through
	// its own handler in the same way (logmask.StandardLog), and which is the one place a line of
	// the proxy's goes that is not this logger.
	errorLog *log.Logger
	serveOne sync.Once

	// conns is the CONNECT target and the grant of each decrypted connection, which
	// ConnContext reads into the context of every request on it.
	conns sync.Map // net.Conn -> connInfo

	// open is every hijacked connection: each tunnel (as its two ends) and each bound
	// connection. The drain closes them, since http.Server.Shutdown does not.
	openMu sync.Mutex
	open   map[io.Closer]struct{}

	// values is each grant's real values this pod read, with the access tokens it exchanged for
	// them, and the expiry index that takes them out (valueCache).
	values *valueCache

	// carried is the watch of every call this pod carries, one entry per grant the calls depend
	// on, each read once per watch interval for all of its calls (carriedCalls).
	carried *carriedCalls
}

// connInfo is what a decrypted connection carries into each request on it: the CONNECT target
// it was opened for, and the proxy password it was opened with, which each request reads the
// grant again with.
type connInfo struct {
	// target is the CONNECT authority, always with a port; host is its host alone, ASCII
	// lower-cased, which is the proxyrules.Request's ConnectHost, and port is that authority's
	// port as a number, which is its ConnectPort. A bound connection is opened on port 443
	// alone (the candidates of any other port are none), and the port travels here all the
	// same so that the decision reads the port the CONNECT named rather than taking it on
	// trust.
	target string
	host   string
	port   uint16
	// password is the proxy password this connection was opened with: a placeholder of the
	// grant. Every request on the connection - every stream of an HTTP/2 one - reads the grant
	// again with it (serveBound), so a grant that has ended, been revoked or had one of its
	// names withheld since the CONNECT stops at the next request rather than at the idle
	// limit. A call that runs on reads no request again, so its watcher reads with it instead
	// (watchCarried).
	password string
	// caller is the caller the CONNECT's proxy credential named (proxyCredential), which every
	// call on the connection logs. It decides nothing.
	caller proxyCaller
	// route is, on the copy one request reads, that request's route when it is a call to the
	// GitHub API host (githubRoute), which every call line of the request names: serveBound sets
	// it from the path, and again once it has read a GraphQL body. "" on the connection's own.
	route string
	// grant is what that password proved when the connection was opened. Nothing is decided
	// from it - each request is decided from the grant it read for itself - and what it is
	// here for is the line a request logs before that read answers. On the copy one request
	// reads, serveBound replaces it with the grant that request is handled for (handledFor),
	// which the call's line, its dials and its watcher read.
	grant requests.AirlockConnection
	// handledBy is a placeholder of the grant one request on this connection is handled for,
	// when that is another live grant of the connection's enrollment than the one password
	// proves (handledFor), and "" otherwise: the watch of the call reads that grant again by it
	// (watchCarried). It is set on the copy of this one request, never on the connection's own.
	handledBy string
	// cut is the connection under this one's TLS, which the cut of a joined connection
	// stops before it writes close_notify (cutJoined). It travels here so that the watcher
	// of a join reaches it as it reaches everything else it was opened with, rather than
	// sniffing a type out of the chain of wrappers under the decrypted connection.
	cut *cutConn
}

// connKey is the context key connInfo travels under.
type connKey struct{}

// decryptedKey is the context key the decrypted connection itself travels under. A request that
// is answered and done needs nothing of it - net/http owns the connection - and an upgrade does:
// once the two connections are joined, closing this one is the only way the grant behind it
// still reaches it (watchCarried, cutJoined).
type decryptedKey struct{}

// New builds the proxy. Nothing is bound and nothing is served until Serve.
func New(o Options) *Server {
	s := &Server{
		grants:         o.Grants,
		hold:           o.Hold,
		ca:             o.CA,
		idle:           o.Idle,
		watch:          o.Watch,
		log:            o.Log,
		answers:        o.Answers,
		dial:           o.Dial,
		clock:          o.Clock,
		dpopKey:        o.DPoPKey,
		resolve:        o.Resolve,
		clusterRanges:  o.ClusterRanges,
		dialAllow:      o.DialAllow,
		keepValues:     o.KeepValues,
		noKind:         o.NoKind,
		innerLn:        newChanListener(),
		grantReadBound: wire.ReleaseDeadline,
		open:           map[io.Closer]struct{}{},
	}
	if o.HashBudget <= 0 {
		o.HashBudget = hashedBodyBudget
	}
	s.hashBudget = semaphore.NewWeighted(o.HashBudget)
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.resolve == nil {
		s.resolve = ResolveHost
	}
	if s.dial == nil {
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		s.dial = dialer.DialContext
	}
	if s.clock == nil {
		s.clock = clock.Real()
	}
	s.values = newValueCache(s.clock, o.ValueEntries)
	s.carried = newCarriedCalls(o.CarriedCalls, o.CarriedGrants)
	s.githubCalls = newGitHubCalls(o.GitHubCalls, s.clock)
	if s.watch <= 0 {
		s.watch = watchInterval
	}
	s.azureAuthority = o.AzureAuthority
	if s.azureAuthority == "" {
		s.azureAuthority = microsoftAuthority
	}
	s.gitHubAPIHost = o.GitHubAPIHost
	if s.gitHubAPIHost == "" {
		s.gitHubAPIHost = githubname.APIHost
	}
	s.upstream = &http.Transport{
		// The whole check-and-dial, so that a request to a bound host reaches the address
		// this proxy resolved and checked for the name and no other: net/http hands this the
		// host name, which dialChecked resolves once, refuses as a whole and then dials. The
		// TLS server name stays the host name, which is what the service's certificate is
		// read against.
		DialContext:         s.dialChecked,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: o.UpstreamRoots},
		ForceAttemptHTTP2:   true,
		MaxIdleConnsPerHost: upstreamIdleConns,
		IdleConnTimeout:     upstreamIdleTimeout,
	}
	// The transport an absolute-URL request is forwarded on, built here rather than cloned from
	// upstream so that nothing of upstream's can make it speak HTTP/2: dialled by dialForwarded,
	// which writes the line of each socket it opens, with upstream's TLS configuration, keeping
	// no connection for a later request, and speaking HTTP/1.1 alone. A kept connection would
	// carry the next request to its host with no dial and so with no line, a request of another
	// caller's among them, so each request opens a socket of its own and its line names its own
	// caller. HTTP/2 would undo that: with keep-alives off an h2 connection still carries every
	// request the transport hands it while it is open, and a request of another caller can be
	// handed one a first request dialled. TLSNextProto is an empty map, never nil, since net/http
	// negotiates h2 over TLS only when it is nil, and Protocols names HTTP/1 alone.
	var forwardProtocols http.Protocols
	forwardProtocols.SetHTTP1(true)
	s.forward = &http.Transport{
		DialContext:       s.dialForwarded,
		TLSClientConfig:   s.upstream.TLSClientConfig.Clone(),
		DisableKeepAlives: true,
		TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
		Protocols:         &forwardProtocols,
	}
	// Each private destination's own transport, for a proxy given any (setPrivateUpstreams).
	s.setPrivateUpstreams(o.PrivateUpstreams)
	// net/http writes a line of its own through ErrorLog: for example for a connection that fails
	// before a handler sees it, for a handler's panic it recovers, or for an accept that failed;
	// routing it through the broker's logger keeps it out of a bare stderr write.
	s.errorLog = log.New(slogWriter{log: s.log}, "", 0)
	s.outer = &http.Server{
		// Every answer a handler of this server writes is recorded (record): a CONNECT the
		// proxy takes over answers 200 on the connection itself. net/http's own answers, which
		// it writes before any handler runs (a 400 for a malformed request, a 431, a 417), are
		// not.
		Handler:           s.record(http.StatusOK, s.serveProxy),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       o.Idle,
		ErrorLog:          s.errorLog,
	}
	s.inner = &http.Server{
		// Every answer a handler of this server writes is recorded (record): an upgrade
		// ReverseProxy joins to its service answers 101 on the connection itself. net/http's
		// own answers, which it writes before any handler runs, are not: a 400 for a malformed
		// request, a 431, a 417, and the 400 "Client sent an HTTP request to an HTTPS server"
		// to plain HTTP on a connection the proxy decrypts.
		Handler:           s.record(http.StatusSwitchingProtocols, s.serveBound),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       o.Idle,
		ErrorLog:          s.errorLog,
		// The two protocols connectBound's TLS offers, named rather than left to net/http's
		// default, which a TLSNextProto map set beside it would narrow to HTTP/1 alone. The
		// one switch that still takes HTTP/2 away is GODEBUG=http2server=0, which net/http
		// reads whatever this says (onceSetNextProtoDefaults); with it, a client offering h2
		// alone has its connection closed once its handshake is done.
		Protocols: innerProtocols(),
		// How many streams one HTTP/2 connection may have open at once: RFC 9113's floor
		// (section 6.5.2), where net/http's default is 250. Each stream is a grant read of its
		// own and a stream to the service, and a gRPC client queues a call past the limit
		// rather than failing it.
		HTTP2: &http.HTTP2Config{MaxConcurrentStreams: maxStreams},
		// The CONNECT target and the grant of the connection this request arrived on, and the
		// connection itself. The request's own Host header - an HTTP/2 stream's :authority - is
		// checked against that target by proxyrules.Decide, so a request that names another host
		// is refused rather than carried; the connection is there for an upgrade, whose handler
		// holds it for as long as the two ends are joined (watchCarried). Every stream of an
		// HTTP/2 connection has this context under its own.
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			info, _ := s.conns.Load(c)
			ctx = context.WithValue(ctx, connKey{}, info)
			return context.WithValue(ctx, decryptedKey{}, c)
		},
		ConnState: func(c net.Conn, state http.ConnState) {
			if state == http.StateClosed || state == http.StateHijacked {
				s.conns.Delete(c)
				s.forget(c)
			}
		},
	}
	return s
}

// maxStreams is the most streams one HTTP/2 connection of a bound host may have open at once.
const maxStreams = 100

// innerProtocols is what the inner server speaks: HTTP/1.1 and HTTP/2 over the TLS the proxy
// opened, and HTTP/2 in the clear never.
func innerProtocols() *http.Protocols {
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	return &protocols
}

// Serve takes the proxy port's listener, and the inner server with it. It returns what
// http.Server.Serve returns, http.ErrServerClosed for a drained proxy among it.
func (s *Server) Serve(ln net.Listener) error {
	s.serveOne.Do(func() {
		go func() {
			// The inner server ends with the channel listener the drain closes, so its own
			// ErrServerClosed and net.ErrClosed are the drain and say nothing.
			_ = s.inner.Serve(s.innerLn)
		}()
	})
	return s.outer.Serve(ln)
}

// Shutdown drains the proxy inside ctx: both servers, and then every hijacked connection, which
// http.Server.Shutdown neither closes nor waits for. A command whose tunnel is open when the pod
// drains therefore loses it at the end of the shutdown rather than at the kubelet's kill. Last, it
// takes every grant's values out of the value cache and clears them, and stops the cache's timer:
// the proxy that held them serves no request any more (valueCache.close); and it drops the repeat
// identities of GitHub calls and stops their timer (githubCalls.close).
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.outer.Shutdown(ctx)
	s.innerLn.Close()
	if innerErr := s.inner.Shutdown(ctx); err == nil {
		err = innerErr
	}
	s.closeOpen()
	s.values.close()
	s.githubCalls.close()
	return err
}

// serveProxy is the whole of the outer server: a proxy request, a credential that proves a live
// grant of a person Dispatch does not hold, and then either a tunnel or a bound host.
func (s *Server) serveProxy(w http.ResponseWriter, r *http.Request) {
	// A request that is neither CONNECT nor an absolute-URL proxy request is somebody treating
	// this port as an ordinary web server. It serves nothing of its own, not even a health
	// endpoint: the API port is where the broker answers.
	if r.Method != http.MethodConnect && !r.URL.IsAbs() {
		s.refuse(w, r, call{host: requestHost(r)}, http.StatusBadRequest, codeNotAProxyRequest, "not a proxy request: this port takes CONNECT and absolute-URL proxy requests alone")
		return
	}
	user, placeholder, why := proxyCredential(r)
	if why != "" {
		s.refuseCredential(w, r, call{host: requestHost(r)}, codeProxyCredential, why)
		return
	}
	// Every grant read of this request, and its hold check, runs under one bound from here
	// (grantReads): the connection read and the hold below, and the enrollment read of the CONNECT
	// or the plain request after them. Nothing else runs under it: the tunnel, the CONNECT's own
	// lookup and a plain request's forward keep the request's own context.
	reads, endReads := s.grantReads(r.Context())
	defer endReads()
	// The grant behind the password: a grant the read finds ended leaves this pod's value cache
	// before the 407, which says how many entries that took out (readConnection).
	grant, removed, err := s.readConnection(reads, placeholder)
	if err != nil {
		valuesRemoved(w, removed)
		// No grant to name, so the refusal names the password by the start of its hash
		// (presentedPlaceholder), and the caller the proxy user names, as every refusal from here
		// on does (refusalFields).
		s.refuseRead(reads, w, r, call{host: requestHost(r), presented: s.presentedPlaceholder(placeholder), caller: user}, "connection", err)
		return
	}
	// The person the grant's session acts for, asked of the hold before anything else of the
	// request is read: a connection a held person opens is refused, a tunnel no less than a bound
	// host, and so is each of their plain requests (holdRefusal).
	if status, code, why := s.holdRefusal(reads, grant.Operator); status != 0 {
		s.refuse(w, r, call{grant: grant, host: requestHost(r), caller: user}, status, code, why)
		return
	}
	// Every dial below this point is made for this grant, and the lines it writes name it
	// (dialFields): the CONNECT's own check and its tunnel's dial run under this context, and a
	// plain-HTTP request's transport dials under it too.
	r = r.WithContext(withCaller(r.Context(), grant))
	if r.Method == http.MethodConnect {
		s.serveConnect(reads, w, r, placeholder, user, grant)
		return
	}
	s.servePlain(reads, w, r, user, grant)
}

// proxyCredential is what a proxy request's Proxy-Authorization Basic credential says: its
// password, the placeholder the request authenticates with, and the caller its user names
// (proxyCallerOf). The third answer is why there is no password, which the caller answers 407. The
// user never refuses a request: a command puts anything there, and several of the measured
// clients put the secret's own name.
func proxyCredential(r *http.Request) (proxyCaller, string, string) {
	credential := r.Header.Get("Proxy-Authorization")
	if credential == "" {
		return proxyCaller{}, "", "this port takes a Proxy-Authorization: Basic credential whose password is a placeholder of a live grant, and this request carries none"
	}
	scheme, payload, ok := strings.Cut(credential, " ")
	if !ok || !strings.EqualFold(scheme, "basic") {
		return proxyCaller{}, "", "the Proxy-Authorization credential is not Basic"
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.Trim(payload, " \t"))
	if err != nil {
		return proxyCaller{}, "", "the Basic credential is not base64"
	}
	user, password, _ := strings.Cut(string(decoded), ":")
	return proxyCallerOf(user), password, ""
}

// requestHost is the host a request of the outer server asks for, as a refusal's line names it
// before anything has read the request as a call: an absolute URL's host, and otherwise the
// request's Host, which is a CONNECT's authority, without its port. Both are ASCII lower-cased,
// as a bound connection's host is.
func requestHost(r *http.Request) string {
	if r.URL.IsAbs() {
		return fold.ASCII(r.URL.Hostname())
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	return fold.ASCII(host)
}

// grantReads is the context the grant reads and the hold check of one proxied request run under,
// taken once as its handler starts reading, or those of one watch read of a grant that carried
// calls depend on, taken as the read starts (readCarried), or one read that comes after the proxy
// read the command's body or called an upstream, taken at that read (placeholderGrant,
// exchangeToken): ctx, so a caller that goes away still ends them, and ended grantReadBound after
// that. A command's request through this port has no deadline of its own - gh, git and curl give
// up when their own timeouts say, or never - so without it a store or an upstream minter that
// stalls would hold the request until the command gave up, which ends the read as
// context.Canceled, the caller's leaving, and leaves no ERROR line (grantRefusal). It bounds those
// reads alone: never the call carried to the service, nor a tunnel, which run for as long as the
// service answers. The caller cancels it when its handler, its watch read or its read returns.
func (s *Server) grantReads(ctx context.Context) (context.Context, context.CancelFunc) {
	bound := s.grantReadBound
	if bound <= 0 {
		bound = wire.ReleaseDeadline
	}
	return context.WithTimeout(ctx, bound)
}

// grantUnreadable is what a command is told when a read of its grant did not answer at all. It
// names nothing of the read that failed - a Postgres connect error carries the database's user,
// its name and its address - and it says the call can be made again, because nothing in such a
// failure says the grant has ended.
const grantUnreadable = "the broker could not read this grant just now; make the call again"

// policyStale is what a command is told when the broker process that read its grant could not
// use the committed policy revision (policy.ErrPolicyStale): nothing of the grant was decided or
// released, and the call can be made again. It names no revision or digest, which the WARN line
// holds.
const policyStale = "the broker's policy is behind the committed policy revision, so nothing was released; make the call again shortly"

// The codes of a grant read's answers (grantRefusal): the API port's own code where it answers
// the same refusal of a grant's release (api's grantValues), and one of this port's own for a
// refusal the API port names no code for and for a read that did not happen.
const (
	codeGrantNotLive       = "GRANT_NOT_LIVE"
	codeRosterUnavailable  = "ROSTER_UNAVAILABLE"
	codeAirlockNoNames     = "AIRLOCK_NO_NAMES"
	codeGrantChain         = "GRANT_CHAIN_INVALID"
	codeSecretNotInStore   = "SECRET_NOT_IN_STORE"
	codeMintFailed         = "MINT_FAILED"
	codeProfileMintRefused = "PROFILE_MINT_REFUSED"
	codeTargetRefused      = "TARGET_REFUSED"
	codeTargetRepositories = "TARGET_REPOSITORIES_REFUSED"
	codeValueShape         = "AIRLOCK_VALUE_SHAPE"
	codeMintedOnly         = "MINTED_ONLY"
	codeGrantRefused       = "GRANT_REFUSED"
	codeGrantUnreadable    = "GRANT_UNREADABLE"
	codePolicyStale        = "POLICY_STALE"
)

// grantRefusal is the status, the code and the words one failed grant read is answered with,
// and it is the one rule for every read of a grant this package makes. Three answers, by what
// the read said:
//
//   - A grant that has ended, and a grant holding no name this session may have, are the read's
//     own answer about that grant, so they are 407 in the broker's own words, which is what
//     tells a command to ask for a new grant.
//   - A mint the secret's own minter could not even ask for - the upstream did not answer, or
//     answered a 5xx, a 408 or a rate limit (secrets.ErrMintUpstream) - is a read that did not
//     happen, and it falls to the last answer below. It reaches here wrapped in ErrMintFailed,
//     which is a refusal of the package the line below asks, so it has to be read first: a
//     re-mint of a github-app, google-login or azure-login name behind the airlock fails this way
//     whenever its upstream has a bad minute, and answering that 403 would tell a command no retry
//     clears it and would close a WebSocket the grant still carries.
//   - Every other refusal the broker made about this grant - a chain that no longer verifies, a
//     secret the store no longer holds, a mint the secret's own minter refused, a profile's scope
//     that minter refused (secrets.ErrMintNarrowingRefused, which the release hands over as it
//     is), a target the live profile does not hold, a value whose shape the airlock cannot take
//     apart, a stored secret under a dpop block - is 403 in those words. No retry clears one of
//     them, so telling a command to make the call again would be untrue, and none of them
//     carries anything of the store the read went to. Which errors those are is the read's own
//     package to say (requests.IsRefusal), since a sentinel added there would be missed by a
//     list kept here; the eight named here have a code of their own, and any other is
//     GRANT_REFUSED.
//   - A release the broker refused because it could not learn whether Dispatch calls the
//     session's person a restricted member (*projectaccess.MemberKindUncheckable) is 503 in its
//     own fixed words under the code the API port answers it with: nothing is released while
//     that cannot be told, and the call can be made again.
//   - A read of a broker process that could not use the committed policy revision, after the one
//     catch-up load it may take (policy.ErrPolicyStale), is 503 POLICY_STALE, the API port's
//     code, in fixed words, with the error in a WARN line: nothing about the grant was decided or
//     released, and the call can be made again, on this process once it has the revision or on
//     another. It is no refusal of the grant (requests.IsRefusal leaves it out), so it is never
//     the 403 a refusal is.
//   - Everything left is a read that did not happen - a database that did not answer, most of
//     them - and is 503 and grantUnreadable, with the error itself in the log, where it is
//     wanted: a failed read is no proof that a grant ended, and a database failover must not
//     send every agent in the middle of a call to ask for a grant it already holds, which on
//     the human tier is a person approving each one. Nor may the answer carry the read's own
//     words, which for a Postgres connect error are the database's user, name and address. The
//     line is grantReadFailed at ERROR, but for a read whose context, ctx, ended with
//     context.Canceled: that is the caller's leaving and no failure of the broker's, so it writes
//     grantReadCallerEnded at INFO instead. A read its bound ended (grantReads,
//     context.DeadlineExceeded) is a store that did not answer in time, and keeps the ERROR line.
func (s *Server) grantRefusal(ctx context.Context, read string, err error) (int, string, string) {
	var uncheckable *projectaccess.MemberKindUncheckable
	switch {
	case errors.As(err, &uncheckable):
		if uncheckable.CallerEnded() {
			s.log.Info("airlock proxy: the caller ended before Dispatch said whether the person is a restricted member, so the release is refused",
				"read", read, "person", uncheckable.Person, "error", uncheckable.Err)
		} else {
			s.log.Error("airlock proxy: whether Dispatch calls a person a restricted member cannot be read, so the release is refused",
				"read", read, "person", uncheckable.Person, "error", uncheckable.Err)
		}
		return http.StatusServiceUnavailable, projectaccess.UncheckableCode, uncheckable.Error()
	case errors.Is(err, policy.ErrPolicyStale):
		s.log.Warn("airlock proxy: the broker's policy is behind the committed revision, so the grant was not read", "read", read, "error", err)
		return http.StatusServiceUnavailable, codePolicyStale, policyStale
	case errors.Is(err, podperson.ErrRosterUnavailable):
		// The grant's session is a person's pod whose roster group has no fresh read: nothing is
		// carried meanwhile, and the grant stays live for the read that recovers.
		return http.StatusServiceUnavailable, codeRosterUnavailable, "the grant's session is a person's pod whose roster group has no fresh read; try again"
	case errors.Is(err, requests.ErrGrantNotLive):
		return http.StatusProxyAuthRequired, codeGrantNotLive, err.Error()
	case errors.Is(err, requests.ErrAirlockNoNames):
		return http.StatusProxyAuthRequired, codeAirlockNoNames, err.Error()
	case errors.Is(err, secrets.ErrMintUpstream):
		// The upstream, not the grant: this one falls through to the 503 below, ahead of the
		// refusal line, which would otherwise take it for one.
	case errors.Is(err, requests.ErrGrantChainInvalid):
		return http.StatusForbidden, codeGrantChain, err.Error()
	case errors.Is(err, requests.ErrSecretNotInStore):
		return http.StatusForbidden, codeSecretNotInStore, err.Error()
	case errors.Is(err, requests.ErrMintFailed):
		return http.StatusForbidden, codeMintFailed, err.Error()
	case errors.Is(err, secrets.ErrMintNarrowingRefused):
		return http.StatusForbidden, codeProfileMintRefused, err.Error()
	case errors.Is(err, requests.ErrTargetRepositoriesRefused):
		return http.StatusForbidden, codeTargetRepositories, err.Error()
	case errors.Is(err, requests.ErrTargetRefused):
		return http.StatusForbidden, codeTargetRefused, err.Error()
	case errors.Is(err, requests.ErrAirlockValueShape):
		return http.StatusForbidden, codeValueShape, err.Error()
	case errors.Is(err, requests.ErrMintedOnly):
		return http.StatusForbidden, codeMintedOnly, err.Error()
	case requests.IsRefusal(err):
		return http.StatusForbidden, codeGrantRefused, err.Error()
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		s.log.Info(grantReadCallerEnded, "read", read, "error", err)
	} else {
		s.log.Error(grantReadFailed, "read", read, "error", err)
	}
	return http.StatusServiceUnavailable, codeGrantUnreadable, grantUnreadable
}

// grantReadFailed is the message of the line a grant read that did not happen logs at ERROR, with
// the read and its error, which no answer carries (grantRefusal).
const grantReadFailed = "airlock proxy: a grant could not be read"

// grantReadCallerEnded is the message of the line that read logs at INFO in grantReadFailed's
// place when its caller went away first (grantRefusal).
const grantReadCallerEnded = "airlock proxy: the caller ended before a grant could be read"

// holdUnreadable is the message of the line a check of the hold that decided nothing logs, with
// the gate's own error, which no answer carries (logHoldUnread).
const holdUnreadable = "airlock proxy: whether Dispatch holds a person could not be read"

// holdCallerEnded is the message of the line that check logs at INFO in holdUnreadable's place
// when its caller went away first (logHoldUnread).
const holdCallerEnded = "airlock proxy: the caller ended before whether Dispatch holds a person could be read"

// logHoldUnread writes the line of a check of the hold asked on ctx that decided nothing
// (holdRefusal, carryHold): holdUnreadable at ERROR, but for a check whose context ended with
// context.Canceled, the caller's leaving, which says nothing of Dispatch or of the broker's store
// and writes holdCallerEnded at INFO instead. A check its bound ended (grantReads,
// context.DeadlineExceeded) keeps the ERROR line.
func (s *Server) logHoldUnread(ctx context.Context, person string, err error) {
	if errors.Is(ctx.Err(), context.Canceled) {
		s.log.Info(holdCallerEnded, "person", person, "error", err)
		return
	}
	s.log.Error(holdUnreadable, "person", person, "error", err)
}

// holdRefusal is the status, the code and the words a request is refused with when the person
// its grant's session acts for (requests.AirlockConnection's Operator) is one the hold refuses,
// by the gate's Verdict (hold.Verdict.Refusal), and zero for a person it serves and for a grant
// whose enrollment names no person - a pod's own, a machine's own session. A held person is 403
// MEMBERSHIP_HELD. Every kind that decides nothing is 503 HOLD_UNCHECKABLE, a held answer the
// broker could not keep among them, since the broker could serve that person in a later outage of
// Dispatch. A request reads it after the connection read and before any value of the grant, so a
// held person's request reaches neither the values this pod holds nor the store's.
//
// The 503 names the failure by its kind in fixed words (hold.Verdict.Words) and never in the
// gate's own words, which hold a Postgres error's database user, name and address when the broker
// could not read or keep an answer, as grantRefusal's 503 holds none of the read's: those words go
// to the log.
func (s *Server) holdRefusal(ctx context.Context, person string) (int, string, string) {
	if person == "" {
		return 0, "", ""
	}
	v := s.hold.Decide(ctx, person)
	if v.Kind != hold.Served && v.Kind != hold.Held {
		s.logHoldUnread(ctx, person, v.Err)
	}
	return v.Refusal()
}

// servePlain answers an absolute-URL proxy request, which is plain HTTP: a command that asked
// for http:// rather than https://, or that sent an https URL to the proxy as it is rather than
// as a CONNECT. reads is the context of the request's grant reads (grantReads), which its
// enrollment read runs under; the forward keeps the request's own. user is the caller the
// request's proxy credential named, which each refusal of it names.
func (s *Server) servePlain(reads context.Context, w http.ResponseWriter, r *http.Request, user proxyCaller, grant requests.AirlockConnection) {
	host := netaddr.Host(fold.ASCII(r.URL.Hostname()))
	// The port as the number it names (portNumber), and the scheme's own for a URL that names
	// none, which is the port the transport dials for it.
	port := r.URL.Port()
	if port == "" {
		port = "80"
		if r.URL.Scheme == "https" {
			port = "443"
		}
	}
	number, ok := portNumber(port)
	if !ok {
		s.refuse(w, r, call{grant: grant, host: host, caller: user}, http.StatusBadRequest, codeProxyTarget, "the request to "+host+" names no port from 1 to 65535")
		return
	}
	port = strconv.FormatUint(uint64(number), 10)
	// A minted capability's plain request is refused here whatever its host: to a host its grant
	// does not bind by mintedHostOnly, and to its bound host as every grant's is, below.
	if s.mintedHostOnly(w, r, user, grant, host, number) {
		return
	}
	// The authority the transport dials, in the one spelling every check and line here reads:
	// the host lowercased and without a zone, and the port as its number. The transport dials
	// the URL's own authority (dialForwarded), so a URL left as the command wrote it would be
	// dialled, and written on its lines, as that text - its own case, a zone, the port's leading
	// zeros - rather than as what was checked. It is set on a copy of the URL, since the request
	// this handler was handed shares its URL with the one the server read.
	forwarded := *r.URL
	forwarded.Host = net.JoinHostPort(host, port)
	r.URL = &forwarded
	// Whether any name of this grant, or of another live grant of its enrollment, may carry a
	// secret to this host, from the one function that says what is bound for a session
	// (sessionBinds). It is asked about 443 because that is the only port a kind's hosts speak
	// about, while the refusal below is about no port at all: a value may not cross in the clear
	// whatever port it was asked for on.
	bound, err := s.sessionBinds(reads, s.grants.AirlockRules(), grant, host, 443)
	if err != nil {
		s.refuseRead(reads, w, r, call{grant: grant, host: host, caller: user}, "enrollment", err)
		return
	}
	if bound {
		// Plain HTTP to a bound host is refused rather than swapped into: the value would
		// cross the network in the clear, and no rule of the airlock says a secret may. The
		// command asks again over https, where the proxy's own certificate covers it.
		s.refuse(w, r, call{grant: grant, host: host, caller: user}, http.StatusForbidden, codePlainHTTP, "refusing plain http to "+host+", a host behind the airlock: a secret of this grant may reach it only inside TLS, so ask for it over https")
		return
	}
	// The name's addresses, checked before anything is forwarded so that the refusal is a 403
	// of this proxy's rather than the transport's 502. The transport below checks and dials
	// the name again (dialForwarded), which is what makes the address it opens a socket to one
	// it checked itself.
	if _, err := s.checkedAddresses(r.Context(), host, port); err != nil {
		s.refuse(w, r, call{grant: grant, host: host, caller: user}, http.StatusForbidden, codeAddressRefused, err.Error())
		return
	}
	// A host no name of a live grant of the session is bound to: the proxy forwards it and puts
	// nothing into it, exactly as the tunnel above carries what it cannot read, on a socket of
	// its own whose line is the tunnel's (Server.forward).
	proxy := &httputil.ReverseProxy{
		Transport:     s.forward,
		FlushInterval: -1,
		// httputil's own lines - a body copy that failed, which quotes what the service sent -
		// go through this package's log rather than the standard logger (Server.errorLog).
		ErrorLog: s.errorLog,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = r.URL
			for _, name := range proxyOnlyHeaders {
				pr.Out.Header.Del(name)
			}
		},
		ErrorHandler: s.badGateway(host, r.URL.Path),
		// The service's own Cipher-Proxy-Values-Removed never reaches the command, here as on a
		// bound host, so no answer of a service reads as the proxy's removal; an informational
		// answer's goes in plainWriter.
		ModifyResponse: func(answer *http.Response) error {
			answer.Header.Del(valuesRemovedHeader)
			return nil
		},
	}
	// The service's answer, which the proxy carries and does not write (record). A transport
	// error the ErrorHandler answers says whether the request may have reached the service
	// (leaving).
	answerOf(w).carry()
	proxy.ServeHTTP(plainWriter{w}, leaving(w, r))
}

// plainWriter is the writer a plain request's answer is carried through: an informational
// answer (1xx, but 101, which ends the exchange) goes on without Cipher-Proxy-Values-Removed.
// ReverseProxy copies a 1xx answer's headers to the command as the service sent them, and
// ModifyResponse sees only the final answer. It unwraps, so record's answerWriter and every
// http.ResponseController call reach the writer under it.
type plainWriter struct{ http.ResponseWriter }

func (w plainWriter) WriteHeader(status int) {
	if informational(status) {
		w.Header().Del(valuesRemovedHeader)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w plainWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// hijack takes the client's connection over from the outer server, with whatever the client
// wrote behind its CONNECT in front of it: a client that did not wait for the "200 Connection
// established" leaves its first bytes in net/http's own reader, where nothing below would see
// them.
func hijack(hijacker http.Hijacker) (net.Conn, error) {
	conn, buffered, err := hijacker.Hijack()
	if err != nil {
		return nil, err
	}
	if n := buffered.Reader.Buffered(); n > 0 {
		ahead, err := buffered.Reader.Peek(n)
		if err != nil {
			conn.Close()
			return nil, err
		}
		// Peek answers a window into net/http's own buffer, so the bytes are copied out of it
		// before that buffer is anybody else's.
		return &prefixConn{Conn: conn, rest: bytes.NewReader(slices.Clone(ahead))}, nil
	}
	return conn, nil
}

// hostHeaderOf is the Host a request on target carries, and the Host the proxy sends upstream:
// the authority with the default HTTPS port left off, as every HTTP client writes it.
func hostHeaderOf(target string) string {
	return strings.TrimSuffix(target, ":443")
}
