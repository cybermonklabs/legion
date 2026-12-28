package proxy

import (
	"bufio"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The codes the proxy port's own answers name: the refusal line and the count read them, one for
// each place the proxy refuses a call or fails it for a cause of its own. A grant read's answers
// name grantRefusal's codes. Each is a word answer.Count accepts as a code.
const (
	// serveProxy: a request that is neither CONNECT nor an absolute-URL proxy request.
	codeNotAProxyRequest = "NOT_A_PROXY_REQUEST"
	// refuseCredential: no Proxy-Authorization, or one that is not Basic or not base64.
	codeProxyCredential = "PROXY_CREDENTIAL_INVALID"
	// serveConnect: a CONNECT authority that is no host and port, or whose port names no number
	// from 1 to 65535 (portNumber).
	codeConnectTarget = "CONNECT_TARGET_INVALID"
	// servePlain: an absolute URL whose port names no number from 1 to 65535 (portNumber).
	codeProxyTarget = "PROXY_TARGET_INVALID"
	// serveConnect and servePlain: a host that resolves nowhere, or somewhere this proxy never
	// dials (checkedAddresses).
	codeAddressRefused = "ADDRESS_REFUSED"
	// serveConnect and servePlain: a minted capability's grant asked for a tunnel or a plain
	// forward to anything but the one host and port its grant binds (mintedHostOnly).
	codeMintedHostOnly = "MINTED_GRANT_HOST_ONLY"
	// servePlain: plain HTTP to a host a name of the password's grant, or of another live grant
	// of its enrollment, is bound to (sessionBinds).
	codePlainHTTP = "PLAIN_HTTP_TO_BOUND_HOST"
	// serveConnect and servePlain on a port ServeBoundOnly serves: a tunnel to a host no grant
	// of the enrollment binds, or any plain forward. A minted capability's request to any host
	// and port but its grant's is refused before this, as codeMintedHostOnly.
	codeHostNotBound = "HOST_NOT_BOUND"
	// serveConnect's 500: a connection the outer server cannot hand over.
	codeNotHijackable = "CONNECTION_NOT_HIJACKABLE"
	// connectTunnel's and badGateway's 502: a service the proxy could not reach.
	codeUpstream = "UPSTREAM_UNREACHABLE"
	// serveBound's 500: a decrypted connection whose CONNECT target was lost.
	codeTargetLost = "CONNECT_TARGET_LOST"
	// serveBound: a bound connection on which no name of any live grant of its enrollment binds
	// the host any more.
	codeNoBoundName = "NO_NAME_BOUND"
	// serveBound: a CONNECT, or an upgrade to h2c, on a connection the proxy decrypted - a request
	// for a protocol whose bytes after the answer are no request the proxy reads.
	codeProtocolSwitch = "PROTOCOL_SWITCH_REFUSED"
	// serveBound: a name or slot the broker released no value for.
	codeNoValue = "NO_VALUE_RELEASED"
	// serveBound: an azure access slot whose token this pod neither holds nor could exchange for
	// (azureAccess).
	codeAccessToken = "ACCESS_TOKEN_UNAVAILABLE"
	// serveBound: a request that still carries a whole placeholder after the swap - one no live
	// grant of the session swaps here, or one outside the headers its kind names
	// (leftoverPlaceholder). It scans the default prefix and every kind's placeholder_prefix.
	codePlaceholderLeft = "PLACEHOLDER_NOT_SWAPPED"
	// serveBound: a request proxyrules.Decide refuses, in its own words.
	codeNotAllowed = "REQUEST_NOT_ALLOWED"
	// serveBound: a request to a host a dpop block binds that does not carry the grant's
	// placeholder as its one Authorization header, DPoP <placeholder>.
	codeNoPlaceholder = "NO_PLACEHOLDER"
	// serveBound: an AWS call the airlock will not sign again (signAWS).
	codeAWSSignature = "AWS_SIGNATURE_REFUSED"
	// serveBound: a request the swap refused although the decision allowed it.
	codeSwapRefused = "SWAP_REFUSED"
	// serveBound: a request that is no token request and carries an azure name's federated
	// token's placeholder, which the header swap would hand the host the request goes to.
	codeFederatedSwap = "FEDERATED_TOKEN_SWAP_REFUSED"
	// exchangeToken: a token request whose form cannot be read.
	codeTokenRequest = "TOKEN_REQUEST_INVALID"
	// exchangeToken: a token request whose client_assertion is not this grant's placeholder.
	codeTokenAssertion = "TOKEN_ASSERTION_REFUSED"
	// exchangeToken: a token request to a host that is not the token authority's, or made as
	// another application or in another tenant than the name's own document names (azureBound).
	codeTokenApplication = "TOKEN_APPLICATION_REFUSED"
	// exchangeToken: an exchange the token endpoint did not answer, or answered with nothing the
	// proxy can hand on.
	codeExchangeFailed = "TOKEN_EXCHANGE_FAILED"
	// exchangeToken: an exchange the token endpoint answered with a status other than 200, which
	// the proxy answers with.
	codeExchangeRefused = "TOKEN_EXCHANGE_REFUSED"
	// serveBound: a request a Limited name may not carry, a private project's grant of a
	// project-channels secret spent other than on a post to a channel its owner named
	// (slackPostAllowed).
	codeChannelNotAllowed = "CHANNEL_NOT_ALLOWED"
	// serveBound: a request carrying an App token's placeholder outside its GitHub API routes.
	codeAppTokenRefused = "APP_TOKEN_REFUSED"
	// serveBound: a request to /installation/token, GitHub's revoke of the installation token a
	// placeholder stands for, which other grants may spend too.
	codeTokenRevokeRefused = "TOKEN_REVOKE_REFUSED"
	// connectTunnel: a tunnel open to a host that a policy activated since binds, which the line of
	// its end names (endUnread).
	codeHostNowBound = "HOST_NOW_BOUND"
	// serveBound: a GitHub request Cedar refused on the profile its grant names, which ends no
	// grant. The refusal writes its own JSON body (refuse).
	codeGitHubRequestNotAllowed = "GITHUB_REQUEST_NOT_ALLOWED"
)

// requestDecision is what the lines of one GitHub request name of its decision, and the refusal
// its answer carries. It is made only where a revision was read: a name Cedar does not decide is
// allowed at revision 0, which no committed revision has, and its lines name no decision.
type requestDecision struct {
	revision int64
	reason   string
	policies []string
	refusal  *ghrequest.Refusal
	err      error
	made     bool
}

// decisionOf is outcome as its lines name it.
func decisionOf(outcome ghrequest.Outcome) requestDecision {
	decision := requestDecision{revision: outcome.Revision, policies: outcome.Policies, refusal: outcome.Refusal, err: outcome.Err, made: outcome.Revision != 0}
	if outcome.Refusal != nil {
		decision.reason, decision.policies = outcome.Refusal.Reason, outcome.Refusal.Policies
	}
	return decision
}

// fields are the three a decided request's lines carry, with decision_error beside them where Cedar
// could not be asked, and none for an undecided request. The line is the only place that says why:
// the caller's body holds the refusal alone.
func (d requestDecision) fields() []any {
	if !d.made {
		return nil
	}
	fields := []any{"decision_reason", d.reason, "decision_policies", d.policies, "decision_revision", d.revision}
	if d.err != nil {
		fields = append(fields, "decision_error", d.err.Error())
	}
	return fields
}

// answerWriter is one answer of the proxy port as it is written: its id, which it sets in the
// answer's header as the status goes, the status, the code the proxy's own writer named, and
// whether the answer is one the proxy carried rather than wrote. It wraps the server's writer
// and carries through what a handler takes it for: Hijacker for a CONNECT and for an upgrade
// httputil.ReverseProxy joins, and Unwrap for http.ResponseController, which ReverseProxy's
// flush reaches the server's writer through.
type answerWriter struct {
	http.ResponseWriter
	id string
	// hijacked is the status of an answer whose connection a handler takes over: the 200 the
	// outer server's CONNECT answers on the connection itself (established), and the 101 an
	// upgrade the inner server joins to its service answers.
	hijacked int
	status   int
	// code is the code the proxy's own writer named (refuse, fail), which the count reads.
	code string
	// carried is whether the answer is a service's that the proxy forwarded (carry), which is
	// counted served whatever its status (answer.CountCarried): the service chose it, and the
	// broker refused nothing.
	carried bool
	// left is whether the command's request may have left the proxy for its service: set once the
	// last check lets it go on a connection to the service (beforeSend), from the transport's own
	// goroutine, and read by ownAnswer.
	left atomic.Bool
	// lost answers the request as its first copy failed: set where that copy may have reached the
	// service, and nil again once another copy may (Server.answerLost). The handler's goroutine alone
	// uses it.
	lost func(http.ResponseWriter)
	// taken is whether a handler took the connection over (Hijack), after which net/http neither
	// tracks it nor waits for its handler.
	taken bool
	// policy is the answer's completion line (answer.PolicyAnswer), nil until the handler reads the
	// grant behind the request's password (readsGrant): an answer written before that read rests on
	// no grant and no policy, and writes none.
	policy *answer.PolicyAnswer
	// cut is the code of the refusal that ended the call after the answer had begun (endedBy), nil for
	// one that nothing ended. The watch sets it beside the handler.
	cut atomic.Pointer[string]
}

// record serves next as the answers of one of the port's two servers: each request's answer is
// given an id, carries it in its header, and is counted once next returns. A next that panics -
// httputil.ReverseProxy aborts a streamed answer whose copy failed that way - is counted all the
// same, as the status it had written, or as the 500 it would have been. An answer whose handler read
// a grant writes its completion line then too (logPolicy). The drain waits for all of it
// (Server.answering), since net/http's own does not wait for a connection a handler took over.
func (s *Server) record(hijacked int, next func(http.ResponseWriter, *http.Request)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.answering.begin()
		defer s.answering.end()
		rec := &answerWriter{ResponseWriter: w, id: answer.NewID(), hijacked: hijacked}
		defer rec.count(r.Context(), s.answers)
		defer rec.logPolicy(s.log)
		// The connection of an upgrade, which its handler has closed by the time it returns.
		defer func() {
			if joined, ok := r.Context().Value(decryptedKey{}).(net.Conn); ok && rec.taken {
				s.forget(joined)
			}
		}()
		if s.mayServe != nil {
			s.mayServe()
		}
		next(rec, r)
		if rec.status == 0 {
			rec.WriteHeader(http.StatusOK)
		}
	})
}

