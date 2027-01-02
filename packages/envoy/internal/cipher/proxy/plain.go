// packages/envoy/internal/cipher/proxy/plain.go
// The forward of a plain HTTP request, which carries no value of a grant: its host is one that no
// name of the grant binds.
package proxy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"

	"github.com/sjawhar/envoy/internal/cipher/netaddr"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/fold"
)

// servePlain answers an absolute-URL proxy request, which is plain HTTP: a command that asked
// for http:// rather than https://, or that sent an https URL to the proxy as it is rather than
// as a CONNECT. reads is the context of the request's grant reads (grantReads), which its
// enrollment read runs under; the forward keeps the request's own. user is the caller the
// request's proxy credential named, which each refusal of it names. placeholder is the password it
// proved grant with and admitted when it did: the watch holds the forward to that grant until its
// service has answered whole, as it holds a call to a bound host, for an answer can stream and an
// upgrade joins the two connections.
func (s *Server) servePlain(reads context.Context, w http.ResponseWriter, r *http.Request, placeholder string, user proxyCaller, grant requests.AirlockConnection, admitted admission) (again bool) {
	host := netaddr.Host(fold.ASCII(r.URL.Hostname()))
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
	if s.mintedHostOnly(w, r, user, grant, host, number) {
		return
	}
	if onBoundOnlyPort(r.Context()) {
		s.refuse(w, r, call{grant: grant, host: host, caller: user}, http.StatusForbidden, codeHostNotBound,
			"this airlock port carries only TLS to hosts a grant binds: refusing plain http to "+host)
		return
	}
	forwarded := *r.URL
	forwarded.Host = net.JoinHostPort(host, port)
	r.URL = &forwarded
	bound, err := s.sessionBinds(reads, grant.Policy.Rules, grant, host, 443)
	if err != nil {
		s.refuseRead(reads, w, r, call{grant: grant, host: host, caller: user}, "enrollment", err)
		return
	}
	if bound {
		s.refuse(w, r, call{grant: grant, host: host, caller: user}, http.StatusForbidden, codePlainHTTP, plainHTTPRefused(host))
		return
	}
	if _, err := s.checkedAddresses(r.Context(), host, port); err != nil {
		s.refuse(w, r, call{grant: grant, host: host, caller: user}, http.StatusForbidden, codeAddressRefused, err.Error())
		return
	}
	info := connInfo{host: host, password: placeholder, caller: user, grant: grant, unbound: true, answer: answerOf(w)}
	carried, cut := context.WithCancelCause(r.Context())
	defer cut(nil)
	r = r.WithContext(carried)
	toCommand := &commandSide{w: w}
	defer toCommand.finish()
	end := func(why *cutCall) { cut(why); toCommand.stop(why) }
	joined := s.watchCarried(grant, admitted, info, r, pair{}, answerOf(w).ID(), plainCutMessage, end)
	defer s.leaveCarried(joined)
	if !s.mayLeave(w, r, joined, info, pair{}, "") {
		return
	}
	leave := s.watchUnread(s.clock.Now(), joined, &unreadCall{
		grant: grant, placeholder: placeholder, rec: answerOf(w), host: host, port: 443,
		bound: &cutCall{http.StatusForbidden, codePlainHTTP, plainHTTPRefused(host)}, end: end,
	})
	defer leave()
	s.track(toCommand, func() {
		end(&cutCall{http.StatusServiceUnavailable, codeUpstream, "the broker is shutting down"})
	})
	defer s.forget(toCommand)
	out, check := s.beforeSend(w, r, grant.Policy)
	proxy := &httputil.ReverseProxy{
		Transport:     s.forward,
		FlushInterval: -1,
		ErrorLog:      s.errorLog,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = r.URL
			for _, name := range proxyOnlyHeaders {
				pr.Out.Header.Del(name)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, sent *http.Request, err error) {
			why := cutOf(sent.Context())
			if why == nil && !errors.As(err, &why) {
				moved, status, code, words := s.refusedSend(r.Context(), check)
				switch {
				case moved:
					why = s.releaseCarried(joined, toCommand)
					if why == nil {
						cause := context.Cause(r.Context())
						if cause == nil {
							again = true
							return
						}
						if !errors.As(cause, &why) {
							s.badGateway(host, r.URL.Path)(w, sent, err)
							return
						}
					}
				case status != 0:
					fail(w, http.StatusServiceUnavailable, code, words)
					return
				default:
					s.badGateway(host, r.URL.Path)(w, sent, err)
					return
				}
			}
			s.refuseCut(w, r, info, pair{}, why)
		},
		ModifyResponse: func(answer *http.Response) error {
			if ended := s.startCarriedAnswer(joined, toCommand); ended != nil {
				return ended
			}
			answer.Header.Del(valuesRemovedHeader)
			return nil
		},
	}
	answerOf(w).carry()
	proxy.ServeHTTP(plainWriter{
		ResponseWriter: w,
		hints:          informationalWrite{ctx: carried, server: s, call: joined, command: toCommand},
	}, out)
	return again
}

func plainHTTPRefused(host string) string {
	return "refusing plain http to " + host + ", a host behind the airlock: a secret of this grant may reach it only inside TLS, so ask for it over https"
}

// plainCutMessage is the message of the line the end of a plain forward whose grant stopped carrying
// it logs, as cutMessage is for a call to a bound host.
const plainCutMessage = "airlock proxy: a plain forward its grant no longer carries"

// plainWriter is the writer a plain request's answer is carried through: an informational
// answer (1xx, but 101, which ends the exchange) goes on without Cipher-Proxy-Values-Removed.
// ReverseProxy copies a 1xx answer's headers to the command as the service sent them, and
// ModifyResponse sees only the final answer. It unwraps, so record's answerWriter and every
// http.ResponseController call reach the writer under it.
type plainWriter struct {
	http.ResponseWriter
	hints informationalWrite
}

func (w plainWriter) WriteHeader(status int) {
	if informational(status) {
		if !w.hints.start() {
			return
		}
		defer w.hints.finish()
		w.Header().Del(valuesRemovedHeader)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w plainWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type informationalWrite struct {
	ctx     context.Context
	server  *Server
	call    *carriedCall
	command *commandSide
}

func (w informationalWrite) start() bool {
	w.server.carried.mu.Lock()
	defer w.server.carried.mu.Unlock()
	return w.ctx.Err() == nil && w.call.cutReason() == nil && w.command.startInformational()
}

func (w informationalWrite) finish() {
	w.command.finishInformational()
}
