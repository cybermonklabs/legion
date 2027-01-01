// packages/envoy/internal/cipher/proxy/bound.go
// One request on a bound host: the proxyrules.Request it is read as, the one (name, slot) pair of
// the grant it is handled for, the real value behind that pair, the decision and the swap
// (proxyrules.Decide and proxyrules.Rewrite, with separate checks for the App's JSON Web Token,
// for a Limited name's Slack channels and for the Legion Slack bot token's channels-only rule),
// what goes upstream, and the line the call logs.
package proxy

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/fold"
)

// mintAgainBefore is how close to its expiry a minted value may come before the next request that
// needs it reads the grant again, which mints it again. The watch of carried calls checks the grant
// then with no value read, and mints nothing (carriedValues). Five minutes, so that no call starts
// on a token about to end: a request the proxy carries may run for minutes - a long poll, a large
// upload - and a token that lapses in the middle of one fails the call rather than being retried.
// It is the broker's own margin for a GitHub scope's token (requests.MintAgainBefore): the broker
// serves a scope's token only while more is left of it, so the read that reaches this margin is
// served a new one rather than the token it is there to replace.
const mintAgainBefore = requests.MintAgainBefore

// nearExpiry reports whether a value that stops working at expires is within mintAgainBefore of
// that at now, and so is not spent: read and minted again, or exchanged again. A zero expires is a
// value no clock ends, which never is.
func nearExpiry(expires, now time.Time) bool {
	return !expires.IsZero() && expires.Sub(now) < mintAgainBefore
}

// storedRecheck is how long the proxy holds a stored value - one with no expiry of its own, such
// as a person's gh or GitLab token - from the read that took it before it reads the grant again.
// It is also how often the watch of carried calls checks a grant whose values held are spent by
// their time alone (carriedValues): a stored value past it, or a minted value at its margin.
// The full release checks can come to refuse a grant whose connection still reads as live: its
// person leaves a Google group the secret's requesters tag names, which moves no policy version,
// rereads no name and is no part of the connection read. Ten minutes is how long a stored
// credential may outlive the broker's refusal of its person on a new call; a call the proxy
// carries ends at its watch's next read of the values after that.
const storedRecheck = 10 * time.Minute

// proxyOnlyHeaders are the headers that belong to this connection and not to the service: removed
// from the forwarded request and from the leftover scan alike. A header taken off one list alone
// would go upstream (or be scanned) while the other did not see it.
var proxyOnlyHeaders = [...]string{"Proxy-Authorization", "Proxy-Connection"}

// boundResult records the upstream status and GitHub rate headers before conditional
// revalidation can replace the response. The body reader finishes the cache result.
type boundResult struct {
	upstreamStatus int
	cache          string
	// rate is what the service's own answer said of the rate limit the call was counted under:
	// GitHub's x-ratelimit-resource (core, graphql, search and the rest), x-ratelimit-remaining
	// and x-ratelimit-used. A 304 of a conditional read carries them too, at what GitHub did not
	// charge. Zero where the answer carried none.
	rate githubRate
	// refusal is the refusal rule's reading of a GitHub API answer's body as the command reads it
	// (githubrate.ReadAnswer), or of github.com's (githubrate.ReadGitAnswer); nil for a call to
	// any other host.
	refusal *githubrate.AnswerReading
}

// githubRate is one answer's x-ratelimit-resource, -remaining and -used, the two counts set only
// where the answer carried a whole number; class, the rate limit GitHub refused the call for by
// the refusal rule (githubrate.AnswerReading), and gap, that the body the rule needed was not read
// whole, both set once the answer's body has been read.
type githubRate struct {
	resource        string
	remaining, used int64
	counted         bool
	class           string
	gap             bool
}

// githubRateOf reads the rate-limit headers of one of GitHub's answers.
func githubRateOf(header http.Header) githubRate {
	rate := githubRate{resource: header.Get("X-Ratelimit-Resource")}
	remaining, remainingErr := strconv.ParseInt(header.Get("X-Ratelimit-Remaining"), 10, 64)
	used, usedErr := strconv.ParseInt(header.Get("X-Ratelimit-Used"), 10, 64)
	if remainingErr == nil && usedErr == nil {
		rate.remaining, rate.used, rate.counted = remaining, used, true
	}
	return rate
}

// fields is the rate's fields of a call's line: ratelimit_resource, ratelimit_remaining,
// ratelimit_used, class and inspection_gap, each where the answer gave it.
func (rate githubRate) fields() []any {
	var fields []any
	if rate.resource != "" {
		fields = append(fields, "ratelimit_resource", rate.resource)
	}
	if rate.counted {
		fields = append(fields, "ratelimit_remaining", rate.remaining, "ratelimit_used", rate.used)
	}
	if rate.class != "" {
		fields = append(fields, "class", rate.class)
	}
	if rate.gap {
		fields = append(fields, "inspection_gap", true)
	}
	return fields
}

type boundStatusTransport struct {
	base        http.RoundTripper
	result      *boundResult
	github, git bool
}

func (t *boundStatusTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := t.base.RoundTrip(r)
	if answer != nil {
		t.result.upstreamStatus = answer.StatusCode
		if t.github {
			t.result.rate = githubRateOf(answer.Header)
			graphQL := r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/graphql")
			answer.Body, t.result.refusal = githubrate.ReadAnswer(answer.StatusCode, answer.Header, answer.Body, graphQL)
		} else if t.git {
			t.result.rate = githubRateOf(answer.Header)
			answer.Body, t.result.refusal = githubrate.ReadGitAnswer(answer.StatusCode, answer.Header, answer.Body)
		}
	}
	return answer, err
}

// serveBound answers one request on a connection the proxy decrypted: the whole of what the
// airlock does to a request, in the order the refusals have to run in. The grant is read again
// for each of them, so that what a connection may carry is what the grant holds now and not
// what it held when the CONNECT was answered. An HTTP/2 connection carries many requests at
// once, each a stream with an authority of its own, and each stream is one call of this
// function: decided, swapped and forwarded to the CONNECT target as an HTTP/1.1 request is.
// Its grant reads and its hold check run under one bound taken as its reads start (grantReads),
// but for those that come after the proxy has read the command's body or called an upstream, which
// take one of their own at the read; what it carries to the service, and the watch of that call, run
// under none.
// The policy can move while a request is decided, or while its values are read or its service is
// dialled. A request the last check found so, with nothing of it sent, is decided again from its
// grant read on (policyTries).
func (s *Server) serveBound(w http.ResponseWriter, r *http.Request) {
	info, ok := r.Context().Value(connKey{}).(connInfo)
	if !ok || info.target == "" {
		// The connection was not registered, which only a drain racing a hand-over leaves.
		// Nothing is forwarded: this request has no CONNECT target to check its Host against.
		fail(w, http.StatusInternalServerError, codeTargetLost, "this connection's CONNECT target was lost, so nothing can be decided about this request")
		return
	}
	// A request for another protocol on this connection: what crosses after its answer is no
	// request the proxy reads, so a decision made for it would let the value ride every byte
	// after it. Refused before the grant is read, since no grant carries one. A CONNECT asks the
	// service for a tunnel, in HTTP/1.1 and HTTP/2 alike; HTTP/2's extended CONNECT, which
	// carries :protocol, is reset by net/http's server unless GODEBUG=http2xconnect=1 turns it on,
	// and is a CONNECT here when it does. An upgrade to h2c asks the service to speak HTTP/2 in
	// the clear on this connection; net/http's HTTP/2 server answers any Upgrade header 400
	// itself, so this is HTTP/1.1's. The decision has no wire format (the Lean model's Request has
	// none), so these two are the proxy's, as the upgrade, the AWS signature and the Azure
	// exchange are.
	switch {
	case r.Method == http.MethodConnect:
		s.refuse(w, r, info.callFor(pair{}), http.StatusForbidden, codeProtocolSwitch, "refusing a CONNECT inside a connection the proxy decrypted: it would open a tunnel to the service whose bytes the proxy does not read")
		return
	case httpguts.HeaderValuesContainsToken(r.Header["Upgrade"], "h2c"):
		s.refuse(w, r, info.callFor(pair{}), http.StatusForbidden, codeProtocolSwitch, "refusing an upgrade to h2c: it would carry HTTP/2 in the clear past the requests the proxy reads")
		return
	}
	// The route of a call to GitHub's API (githubRoute), which every call line of the request names:
	// its path alone until its GraphQL body, if it is one, is read below.
	if info.host == s.gitHubAPIHost {
		info.route = githubRoute(r.Method, r.URL.Path, graphQLCall{})
	}
	answerOf(w).readsGrant(s.completions, routeCall)
	var tries policyTries
	for {
		next := s.serveDecided(w, r, info, &tries)
		if next == nil {
			return
		}
		r = next
		answerOf(w).decidesAgain()
	}
}

