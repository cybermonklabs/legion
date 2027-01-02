// packages/envoy/internal/cipher/proxy/connect.go
// The CONNECT ingress: what the proxy does with one CONNECT once its grant is read. The target is
// read once (portNumber), a minted capability's grant is held to its one bound host (mintedHostOnly),
// and the connection is then either opened and read by the proxy itself (connectBound), for a host
// a name of the grant, or of another live grant of its enrollment, binds (sessionBinds), or carried
// as bytes it never reads (connectTunnel). serveProxy decides that a request is a CONNECT; what a
// decrypted request may carry is bound.go's.
package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"

	"github.com/sjawhar/envoy/internal/cipher/netaddr"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/tunnelconn"
	"github.com/sjawhar/envoy/internal/fold"
)

// serveConnect answers one CONNECT: a host a name of the grant, or of another live grant of its
// enrollment, is bound to is decrypted and read, any other host is a tunnel. Both are refused
// before any dial when the host resolves somewhere this proxy never goes; the private
// destination's bound host, when it is bound for the session, is refused when the destination
// resolves anywhere but where upstreamAddresses allows. reads is the context of the CONNECT's
// grant reads (grantReads), which its enrollment read runs under; the lookup, the dial and the
// tunnel keep the request's own, since a tunnel runs for as long as its service answers. user is
// the caller the CONNECT's proxy credential named, which each refusal of the CONNECT names, and
// which the decrypted connection carries for its calls' lines. admitted is when the reads that
// proved the grant began, which a tunnel joins the watch with.
func (s *Server) serveConnect(reads context.Context, w http.ResponseWriter, r *http.Request, placeholder string, user proxyCaller, grant requests.AirlockConnection, admitted admission) (again bool) {
	target := r.Host
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "443")
	}
	// The authority, with its host ASCII lower-cased: it is the URL and the Host header of
	// every request this connection carries, and the one string a kind's hosts and the
	// request's own Host header are compared against. The reason quotes it lowercased too, as
	// every line names a host the command wrote: a command may write anything here, its own
	// placeholder among it.
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		s.refuse(w, r, call{grant: grant, host: requestHost(r), caller: user}, http.StatusBadRequest, codeConnectTarget, fold.ASCII(r.Host)+" is no host and port")
		return
	}
	// An address literal written as every address check reads it (netaddr.Host): the bound-host
	// check, the certificate and the dial below all read this one spelling of the host.
	host = netaddr.Host(fold.ASCII(host))
	// And the port as the number it names, in the one spelling of that number, before the check,
	// the bound-host decision, the dial and the lines read it (portNumber). The refusal names no
	// port: the text that is no port is the command's own, which may be anything at all.
	connectPort, ok := portNumber(port)
	if !ok {
		s.refuse(w, r, call{grant: grant, host: host, caller: user}, http.StatusBadRequest, codeConnectTarget, "the CONNECT to "+host+" names no port from 1 to 65535")
		return
	}
	port = strconv.FormatUint(uint64(connectPort), 10)
	target = net.JoinHostPort(host, port)
	if s.mintedHostOnly(w, r, user, grant, host, connectPort) {
		return
	}
	// Whether this CONNECT may be decrypted and read: whether a (name, slot) pair of the grant,
	// or of another live grant of its enrollment, has a kind that binds this host on the port
	// the CONNECT named. One answer from the one function that says what is bound for a session
	// (sessionBinds, over candidates), so a change to what is bound is made in one place. The
	// command holds the placeholders of every grant its session has - a role's own GitHub grant
	// beside the one an agent-secrets run inside it asked for - and its password names one of
	// them, so a host only another of them binds is read all the same.
	//
	// A false answer is a tunnel rather than a refusal, whether it is a host no name binds or
	// another port of a bound name: the airlock blocks nothing it does not bind (R3), the
	// proxy reads nothing on such a connection and puts nothing into it, and the command
	// reaches that service exactly as it reaches every host the rules say nothing about. A minted
	// capability's grant is the one exception, refused above (mintedHostOnly). The
	// port is in it because every name the decision compares - the CONNECT host, the TLS name
	// and the Host header - carries no port, so 443 is the only port a kind's hosts speak
	// about and another port of one name is another service.
	bound, err := s.sessionBinds(reads, grant.Policy.Rules, grant, host, connectPort)
	if err != nil {
		s.refuseRead(reads, w, r, call{grant: grant, host: host, caller: user}, "enrollment", err)
		return
	}
	if !bound && onBoundOnlyPort(r.Context()) {
		s.refuse(w, r, call{grant: grant, host: host, caller: user}, http.StatusForbidden, codeHostNotBound,
			"this airlock port carries only hosts a grant binds: refusing a tunnel to "+target)
		return
	}
	// The addresses this name has, read and checked once: the tunnel below dials these and
	// resolves nothing of its own, and a bound host's requests are checked and dialled the
	// same way by the transport they go out on (dialChecked). A private destination's bound
	// host, bound for this session, is checked where its requests go instead, that destination's
	// own addresses (upstreamAddresses), which its transport checks and dials again for each
	// request (dialUpstream); its public name is not read, since nothing is sent there. Not
	// bound for this session, it is a host like any other.
	var addrs []netip.Addr
	if d := s.destinationOf(host); bound && d != nil {
		_, err = s.upstreamAddresses(r.Context(), d)
	} else {
		addrs, err = s.checkedAddresses(r.Context(), host, port)
	}
	if err != nil {
		s.refuse(w, r, call{grant: grant, host: host, caller: user}, http.StatusForbidden, codeAddressRefused, err.Error())
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		fail(w, http.StatusInternalServerError, codeNotHijackable, "this connection cannot be taken over")
		return
	}
	if bound {
		s.connectBound(w, hijacker, placeholder, user, grant, target, host, connectPort)
		return
	}
	return s.connectTunnel(w, r, hijacker, connInfo{
		target: target, host: host, port: connectPort, password: placeholder, caller: user, grant: grant, unbound: true, answer: answerOf(w),
	}, admitted, addrs)
}