// count counts the answer on answers, under caller class airlock. ctx is the context of the
// request the answer is for, read once the handler has returned and before net/http ends it. An
// answer of 500 and above the proxy wrote itself, rather than carried, to a request whose context
// ended with context.Canceled reached nobody: its command closed its connection or ended its
// request first, as GRANT_UNREADABLE's 503 to a command that left while its grant was read is. It
// is counted cancelled under its code (answer.CountCallerEnded), as the API port counts an answer
// whose caller had gone. Every other answer is counted by its status and its code, a 503 that a
// read's bound ended among them, which is the broker's own failure.
func (w *answerWriter) count(ctx context.Context, answers *metrics.Counter) {
	status := w.status
	if status == 0 {
		status = http.StatusInternalServerError
	}
	switch {
	case w.carried:
		answer.CountCarried(answers, status, answer.CallerAirlock)
	case w.status >= http.StatusInternalServerError && errors.Is(ctx.Err(), context.Canceled):
		answer.CountCallerEnded(answers, status, w.code, answer.CallerAirlock)
	default:
		answer.Count(answers, status, w.code, answer.CallerAirlock)
	}
}

// The routes the completion line names the proxy port's answers by. A command's call to a bound host
// is two answers, its CONNECT's and its request's, so each has a name of its own.
const (
	// serveProxy's CONNECT: a bound host's connection, or a tunnel.
	routeConnect = "airlock/connect"
	// serveProxy's absolute-URL request: a plain-HTTP forward.
	routeForward = "airlock/forward"
	// serveBound's request on a decrypted connection, the one a released value goes into.
	routeCall = "airlock/call"
)