// serveDecided is one decision of serveBound's request, from the read of its grant on, and what it
// comes to. again is nil for a request it answered, and otherwise the request to decide again: the
// policy moved past the decision before anything of the request was sent, and nothing has been
// answered. That request is r with whatever of its body the decision read put back.
func (s *Server) serveDecided(w http.ResponseWriter, r *http.Request, info connInfo, tries *policyTries) (retryRequest *http.Request) {
	info.handledBy, info.unswapped, info.decided = "", "", nil
	// The grant behind this connection's password, read again for this request. A grant that
	// has ended, been revoked, had its enrollment's lease lapse or had this name withheld
	// since the CONNECT must stop at the next request on the connection, and the connection's
	// own idle limit is no bound on when that is: a command sending one request every few
	// minutes holds one connection open for as long as it likes. The read is the three
	// indexed reads AirlockConnection makes and nothing else, which is what its own contract
	// says it is for - the full release checks are AirlockValues's, once for each value
	// generation of the grant on this pod.
	// Every grant read below and the hold check run under this one bound (grantReads), but for four
	// that take a bound of their own from the call's own context at the read: the read of the values
	// again after a body the proxy read from the command (valuesAfterBody), the read of a leftover
	// placeholder's grant (placeholderGrant), which comes after such a body too, the last look at the
	// grants before the request leaves (lastLook), and the read of an access token's placeholder
	// (exchangeToken), which comes after the exchange at the token endpoint. A long upload or a slow
	// exchange could otherwise leave them this bound already ended, and a false ERROR line.
	// The call carried to the service runs on the call's own context, and its watch reads under
	// bounds of its own from the context of its grant's entry (readWatched).
	reads, endReads := s.grantReads(r.Context())
	defer endReads()
	var joined *carriedCall
	if info.cut != nil {
		info.cut.requests.Add(1)
		defer func() { s.returned(info.cut, joined) }()
	}
	var admitted admission
	admitted.presented = s.clock.Now()
	admitted.handled = admitted.presented
	info.asked = s.carried.begin(admitted.presented).began
	connection, removed, err := s.readConnection(reads, info.password)
	if err != nil {
		// The one rule for a failed grant read (grantRefusal): the read's own answer about
		// this grant is 407 in the broker's words, which a command reads from its proxy, and
		// a read that did not happen is 503 and says nothing of why. The line is logged
		// against the grant the connection was opened for, which is the only grant this
		// request has a name for, with why that grant is no longer live (endedOf). A grant the
		// read found ended has left this pod's value cache already, where its entry is no newer
		// than the read, and the 407 says how many entries that took out (valuesRemoved).
		valuesRemoved(w, removed)
		status, code, why := s.grantRefusal(reads, "connection", err)
		refused := info.callFor(pair{})
		refused.ended = endedOf(err)
		s.refuse(w, r, refused, status, code, why)
		return
	}
	// Until handledFor answers, a refusal's line names the connection's own grant, as this
	// request read it.
	info.grant = connection
	answerOf(w).ofRequest(connection.RequestID)
	if !tries.under(connection.Policy) {
		s.refuse(w, r, info.callFor(pair{}), http.StatusServiceUnavailable, codePolicyStale, policyStale)
		return
	}
	r = r.WithContext(withCaller(r.Context(), connection))
	// The person the grant's session acts for, asked of the hold for this request as for the
	// CONNECT, and before any value is read: a request on a connection opened before Dispatch
	// held them stops here, the values this pod holds for the grant left unread (holdRefusal).
	admitted.hold = s.clock.Now()
	if status, code, why := s.holdRefusal(reads, heldAs(connection)); status != 0 {
		s.refuse(w, r, info.callFor(pair{}), status, code, why)
		return
	}
	request := &proxyrules.Request{
		ConnectHost: info.host,
		// The port the CONNECT named, which is 443 for every connection the proxy decrypts
		// (serveConnect's candidates answer nothing on another port). The decision reads it
		// all the same, so a connection that ever reached here on another port carries no
		// value off it.
		ConnectPort: info.port,
		// The three names the decision compares are ASCII lower-cased, as a kind's hosts
		// are: host names are case-insensitive and the model compares them exactly, so a
		// client that wrote "API.example.com" in one of the three is not a mismatch. The fold
		// is fold.ASCII, ASCII-only for the reason the proxyrules package gives.
		SNI:        fold.ASCII(sniOf(r)),
		HostHeader: fold.ASCII(hostHeaderOf(r.Host)),
		Method:     r.Method,
		Path:       r.URL.Path,
		// The path as the command sent it, percent-encoding kept, which is the one form that
		// tells an encoded "/" the decision refuses from a "/".
		RawPath: r.URL.EscapedPath(),
		Headers: headersOf(r.Header),
		Query:   r.URL.RawQuery,
		// The decision never reads the body. The airlock swaps headers alone, so nothing it
		// decides depends on the body; reading one would mean holding every upload a command
		// makes in the broker's memory before it could be forwarded, and the proxy streams
		// instead. The Slack bodies this function reads are a Limited name's, which
		// slackPostAllowed below reads, bounded, to tell which Slack channel it posts to, and a
		// call of the Legion Slack bot token's, which slackChannelsOnly reads to tell whether it is
		// one the token may make.
		Body: "",
	}
	// The airlock's rules once for this request, those of the policy its grant was read under: a
	// secret's proxy tag can change between two requests of one connection, as a name can be
	// withheld, and the candidates and decision below read this one copy.
	rules := connection.Policy.Rules
	info.decided = &decision{policy: connection.Policy, request: request}
	// The grant and the (name, slot) pair this request is handled for, from the grants as they are
	// now: a name the operator has withheld since the CONNECT is not among them, and its placeholder
	// stops at this request while the grant's other names go on.
	enrollmentRead := s.carried.begin(s.clock.Now())
	handled, found, err := s.handledFor(reads, rules, connection, request)
	if err != nil {
		// The same rule as the connection read above (grantRefusal): a read of the enrollment's other
		// grants that did not happen is 503, since nothing says which grant the request is for.
		status, code, why := s.grantRefusal(reads, "enrollment", err)
		s.refuse(w, r, info.callFor(pair{}), status, code, why)
		return
	}
	if !found {
		// The host was bound for this connection and no name of a live grant of the enrollment binds
		// it now: every name that did has been withheld or has ended since the CONNECT. Refused rather
		// than forwarded, since a connection to a bound host that carries no name has no business on it.
		// The refusal ends the connection, or a client that keeps it would be refused on it for as long
		// as it stays open, where a new CONNECT is answered by the policy of its own moment. HTTP/2 has
		// no such header: net/http's server sends GOAWAY for it, so the connection takes no new stream
		// and closes once the open ones have ended.
		w.Header().Set("Connection", "close")
		s.refuse(w, r, info.callFor(pair{}), http.StatusForbidden, codeNoBoundName, "no name of a live grant of this session is bound to "+info.host)
		return
	}
	if handled.grant.Paused != nil {
		// Another grant of the enrollment, paused because its requesters group has no fresh read
		// (requests.RequesterGroupUnread): it is not ended, so the request is refused 503 in the
		// pause's words, which name the secret and the group, and the command makes it again. Its
		// values are not read, and the connection's own grant and the enrollment's other grants
		// go on. The line names the paused grant.
		info.grant = handled.grant
		status, code, why := s.grantRefusal(reads, "enrollment", *handled.grant.Paused)
		s.refuse(w, r, info.callFor(pair{}), status, code, why)
		return
	}
	if handled.grant.GrantID != connection.GrantID {
		// Another grant of the enrollment than the one the password proves, which the watch of the
		// call reads again by the placeholder this request is handled for (watchCarried).
		info.handledBy = handled.grant.Names[handled.chosen.name].Slots[handled.chosen.slot]
		admitted.handled = enrollmentRead.start
		info.handledAsked = enrollmentRead.began
	}
	// Everything below reads the grant this request is handled for (handledFor): the connection's
	// own, read again above, or another live grant of its enrollment whose placeholder the request
	// carries. Every dial made for it runs under that grant too (withCaller).
	info.grant = handled.grant
	answerOf(w).ofRequest(info.grant.RequestID)
	r = r.WithContext(withCaller(r.Context(), info.grant))
	chosen, holdsPlaceholder := handled.chosen, handled.holdsPlaceholder
	// The binding's way is how the value behind this name goes into the call: swap and mint, a
	// string a header carries, which the swap below puts there; sign, a key pair the call itself has
	// to be signed with; exchange, a federated token exchanged at a token endpoint; or dpop, a token
	// the broker minted for a minted capability's grant. It is carried on the pair rather than looked
	// up again.
	way := chosen.way
	if s.noKind && way != proxyrules.WayDPoP {
		// Options.NoKind: the binding's way is read as a swap, so an exchange or a sign takes
		// the plain header swap below, and the federated token's refusal below holds as it does
		// under every way. It is the negative control of the check those two ways belong to,
		// and is refused on a production start. A dpop binding keeps its way: read as a swap,
		// it would send the grant's token on with no proof and with the command's forwarding
		// headers.
		way = proxyrules.WaySwap
	}
	exchange := way == proxyrules.WayExchange && isTokenRequest(r)
	if exchange {
		// A token request carries the grant's placeholder in its form rather than in a header,
		// so what it is handled for is the federated slot whatever choosePair read of its
		// headers. The exchange below checks the form itself.
		chosen.slot = requests.SlotAzureFederated
	} else if holdsPlaceholder && chosen.slot == requests.SlotAzureFederated {
		// The federated token leaves the broker inside an exchange at the token authority and
		// nowhere else (exchangeToken, azureBound): Entra takes it as the assertion of every
		// application federated with the broker, so the header swap below would hand the host
		// this request goes to - the authority or any other host the kind binds - the
		// assertion of each of them. The refusal follows the slot rather than the way: an
		// azure-login name's value fills this slot whatever way its binding takes
		// (requests.airlockSplitOf reads the policy type first), so under another way, where no
		// exchange is made, it is the same token. A request that
		// carries no placeholder of the grant is still handled for this slot while the grant
		// holds no access slot, and goes on with nothing swapped into it: az reads the tenant's
		// OpenID configuration that way before its first token request.
		s.refuse(w, r, info.callFor(chosen), http.StatusForbidden, codeFederatedSwap, "refusing to swap "+chosen.name+"'s federated token into a request that is no token request: that token leaves the broker only in an exchange at the token authority")
		return
	}
	// Swap the placeholder the command sent, even when the requested account uses a different
	// installation slot of the same bound App.
	commandPlaceholder := info.grant.Names[chosen.name].Slots[chosen.slot]
	// The decision and swap both use the name and placeholder already bound to the request.
	grant := proxyrules.Grant{Secret: chosen.name, Placeholder: commandPlaceholder}
	if way == proxyrules.WayDPoP {
		// A minted capability: its own admission, every rule of which is read before any value is
		// minted or any dial is made (mintedRefusal, dpop.go). Neither azure branch above is taken
		// for one: its way is dpop, and a minted grant's one slot is SlotValue (requests'
		// mintedConnection), never the federated one.
		if code, why := s.mintedRefusal(rules, r, request, grant, holdsPlaceholder); code != "" {
			s.refuse(w, r, info.callFor(chosen), http.StatusForbidden, code, why)
			return
		}
	}
	// Reading the grant's values can mint them, and a refusal of that mint refuses the call. A call
	// that takes nothing of the grant with it (unswappedCredential) has no use for either, so it
	// reads none: secret is nil for it, rather than an empty secret whose zero fields would read as
	// a released name with no rule of its own.
	info.unswapped = unswappedCredential(holdsPlaceholder, way, isGitHubHost(info.host, s.gitHubAPIHost), r.Header)
	var secret *requests.AirlockSecret
	if info.unswapped == "" {
		values, err := s.valuesFor(reads, info.grant)
		if err != nil {
			// The same rule as the connection read above (grantRefusal), so that one answer does
			// not say the grant has ended where the other says the broker could not read it: the
			// full release checks ending a grant is 407, and a read of them that did not happen
			// is 503 and carries none of its own words, which here would be the store's.
			status, code, why := s.grantRefusal(reads, "values", err)
			s.refuse(w, r, info.callFor(chosen), status, code, why)
			return
		}
		released, ok := values[chosen.name]
		if !ok {
			s.refuse(w, r, info.callFor(chosen), http.StatusForbidden, codeNoValue, "the broker released no value for "+chosen.name)
			return
		}
		secret = &released
	}
	rec := answerOf(w)
	id := rec.ID()
	info.answer = rec
	// The watch begins before anything below reads the request's body or asks a service about it,
	// since the command decides how long its body takes (watchCarried). carried is the
	// call's own context: the watch cancels it with why, which ends the call at the service, and
	// ServeHTTP's return cancels it too. The request carries it from here on, so whatever is asked
	// for the call ends with the call.
	original := r.Context()
	carried, cut := context.WithCancelCause(original)
	defer cut(nil)
	r = r.WithContext(carried)
	// The command's side of the call, which the watcher ends too: the cancel above ends the
	// call at the service, and neither the command's upload nor a write of the service's answer
	// to the command is ended by it (commandSide).
	toCommand := &commandSide{w: w}
	defer toCommand.finish()
	end, message := func(why *cutCall) { cut(why); toCommand.stop(why) }, cutMessage
	if decrypted, ok := r.Context().Value(decryptedKey{}).(net.Conn); ok && upgrading(r) && !exchange {
		// An upgrade is the one request here whose connection outlives it, but for a token request,
		// which the proxy answers itself. ReverseProxy joins the two connections inside the call
		// below and copies bytes until one end closes, so it is the connection the watcher ends,
		// the command's side first (cutJoined).
		end, message = func(why *cutCall) { cut(why); cutJoined(info.cut, decrypted) }, joinMessage
	}
	// A bound App's call takes the slot of the account it names, which its GraphQL body may say.
	picksAccount := holdsPlaceholder && strings.HasPrefix(chosen.slot, requests.SlotGitHubPrefix) &&
		isGitHubHost(info.host, s.gitHubAPIHost) && request.HostHeader == info.host && request.SNI == info.host
	watched := chosen
	if picksAccount {
		watched.slot = ""
	}
	joined = s.watchCarried(connection, admitted, info, r, watched, id, message, end)
	// The call leaves the watch as this function returns, before the cancel above.
	defer s.leaveCarried(joined)
	served := &statusWriter{
		ResponseWriter: w,
		hints:          informationalWrite{ctx: carried, server: s, call: joined, command: toCommand},
	}
	// refuseAs answers what this request is refused for, in a line that names c, and for a call the
	// watch has ended, why it was: the end fails the read of its body and the questions asked for it,
	// so what they answer says nothing of the request.
	refuseAs := func(c call, status int, code, reason string) {
		if why := cutOf(carried); why != nil {
			s.refuseCut(w, r, info, chosen, why)
			return
		}
		s.refuse(w, r, c, status, code, reason)
	}
	refuse := func(status int, code, reason string) { refuseAs(info.callFor(chosen), status, code, reason) }
	var originalHeader http.Header
	retry := func() *http.Request {
		if why := s.releaseCarried(joined, toCommand); why != nil {
			s.refuseCut(w, r, info, chosen, why)
			return nil
		}
		if originalHeader != nil {
			r.Header = originalHeader
		}
		if captured, ok := r.Body.(*graphQLCapture); ok {
			r.Body = captured.ReadCloser
		}
		return r.WithContext(original)
	}
	unsent := func(err error) *http.Request {
		moved, status, code, why := s.unsentAnswer(r.Context(), err)
		if moved {
			return retry()
		}
		refuse(status, code, why)
		return nil
	}
	bodyRead := false
	refuseChanged := func() { refuse(http.StatusServiceUnavailable, codeGrantUnreadable, credentialChanged) }
	afterBody := func(slot string) (requests.AirlockSecret, bool) {
		read := chosen
		read.slot = slot
		again, ok := s.valuesAfterBody(r, info, read, refuse)
		if !ok {
			return requests.AirlockSecret{}, false
		}
		bodyRead = false
		if !sameShape(*secret, again) {
			refuseChanged()
			return requests.AirlockSecret{}, false
		}
		for held, refreshed := range again.Slots {
			if refreshed == secret.Slots[held] {
				continue
			}
			if allowed, _ := proxyrules.Decide(rules, grant, refreshed, request); !allowed {
				refuseChanged()
				return requests.AirlockSecret{}, false
			}
		}
		return again, true
	}
	bound := !picksAccount
	// The GraphQL call GitHub runs (readGitHubGraphQL), the zero call for a request that is none:
	// the account binding, the route and the call log read it, and an operation row's check reads
	// it where the request is one and a parse of its own of any other request's body.
	var graphqlCall graphQLCall
	var account githubAccount
	operationChecked := false
	// operationHeld is the operation whose rows the request's body was held to, "" for none.
	operationHeld := ""
	operationRefused := func() bool {
		if operationChecked {
			return false
		}
		operationChecked = true
		operation := proxyrules.Operation(rules, grant, request)
		if operation == "" {
			return false
		}
		if operation == proxyrules.OperationLegionFullSuiteStatus {
			if request.ConnectHost != s.gitHubAPIHost || r.Method != http.MethodPost {
				refuse(http.StatusForbidden, codeNotAllowed, "the Legion status operation requires POST to the GitHub API host")
				return true
			}
			bodyRead = true
			body, why := legionFullSuiteStatusBody(r)
			if why != "" {
				refuse(http.StatusForbidden, codeNotAllowed, why)
				return true
			}
			r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
			operationHeld = operation
			return false
		}
		if !graphqlCall.attempted {
			graphqlCall = readGitHubGraphQL(r, s.gitHubAPIHost, info.host)
			if graphqlCall.attempted {
				info.route = githubRoute(r.Method, r.URL.Path, graphqlCall)
				bodyRead = true
			}
		}
		parsed := graphqlCall.githubGraphQL
		if !graphqlCall.attempted {
			bodyRead = true
			if body, whole := readBoundedBody(r); whole {
				parsed = parseGitHubGraphQL(body)
			}
		}
		if why := graphQLOperationRefusal(parsed, operation); why != "" {
			refuse(http.StatusForbidden, codeNotAllowed, "not allowed by rule: its allow admits it by rows of the GraphQL operation "+operation+" alone, and "+why)
			return true
		}
		operationHeld = operation
		return false
	}
	if picksAccount {
		// The enclosing grant and its rules do not change when the App's slot changes, so what the
		// kind's and the profile's allow refuse, and a body an operation row refuses on any path,
		// are refused before any installation spends a lookup.
		if _, why := proxyrules.Admit(rules, grant, request); why != "" {
			refuse(http.StatusForbidden, codeNotAllowed, why)
			return
		}
		graphqlCall = readGitHubGraphQL(r, s.gitHubAPIHost, info.host)
		if graphqlCall.attempted {
			info.route = githubRoute(r.Method, r.URL.Path, graphqlCall)
			bodyRead = true
		}
		readAgain := func() bool {
			if !bodyRead {
				return true
			}
			slot := ""
			if bound {
				slot = chosen.slot
			}
			again, ok := afterBody(slot)
			if ok {
				secret = &again
			}
			return ok
		}
		if operationRefused() || !readAgain() {
			return
		}
		app := boundGitHubApp{name: chosen.name, slots: info.grant.Names[chosen.name].Slots, value: *secret}
		// Attribute each lookup to its installation and to the caller that caused it.
		var refusedLookup error
		owners := githubOwnerLookup{s: s, decided: info.decided.policy, unsent: &refusedLookup, call: githubCall{grant: info.grant.GrantID, profile: chosen.name}, line: func(asked ownerAsk) {
			c := call{grant: info.grant, host: s.gitHubAPIHost, chosen: pair{name: chosen.name, slot: asked.slot, way: chosen.way}, caller: info.caller}
			s.log.Info(callMessage, s.ownerLookupFields(answerOf(w).ID(), c, asked)...)
		}}
		bodyRead = bodyRead || eventSubscriptionCreate(r, info.host, s.gitHubAPIHost)
		picked, refusal := s.bindGitHubAccount(r, info.host, graphqlCall, app, owners)
		if refusedLookup != nil {
			return unsent(refusedLookup)
		}
		if refusal != nil {
			refuse(refusal.status, refusal.code, refusal.why)
			return
		}
		chosen.slot, bound = requests.GitHubSlot(picked.Account), true
		if !readAgain() {
			return
		}
		picked.Installation = secret.GitHubScopes[chosen.slot].InstallationID
		account = picked
	}
	if secret != nil && !slotReleased(*secret, chosen.slot) {
		// The grant holds a placeholder for a slot the broker's read of this name no longer
		// fills: a github-app whose installation on that owner has gone since the release.
		// Refused rather than forwarded with the placeholder in it, which would read as the
		// service's own refusal.
		refuse(http.StatusForbidden, codeNoValue, noSlotValue(chosen))
		return
	}
	// value stays "" for a call that reads no value: it holds no placeholder for one to replace.
	value := ""
	if secret != nil {
		held := false
		if value, held = secret.Slots[chosen.slot]; !held {
			// An access token of an exchange some pod made: the broker holds no value for such a
			// slot, and this pod either holds the token already or exchanges for itself to get it.
			value, err = s.azureAccess(r.Context(), info, chosen, *secret)
			if errors.Is(err, errUnsent) {
				return unsent(err)
			}
			if err != nil {
				refuse(http.StatusForbidden, codeAccessToken, err.Error())
				return
			}
		}
	}
	if !tries.repeats(value) && s.answerLost(w, r, info.callFor(chosen)) {
		return
	}
	if holdsPlaceholder && secret.GitHubValue == githubname.ValueApp &&
		(request.ConnectHost != s.gitHubAPIHost ||
			(request.Method != http.MethodGet && request.Method != http.MethodHead) ||
			!proxyrules.PathUnder("/app", request)) {
		refuse(http.StatusForbidden, codeAppTokenRefused,
			"the App's JSON Web Token goes into GET and HEAD under /app on "+s.gitHubAPIHost+" alone")
		return
	}
	if revokePath := fold.ASCII(request.Path); holdsPlaceholder && policy.ServesGitHubTokens(secret.Type) && secret.GitHubValue != githubname.ValueApp &&
		(revokePath == "/installation/token" || strings.HasPrefix(revokePath, "/installation/token/")) {
		// A value-token profile's token is its scope's, which the broker serves every grant of
		// that scope (requests' scope tokens), and a github-installations token is the stored
		// value every release of it hands out: a revoke a grant sent through here would end the
		// token other grants spend. GitHub's API serves nothing but the revoke at this path, and
		// its authentication matches the path in any letter case, so every method and case of it
		// is refused, on every host the kind binds (on github.com the path would name a
		// repository installation/token, which no command needs). The path is matched as it is,
		// not through the allow checks' PathUnder, whose false for a method override or another
		// ambiguous form would carry the revoke: GitHub revokes on a DELETE that carries an
		// override header or a _method query word all the same.
		refuse(http.StatusForbidden, codeTokenRevokeRefused, "a GitHub installation token the broker serves is never revoked through the proxy: other grants may spend the same token, and one the command no longer needs lapses within its hour")
		return
	}
	limited := secret != nil && info.grant.Names[chosen.name].Limited
	if limited && way != proxyrules.WaySwap {
		// A Limited name is spent only on a Slack post, which is a header swap. A binding of
		// another way mints, signs or exchanges what it carries, which slackPostAllowed has no
		// reading of, so it carries nothing rather than go out unchecked.
		refuse(http.StatusForbidden, codeChannelNotAllowed, channelNotAllowed+": this secret's way is "+way+", not a header swap")
		return
	}
	if secret != nil && secret.ChannelsOnly && way != proxyrules.WaySwap {
		// The Legion Slack bot token is a header swap too, and slackChannelsOnly has no reading of
		// a binding of another way, so it carries nothing rather than go out unchecked.
		refuse(http.StatusForbidden, codeChannelsOnly, channelsOnly+": this secret's way is "+way+", not a header swap")
		return
	}

	// refused answers a request the decision will not carry, and reports that it did. The
	// reason and the status are proxyrules.Decide's own, as they were when every path through
	// this function asked it first.
	refused := func() bool {
		allowed, why := proxyrules.Decide(rules, grant, value, request)
		if !allowed {
			refuse(http.StatusForbidden, codeNotAllowed, why)
		}
		return !allowed
	}
	decidedAgain := func(again requests.AirlockSecret) bool {
		refreshed, held := again.Slots[chosen.slot]
		if !held || refreshed == value {
			return true
		}
		if refreshed == "" {
			refuseChanged()
			return false
		}
		value = refreshed
		return true
	}
	if exchange {
		if refused() || operationRefused() {
			return
		}
		form, status, code, why := tokenRequestForm(r)
		if status != 0 {
			refuse(status, code, why)
			return
		}
		again, ok := afterBody(chosen.slot)
		if !ok || !decidedAgain(again) {
			return
		}
		if !s.mayLeave(w, r, joined, info, chosen, "") {
			return
		}
		// The one request the proxy answers itself: the broker makes the exchange with the
		// real federated token and hands the command a placeholder access token, as the
		// application and in the tenant the name's own document names and no other.
		info.decided.grant = grant
		info.decided.operation = func(operation string) string {
			if operation == operationHeld {
				return ""
			}
			return "the proxy did not read the body of this call for it"
		}
		if !s.mayLeave(w, r, joined, info, chosen, "") {
			return
		}
		document, status, code, why, notSent := s.exchangeToken(info, r, chosen, again, form)
		if notSent != nil {
			return unsent(notSent)
		}
		if status != 0 {
			refuse(status, code, why)
			return
		}
		if err := s.stillHolds(r.Context(), info.decided.policy); err != nil {
			status, code, why := s.grantRefusal(r.Context(), "policy", err)
			refuse(status, code, why)
			return
		}
		if ended := s.startCarriedAnswer(joined, toCommand); ended != nil {
			s.refuseCut(w, r, info, chosen, ended)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(document)
		s.log.Info(callMessage, s.callFields(id, info.callFor(chosen), r, http.StatusOK, "")...)
		return
	}

	// What the request leaves with: its headers and its query. A header swap changes the
	// headers the kind names, and removes Cipher-Repository, and nothing else; the AWS path
	// replaces the signature, which is the Authorization header, the date, the session token and
	// the canonical query, after it removes Cipher-Repository itself, as the swap would, so that
	// header never reaches the service and the signature never covers it.
	header, rawQuery := http.Header(nil), r.URL.RawQuery
	// channel is the Slack channel that a Limited name's post goes to, and "" for any other call.
	channel := ""
	if way == proxyrules.WaySign {
		if refused() || operationRefused() {
			return
		}
		originalHeader = r.Header
		r.Header = r.Header.Clone()
		r.Header.Del(proxyrules.CipherRepositoryHeader)
		signing, release, why := s.prepareAWSSigning(r.Context(), r, info.grant.Names[chosen.name].Slots, secret.Slots)
		if why != "" {
			// A refusal gave back whatever of the hashing budget it took, so there is no
			// release to defer here.
			refuse(http.StatusForbidden, codeAWSSignature, why)
			return
		}
		defer release()
		again, ok := afterBody(chosen.slot)
		if !ok || !decidedAgain(again) {
			return
		}
		header, rawQuery, why = s.signAWS(r.Context(), r, hostHeaderOf(info.target), signing, again.Slots)
		if why != "" {
			if !maps.Equal(again.Slots, secret.Slots) {
				refuseChanged()
				return
			}
			refuse(http.StatusForbidden, codeAWSSignature, why)
			return
		}
	} else {
		// The swap first, and the decision only to explain a refusal. Decide and Rewrite take
		// the same decision (proxyrules.check), which is deterministic and has no side effect, so
		// Rewrite answers nil for exactly the requests Decide refuses: running it first costs
		// an allowed swap (the commonest request the proxy serves) one decision rather than
		// two, and leaves the refusal, the order its reasons are reported in and the 403
		// exactly as they were. A dpop request has had every rule of the decision but the value's
		// read already, before its values were read (mintedRefusal, proxyrules.Admit).
		rewritten := proxyrules.Rewrite(rules, grant, value, request)
		if rewritten == nil {
			if refused() {
				return
			}
			// Decide allowed what Rewrite refused, which the one decision behind both makes
			// unreachable; refusing rather than forwarding is what keeps it unreachable and
			// harmless if the two ever part.
			refuse(http.StatusForbidden, codeSwapRefused, "the swap refused a request the decision allowed")
			return
		}
		if operationRefused() {
			return
		}
		header = headerOf(rewritten.Headers)
		var post string
		if limited {
			body, to, why := slackPostAllowed(r, info.grant.Names[chosen.name].Channels)
			if why != "" {
				refuse(http.StatusForbidden, codeChannelNotAllowed, channelNotAllowed+": "+why)
				return
			}
			r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
			channel, bodyRead = to, true
		}
		if secret != nil && secret.ChannelsOnly {
			body, read, to, why := slackChannelsOnly(r, info.host)
			if why != "" {
				refuse(http.StatusForbidden, codeChannelsOnly, channelsOnly+": "+why)
				return
			}
			if read {
				r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
				bodyRead = true
			}
			post = to
		}
		if bodyRead && secret != nil {
			again, ok := afterBody(chosen.slot)
			if !ok {
				return
			}
			if !again.ChannelsOnly {
				post = ""
			}
			if refreshed, held := again.Slots[chosen.slot]; held && refreshed != value {
				rewritten = proxyrules.Rewrite(rules, grant, refreshed, request)
				if refreshed == "" || rewritten == nil {
					refuseChanged()
					return
				}
				value, header = refreshed, headerOf(rewritten.Headers)
			}
			secret = &again
			if account.Account != "" {
				account.Installation = again.GitHubScopes[chosen.slot].InstallationID
			}
		}
		if post != "" && holdsPlaceholder {
			if err := s.slackChannelLookup(r.Context(), info.host, value, post, info.decided.policy); err != nil {
				if errors.Is(err, errUnsent) {
					return unsent(err)
				}
				refuse(http.StatusForbidden, codeChannelsOnly, channelsOnly+": "+err.Error())
				return
			}
		}
	}
	// Headers of the proxy itself, which belong to this connection and not to the service. The
	// swap and the signature have already run, so a header the kind names keeps its value and the
	// signature covers neither of these.
	for _, name := range proxyOnlyHeaders {
		header.Del(name)
	}
	// SC14 scans the request as the command wrote it, leaving out only the placeholder the swap
	// replaced. A second, ended or unknown placeholder in the same named header remains and is
	// refused. proxyrules.SwapForScan puts one space where the swap put the value, inside a Basic
	// credential too, and changes nothing else, so the text on the two sides of the placeholder
	// stays apart in the scan as the value keeps it apart upstream. A kind prefix right after the
	// placeholder therefore has a boundary before it and is read whatever the value ends in, and
	// the default prefix right before it is not joined to the text after it into a placeholder
	// the request never sends. A space is no letter or digit and no character of
	// placeholder.Alphabet. The empty string would join the two sides. The AWS sign path removes
	// signerHeaders because the signer wrote them; the query is scanned as the command wrote it,
	// since the sign path does not rewrite it (presigned URLs are refused earlier). Proxy-only
	// headers and Cipher-Repository leave before the service and are left out too.
	var scannedHeaders http.Header
	if way == proxyrules.WaySign {
		scannedHeaders = headerOf(request.Headers)
		for _, name := range signerHeaders {
			scannedHeaders.Del(name)
		}
	} else {
		// SwapForScan, not a second Rewrite: Rewrite decides again, and its check refuses a
		// request whose headers already hold the value it is given. SwapForScan takes no
		// decision and bakes in the space separator. Rewrite above has decided this request.
		scannedHeaders = headerOf(proxyrules.SwapForScan(rules.KindOf(rules.Lookup(grant.Secret)), grant.Placeholder, request).Headers)
	}
	for _, name := range proxyOnlyHeaders {
		scannedHeaders.Del(name)
	}
	scannedHeaders.Del(proxyrules.CipherRepositoryHeader)
	// A placeholder the command still carries after the swap would leave the proxy with it: an
	// ended grant's, another session's, a grant's beside the one this request is handled for, or
	// one outside the headers its kind names. The body is not read. Trailers are scanned where the
	// proxy already read the body to its end; a streamed request's trailer has no value yet.
	if left, carried := leftoverPlaceholder(placeholderPrefixes(rules), scannedHeaders, r.Trailer, request.Path, request.RawPath, request.Query); carried {
		refused := info.callFor(chosen)
		refused.placeholderGrant = s.placeholderGrant(r.Context(), left)
		refuseAs(refused, http.StatusForbidden, codePlaceholderLeft, placeholderLeft)
		return
	}

	// Observe unchecked GraphQL as it streams, without delaying the upstream request.
	var streamed *graphQLCapture
	if !graphqlCall.attempted && info.host == s.gitHubAPIHost && r.Method == http.MethodPost &&
		r.URL.Path == githubGraphQLPath && r.Body != nil && r.Body != http.NoBody {
		streamed = &graphQLCapture{ReadCloser: r.Body}
		r.Body = streamed
	}

	info.decided.grant = grant
	info.decided.operation = func(operation string) string {
		switch {
		case operation == operationHeld:
			return ""
		case operation == proxyrules.OperationQuery && graphqlCall.attempted:
			return graphQLOperationRefusal(graphqlCall.githubGraphQL, operation)
		case operation == proxyrules.OperationQuery && streamed != nil:
			return graphQLOperationRefusal(streamed.call().githubGraphQL, operation)
		}
		return "the proxy did not read the body of this call for it"
	}
	// The body has settled the route, the slot and the channel of the call.
	if !s.mayLeave(w, r, joined, info, chosen, channel) {
		return
	}
	// The transport checks the captured policy on the connection it will write to.
	// ReverseProxy drops the hop-by-hop headers of what it is handed - the Connection header
	// and every header it names, Keep-Alive, Te, Upgrade and the rest - before it builds what
	// leaves, and sets back the ones an upgrade or trailers need, so the swap's headers go to it
	// as the request's own rather than over what it built: a Connection header the command sent
	// would otherwise reach the service, and fail every call to one that speaks HTTP/2.
	out, last := s.beforeSend(w, r, info.decided.policy)
	out.Header = header

	upstreamFailed := s.badGateway(info.host, r.URL.Path)
	// answered is whether the proxy answered the call itself, as a refusal: the watcher ended it
	// before its service answered, or the last check refused to send it. ErrorHandler answers so; it
	// runs inside ServeHTTP, on this goroutine.
	answered := false
	// Where the request goes: the CONNECT target over TLS on the proxy's own transport, which
	// checks and dials the target's addresses (dialChecked); or, for a private destination's
	// bound host, that destination URL's scheme and host on that destination's own transport,
	// which checks and dials its addresses (dialUpstream). Every other host keeps the proxy's own
	// transport, so each destination takes the requests of its one host and no other.
	var transport http.RoundTripper = s.upstream
	scheme, upstreamHost := "https", info.target
	if d := s.destinationOf(info.host); d != nil {
		transport, scheme, upstreamHost = d.transport, d.upstream.URL.Scheme, d.upstream.URL.Host
		// A call the destination did not answer is answered without the transport's error,
		// which names the destination's in-cluster address (destinationUnreachable).
		upstreamFailed = s.destinationUnreachable(info.host, r.URL.Path)
	}
	if way == proxyrules.WayDPoP {
		// The swap put the grant's token in; mintedTransport signs its proof with the pod's key,
		// for the bound host's origin whatever address the request is sent to, and hands it to
		// the transport above.
		transport = &mintedTransport{key: s.dpopKey, origin: "https://" + info.host, base: transport}
	}
	// lined is the pair the call's line names, and installation the GitHub App installation whose
	// token the call carries, from the slot the call was handled for
	// (requests.AirlockSecret.Installations), zero for a call of any other value. A call to a GitHub
	// host that carries no placeholder of its grant leaves with nothing swapped into it (choosePair):
	// neither its line nor broker_airlock_github_calls_total names the slot it fell to or an
	// installation, and its line says instead whether it carried an Authorization value of the
	// command's own and which family of client sent it.
	lined, installation := chosen, int64(0)
	if secret != nil {
		installation = secret.Installations[chosen.slot].ID
	} else {
		lined.slot = ""
	}
	result := &boundResult{}
	transport = &boundStatusTransport{base: transport, result: result, github: info.host == s.gitHubAPIHost, git: info.host == gitHubGitHost}
	if info.host == s.gitHubAPIHost && s.githubCalls != nil {
		// broker_airlock_github_calls_total counts each call GitHub answers, by the grant this
		// request is handled for, its name and the installation of the slot whose token it
		// carries. It sits below the conditional cache, so GitHub's own 304 counts and a body the
		// cache replays does not (githubCallTransport).
		transport = &githubCallTransport{base: transport, calls: s.githubCalls, call: githubCall{
			grant: info.grant.GrantID, profile: chosen.name, installation: installation,
		}}
	}
	if info.host == s.gitHubAPIHost && r.Method == http.MethodGet {
		result.cache = "none"
		// The conditional cache stores no answer that holds the grant's token, so it takes no answer
		// to a call for which the proxy read no token to look for.
		if secret != nil {
			transport = &githubConditionalTransport{base: transport, cache: &s.githubCache, clock: s.clock, result: result, credential: value, grant: info.grant.GrantID}
		}
	}
	// A subscription ID stays bound to the App and installation that created it.
	if recorder, records := s.grants.(eventSubscriptionRecorder); records && account.Account != "" && eventSubscriptionCreate(r, info.host, s.gitHubAPIHost) {
		transport = &eventSubscriptionTransport{base: transport, recorder: recorder, log: s.log, record: requests.EventSubscription{
			Secret: chosen.name, Slot: chosen.slot, Account: account.Account, Repository: account.Repository, Installation: account.Installation,
		}}
	}
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		// httputil's own lines - a body copy that failed, which quotes what the service sent -
		// go through this package's log rather than the standard logger (Server.errorLog).
		ErrorLog: s.errorLog,
		// -1: every write is flushed as it arrives, so a streamed answer - a long poll, a
		// server-sent event stream, a large download - reaches the command as the service
		// sends it rather than in buffers. An answer with no body is the one exception
		// (statusWriter.whole).
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &url.URL{
				Scheme:   scheme,
				Host:     upstreamHost,
				Path:     r.URL.Path,
				RawPath:  r.URL.RawPath,
				RawQuery: rawQuery,
			}
			// The bound host, wherever the request is sent: the service reads the request as one
			// to its public name, which a dpop binding's proof names too.
			pr.Out.Host = hostHeaderOf(info.target)
			if way == proxyrules.WayDPoP {
				// A minted capability's request goes on without any forwarding header the command
				// sent, so Dispatch reads the broker's address and never one the command wrote:
				// ReverseProxy has dropped Forwarded and X-Forwarded-*, which are not set back
				// here, and dpopDroppedHeaders are the two it leaves.
				for _, name := range dpopDroppedHeaders {
					pr.Out.Header.Del(name)
				}
				return
			}
			// ReverseProxy drops the command's own Forwarded and X-Forwarded-* headers before
			// Rewrite runs, for a proxy that writes its own; this one writes none and changes
			// no header but the ones the kind names and Cipher-Repository, which it removes, so
			// they go on as the command sent them, and as an AWS signature covered them - all but
			// one the command's Connection header names, which belongs to its connection to the
			// proxy as every header named there does, and which ReverseProxy dropped for that
			// reason.
			for _, name := range forwardedHeaders {
				values, sent := pr.In.Header[name]
				if sent && !httpguts.HeaderValuesContainsToken(r.Header["Connection"], name) {
					pr.Out.Header[name] = values
				}
			}
		},
		// Answers stream to the command. The GitHub transport alone retains a bounded
		// candidate while it streams, or replaces our 304 with the validated cached body.
		// These headers distinguish the service's answer from the proxy's own refusal, and a
		// service's own Cipher-Proxy-Values-Removed never reads as the proxy's removal.
		ModifyResponse: func(answer *http.Response) error {
			if ended := s.startCarriedAnswer(joined, toCommand); ended != nil {
				// The watcher ended the call between the service's answer and here, so
				// nothing of that answer has reached the command: it is refused as one the
				// service had not answered (ErrorHandler).
				return ended
			}
			answer.Header.Set(forwardedHeader, "true")
			answer.Header.Del(codeHeader)
			answer.Header.Del(valuesRemovedHeader)
			served.whole.Store(answer.ContentLength == 0)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, sent *http.Request, err error) {
			var why *cutCall
			if !errors.As(context.Cause(carried), &why) && !errors.As(err, &why) {
				moved, status, code, words := s.refusedSend(r.Context(), last)
				switch {
				case moved && original.Err() != nil:
					upstreamFailed(w, sent, err)
					return
				case moved:
					if _, arrived := last.Refusal(); arrived && rec != nil {
						tries.copied = &value
						rec.lost = func(w http.ResponseWriter) { upstreamFailed(w, sent, errAnswerLost) }
					}
					retryRequest = retry()
					answered = retryRequest == nil
					return
				case status != 0:
					answered = true
					s.refuse(w, r, info.callFor(chosen), status, code, words)
					return
				default:
					upstreamFailed(w, sent, err)
					return
				}
			}
			// The watcher ended this call before its service's answer reached the command, so
			// the answer is the refusal every call of this grant now gets, rather than a 502
			// that would read as a service out of reach. Its record is the call's one line, as
			// every refusal's is. The call may have reached the service before the cut - it can
			// hold a whole write and not have answered, or have answered on the way back - so the
			// answer says Cipher-Proxy-Forwarded: unknown once the transport held a connection for it
			// (beforeSend, ownAnswer).
			answered = true
			s.refuseCut(w, r, info, chosen, why)
		},
	}
	// The service's answer, which the proxy carries and does not write: counted served whatever
	// its status, unless the service could not be reached (badGateway) or the watcher ended the
	// call before it answered (refuse).
	answerOf(w).carry()
	// logCarried writes the call's one line once the service's answer has been carried. A copy of
	// that answer that fails part way - the command went away, the service broke off its answer,
	// or the watcher ended the call - makes ReverseProxy abort this handler with
	// http.ErrAbortHandler. The service has answered such a call, and a reader that counts the
	// calls a service answered (a GitHub GET it charged) reads this line, so the line is written
	// as the handler aborts, marked aborted, as the broker's edge request line marks a handler
	// that panicked.
	logCarried := func(aborted bool) {
		if streamed != nil {
			info.route = graphqlRoute(streamed.call())
		}
		fields := append(s.callFields(id, info.callFor(lined), r, served.status, ""), account.callFields()...)
		if result.upstreamStatus != 0 {
			fields = append(fields, "upstream_status", result.upstreamStatus)
		}
		if result.cache != "" {
			fields = append(fields, "cache", result.cache)
		}
		// A call that carries no placeholder of its grant: whether it carried an Authorization
		// value of the command's own, and the family of the client that sent it, which the grant
		// does not name: any process of the session reaches the host under a live grant that binds
		// it. The family is one of a fixed list (userAgentFamily), never the caller's own text. It
		// is a hint from a header the caller writes, and no decision reads it.
		if info.unswapped != "" {
			fields = append(fields, "credential", info.unswapped, "user_agent_family", userAgentFamily(r.UserAgent()))
		}
		// The slot's installation, from the value generation's Installations, else from the
		// GitHubScopes the account binding read (requests.AirlockSecret).
		if logged := cmp.Or(installation, account.Installation); logged != 0 {
			fields = append(fields, "installation", logged)
		}
		// A call to GitHub's API names the rate limit GitHub counted it under, beside the route
		// callFields names, so an hour of lines is counted by what each call asked and what it cost,
		// and the class of a rate-limit refusal, which neither a 403's status nor a 200's tells. A
		// 429 of git's own transport names a class of its own, since it names no budget of the API's.
		// Any other call to github.com names the rate headers its answer carried, and a class only
		// for a 403 whose answer names a rate limit (githubrate.ReadGitAnswer): none for one whose
		// body is a documented permission message.
		switch {
		case info.host == s.gitHubAPIHost:
			result.rate.class, result.rate.gap = result.refusal.Class()
			fields = append(fields, result.rate.fields()...)
		case info.host == gitHubGitHost && result.upstreamStatus == http.StatusTooManyRequests:
			fields = append(fields, "class", githubrate.GitTransportClass)
		case info.host == gitHubGitHost:
			result.rate.class, result.rate.gap = result.refusal.Class()
			fields = append(fields, result.rate.fields()...)
		}
		if aborted {
			fields = append(fields, "aborted", true)
		}
		// The whole list passes the cut (answer.ClipFields), the fields added after callFields'
		// among them: ratelimit_resource is the service's own header.
		s.log.Info(callMessage, answer.ClipFields(fields)...)
	}
	returned := false
	defer func() {
		if !returned {
			logCarried(true)
		}
	}()
	proxy.ServeHTTP(served, out)
	returned = true
	if answered || retryRequest != nil {
		return
	}
	logCarried(false)
	if result.upstreamStatus == http.StatusUnauthorized && holdsPlaceholder && policy.ServesGitHubTokens(secret.Type) && secret.GitHubValue == githubname.ValueToken {
		if refuser, ok := s.grants.(scopeTokenRefuser); ok {
			// In the background: the handler's return is what ends the answer's stream, and
			// the confirm, a call to GitHub, must not hold the command's 401 open.
			go s.scopeTokenRefused(context.WithoutCancel(r.Context()), refuser, value)
		}
	}
	return nil
}