// portNumber is the port a caller wrote as the number it names, and false for text that names no
// port: anything but decimal digits, 0, or a number past 16 bits. A command writes the port it
// asks for, and the dialer reads more than one spelling of one port - leading zeros, a service
// name such as "https", a sign - so a port the proxy did not read for itself could reach a bound
// host's 443 as a tunnel, or be written on a line as text no query for its number finds. The
// proxy reads it once, here, and writes it back as strconv.FormatUint spells the number before
// anything checks it, dials it or logs it.
func portNumber(port string) (uint16, bool) {
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return 0, false
	}
	return uint16(number), true
}

// mintedHostOnly refuses, and answers true for, a CONNECT or a plain-HTTP request of a minted
// capability's grant (requests.AirlockConnection.Minted) to anything but the one host its grant
// binds, on 443: such a grant's work is requests to that one host, which the proxy decrypts and
// reads, so its placeholder opens no tunnel and no plain forward to any other host or port, and is no
// egress password of the broker's address. Every other grant keeps the airlock's rule that it
// blocks nothing it does not bind. It is answered before anything is resolved or dialled, with
// codeMintedHostOnly and the rule's words, and its line names user, the caller the request's
// proxy credential named, as every refusal's line does.
func (s *Server) mintedHostOnly(w http.ResponseWriter, r *http.Request, user proxyCaller, grant requests.AirlockConnection, host string, port uint16) bool {
	if !grant.Minted || len(candidates(grant.Policy.Rules, grant, host, port)) > 0 {
		return false
	}
	s.refuse(w, r, call{grant: grant, host: host, caller: user}, http.StatusForbidden, codeMintedHostOnly,
		"a minted capability's grant carries its requests to the host its grant binds and nowhere else: refusing "+net.JoinHostPort(host, strconv.FormatUint(uint64(port), 10)))
	return true
}