// readsGrant starts the completion line of an answer whose handler is about to read the grant
// behind the request's password: from that read on, a grant's end, a release and the policy each
// change the answer.
func (w *answerWriter) readsGrant(completions answer.PolicyCompletions, route string) {
	if w == nil {
		return
	}
	w.policy = completions.Answer(route)
	w.policy.Deciding()
}

// decidesAgain takes back what the answer noted of a decision the policy moved past: the next decision is
// the one its completion line names. A copy that may have reached the service stays noted.
func (w *answerWriter) decidesAgain() {
	if w == nil {
		return
	}
	w.carried = false
	w.left.Store(w.lost != nil)
	w.cut.Store(nil)
	w.policy.Deciding()
}

// ofRequest names the secret request whose grant the answer rests on; a minted capability's grant
// names none.
func (w *answerWriter) ofRequest(id string) {
	if w == nil {
		return
	}
	w.policy.NoteRequest(id)
}

// endedBy notes that the call the answer carries is about to be ended with the refusal code names. The
// answer's completion line then names it, since its outcome is of the answer the call had begun with.
func (w *answerWriter) endedBy(code string) {
	if w != nil {
		w.cut.Store(&code)
	}
}

// logPolicy writes the answer's completion line, for an answer that has one. An answer the proxy
// carried is the service's, whatever its status, and refuses nothing. An answer the proxy named a
// code for is a refusal whatever its status, since a refused token exchange answers the endpoint's
// own.
func (w *answerWriter) logPolicy(log *slog.Logger) {
	status := w.status
	if status == 0 {
		status = http.StatusInternalServerError
	}
	if cut := w.cut.Load(); cut != nil {
		w.policy.NoteCut(*cut)
	}
	if w.carried || w.code == "" && status < http.StatusBadRequest {
		w.policy.LogAnswered(log)
		return
	}
	w.policy.LogRefused(log, status, w.code)
}