// scopeTokenDroppedMessage is logged, at INFO, when GitHub refused a call that carried a scope's
// token, confirmed the token ended, and the broker dropped it (requests.Machine.ScopeTokenRefused),
// followed by names=, the names whose values this pod dropped with it.
const scopeTokenDroppedMessage = "airlock: GitHub ended a scope's token, which the broker dropped"

// scopeTokenRefuser is a GrantSource that serves each GitHub scope one token, and drops it once
// GitHub confirms it ended (requests.Machine).
type scopeTokenRefuser interface {
	ScopeTokenRefused(ctx context.Context, token string) []string
}

// scopeTokenCheckPanickedMessage is logged, at ERROR, when the broker's check of a scope's token
// GitHub refused panicked, followed by error= and stack=. Nothing was dropped, and the next
// refusal of the token checks it again.
const scopeTokenCheckPanickedMessage = "airlock: the check of a scope's token GitHub refused panicked"

// panicText is what a log line says of the panic p from the check of a scope's token, which holds
// the token: a runtime error's message, which names types and indexes and no data, or else the
// panic value's type alone (the rule of requests' panicText, which the give-back's recover uses).
func panicText(p any) string {
	if err, ok := p.(runtime.Error); ok {
		return err.Error()
	}
	return fmt.Sprintf("a panic of type %T", p)
}