// connectBound answers a CONNECT to a host a name of the grant, or of another live grant of its
// enrollment, is bound to, on port 443: the proxy opens the TLS itself, with a certificate of the
// authority of the policy live at the handshake (certificate), and hands the decrypted connection to
// the inner server. What travels with the connection is the target and the password it was opened
// with: each request on it reads the grant again with that password and builds its own candidates
// from what that read answers (serveBound), so a grant that ends or a name that is withheld between
// two requests stops at the second one.
func (s *Server) connectBound(w http.ResponseWriter, hijacker http.Hijacker, placeholder string, user proxyCaller, grant requests.AirlockConnection, target, host string, port uint16) {
	client, err := hijack(hijacker)
	if err != nil {
		return
	}
	if _, err := client.Write(established(w)); err != nil {
		client.Close()
		return
	}
	// The idle limit wraps the client's own connection, through which every byte of the
	// decrypted connection passes in both directions, so one wrapper bounds both: a read is a
	// byte from the command and a write is a byte on its way back to it.
	cut := &cutConn{Conn: tunnelconn.Idle(client, s.idle, s.clock)}
	decrypted := tls.Server(cut, &tls.Config{
		// http/1.1 first and h2 after it, and crypto/tls answers the first protocol of this
		// list the client offers too, so a client that offers both - net/http's own, curl,
		// git - speaks HTTP/1.1 here, and a client that offers h2 alone - every gRPC client -
		// speaks HTTP/2. One HTTP/2 connection carries many requests at once, each a stream
		// with its own :authority, which net/http puts in r.Host; each stream is one request
		// to serveBound, which reads the grant again for it and has proxyrules.Decide check its
		// Host against the CONNECT target, and what it forwards goes to that target whatever
		// the stream named. So the Host check covers every stream, as it covers every
		// request of an HTTP/1.1 connection.
		NextProtos: []string{"http/1.1", "h2"},
		// HTTP/2 over TLS needs 1.2 at least (RFC 9113, section 9.2). It is crypto/tls's own
		// default for a server, written here so the HTTP/2 this connection speaks never rests
		// on a default.
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			// The CONNECT target's host, not the ClientHello's name: a client that sends no
			// SNI still gets the certificate of the host it asked for, and a client whose SNI
			// differs from its CONNECT is refused by the decision rather than served a
			// certificate for the name it smuggled in.
			return s.certificate(hello.Context(), placeholder, host, port)
		},
	})
	connection := net.Conn(decrypted)
	s.conns.Store(connection, connInfo{target: target, host: host, port: port, password: placeholder, caller: user, grant: grant, cut: cut})
	s.track(connection, func() { s.endJoined(cut, connection) })
	if !s.innerLn.Hand(connection) {
		// The drain closed the listener between the hijack and here.
		s.conns.Delete(connection)
		s.forget(connection)
		connection.Close()
	}
}

// certificate is the certificate a decrypted connection's TLS handshake shows, decided at the
// handshake as the CONNECT was: a command can take any time between the two, so the grant is read
// again, and a host no name of the session binds under the policy the read answers gets none. It is
// signed by that policy's own authority, and only while the committed head still admits the policy
// once it is signed. Each connection has a TLS configuration of its own, so a session ticket of one
// resumes no other past this.
func (s *Server) certificate(ctx context.Context, placeholder, host string, port uint16) (*tls.Certificate, error) {
	reads, endReads := s.grantReads(ctx)
	defer endReads()
	var tries policyTries
	for {
		grant, _, err := s.readConnection(reads, placeholder)
		if err != nil {
			return nil, s.unsignedFor(reads, err)
		}
		if !tries.under(grant.Policy) {
			return nil, errPolicyMoved
		}
		bound, err := s.sessionBinds(reads, grant.Policy.Rules, grant, host, port)
		if err != nil {
			return nil, s.unsignedFor(reads, err)
		}
		if !bound {
			return nil, errors.New("no name of a live grant of this session is bound to " + host)
		}
		signed, err := s.ca.leaf(grant.Policy.Head.ProfileGeneration, host)
		if err != nil {
			return nil, err
		}
		err = s.stillHolds(reads, grant.Policy)
		if err == nil {
			return signed, nil
		}
		if !errors.Is(err, errPolicyMoved) {
			return nil, s.unsignedFor(reads, err)
		}
	}
}

// unsignedFor is a handshake's end for a read that failed, in the words the read is answered with
// (grantRefusal): net/http's server writes them on its line of the failed handshake, and the command
// is sent a TLS alert, which carries none.
func (s *Server) unsignedFor(ctx context.Context, err error) error {
	_, _, why := s.grantRefusal(ctx, "handshake", err)
	return errors.New(why)
}

// tunnelCutMessage is the message of the line the end of a tunnel whose grant stopped carrying it
// logs, as cutMessage is for a call to a bound host.
const tunnelCutMessage = "airlock proxy: a tunnel its grant no longer carries"

