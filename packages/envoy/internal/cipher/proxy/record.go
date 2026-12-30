package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/cipher/answer"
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
	// serveBound: a request spending the Legion Slack bot token that is none of the calls it may
	// make (slackChannelsOnly), or a post whose channel Slack's conversations.info does not call a
	// channel (slackChannelLookup).
	codeChannelsOnly = "DIRECT_MESSAGE_REFUSED"
	// serveBound: a request carrying an App token's placeholder outside its GitHub API routes.
	codeAppTokenRefused = "APP_TOKEN_REFUSED"
	// serveBound: a request to /installation/token, GitHub's revoke of the installation token a
	// placeholder stands for, which other grants may spend too.
	codeTokenRevokeRefused = "TOKEN_REVOKE_REFUSED"
)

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
	// transport that carries it holds a connection to the service (leaving), from the transport's
	// own goroutine, and read by ownAnswer.
	left atomic.Bool
}

// record serves next as the answers of one of the port's two servers: each request's answer is
// given an id, carries it in its header, and is counted once next returns. A next that panics -
// httputil.ReverseProxy aborts a streamed answer whose copy failed that way - is counted all the
// same, as the status it had written, or as the 500 it would have been.
func (s *Server) record(hijacked int, next func(http.ResponseWriter, *http.Request)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &answerWriter{ResponseWriter: w, id: answer.NewID(), hijacked: hijacked}
		defer rec.count(r.Context(), s.answers)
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
// it carries.
func (w *answerWriter) note(code string) {
	if w == nil {
		return
	}
	w.code, w.carried = code, false
}

// carry marks the answer as the service's, which the proxy forwards as it came.
func (w *answerWriter) carry() {
	if w == nil {
		return
	}
	w.carried = true
}

// leaving is the request the proxy hands a transport to carry to its service, with a trace that
// marks this answer the moment that transport holds a connection for it (httptrace's GotConn):
// from there on bytes of the request may have reached the service, so an answer the proxy writes
// itself after it - a transport error, the grant watcher's cut - says so (ownAnswer). Before it,
// a refused or failed dial, a refused address, a TLS handshake that failed and a refusal of the
// transport's own (mintedTransport) sent nothing of the request.
func leaving(w http.ResponseWriter, r *http.Request) *http.Request {
	rec := answerOf(w)
	if rec == nil {
		return r
	}
	return r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { rec.left.Store(true) },
	}))
}

// recheckedOnConnection is ctx with a trace that calls verify once the transport holds a
// connection for a request made under ctx (httptrace's GotConn): after the dial and the TLS
// handshake, and before the transport writes any byte of the request on that connection, so a
// recipient whose authority ended while the connection was set up is refused there. The
// handoff's verify is its fence (handoff), which waits there for the writers of the request's
// grants. A refusal ends the context with verify's error, which stops an HTTP/2 stream before
// its headers are written, and closes a connection that carries the request alone, which an
// HTTP/1.1 request is written on, so nothing of the request reaches the service.
//
// One window stays open: on a shared HTTP/2 connection the request can wait for the connection's
// header lock (cc.reqHeaderMu, and the stream slot taken under it) after this check, while other
// streams on that connection write and flush their headers, and authority that ends during that
// wait is not seen. The proxy sets no write deadline on its upstream transports, so no write
// deadline bounds that wait. Separately, the watch of carried calls reads the grant again every
// watchInterval (13 seconds by default, proxy.go:57-71) and ends a carried call whose recipient
// is gone.
func recheckedOnConnection(ctx context.Context, verify func() error) context.Context {
	ctx, refuse := context.WithCancelCause(ctx)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if err := verify(); err != nil {
				refuse(err)
				if !multiplexed(info.Conn) {
					_ = info.Conn.Close()
				}
			}
		},
	})
}

// multiplexed is whether conn is one other requests share: a connection that negotiated HTTP/2
// in its TLS handshake.
func multiplexed(conn net.Conn) bool {
	state, ok := conn.(interface{ ConnectionState() tls.ConnectionState })
	return ok && state.ConnectionState().NegotiatedProtocol == "h2"
}

// mayHaveLeft is whether the command's request may have reached its service (leaving); false on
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
	}
	return hijacker.Hijack()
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
// the request may have reached its service first (leaving): a connection that broke after the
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