// answerOf is the answerWriter w is or wraps, through Unwrap as http.ResponseController reaches
// a writer (serveBound's statusWriter wraps one), and nil for a writer record did not make.
// Every method below takes a nil one.
func answerOf(w http.ResponseWriter) *answerWriter {
	for {
		switch writer := w.(type) {
		case *answerWriter:
			return writer
		case interface{ Unwrap() http.ResponseWriter }:
			w = writer.Unwrap()
		default:
			return nil
		}
	}
}

// ID is the answer's id; empty on a nil answerWriter.
func (w *answerWriter) ID() string {
	if w == nil {
		return ""
	}
	return w.id
}

// note names the code of the answer the proxy is about to write itself, which is no longer one
// it carries. Its completion line reads the policy's revision again, since the watch that cuts a
// carried call decides after the call's own reads.
func (w *answerWriter) note(code string) {
	if w == nil {
		return
	}
	w.code, w.carried = code, false
	w.policy.Decided()
}

// carry marks the answer as the service's, which the proxy forwards as it came. Its completion line
// reads the policy's revision here, before the call: a stream can outlast many revisions, and what
// was decided about it was decided by now.
func (w *answerWriter) carry() {
	if w == nil {
		return
	}
	w.carried = true
	w.policy.Decided()
}

// settle reads the policy's revision for the completion line of an answer the proxy neither carries
// nor names a code for, as its status goes: a CONNECT it takes over, or a token exchange it answers.
func (w *answerWriter) settle() {
	if !w.carried && w.code == "" {
		w.policy.Decided()
	}
}

// leaves marks the command's request as one that may reach its service from here on: a transport
// holds a connection for it, and the last check has let it go (beforeSend). So an answer the proxy
// writes itself after it - a transport error, the grant watcher's cut - says so (ownAnswer). Before
// it, a refused or failed dial, a refused address, a TLS handshake that failed, a refusal of the
// transport's own (mintedTransport) and a refusal of the last check sent nothing of the request.
func (w *answerWriter) leaves() {
	if w != nil {
		w.lost = nil
		w.left.Store(true)
	}
}

// mayHaveLeft is whether the command's request may have reached its service (leaves); false on
// a nil answerWriter.
func (w *answerWriter) mayHaveLeft() bool {
	return w != nil && w.left.Load()
}