// connectTunnel answers a CONNECT to every other host: bytes in both directions and nothing
// read. The watch holds the tunnel to the grant its password proves, from before the dial until both
// of its ends have closed, and a cut closes the two together. The dial comes before the hijack, so a
// service that cannot be reached is a 502 the command's own HTTP client reports, rather than a
// tunnel that opens and then dies. It dials the addresses serveConnect checked, in order, and
// resolves nothing of its own.
//
// The socket that opened writes one line (logTunnel) as soon as it is open, and a dial that
// failed writes one (logUnreachable): no request of a tunnel is read, so these are the whole of
// what the broker knows about where a command went through it. The line comes before the hijack
// and the 200, so a command that went away between its dial and its answer, whose tunnel never
// carries a byte, still leaves the line of the socket the proxy opened for it.
func (s *Server) connectTunnel(w http.ResponseWriter, r *http.Request, hijacker http.Hijacker, info connInfo, admitted admission, addrs []netip.Addr) (again bool) {
	// The tunnel's own context: net/http ends the request's as this function returns, which the
	// tunnel outlives. Until then the command's leaving ends the tunnel too.
	parent := r.Context()
	carried, cut := context.WithCancelCause(context.WithoutCancel(parent))
	release := context.AfterFunc(parent, func() { cut(context.Cause(parent)) })
	defer release()
	r = r.WithContext(carried)
	joined := s.watchCarried(info.grant, admitted, info, r, pair{}, answerOf(w).ID(), tunnelCutMessage,
		func(why *cutCall) { cut(why) })
	leave := func() {
		s.leaveCarried(joined)
		cut(nil)
	}
	opened := false
	defer func() {
		if !opened {
			leave()
		}
	}()
	if !s.mayLeave(w, r, joined, info, pair{}, "") {
		return
	}
	port := strconv.FormatUint(uint64(info.port), 10)
	upstream, dialed, err := s.dialAddrs(carried, "tcp", addrs, port)
	if err != nil {
		if why := cutOf(carried); why != nil {
			s.refuseCut(w, r, info, pair{}, why)
			return
		}
		s.logUnreachable(carried, info.host, port, addrs, err)
		fail(w, http.StatusBadGateway, codeUpstream, "dial "+info.target+": "+err.Error())
		return
	}
	s.logTunnel(carried, info.host, port, dialed)
	if why := cutOf(carried); why != nil {
		upstream.Close()
		s.refuseCut(w, r, info, pair{}, why)
		return
	}
	confirmed := s.clock.Now()
	if err := s.stillHolds(r.Context(), info.grant.Policy); err != nil {
		upstream.Close()
		moved, _, code, why := s.unsentAnswer(r.Context(), err)
		if !moved {
			fail(w, http.StatusServiceUnavailable, code, why)
		}
		return moved
	}
	if why := s.startCarriedAnswer(joined, nil); why != nil {
		upstream.Close()
		s.refuseCut(w, r, info, pair{}, why)
		return
	}
	client, err := hijack(hijacker)
	if err != nil {
		upstream.Close()
		return
	}
	if _, err := client.Write(established(w)); err != nil {
		client.Close()
		upstream.Close()
		return
	}
	// The idle limit on both sides, so that neither end of the tunnel outlives it. The
	// command's side alone would not: once that side has half-closed, the copy below sits in
	// a read of the upstream connection, which a service that answers nothing and closes
	// nothing never ends, and closing the command's side would not wake it. Both wrappers see
	// the same bytes at the same moment - every byte read from one end is written to the
	// other - so the window is the one window, counted twice.
	bounded := tunnelconn.Idle(client, s.idle, s.clock)
	boundedUpstream := tunnelconn.Idle(upstream, s.idle, s.clock)
	ends := bothEnds{client: bounded, upstream: boundedUpstream}
	leavePolicy := s.watchUnread(confirmed, joined, &unreadCall{
		grant: info.grant, placeholder: info.password, rec: answerOf(w), host: info.host, port: info.port,
		bound: &cutCall{http.StatusForbidden, codeHostNowBound, "the policy now binds " + info.host + ", whose requests the airlock reads, so a tunnel to it is not carried"},
		end:   func(why *cutCall) { cut(why) },
	})
	// The one end of this tunnel, whichever of the two copies and the watch reaches it first: both
	// connections closed, the registry's entry dropped and the watch left, so nothing of a tunnel
	// outlives what ended it.
	opened = true
	var closed sync.Once
	end := func() {
		closed.Do(func() {
			ends.Close()
			leave()
			s.forget(ends)
			leavePolicy()
		})
	}
	s.track(ends, end)
	context.AfterFunc(carried, end)
	go func() {
		if _, err := io.Copy(boundedUpstream, bounded); err != nil {
			// The command's side is gone, or the idle limit closed it: there is nothing left
			// to carry in either direction.
			end()
			return
		}
		// A command that has said everything it has to say - git's upload-pack, a shell
		// pipeline - closes its half and waits for the answer, so the half-close is passed on
		// rather than turned into a close of the whole tunnel. What bounds the half-closed
		// state is the upstream's own idle limit above: the service has that long to send
		// something, and each byte it sends pushes the window out again.
		if closer, ok := upstream.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite()
			return
		}
		end()
	}()
	go func() {
		_, _ = io.Copy(bounded, boundedUpstream)
		end()
	}()
	return
}