// scopeTokenRefused reports GitHub's 401 to a call that carried token to the broker, under the
// bound of a grant's read (grantReads), and drops the values of every name the broker dropped the
// token of, so the next call of each grant of that scope reads its grant again and is served a
// token minted anew.
func (s *Server) scopeTokenRefused(ctx context.Context, refuser scopeTokenRefuser, token string) {
	// It runs on a goroutine of its own, where a panic would end the broker: net/http recovers
	// one only on a handler's own goroutine.
	defer func() {
		if p := recover(); p != nil {
			s.log.Error(scopeTokenCheckPanickedMessage, "error", panicText(p), "stack", string(debug.Stack()))
		}
	}()
	check, cancel := s.grantReads(ctx)
	defer cancel()
	names := refuser.ScopeTokenRefused(check, token)
	for _, name := range names {
		s.DropName(name)
	}
	if len(names) > 0 {
		s.log.Info(scopeTokenDroppedMessage, "names", names)
	}
}

// cutOf is why the watch ended the call that ctx is the context of, and nil while it has not.
func cutOf(ctx context.Context) *cutCall {
	var why *cutCall
	errors.As(context.Cause(ctx), &why)
	return why
}

// mayLeave is the last check of a call before its request leaves for its service: the last look at
// its grants (lastLook), and then what their newest answers say of the route, the slot and the
// Slack channel it leaves with (settleCarried). It answers false for a call that it has refused.
func (s *Server) mayLeave(w http.ResponseWriter, r *http.Request, carried *carriedCall, info connInfo, chosen pair, channel string) bool {
	if refused := s.lastLook(r.Context(), carried); refused != nil {
		if why := s.startCarriedAnswer(carried, nil); why != nil {
			s.refuseCut(w, r, info, chosen, why)
			return false
		}
		s.refuseCarried(w, r, info, chosen, refused)
		return false
	}
	if why := s.settleCarried(carried, info, chosen, channel); why != nil {
		s.refuseCut(w, r, info, chosen, why)
		return false
	}
	return true
}