// WriteHeader records the answer's status and sets its id header. A 1xx informational answer
// goes on as it is, and the final status still follows it.
func (w *answerWriter) WriteHeader(status int) {
	if w.status == 0 && (status < 100 || status > 199 || status == http.StatusSwitchingProtocols) {
		w.status = status
		w.Header().Set(answer.Header, w.id)
		w.settle()
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *answerWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

// Hijack hands the handler the connection. The answer is the status a handler that takes one
// writes on it (hijacked), and its id is set in the header first, which is the header
// httputil.ReverseProxy writes an upgrade's 101 from.
func (w *answerWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	if w.status == 0 {
		w.status = w.hijacked
		w.Header().Set(answer.Header, w.id)
		w.settle()
	}
	conn, buffered, err := hijacker.Hijack()
	w.taken = err == nil
	return conn, buffered, err
}

// Unwrap gives http.ResponseController the server's own writer.
func (w *answerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// established is the answer to a CONNECT the proxy takes over, written on the connection itself:
// 200 Connection established, with the answer's id.
func established(w http.ResponseWriter) []byte {
	return []byte("HTTP/1.1 200 Connection established\r\n" + answer.Header + ": " + answerOf(w).ID() + "\r\n\r\n")
}

// fail answers a call the proxy could not carry for a cause of its own rather than a refusal of
// the caller: status is a 5xx, counted failed under code, and the answer writes no refusal line,
// since the writer that knows the cause logs it where it is wanted. A transport error after the
// request may have reached its service (badGateway) says so in Cipher-Proxy-Forwarded (ownAnswer).
func fail(w http.ResponseWriter, status int, code, message string) {
	answerOf(w).note(code)
	ownAnswer(w, code)
	http.Error(w, "airlock: "+message, status)
}

// The two headers that tell the command whether an answer is the proxy's own or a service's, and
// what its own answer says of the request. The proxy's own answer (fail, refuse) names its code
// in Cipher-Proxy-Code and says Cipher-Proxy-Forwarded: false when it was written before any byte of the
// request left the proxy, so the request reached no service, and Cipher-Proxy-Forwarded: unknown when
// the request may have reached its service first (leaves): a connection that broke after the
// write was sent, a grant that ended while the service held the call, a service's answer cut on
// its way to the command. A service's answer the proxy carried says Cipher-Proxy-Forwarded: true and
// carries no Cipher-Proxy-Code, whatever the service sent, so a service cannot pass for the proxy
// (serveBound's ModifyResponse), and an informational (1xx) answer it carried carries neither
// header (statusWriter). dispatch's client reads them to tell a write the airlock
// refused, which stored nothing, from one that may have been stored, which it asks again under
// its key, and from one Dispatch answered.
const (
	forwardedHeader = "Cipher-Proxy-Forwarded"
	codeHeader      = "Cipher-Proxy-Code"
)

// valuesRemovedHeader is the count a request's 407 carries when the read that refused it found
// its grant ended and took the grant's entry out of this pod's value cache (valuesRemoved): the
// entries taken out, in broker_airlock_value_entries' own units, set once that removal has
// finished and before the 407 is written. An answer that took nothing out carries none, nor does
// a refusal of a placeholder no row holds, which names no grant. A service's answer the proxy
// carried never carries one, to a bound host (serveBound's ModifyResponse, statusWriter) or in the
// clear to an unbound one (servePlain's ModifyResponse, plainWriter); a tunnel's bytes the proxy
// never reads. So the header reads as the proxy's own only on an answer that says
// Cipher-Proxy-Forwarded: false.
const valuesRemovedHeader = "Cipher-Proxy-Values-Removed"

// ownAnswer marks an answer the proxy writes itself, before its status is written.
func ownAnswer(w http.ResponseWriter, code string) {
	forwarded := "false"
	if answerOf(w).mayHaveLeft() {
		forwarded = "unknown"
	}
	w.Header().Set(forwardedHeader, forwarded)
	w.Header().Set(codeHeader, code)
}

// callerOf is the caller a refusal's line names: the grant the proxy password proved and the
// enrollment it belongs to, as <grant>@<enrollment>, and empty before a grant is proved. A minted
// capability's grant belongs to no enrollment, and is named by the grant alone.
func callerOf(grant requests.AirlockConnection) string {
	if grant.GrantID == "" {
		return ""
	}
	if grant.EnrollmentID == "" {
		return grant.GrantID
	}
	return grant.GrantID + "@" + grant.EnrollmentID
}
