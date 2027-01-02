// packages/envoy/internal/cipher/proxy/plain.go
// The forward of a plain HTTP request, which carries no value of a grant: its host is one that no
// name of the grant binds.
package proxy

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"

	"github.com/cybermonklabs/legion/internal/fold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/netaddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
)

// servePlain answers an absolute-URL proxy request, which is plain HTTP: a command that asked
// for http:// rather than https://, or that sent an https URL to the proxy as it is rather than
// as a CONNECT. reads is the context of the request's grant reads (grantReads), which its
// enrollment read runs under; the forward keeps the request's own. user is the caller the
// request's proxy credential named, which each refusal of it names. placeholder is the password it
// proved grant with and admitted when it did: the watch holds the forward to that grant until its
// service has answered whole, as it holds a call to a bound host, for an answer can stream and an
// upgrade joins the two connections.
func (s *Server) servePlain(reads context.Context, w http.ResponseWriter, r *http.Request, placeholder string, user proxyCaller, grant requests.AirlockConnection, admitted admission) {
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
	bound, err := s.sessionBinds(reads, s.grants.AirlockRules(), grant, host, 443)
	if err != nil {
		s.refuseRead(reads, w, r, call{grant: grant, host: host, caller: user}, "enrollment", err)
		return
	}
	if bound {
		s.refuse(w, r, call{grant: grant, host: host, caller: user}, http.StatusForbidden, codePlainHTTP, "refusing plain http to "+host+", a host behind the airlock: a secret of this grant may reach it only inside TLS, so ask for it over https")
		return
	}
	if _, err := s.checkedAddresses(r.Context(), host, port); err != nil {
		s.refuse(w, r, call{grant: grant, host: host, caller: user}, http.StatusForbidden, codeAddressRefused, err.Error())
		return
	}
	info := connInfo{host: host, password: placeholder, caller: user, grant: grant, unbound: true}
	carried, cut := context.WithCancelCause(r.Context())
	defer cut(nil)
	r = r.WithContext(carried)
	toCommand := &commandSide{w: w}
	defer toCommand.finish()
	joined := s.watchCarried(grant, admitted, info, r, pair{}, answerOf(w).ID(), plainCutMessage,
		func(why *cutCall) { cut(why); toCommand.stop(why) })
	defer s.leaveCarried(joined)
	if !s.mayLeave(w, r, joined, info, pair{}, "") {
		return
	}
	failed := s.badGateway(host, r.URL.Path)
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
			if why := cutOf(sent.Context()); why != nil {
				s.refuseCut(w, r, info, pair{}, why)
				return
			}
			failed(w, sent, err)
		},
		ModifyResponse: func(answer *http.Response) error {
			if why := toCommand.start(); why != nil {
				return why
			}
			answer.Header.Del(valuesRemovedHeader)
			return nil
		},
	}
	answerOf(w).carry()
	proxy.ServeHTTP(plainWriter{w}, leaving(w, r))
}

// plainCutMessage is the message of the line the end of a plain forward whose grant stopped carrying
// it logs, as cutMessage is for a call to a bound host.
const plainCutMessage = "airlock proxy: a plain forward its grant no longer carries"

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