// refuseCut answers a call that the watch ended before its service's answer reached the command.
func (s *Server) refuseCut(w http.ResponseWriter, r *http.Request, info connInfo, chosen pair, why *cutCall) {
	if r.ProtoMajor == 1 {
		// The cut set a read deadline in the past on this HTTP/1.1 connection
		// (commandSide.stop), which ends net/http's background read of it, and that end
		// cancels the context of every later request on the connection: the next request
		// the command sent on it would be answered 502 before it reached the service. So
		// the refusal closes the connection, and the command's next request opens one of
		// its own. An HTTP/2 stream's cut ends that stream alone, and its connection goes on.
		w.Header().Set("Connection", "close")
	}
	s.refuseCarried(w, r, info, chosen, &readRefusal{cut: *why})
}

// refuseCarried answers a call that had joined the watch as a new request of its server is answered
// for the same refusal: in the outer server's form for a tunnel and a plain forward (answerRead).
func (s *Server) refuseCarried(w http.ResponseWriter, r *http.Request, info connInfo, chosen pair, refused *readRefusal) {
	valuesRemoved(w, refused.removed)
	c := info.callFor(chosen)
	c.ended = endedOf(refused.err)
	if info.unbound {
		s.answerRead(w, r, c, refused.cut.status, refused.cut.code, refused.cut.why)
		return
	}
	s.refuse(w, r, c, refused.cut.status, refused.cut.code, refused.cut.why)
}

// commandSide is the command's side of one carried call, which the call's watch ends as well
// as the service's. Cancelling the call's context does not end it, for these reasons:
//
//   - The command's upload. The transport sends the reset that ends the call at the service only
//     once it has closed the request body it was copying from the command, and an HTTP/1.1
//     request body's Close reads on from the command, for up to 256 KiB, until the body ends:
//     an upload the command is still sending holds that Close, and so the service's read of it,
//     for as long as the command likes. So the watcher's end sets a read deadline in the past on
//     the command's side, whatever the call has reached: on HTTP/1.1 every read of the
//     command's connection fails at once, which lets the Close return and closes the connection
//     once the call has been answered; on an HTTP/2 stream net/http ends that stream's request
//     body alone. A read deadline stops no write, so the refusal the call gets before its
//     service has answered (ErrorHandler) still reaches the command.
//   - The service's answer. A write of it that is waiting for the command to read goes on
//     waiting: an HTTP/2 stream whose receive window the client keeps at zero holds the handler
//     in that write for as long as the client likes, and hands the client the answer's bytes when
//     it opens the window. So once the answer has begun reaching the command, the watcher's end
//     sets a write deadline in the past too: on an HTTP/2 stream net/http resets that stream at
//     once (RST_STREAM) and leaves the connection's other streams alone, and on an HTTP/1.1
//     connection, which carries this call alone, the write fails and the connection closes.
//     A write of an informational answer also needs that deadline while it is in progress.
//
// The watch runs on a goroutine of its own, so the steps are taken under one lock, and nothing
// is set once the call's handler has returned and the writer is net/http's again.
type commandSide struct {
	w                    http.ResponseWriter
	mu                   sync.Mutex
	started              bool     // the final answer has begun reaching the command (start)
	writingInformational bool     // an informational answer is being written
	ended                *cutCall // why the watcher has ended the call (stop), nil while it has not
	done                 bool     // the call's handler has returned (finish)
}

// pastDeadline is the deadline that ends a read or a write at once: any instant before now.
var pastDeadline = time.Unix(1, 0)

// start marks the call's answer as about to be written to the command. Where the watcher has
// already ended the call it answers why, and that answer must not be written.
func (c *commandSide) start() *cutCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended == nil {
		c.started = true
	}
	return c.ended
}

func (c *commandSide) startInformational() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended != nil {
		return false
	}
	c.writingInformational = true
	return true
}

func (c *commandSide) finishInformational() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writingInformational = false
}

// stop ends the command's side of the call for why: its upload, and the service's answer where that
// has begun reaching it.
func (c *commandSide) stop(why *cutCall) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ended = why
	if c.done {
		return
	}
	controller := http.NewResponseController(c.w)
	_ = controller.SetReadDeadline(pastDeadline)
	if c.started || c.writingInformational {
		_ = controller.SetWriteDeadline(pastDeadline)
	}
}

// finish marks the call's handler as returned, after which stop leaves the writer alone.
func (c *commandSide) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.done = true
}

// release leaves the writer to the next decision of an unsent request and returns any cut.
func (c *commandSide) release() *cutCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.done = c.ended == nil
	return c.ended
}

// forwardedHeaders are the forwarding headers httputil.ReverseProxy drops from a request before
// Rewrite runs, which serveBound sets back as the command sent them, each that the command's
// Connection header does not name.
var forwardedHeaders = []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"}

// dpopDroppedHeaders are the forwarding headers ReverseProxy leaves on a request, which a request
// to a host a dpop binding binds loses in Rewrite: with the four ReverseProxy drops and
// serveBound does not set back for that kind, they are the six that Dispatch reads a caller's
// address from (internal/dispatch/routes's forwardingHeaders), so a minted capability's request
// reaches Dispatch with the broker's address and none the command wrote.
var dpopDroppedHeaders = []string{"X-Real-IP", "Via"}

// upgrading reports whether a request asks to leave HTTP behind: a Connection header naming the
// Upgrade token and an Upgrade header naming a protocol, which is how net/http and
// httputil.ReverseProxy themselves read one.
func upgrading(r *http.Request) bool {
	return httpguts.HeaderValuesContainsToken(r.Header["Connection"], "Upgrade") && r.Header.Get("Upgrade") != ""
}

// valuesAfterBody reads the values of the grant a request is handled for again once the proxy has
// read the request's body and before anything of the request leaves, and refuses the request when
// the grant's own end has passed, when that read refuses, or when it no longer releases its name's
// slot, in the answers a new request of the grant gets. Each path that reads a body before it sends
// reads it for as long as the command holds it open - the AWS sign path, for a call that carries no
// payload-hash header, a Limited post, a call of the Legion Slack bot token, a GitHub GraphQL call,
// the create of an event subscription, a call an operation row checks and a token request's form -
// and the last look before the request leaves (lastLook) reads no values: so the grant can have
// ended, and the values the request started with can have passed their hold (storedRecheck,
// mintAgainBefore), by then, and a grant the release checks refused since the watch last read its
// values would otherwise send an action the command chose after the refusal. The end is the
// connection's Expires, read off the clock as carryRefusal reads it, since values held within their
// hold read nothing that would see it. A read whose values are still held reads nothing. A GitHub
// App's call whose body names its account has no slot until the binding names it, so a chosen.slot
// of "" leaves the slot to the caller, as carryRefusal leaves it. It answers the name's values as
// this read holds them, which is all the request may send, and whether the request may go on.
func (s *Server) valuesAfterBody(r *http.Request, info connInfo, chosen pair, refuse func(int, string, string)) (requests.AirlockSecret, bool) {
	if expires := info.grant.Expires; expires != nil && !s.clock.Now().Before(*expires) {
		refuse(http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error())
		return requests.AirlockSecret{}, false
	}
	reads, endReads := s.grantReads(r.Context())
	defer endReads()
	values, err := s.valuesFor(reads, info.grant)
	if err != nil {
		status, code, why := s.grantRefusal(reads, "values", err)
		refuse(status, code, why)
		return requests.AirlockSecret{}, false
	}
	secret, ok := values[chosen.name]
	if !ok {
		refuse(http.StatusForbidden, codeNoValue, "the broker released no value for "+chosen.name)
		return requests.AirlockSecret{}, false
	}
	if chosen.slot != "" && !slotReleased(secret, chosen.slot) {
		refuse(http.StatusForbidden, codeNoValue, noSlotValue(chosen))
		return requests.AirlockSecret{}, false
	}
	return secret, true
}

// sameShape reports whether after, a read of a name's values after a request's body, is of the
// shape of before, the read the request was decided on: the same policy type and GitHub value, and
// not the Legion Slack bot token's channels-only rule where before did not hold it. What the proxy
// decided before it read the body - the way a name may take, the App's JSON Web Token's routes, the
// revoke path - reads the type and the GitHub value, and a request was read by the channels-only
// check only where before holds that rule, so a request whose values changed one of those is not
// sent on the decisions made for the other. A rule that before held and after does not is no change
// of shape: a grant made more permissive while the body was held lets the request go, as it lets a
// new one. Each slot's value is read again where the request is sent (serveBound), and a private
// project's limit, which comes with the connection read, as it leaves (carryRefusal).
func sameShape(before, after requests.AirlockSecret) bool {
	return before.Type == after.Type &&
		before.GitHubValue == after.GitHubValue &&
		(before.ChannelsOnly || !after.ChannelsOnly)
}

// credentialChanged is the words a request is refused with, 503 GRANT_UNREADABLE, when the values
// read after its body are not the ones it was decided on (serveBound's refuseChanged), or its name
// has been given a limit that it was not read by (carryRefusal). Both come before it leaves.
const credentialChanged = "the credential changed while the proxy prepared the request. Try the request again"

// limitGained is the words a call is ended with, 403 CHANNEL_NOT_ALLOWED, when its name is given a
// limit after the call may have left for its service. They say nothing of sending it again: a
// message that had arrived would then be posted twice.
const limitGained = "this secret now posts only to the channels of a private project, so the broker ended the call, which was not read for them"

// joinMessage is the message of the line the close of a joined connection logs. The call itself
// logs its own line when the join ends (callMessage), so this one is no second call line: it
// says why the join ended rather than how the call did.
const joinMessage = "airlock proxy: a joined connection its grant no longer carries"

// cutMessage is the message of the line the end of any other carried call its grant stopped
// carrying logs: a streamed answer, a long poll, a gRPC call whose answers stream. It says why the
// call was ended, as joinMessage does for a joined connection. A call cut before its service
// answered is refused after it (serveBound's refuseCut), and its refusal record is its call's
// one line; one cut while its answer streams logs this line beside its call line, which serveBound
// writes marked aborted as ReverseProxy aborts the handler that was copying it, so this one is no
// second call line either.
const cutMessage = "airlock proxy: a carried call its grant no longer carries"

// cutCall is why the grant behind a carried call stopped carrying it: the status, the code and
// the words every later call of that grant is refused with. The watch cancels the call's context
// with it, which is how serveBound tells a call the watch ended from one that it refuses itself
// (cutOf) and from a service that could not be reached (ErrorHandler).
type cutCall struct {
	status int
	code   string
	why    string
}

func (c *cutCall) Error() string { return c.why }

// cutJoined stops the bytes of a joined connection and then closes it. The stop comes first
// because the connection is a *tls.Conn, and tls.Conn.Close writes close_notify, which the
// command reads as the end of the stream, and closes the socket under it only after that
// write, which crypto/tls gives five seconds of its own: in that window the copy from the
// command is still running on an open socket, so a command that answers the end of the stream
// with one more frame would have that frame carried to the service after the airlock decided
// the grant no longer carries this connection.
//
// What shuts that window is the connection under the TLS, which carries no byte it reads once
// the cut is decided (cutConn, where why a read deadline does not decide it is written out).
// The flag goes first because it is the decision; the deadline follows, since it is what wakes
// a read parked in the poller; and the close follows that, still writing close_notify, so the
// command reads a clean end of stream, a read deadline bounding no write.
func cutJoined(cut *cutConn, c net.Conn) {
	cut.stopped.Store(true)
	_ = c.SetReadDeadline(time.Now())
	_ = c.Close()
}

// endsCalls is whether the answer that one failed read of a grant gives a request ends the calls
// that depend on the grant too: a refusal of the grant does, in the status, code and words every
// other call of it is refused with, and anything else does not - a read that did not happen, which
// grantRefusal has logged, or a Google account whose token is live or being minted, which it
// answers 409. The broker ends the grant for a live one, and the next connection read finds that.
//
// The answer tells the two apart and not the error, because the two do not always agree: a mint
// whose upstream could not be asked is an ErrMintFailed, which is a refusal of the requests package,
// and grantRefusal answers it 503 all the same, since nothing of it says the grant has ended. Reading
// the error would end a WebSocket or a stream that a github-app, google-login or azure-login name
// still carries every time its upstream has a bad minute.
func (c cutCall) endsCalls() bool {
	return c.status == http.StatusProxyAuthRequired || c.status == http.StatusForbidden
}

// carryRefusal is why the grant that call is handled for no longer carries it, and nil while it
// does, read in memory from the newest answers of the watch that began after the call joined
// (connectionFor, valuesFor). A part with no such answer leaves its checks undone: the call's own
// request made them. The caller holds carriedCalls.mu. In order:
//
//   - the grant's own expiry at now, which needs no read, and which is all there is to check of a
//     tunnel and a plain forward (connInfo.unbound): they go to no name of the grant;
//   - the name the call was decided for is no longer a name of the grant, which is how a name that
//     an operator withholds reaches a call that reads no request again;
//   - for a call that carries a value (connInfo.takesValue), a name that has been given a limit
//     since the call was read (requests.AirlockGrantName.Limited), which the call was not held to,
//     and a limited post whose channel the grant no longer allows;
//   - and the value: its name or its slot is released no more (slotReleased), the rule a new call of
//     that slot is refused by - a github-app installation gone since the release.
//
// A refusal of a whole grant is no part of this: it ends the calls as it is read (refuseCalls).
func carryRefusal(now time.Time, call *carriedCall) *cutCall {
	info, chosen := call.info, call.chosen
	if expires := info.grant.Expires; expires != nil && !now.Before(*expires) {
		return &cutCall{http.StatusProxyAuthRequired, codeGrantNotLive, "this grant expired while the proxy carried this call"}
	}
	connection, values := call.handled.connectionFor(call), call.handled.valuesFor(call)
	if info.unbound {
		return nil
	}
	if connection != nil && (call.policy == nil || policyKeyOf(connection.grant.Policy) == call.policy.key) {
		name, held := connection.grant.Names[chosen.name]
		if why := carriedNameRefusal(call, name, held, connection.began > call.joined); why != nil {
			return why
		}
	}
	if values == nil || !info.takesValue() {
		return nil
	}
	secret, carried := values.secrets[chosen.name]
	if !carried {
		return &cutCall{http.StatusForbidden, codeNoValue, chosen.name + " is no longer a name of this grant"}
	}
	if chosen.slot != "" && !slotReleased(secret, chosen.slot) {
		return &cutCall{http.StatusForbidden, codeNoValue, noSlotValue(chosen)}
	}
	return nil
}

func carriedNameRefusal(call *carriedCall, name requests.AirlockGrantName, held, checkChannel bool) *cutCall {
	info, chosen := call.info, call.chosen
	switch {
	case !held:
		return &cutCall{http.StatusForbidden, codeNoBoundName, chosen.name + " is no longer a name of this grant"}
	case !checkChannel || !info.takesValue() || !name.Limited:
	case !info.grant.Names[chosen.name].Limited && call.leaving:
		return &cutCall{http.StatusForbidden, codeChannelNotAllowed, limitGained}
	case !info.grant.Names[chosen.name].Limited:
		return &cutCall{http.StatusServiceUnavailable, codeGrantUnreadable, credentialChanged}
	case call.channel != "":
		if why := slackChannelRefused(name.Channels, call.channel); why != "" {
			return &cutCall{http.StatusForbidden, codeChannelNotAllowed, channelNotAllowed + ": " + why}
		}
	}
	return nil
}

// decision is what one request on a bound host was decided by: the policy, which the last check
// before each send of it asks the head about, and what the rules read of the request, by which a
// carried call is decided again under each policy its grant is read under (carryRefusal). grant,
// and operation are set once the decision has admitted the request.
type decision struct {
	policy  requests.AirlockPolicy
	request *proxyrules.Request
	grant   proxyrules.Grant
	// operation is why the request's body, as far as the proxy read it, is not one that rows of
	// operation alone admit (proxyrules.Operation), and "" where it is.
	operation func(operation string) string
}

// refusedUnder is why rules refuse the request, and nil where they admit it: every rule of the
// decision that reads no value, and the check of the body an operation row asks for. What the
// request was already sent with is not decided again.
func (d *decision) refusedUnder(rules proxyrules.Rules) *cutCall {
	if _, why := proxyrules.Admit(rules, d.grant, d.request); why != "" {
		return &cutCall{http.StatusForbidden, codeNotAllowed, why}
	}
	if operation := proxyrules.Operation(rules, d.grant, d.request); operation != "" {
		if why := d.operation(operation); why != "" {
			return &cutCall{http.StatusForbidden, codeNotAllowed, "not allowed by rule: its allow admits it by rows of the operation " + operation + " alone, and " + why}
		}
	}
	return nil
}

// carryHold reports whether the hold admits the call and whether the call must end. An unreadable
// hold leaves the ordinary watch to its other checks but cannot admit a call to a new policy.
// A held answer that could not be kept still proves a hold. An expired not-held answer also ends
// the call, since that deadline bounds how long the broker serves the person.
func (s *Server) carryHold(ctx context.Context, operator string) (served bool, cut *cutCall) {
	if operator == "" {
		return true, nil
	}
	switch v := s.hold.Decide(ctx, operator); v.Kind {
	case hold.Served:
		return true, nil
	case hold.Held, hold.HeldUnkept:
		return false, &cutCall{http.StatusForbidden, hold.CodeHeld, v.HeldWords()}
	case hold.DeadlinePassed:
		s.logHoldUnread(ctx, operator, v.Err)
		status, code, words := v.Refusal()
		return false, &cutCall{status, code, words}
	default:
		// Every other check that decides nothing — Dispatch refusing the broker's own account
		// (hold.BrokerRefused), an answer the broker can neither ask for nor read (hold.Uncheckable)
		// — leaves the calls to the checks after it, logged as a read that failed is.
		s.logHoldUnread(ctx, operator, v.Err)
	}
	return false, nil
}

// slotReleased is whether the broker's read of a name still fills the slot a call is handled
// for, the one rule serveBound refuses a new call by and carryRefusal ends a carried one by: a
// slot it holds a value for, or an azure access slot, whose token no broker read holds and the
// proxy holds or exchanges for itself (azureAccess).
func slotReleased(secret requests.AirlockSecret, slot string) bool {
	_, held := secret.Slots[slot]
	return held || isAzureAccessSlot(slot)
}

// noSlotValue is the words a call is refused or ended with when the broker no longer releases the
// slot it is handled for.
func noSlotValue(chosen pair) string {
	return "the broker released no " + chosen.slot + " value for " + chosen.name
}

// callMessage is the message of the one line a call to a bound host logs that the airlock carried
// or failed, a call whose answer's copy was cut part way among them (marked aborted). A call it
// refused logs the refusal's line in its place (refuse), so every such call still logs exactly
// one.
const callMessage = "airlock proxy: a call to a bound host"

// call is what is known of a call when the proxy answers it, for the answer's line: the grant
// the proxy password proved (zero until one has), the host the call was for, and the (name,
// slot) pair it was handled for (zero until one was chosen). A refusal of the outer server knows
// the first two at most, and the password's hash where no grant was read for it (presented); a
// request on a decrypted connection knows its connection's (connInfo.callFor).
type call struct {
	grant  requests.AirlockConnection
	host   string
	chosen pair
	// placeholderGrant is the grant a placeholder the request still carried after the swap was
	// minted for (Server.placeholderGrant), which the refusal of such a request names, and "" for
	// every other call and where the broker holds no such grant.
	placeholderGrant string
	// presented is the start of the SHA-256 of the proxy password a request presented when no
	// grant could be read for it (presentedPlaceholder), which the refusal of that read names,
	// and "" for every other call and for a password that is no placeholder.
	presented string
	// ended is what the broker's row says of the grant a refused read found not live
	// (requests.EndedGrant, endedOf), which the refusal of that read names, and nil for every
	// other call and for a password no row holds.
	ended *requests.EndedGrant
	// caller is the caller the connection's proxy credential named (proxyCaller): the session, the
	// machine and the invocation each line of the call names where it names one.
	caller proxyCaller
	// route is the route of a call to the GitHub API host (githubRoute), "" for any other host.
	route string
	// unbound is whether no grant binds the host (connInfo.unbound), so that the call's line names
	// no path.
	unbound bool
}

// callFor is what a request on this connection knows of its call, once chosen is.
func (info connInfo) callFor(chosen pair) call {
	return call{grant: info.grant, host: info.host, chosen: chosen, caller: info.caller, route: info.route, unbound: info.unbound}
}

// refuse answers a call the airlock will not carry, and it is the one writer of this port's
// refusals, refuseCredential's 407 among them. The answer is written here, on the connection the
// proxy opened, and nothing more of the request reaches the service: every caller but one refuses
// before it hands the request to a transport, and the one that refuses after, serveBound's
// ErrorHandler for a call its grant watcher cut, answers with Cipher-Proxy-Forwarded: unknown when the
// request may already have reached the service (ownAnswer). c is what is known of the call, code
// names the refusal, and reason is the broker's own words for it.
//
// A refusal (answer.Refused: a status from 400 to 499 but a 429) is one line under
// answer.RefusalMessage at WARN (refusalFields), and then the answer, whose text body ends with
// its answer id, which its X-Broker-Answer-Id header carries too. That line is a refused call's
// one line, written in place of callMessage's. Any other status is one its callers pass here as
// well - an exchange the token endpoint could not make, a grant read that did not happen, an
// endpoint's own status that is no refusal, a 429 among them - which keeps callMessage's line at
// INFO and writes no refusal line, as the API port writes none for a 429.
//
// A request whose first copy may have reached its service is not refused: it is answered as that copy
// failed (answerLost).
func (s *Server) refuse(w http.ResponseWriter, r *http.Request, c call, status int, code, reason string) {
	if s.answerLost(w, r, c) {
		return
	}
	rec := answerOf(w)
	rec.note(code)
	ownAnswer(w, code)
	if !answer.Refused(status, code) {
		s.log.Info(callMessage, s.callFields(rec.ID(), c, r, status, reason)...)
		http.Error(w, "airlock: "+reason, status)
		return
	}
	s.log.Warn(answer.RefusalMessage, s.refusalFields(rec.ID(), c, r, status, code, reason)...)
	http.Error(w, "airlock: "+reason+" (answer "+rec.ID()+")", status)
}

// refusalFields is what one refusal of this port logs: the fields of the API port's refusal line
// (answer.RefusalLine), read for this port - no route, since it has no mux; caller class airlock,
// and the grant and its enrollment as the caller once the proxy password has proved them; the
// name the call was handled for as its secrets, once one was chosen, listed and counted by the API
// port's rule (answer.SecretNames) - and beside them the host, the reason, the path and the
// client's address before the caller's correlation id, and after it the issue the grant was given
// for, the session its enrollment names or, where the proxy user names one, that user's session,
// that user's machine and invocation, the runtime the enrollment names, the slot, and, for a
// refusal before any grant, the start of the hash of the password presented
// (presentedPlaceholder). Never the value
// and never the placeholder: no field is read from a header the swap puts one in, nor from the
// body, and the password is written as a hash alone. The method, the host, the path and the
// correlation id (X-Correlation-Id) are the caller's own text, and a reason may quote the host
// (serveConnect's target that is no host and port, and checkedAddresses' name that does not
// resolve): RefusalLine.Fields cuts each of them, as it cuts every text field of the line
// (answer.ClipFields), and the broker writes the line through its placeholder mask
// (logmask.Writer), which writes each placeholder such text holds as logmask.Mark, since a cut is
// no redaction.
//
// The client's address is the connection's own (r.RemoteAddr, as net/http read it from the
// socket), never a header, so a refusal names who sent it even where it comes before the proxy
// password proved a grant, as PROXY_CREDENTIAL_INVALID and GRANT_NOT_LIVE do: the address of the
// command, or of whatever between it and the broker rewrote the connection's source.
//
// A refusal of a grant that is not live, where the broker still holds the row of the password's
// placeholder (c.ended), names what that row says: the grant as placeholder_grant and its
// session and runtime where no grant was proved, the caller naming them where one was, and in
// both cases why the grant is not live (not_live), when that end came (ended_at) and who revoked
// the grant (revoked_by), where someone did. The command that keeps sending a placeholder of an
// ended grant often reaches the broker through a front door, whose address is then the client's,
// so the grant's session is what names that command. placeholder_grant, runtime, not_live,
// ended_at and revoked_by are the broker's own record of the grant; session, machine and
// invocation are the caller's claim where its proxy user names them (proxyCaller), and the
// grant's session otherwise.
func (s *Server) refusalFields(id string, c call, r *http.Request, status int, code, reason string) []any {
	line := answer.RefusalLine{ID: id, Status: status, Code: code, Method: r.Method,
		CallerClass: answer.CallerAirlock, Caller: callerOf(c.grant), Correlation: answer.CorrelationID(r)}
	if c.chosen.name != "" {
		line.Secrets.Note(c.chosen.name)
	}
	trailing := make([]any, 0, 20)
	// The session and the runtime the grant's enrollment names (a pod's uid for a pod's
	// enrollment), as the tunnel's line names them (dialFields), each where the grant names one:
	// a minted capability's grant belongs to no enrollment, and names no runtime.
	session, runtime, placeholderGrant := c.grant.SessionID, c.grant.RuntimeID, c.placeholderGrant
	if c.grant.GrantID != "" {
		trailing = append(trailing, "issue", c.grant.Issue)
		if c.grant.CheckRunID != "" {
			trailing = append(trailing, "ci_check_run_id", c.grant.CheckRunID)
		}
	} else if c.ended != nil {
		session, runtime, placeholderGrant = c.ended.SessionID, c.ended.RuntimeID, c.ended.GrantID
	}
	// A session the caller's proxy user names is the session the call was made for, which the
	// grant's own cannot say: every session of a box spends its enrollment's grant. Where the user
	// names none, the line names the grant's.
	caller := c.caller
	if caller.session == "" {
		caller.session = session
	}
	trailing = append(trailing, caller.fields()...)
	if runtime != "" {
		trailing = append(trailing, "runtime", runtime)
	}
	if slot := c.chosen.namedSlot(); slot != "" {
		trailing = append(trailing, "slot", slot)
	}
	if placeholderGrant != "" {
		trailing = append(trailing, "placeholder_grant", placeholderGrant)
	}
	if c.presented != "" {
		trailing = append(trailing, "placeholder_sha256_prefix", c.presented)
	}
	if c.ended != nil {
		trailing = append(trailing, "not_live", c.ended.Why, "ended_at", c.ended.At)
		if c.ended.RevokedBy != "" {
			trailing = append(trailing, "revoked_by", c.ended.RevokedBy)
		}
	}
	return line.Fields([]any{
		"host", c.host,
		"reason", reason,
		// The path alone, as callFields: a query can carry anything a command put in it.
		"path", r.URL.Path,
		"client_address", r.RemoteAddr,
	}, trailing...)
}

// callFields is what one call to a bound host logs when it was carried or failed, and what the
// end of a carried call its grant stopped carrying logs (cutLocked): its answer id, who made
// it, which secret it was handled for, where it went, and how it ended. Never the placeholder and
// never the value - the airlock exists so that neither is ever written down, and a log line is
// the first place one would leak. The reason is there for a call that was not carried alone, so
// a line reads as allowed, or as not and why. Every text field is cut by answer.ClipFields, as
// the refusal line's are, so whatever method and path the caller sent, the line stays one Cloud
// Logging entry.
func (s *Server) callFields(id string, c call, r *http.Request, status int, reason string) []any {
	fields := []any{
		"answer_id", id,
		"enrollment", c.grant.EnrollmentID,
		"grant", c.grant.GrantID,
		"secret", c.chosen.name,
		"issue", c.grant.Issue,
		"host", c.host,
		"method", r.Method,
	}
	// What a command asks of a host no grant binds is its own affair, and such a path can hold a
	// secret that the broker knows nothing of.
	if !c.unbound {
		// The path alone: a query can carry anything a command put in it.
		fields = append(fields, "path", r.URL.Path)
	}
	fields = append(fields, "status", status, "allowed", reason == "")
	if c.grant.CheckRunID != "" {
		// A CI run's result grant: the check run of the job whose write this is, which ties
		// the line to the run Dispatch stores the result for.
		fields = append(fields, "ci_check_run_id", c.grant.CheckRunID)
	}
	if slot := c.chosen.namedSlot(); slot != "" {
		fields = append(fields, "slot", slot)
	}
	// The way the name's credential went in, or would have: swap, mint, sign, exchange or dpop.
	// A line of no name (a refusal before one was chosen) names none.
	if c.chosen.way != "" {
		fields = append(fields, "way", c.chosen.way)
	}
	if reason != "" {
		fields = append(fields, "reason", reason)
	}
	// Who the call was made for, where its proxy user names it: the session, the machine and the
	// one gh invocation (proxyCaller). The grant's enrollment names none of the three.
	fields = append(fields, c.caller.fields()...)
	// The route of a call to GitHub's API: the path with each part that names one object a
	// placeholder, or a GraphQL call's operation and field (githubRoute). It keeps each segment no
	// rule makes a placeholder as the caller wrote it, so it is cut as every caller's text is.
	if c.route != "" {
		fields = append(fields, "route", c.route)
	}
	return answer.ClipFields(fields)
}

// ownerLookupFields records the caller, installation, route and rate data of an actual
// repository ID lookup under the bound App.
func (s *Server) ownerLookupFields(id string, c call, asked ownerAsk) []any {
	lookup := &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/repositories/" + strconv.FormatInt(asked.repositoryID, 10)}}
	c.route = restRoute(lookup.URL.Path)
	fields := append(s.callFields(id, c, lookup, asked.status, asked.reason), "owner_lookup", true)
	if asked.status != 0 {
		fields = append(fields, "upstream_status", asked.status)
	}
	if asked.account != "" {
		fields = append(fields, "account", asked.account)
	}
	if asked.installation != 0 {
		fields = append(fields, "installation", asked.installation)
	}
	return answer.ClipFields(append(fields, asked.rate.fields()...))
}

// kindBinds is whether a kind binds host on port: port 443, a kind that exists and whose hosts
// hold host. It is the one predicate candidates and boundEntries both call, so a change to what
// is bound is made in one place.
func kindBinds(kind *proxyrules.Kind, host string, port uint16) bool {
	return port == 443 && kind != nil && proxyrules.HostBound(kind.Hosts, host)
}

// pair is one (name, slot) of a grant: which secret a request may be handled for, and which of
// that secret's values. A github-app name has one slot per installation and no value slot, so
// the pair rather than the name is what says which token a request's placeholder stands for.
// way is the binding's own way, read when the pair was made, so that the request this pair is
// chosen for needs no second Lookup of the name.
type pair struct{ name, slot, way string }

// namedSlot is the slot a line names: which of the name's values the call used, where the name
// has more than one. A github-app secret holds one token per installation, and an operator
// reading the line has to know which account's token went to the service, not only which secret
// it came from. A name whose value is the one "value" slot says nothing by naming it, so that
// slot, and none, is "".
func (p pair) namedSlot() string {
	if p.slot == requests.SlotValue {
		return ""
	}
	return p.slot
}

// candidates is every (name, slot) pair of the grant whose name's kind binds the CONNECT host on
// the port the CONNECT named, sorted by name and then by slot. Sorted because the choice below
// takes the first of them, and a map's order would make which value a request is handled for
// depend on the run.
//
// It is a pure function of the rules, the grant, the host and the port, and it runs once per
// request on a bound connection, over the grant that request read for itself and the rules the
// live policy held then: the grant and a secret's proxy tag are what change between two requests
// of one connection - a name withheld, a name ended, a kind retagged - and a list built once at
// the CONNECT would answer for them as they were then.
func candidates(rules proxyrules.Rules, grant requests.AirlockConnection, host string, port uint16) []pair {
	var pairs []pair
	for name, held := range grant.Names {
		binding := rules.Lookup(name)
		if !kindBinds(rules.KindOf(binding), host, port) {
			continue
		}
		for slot := range held.Slots {
			pairs = append(pairs, pair{name: name, slot: slot, way: binding.Way})
		}
	}
	slices.SortFunc(pairs, func(a, b pair) int {
		return cmp.Or(strings.Compare(a.name, b.name), strings.Compare(a.slot, b.slot))
	})
	return pairs
}

// choosePair is the one (name, slot) pair a request is handled for: the first candidate a header
// of the request already carries the placeholder of, and otherwise the first candidate.
// holdsPlaceholder is whether the request carries the placeholder of the pair answered, so the
// caller tells the request that asks for that pair's value from the one that only fell to it.
//
// Why one pair at all. The decision and the swap are over one grant and one secret
// (proxyrules.Grant), and the model that is proved is over that pair, so a request is decided for
// one secret or it is decided by something other than the model. Two secrets of one grant can
// be bound to one host - two GitHub tokens of different reach both bind api.github.com - and so
// can two slots of one secret, since a github-app name holds one token per installation, so
// which one a request is for cannot come from the host. What the request itself says is which
// placeholder it put in a header, and that is what is read here (proxyrules.Carries, the same
// function the model calls carries).
//
// A request that carries no placeholder of any candidate is still decided, for the first
// candidate: its kind's hosts, method and path rules and its profile's apply to it, and it is
// forwarded with nothing swapped. That is what makes an allow list a bound on the whole connection
// rather than on the requests that happen to ask for a swap.
func choosePair(candidates []pair, grant requests.AirlockConnection, request *proxyrules.Request) (chosen pair, holdsPlaceholder bool) {
	for _, candidate := range candidates {
		placeholder := grant.Names[candidate.name].Slots[candidate.slot]
		if placeholder == "" {
			continue
		}
		for _, header := range request.Headers {
			if proxyrules.Carries(placeholder, header[1]) {
				return candidate, true
			}
		}
	}
	return candidates[0], false
}

// What the line of a call to a GitHub host that carries no placeholder of its grant says of the
// Authorization header the proxy saw (credential): none, no value in it at all; or command, a
// value of the command's own, which the swap leaves as the command wrote it. none says only that
// the proxy saw no Authorization value. It is no proof that GitHub read the call as one with no
// credential.
const (
	credentialNone    = "none"
	credentialCommand = "command"
)

// unswappedCredential is what a call's line says of its Authorization header when nothing of its
// grant goes out with it: a call to a GitHub host that carries no placeholder of the pair it fell
// to, of a way that puts the value into a header (swap or mint). The proxy reads none of the grant's
// values for such a call (connInfo.unswapped). Every value of a repeated header counts: one that is
// not blank is the command's own. It is "" for every other call: one that carries its placeholder,
// one to another host, and one of a way that signs or exchanges, whose credential does not come from
// a placeholder.
func unswappedCredential(holdsPlaceholder bool, way string, github bool, header http.Header) string {
	if holdsPlaceholder || !github || (way != proxyrules.WaySwap && way != proxyrules.WayMint) {
		return ""
	}
	for _, value := range header.Values("Authorization") {
		if strings.TrimSpace(value) != "" {
			return credentialCommand
		}
	}
	return credentialNone
}

// userAgentFamilies maps the name of a User-Agent product, lowercased, to the family a call
// line names (user_agent_family). The names and the forms below are what each client sends:
// measured for curl (curl/8.14.1), git (git/2.47.3), Python's urllib (Python-urllib/3.13), Go's
// net/http (Go-http-client/1.1), mise (mise/2026.8.12 linux-x64 (2026-08-24) bash), Node's fetch
// (node), Bun's fetch (Bun/1.4.4) and gh (GitHub CLI 2.98.0 Agent/claude-code, ghCLIPrefix); and
// from each library's default for requests (python-requests/<version>), aiohttp
// (Python/<version> aiohttp/<version>), node-fetch (node-fetch/1.0 (+https://github.com/bitinn/node-fetch)),
// undici (undici), axios (axios/<version>), Octokit (octokit-core.js/<version>, octokit.js,
// octokit-rest.js) and the GitHub Actions toolkit (actions/<package>, as in
// actions/github-script). omp is the reader of oh-my-pi, whose GitHub API requests send omp or
// omp/<version> (crates/web/src/reader.rs, api_user_agent).
var userAgentFamilies = map[string]string{
	"curl":            "curl",
	"git":             "git",
	"python-urllib":   "python-urllib",
	"python-requests": "python-requests",
	"aiohttp":         "aiohttp",
	"go-http-client":  "go-http-client",
	"mise":            "mise",
	"node":            "node",
	"node-fetch":      "node-fetch",
	"undici":          "undici",
	"axios":           "axios",
	"bun":             "bun",
	"octokit.js":      "octokit",
	"octokit-core.js": "octokit",
	"octokit-rest.js": "octokit",
	"actions":         "github-actions-toolkit",
	"omp":             "omp",
}

// ghCLIPrefix begins every User-Agent gh sends (GitHub CLI <version>), whose first word is no
// product name of its own.
const ghCLIPrefix = "GitHub CLI "

// userAgentFamily is the family of the client that sent a User-Agent: gh for gh's, else the
// family of its first product whose name userAgentFamilies holds, a comment in parentheses
// skipped, else unknown. It returns only a value of that fixed list, never the caller's own text,
// which can hold anything, a credential included. The answer is a hint, never an identity: the
// caller writes the header and can send any client's, gh's included, and a ')' escaped inside a
// comment can make the parenthesis count misread it. No decision reads it; only the call line does.
func userAgentFamily(userAgent string) string {
	if strings.HasPrefix(userAgent, ghCLIPrefix) {
		return "gh"
	}
	depth := 0
	for _, word := range strings.Fields(userAgent) {
		if depth > 0 || strings.HasPrefix(word, "(") {
			depth += strings.Count(word, "(") - strings.Count(word, ")")
			continue
		}
		name, _, _ := strings.Cut(word, "/")
		if family, ok := userAgentFamilies[strings.ToLower(name)]; ok {
			return family
		}
	}
	return "unknown"
}

// sniOf is the name the command asked for in its TLS handshake, "" for a client that sent none.
// net/http fills r.TLS for a connection it reads as a *tls.Conn, which is every connection the
// inner server serves.
func sniOf(r *http.Request) string {
	if r.TLS == nil {
		return ""
	}
	return r.TLS.ServerName
}

// headersOf is the request's headers as the decision reads them: every header, every value, in
// one stable order - by name, and within a name in the order they arrived. Stable because the
// swap answers the same list and the headers that go upstream are rebuilt from it, and because
// two runs of one request must be decided alike.
func headersOf(h http.Header) [][2]string {
	names := slices.Sorted(maps.Keys(h))
	headers := make([][2]string, 0, len(h))
	for _, name := range names {
		for _, value := range h[name] {
			headers = append(headers, [2]string{name, value})
		}
	}
	return headers
}

// headerOf turns the swap's answer back into headers for the request upstream. Rewrite changes
// no name and no order, so this is headersOf read backwards; the names are net/http's own
// canonical form, since that is what they came out of the request as.
func headerOf(headers [][2]string) http.Header {
	h := make(http.Header, len(headers))
	for _, header := range headers {
		h[header[0]] = append(h[header[0]], header[1])
	}
	return h
}

// statusWriter records the status the service answered, which the call's log line names. It
// unwraps, so every http.ResponseController call but a flush reaches the real writer, and the
// flush that streams each write (FlushInterval -1) reaches it through FlushError.
//
// An informational answer (1xx, but 101, which ends the exchange) is not the status the call
// ended with, and goes to the command without the headers that say whose answer it is and what
// the proxy's own answer reports (ownAnswer, valuesRemoved): ReverseProxy copies a 1xx answer's
// headers to the command as the service sent them, and ModifyResponse, which sets
// Cipher-Proxy-Forwarded and removes the service's Cipher-Proxy-Code and
// Cipher-Proxy-Values-Removed, sees only the final answer, so a service could otherwise pass for
// the proxy in a 1xx.
type statusWriter struct {
	http.ResponseWriter
	hints  informationalWrite
	status int
	// whole is whether the service's answer has no body (ModifyResponse). It is read by the
	// flush ReverseProxy's own timer runs, on a goroutine of its own.
	whole atomic.Bool
}

// FlushError flushes what has been written, except for an answer with no body, which net/http
// writes whole once the call returns. ReverseProxy flushes the header of every answer it
// streams on a timer of its own, which races the end of an answer with no body: when the timer
// wins, the header goes out alone and the end of the stream after it. A gRPC service answers a
// call that failed with such an answer ("Trailers-Only"), the status in that one header, and a
// gRPC client reads a status that arrives in a header the stream does not end with as no status
// at all: the call fails with "server closed the stream without sending trailers" and not with
// the service's own status.
func (w *statusWriter) FlushError() error {
	if w.whole.Load() {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *statusWriter) WriteHeader(status int) {
	if informational(status) {
		if !w.hints.start() {
			return
		}
		defer w.hints.finish()
		w.Header().Del(forwardedHeader)
		w.Header().Del(codeHeader)
		w.Header().Del(valuesRemovedHeader)
	} else if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// informational reports whether status is an informational answer, which another answer follows:
// a 1xx, but 101, which ends the exchange.
func informational(status int) bool {
	return status >= 100 && status < 200 && status != http.StatusSwitchingProtocols
}
