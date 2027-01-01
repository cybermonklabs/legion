//go:build linux

package helper

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	neturl "net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/buildversion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/leasetime"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
)

type Server struct {
	Registry            *Registry
	Broker              *Broker
	Hostname            string
	PeerOf              func(*net.UnixConn) (*Peer, error)
	Log                 *slog.Logger
	MinRenew            time.Duration
	Clock               clock.Clock
	ExchangeBound       time.Duration
	calls               sync.WaitGroup
	pending             atomic.Int64
	dormantGraceNS      atomic.Int64
	drainBoundNS        atomic.Int64
	drainTimer          atomic.Pointer[func(bound time.Duration, end func())]
	testRegisterWaiting atomic.Pointer[func()]
	revokesMu           sync.Mutex
	revokesInFlight     int
	revokesIdle         chan struct{}
}

func (s *Server) clock() clock.Clock {
	if s.Clock == nil {
		return clock.Real()
	}
	return s.Clock
}

func (s *Server) exchangeBound() time.Duration {
	if s.ExchangeBound > 0 {
		return min(s.ExchangeBound, maxExchangeBound)
	}
	return DefaultExchangeBound
}

// UnixListener is where Serve takes its connections from. *net.UnixListener is one.
// agent-secrets-helper hands Serve a listener that moves to the socket it binds again
// when the path is swept out from under it, so one Serve, with one count of the calls
// it owes answers, spans every socket the helper listens on.
type UnixListener interface {
	AcceptUnix() (*net.UnixConn, error)
	Close() error
}

func (s *Server) Serve(ctx context.Context, ln UnixListener) error {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.AcceptUnix()
		if err != nil {
			s.awaitCalls()
			s.awaitRevokes()
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		s.calls.Add(1)
		s.pending.Add(1)
		go s.handle(ctx, conn)
	}
}

func (s *Server) awaitCalls() {
	if n := s.pending.Load(); n > 0 {
		s.Log.Warn("the helper is stopping; it waits for the connections that may still owe a broker call's answer", "connections", n, "bound", DefaultBrokerCallBound)
	}
	s.calls.Wait()
}

func (s *Server) awaitRevokes() {
	for {
		s.revokesMu.Lock()
		idle, inFlight := s.revokesIdle, s.revokesInFlight
		s.revokesMu.Unlock()
		if inFlight == 0 {
			return
		}
		<-idle
	}
}

func (s *Server) doneCall() {
	s.pending.Add(-1)
	s.calls.Done()
}

var peerOps = map[string]bool{"register": true, "sign": true, "sign-request": true, "sign-launcher": true, "unregister": true}

func (s *Server) handle(ctx context.Context, conn *net.UnixConn) {
	release := sync.OnceFunc(s.doneCall)
	defer release()
	defer conn.Close()
	deadline := &connDeadline{clock: s.clock(), conn: conn}
	defer deadline.stop()
	deadline.set(s.exchangeBound())
	line, err := bufio.NewReaderSize(conn, maxLine).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		s.reply(conn, Response{Code: CodeBadRequest, Error: "one JSON object per line"})
		return
	}
	if brokerCallOps[req.Op] == nil {
		release()
	}
	var peer *Peer
	var pid int
	if peerOps[req.Op] {
		if peer, err = s.PeerOf(conn); err != nil {
			s.reply(conn, Response{Code: CodeUnidentified, Error: "the kernel did not identify the peer: " + err.Error()})
			return
		}
		if pid = peer.PID(); pid == 0 {
			peer.Close()
			s.reply(conn, Response{Code: CodeUnidentified, Error: "the peer exited before it was identified"})
			return
		}
	}
	var resp Response
	switch req.Op {
	case "register":
		if req.WaitSeconds < 0 || int64(req.WaitSeconds) > MaxWaitSeconds {
			peer.Close()
			resp = Response{Code: CodeBadRequest, Error: fmt.Sprintf("wait_seconds is out of range: a register waits 0 to %d seconds", MaxWaitSeconds)}
			break
		}
		wait := time.Duration(req.WaitSeconds) * time.Second
		if wait > 0 {
			deadline.set(wait + s.exchangeBound())
		}
		sessionID := ""
		if req.SessionID != nil {
			sessionID = *req.SessionID
		}
		projects, err := sessionProjects(req.Projects)
		if err != nil {
			peer.Close()
			resp = Response{Code: CodeBadRequest, Error: err.Error()}
			break
		}
		resp = s.register(ctx, peer, pid, sessionID, projects, req.Attach, req.RootPID, wait)
	case "sign":
		resp = s.sign(peer, pid, req.Method, req.URL)
	case "sign-request":
		resp = s.signRequest(peer, pid, req)
	case "sign-launcher":
		resp = s.signLauncher(peer, pid, req.Method, req.URL)
	case "unregister":
		resp = s.unregister(ctx, peer, pid)
	case "sessions":
		resp = s.sessions()
	case "drain":
		resp = s.drain()
	case "undrain":
		s.Registry.Undrain()
		s.Log.Info("undrained: taking new sessions again")
		resp = Response{OK: true}
	case "login":
		resp = s.brokerCall(ctx, deadline, req.Op, s.login)
	case "login-status":
		resp = s.loginStatus()
	case "enroll-session-key":
		if s.Registry.Draining() {
			resp = drainingResponse
			break
		}
		projects, err := sessionProjects(req.Projects)
		if err != nil {
			resp = Response{Code: CodeBadRequest, Error: err.Error()}
			break
		}
		resp = s.brokerCall(ctx, deadline, req.Op, func(ctx context.Context) Response {
			return s.enrollSessionKey(ctx, req.RuntimeID, req.Thumbprint, req.SessionID, projects)
		})
	case "unenroll-session-key":
		resp = s.brokerCall(ctx, deadline, req.Op, func(ctx context.Context) Response {
			return s.unenrollSessionKey(ctx, req.EnrollmentID)
		})
	case "version":
		resp = Response{OK: true, Version: buildversion.String()}
	default:
		resp = Response{Code: CodeBadRequest, Error: "unknown op " + req.Op}
	}
	s.reply(conn, resp)
}

func (s *Server) reply(conn net.Conn, resp Response) {
	data, err := json.Marshal(resp)
	if err != nil {
		return
	}
	_, _ = conn.Write(append(data, '\n'))
}

type connDeadline struct {
	clock clock.Clock
	conn  net.Conn
	mu    sync.Mutex
	timer clock.Timer
}

func (c *connDeadline) set(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
	}
	_ = c.conn.SetDeadline(time.Time{})
	var timer clock.Timer
	timer = c.clock.AfterFunc(d, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.timer == timer {
			_ = c.conn.SetDeadline(time.Now())
		}
	})
	c.timer = timer
}

func (c *connDeadline) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
}

var brokerCallOps = map[string]func(cause string) Response{"login": loginUnknown, "enroll-session-key": enrollUnknown, "unenroll-session-key": unenrollUnknown}

const brokerCallConnSpare = DefaultExchangeBound - DefaultBrokerCallSlack

func (s *Server) brokerCall(ctx context.Context, deadline *connDeadline, op string, call func(context.Context) Response) Response {
	bound, slack := DefaultBrokerCallBound, DefaultBrokerCallSlack
	deadline.set(bound + slack + brokerCallConnSpare)
	callCtx, cancel := s.clock().WithTimeout(ctx, bound)
	result := make(chan Response, 1)
	go func() {
		defer cancel()
		result <- call(callCtx)
	}()
	timer := s.clock().NewTimer(bound + slack)
	defer timer.Stop()
	select {
	case resp := <-result:
		return resp
	case <-timer.C():
	}
	s.Log.Warn("a broker call did not end within its bound; its outcome is answered as unknown", "op", op, "bound", bound)
	go func() {
		s.Log.Warn("a broker call answered as unknown has ended", append([]any{"op", op}, resultAttrs(<-result)...)...)
	}()
	return brokerCallOps[op](fmt.Sprintf("the operation did not end in %s, so the helper does not know if the broker got the request", bound))
}

func resultAttrs(resp Response) []any {
	attrs := []any{"ok", resp.OK}
	if !resp.OK {
		attrs = append(attrs, "code", resp.Code, "error", resp.Error)
	}
	if resp.EnrollmentID != "" {
		attrs = append(attrs, "enrollment_id", resp.EnrollmentID)
	}
	return attrs
}

const sessionHeldMsg = "session %q is already registered as pid %d; a second process may not take its broker identity"

const sessionAlreadyNamedMsg = "this process is in session %q, which cannot become session %q"

const sessionGoneMsg = "the session this process was in ended before this register could answer for it; run: agent-secrets register"

const noLauncherMsg = "pid %d is in no registered session and no session launcher (omp) is an ancestor of it, so a session registered for it would end with this command; relaunch the session under agent-secrets register --exec -- omp …"

const coversMsg = "pid %d is above the live session rooted at pid %d, so a session rooted at it would hold that session's processes too; register from inside that session, or relaunch this one under agent-secrets register --exec -- omp …"

// register makes pid a session root — unless pid is already inside a session, whose reply it
// then gets — generating the key and starting enrollment in the background. A service of an omp
// session is inside the session that asked for it, and one that names no live session is refused
// (Registry.Signer). Registry.Signer and
// Registry.AdmitRoot both walk /proc ancestry from pid while peer's pidfd stays open; the kernel
// can still reuse the pid number meanwhile (Peer's doc comment), so each walk's result is
// trusted only once peer.PID() is re-read here and still names pid — otherwise this answers
// CodeUnidentified instead of adopting or handing back a session for a peer that no longer is
// who it was.
//
// attach and rootPID are what a register run without --exec sends (Request.Attach and RootPID).
//
// sessionID is the omp session id the launcher names, or "" for a session with none. With one,
// the runtime id is `session-<sessionID>` rather than `<host>:<pid>:<start ticks>`, and the
// identity a dormant record holds for that session — its key AND its enrollment — is taken back
// rather than made afresh, so the broker answers the enrollment it already has (its conflict is
// keyed on (launcher credential, runtime id), and the same key under the same runtime id gets
// the same row). That is what carries a session's pending requests and its grants across a
// reboot. A session already registered without an id takes one here (adoptSessionID), which is
// how a launcher that learns the id only after the agent starts gives it.
//
// The record is consumed where the session is inserted and nowhere else: AdmitRoot takes it,
// re-reads the peer's pid and inserts the session, all under one lock, so a registration that
// does not happen — the helper draining, another root winning the pid, a key that will not
// generate, a peer the kernel replaced mid-walk — leaves the record exactly where it was and
// never publishes a session another request or a Save beside it could see. An identity taken
// by a registration that then fails is an identity nothing can ever reclaim, and a session
// published before it is certain is one a restart could re-pin for a stranger.
func (s *Server) register(ctx context.Context, peer *Peer, pid int, sessionID string, projects []string, attach bool, rootPID int, wait time.Duration) (resp Response) {
	existing, service, refused := s.Registry.Signer(pid)
	defer func() { resp.Service = service }()
	if existing != nil || refused != nil {
		if peer.PID() != pid {
			peer.Close()
			return Response{Code: CodeUnidentified, Error: "the peer no longer matches the identified pid"}
		}
		peer.Close()
		if refused != nil {
			return Response{Code: CodeServiceSession, Error: refused.Error()}
		}
		if resp, refused := projectsDiffer(existing, projects); refused {
			return resp
		}
		if resp, refused := s.adoptSessionID(ctx, existing, sessionID); refused {
			return resp
		}
		return s.registerReply(existing, wait)
	}
	caller := pid
	switch {
	case rootPID != 0:
		root, err := OpenAncestor(peer, rootPID)
		peer.Close()
		if err != nil {
			s.Log.Warn("register refused: the root it named is not one this caller may name", "caller_pid", caller, "root_pid", rootPID, "error", err)
			return Response{Code: CodeBadRequest, Error: err.Error()}
		}
		peer, pid = root, rootPID
	case attach:
		peer.Close()
		return Response{Code: CodeNotASession, Error: fmt.Sprintf(noLauncherMsg, caller)}
	}
	ticks, err := StartTicks(pid)
	if err != nil {
		peer.Close()
		return Response{Code: CodeBadRequest, Error: err.Error()}
	}
	var orphans []string
	adm := s.Registry.AdmitRoot(pid, sessionID, func(rec Record, kept bool) (*Session, error) {
		got := s.reclaimIdentity(sessionID, rec, kept, projects)
		if got.RuntimeID == "" {
			got.RuntimeID = fmt.Sprintf("%s:%d:%d", s.Hostname, pid, ticks)
		}
		sess, err := newSession(pid, ticks, got.RuntimeID, sessionID, got.Key, peer)
		if err != nil {
			return nil, err
		}
		sess.projects = projects
		if got.EnrollmentID != "" {
			sess.inherit(got.EnrollmentID)
		}
		orphans = takeLapsed(sess, got.Revoke, got.Blocking)
		return sess, nil
	}, func() bool { return peer.PID() == pid })
	service = service || adm.Service
	switch {
	case adm.Draining:
		peer.Close()
		return drainingResponse
	case adm.Refused != nil:
		peer.Close()
		return Response{Code: CodeServiceSession, Error: adm.Refused.Error()}
	case adm.Err != nil:
		peer.Close()
		return Response{Code: CodeKeygen, Error: adm.Err.Error()}
	case adm.Held:
		peer.Close()
		return Response{Code: CodeBadRequest, Error: fmt.Sprintf(sessionHeldMsg, sessionID, adm.Session.PID)}
	case adm.Covers:
		peer.Close()
		s.Log.Warn("register refused: the root it named is above a live session", "caller_pid", caller, "root_pid", pid, "session_pid", adm.Session.PID)
		return Response{Code: CodeBadRequest, Error: fmt.Sprintf(coversMsg, pid, adm.Session.PID)}
	case adm.Unidentified:
		peer.Close()
		return Response{Code: CodeUnidentified, Error: "the peer no longer matches the identified pid"}
	}
	sess := adm.Session
	if !adm.Won {
		peer.Close()
		if resp, refused := projectsDiffer(sess, projects); refused {
			return resp
		}
		if resp, refused := s.adoptSessionID(ctx, sess, sessionID); refused {
			return resp
		}
		return s.registerReply(sess, wait)
	}
	s.save()
	s.adopt(ctx, sess)
	for _, id := range orphans {
		s.goRevoke(ctx, id)
	}
	if adm.Took {
		s.Log.Info("session registered, taking back the identity it had before", "pid", pid, "caller_pid", caller, "runtime_id", sess.RuntimeID(), "session_id", sessionID, "enrollment_id", adm.Record.EnrollmentID)
	} else {
		s.Log.Info("session registered", "pid", pid, "caller_pid", caller, "runtime_id", sess.RuntimeID())
	}
	return s.registerReply(sess, wait)
}

func (s *Server) dormantRecord(sess *Session) func(identity) (Record, bool) {
	return func(cur identity) (Record, bool) {
		if cur.SessionID == "" {
			return Record{}, false
		}
		gone := s.clock().Now()
		rec, err := s.Registry.record(sess, cur)
		if err != nil {
			s.Log.Error("this session is parked without its signing key, so coming back under its name gets it a new identity, not the requests and grants of the one it had",
				"runtime_id", cur.RuntimeID, "session_id", cur.SessionID, "error", err)
		}
		rec.GoneAt = &gone
		return rec, true
	}
}

// reclaimIdentity is the identity a session named sessionID takes, from the record rec of that
// name where kept. The enrollments the record holds go to the session as ones to revoke first,
// the first of them in the lapsed slot (Blocking): the one the record held, or else the one it
// had yet to revoke, can still be live under the runtime id the session enrolls under again, and
// an enroll call before its revoke gets ALREADY_ENROLLED. An enrollment the session held before it
// was named makes way for it (takeLapsedLocked), since it was made under another runtime id.
func (s *Server) reclaimIdentity(sessionID string, rec Record, kept bool, projects []string) reclaimed {
	if sessionID == "" {
		return reclaimed{}
	}
	if !kept {
		return reclaimed{RuntimeID: SessionRuntimeID(sessionID)}
	}
	if !slices.Equal(rec.Projects, projects) {
		s.Log.Warn("a session came back naming other projects than its record; it gets a new identity, and the enrollments of the old one are revoked", "session_id", sessionID,
			"projects", oauthwire.JoinProjects(projects), "recorded_projects", oauthwire.JoinProjects(rec.Projects))
		return reclaimed{RuntimeID: SessionRuntimeID(sessionID), Revoke: rec.enrollments(), Blocking: true}
	}
	key, err := rec.PrivateKey()
	if err != nil || key == nil {
		if err != nil {
			s.Log.Warn("the recorded key of a session coming back could not be read; it gets a new identity and its pending requests end with the old one", "session_id", sessionID, "error", err)
		}
		return reclaimed{RuntimeID: SessionRuntimeID(sessionID), Revoke: rec.enrollments(), Blocking: true}
	}
	return reclaimed{RuntimeID: rec.RuntimeID, Key: key, EnrollmentID: rec.EnrollmentID,
		Revoke: nonEmpty(rec.LapsedEnrollmentID), Blocking: true}
}

func sessionProjects(projects []string) ([]string, error) {
	if len(projects) == 0 {
		return nil, nil
	}
	sorted := slices.Sorted(slices.Values(projects))
	if err := oauthwire.ValidProjects(sorted); err != nil {
		return nil, cipherclient.ProjectsRefusal("projects", cipherclient.ProjectsListed)
	}
	return sorted, nil
}

func projectsDiffer(sess *Session, projects []string) (Response, bool) {
	if slices.Equal(sess.projects, projects) {
		return Response{}, false
	}
	return Response{Code: CodeBadRequest, Error: fmt.Sprintf("this session is registered naming the projects %q, and a session's projects are fixed at its first register: start a new session to name %q",
		oauthwire.JoinProjects(sess.projects), oauthwire.JoinProjects(projects))}, true
}

func (s *Server) adoptSessionID(ctx context.Context, sess *Session, sessionID string) (Response, bool) {
	cur := sess.identity()
	if sessionID == "" || cur.SessionID == sessionID {
		if !s.Registry.Holds(sess) {
			return Response{Code: CodeNotASession, Error: sessionGoneMsg}, true
		}
		return Response{}, false
	}
	if cur.SessionID != "" {
		return Response{Code: CodeBadRequest, Error: fmt.Sprintf(sessionAlreadyNamedMsg, cur.SessionID, sessionID)}, true
	}
	got := s.Registry.ClaimName(sess, sessionID, func(rec Record, kept bool) reclaimed {
		return s.reclaimIdentity(sessionID, rec, kept, sess.projects)
	})
	if got.Held != nil {
		return Response{Code: CodeBadRequest, Error: fmt.Sprintf(sessionHeldMsg, sessionID, got.Held.PID)}, true
	}
	if got.Gone {
		return Response{Code: CodeNotASession, Error: fmt.Sprintf("the session this process was in ended before it could be named %q; run: agent-secrets register", sessionID)}, true
	}
	if !got.Named {
		now := sess.identity()
		if now.SessionID != "" && now.SessionID != sessionID {
			return Response{Code: CodeBadRequest, Error: fmt.Sprintf(sessionAlreadyNamedMsg, now.SessionID, sessionID)}, true
		}
		return Response{}, false
	}
	s.save()
	for _, id := range got.Orphans {
		s.goRevoke(ctx, id)
	}
	s.Log.Info("session named by its launcher; enrolling it under that name", "pid", sess.PID, "runtime_id", sess.RuntimeID(), "session_id", sessionID)
	return Response{}, false
}

func (s *Server) registerReply(sess *Session, wait time.Duration) Response {
	credential := s.Broker.HasCredential()
	var settled <-chan struct{}
	if !credential {
		settled = sess.confirmationInFlight()
	}
	if wait > 0 && (credential || settled != nil) {
		s.waitForRegister(sess.readyCh(), sess.refusedCh(), settled, sess.stop, wait)
	}
	if !s.Registry.Holds(sess) {
		return Response{Code: CodeNotASession, Error: sessionGoneMsg}
	}
	st := sess.snapshot()
	resp := Response{OK: true, EnrollmentID: st.EnrollmentID, RuntimeID: sess.RuntimeID(), RootPID: sess.PID, Operator: s.Broker.Operator(), State: st.State, Error: st.LastError}
	if resp.State != "enrolled" && resp.State != "refused" && !credential {
		resp.Code, resp.Error = CodeNoCredential, s.Broker.noCredentialText()
	}
	return resp
}

func (s *Server) waitForRegister(ready, refused, settled, stop <-chan struct{}, wait time.Duration) {
	if waiting := s.testRegisterWaiting.Load(); waiting != nil {
		select {
		case <-ready:
		case <-refused:
		case <-settled:
		case <-stop:
		default:
			(*waiting)()
		}
	}
	select {
	case <-ready:
	case <-refused:
	case <-settled:
	case <-s.clock().After(wait):
	case <-stop:
	}
}

func (s *Server) notEnrolled(st enrollmentState) Response {
	if st.State == "refused" {
		return Response{Code: CodeNotEnrolled, Error: "the broker refuses to enroll this session, and the helper asks no more: " + st.LastError}
	}
	if !s.Broker.HasCredential() {
		return Response{Code: CodeNoCredential, Error: s.Broker.noCredentialText()}
	}
	msg := "this session is not enrolled with the broker yet"
	if st.LastError != "" {
		msg += "; last attempt: " + st.LastError
	}
	return Response{Code: CodeNotEnrolled, Error: msg}
}

func (s *Server) resolveDescendant(peer *Peer, pid int, notASession string) (*Session, Response, bool) {
	sess, _, refused := s.Registry.Signer(pid)
	if sess == nil && refused == nil {
		peer.Close()
		return nil, Response{Code: CodeNotASession, Error: notASession}, false
	}
	if peer.PID() != pid {
		peer.Close()
		return nil, Response{Code: CodeUnidentified, Error: "the peer no longer matches the identified pid"}, false
	}
	peer.Close()
	if refused != nil {
		return nil, Response{Code: CodeServiceSession, Error: refused.Error()}, false
	}
	return sess, Response{}, true
}

func (s *Server) signerBinding(cur identity) string {
	if !cur.Confirmed {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s.Broker.URL.Raw()+"\x00"+cur.RuntimeID+"\x00"+cur.Thumbprint+"\x00"+cur.EnrollmentID)))
}

func (s *Server) sign(peer *Peer, pid int, method, url string) Response {
	if method == "" || url == "" {
		peer.Close()
		return Response{Code: CodeBadRequest, Error: "sign needs method and url"}
	}
	sess, resp, ok := s.resolveDescendant(peer, pid, fmt.Sprintf("pid %d is not inside a registered machine session; a session root is started with `agent-secrets register --exec -- <agent argv>`", pid))
	if !ok {
		return resp
	}
	cur := sess.identity()
	st := sess.snapshot()
	id := cur.EnrollmentID
	if id == "" || st.EnrollmentID != id {
		return s.notEnrolled(st)
	}
	compact, err := proof.Sign(cur.Key, id, method, url, time.Now())
	if err != nil {
		return Response{Code: CodeSign, Error: err.Error()}
	}
	return Response{OK: true, Proof: compact, EnrollmentID: id, RuntimeID: cur.RuntimeID, SignerBinding: s.signerBinding(cur)}
}

func (s *Server) signRequest(peer *Peer, pid int, req Request) Response {
	if len(req.Secrets) == 0 {
		peer.Close()
		return Response{Code: CodeBadRequest, Error: "sign-request needs at least one secret name"}
	}
	sess, resp, ok := s.resolveDescendant(peer, pid, fmt.Sprintf("pid %d is not inside a registered machine session; a session root is started with `agent-secrets register --exec -- <agent argv>`", pid))
	if !ok {
		return resp
	}
	cur := sess.identity()
	st := sess.snapshot()
	if cur.EnrollmentID == "" || st.EnrollmentID != cur.EnrollmentID {
		return s.notEnrolled(st)
	}
	compact, err := record.SignAgentRequest(cur.Key, s.Broker.URL.Raw(), req.Secrets, req.Reason, req.LifetimeSeconds, req.Locations, time.Now(), req.SessionLabel)
	if err != nil {
		return Response{Code: CodeSign, Error: err.Error()}
	}
	return Response{OK: true, RequestObject: compact, SignerBinding: s.signerBinding(cur)}
}

func (s *Server) signLauncher(peer *Peer, pid int, method, url string) Response {
	if method == "" || url == "" {
		peer.Close()
		return Response{Code: CodeBadRequest, Error: "sign-launcher needs method and url"}
	}
	if !operatorRoute(s.Broker.URL.Raw(), method, url) {
		peer.Close()
		return Response{Code: CodeBadRequest, Error: s.operatorRouteRefusal(url)}
	}
	sess, _, refused := s.Registry.Signer(pid)
	if refused != nil {
		peer.Close()
		return Response{Code: CodeInSession, Error: fmt.Sprintf("%v; run machine and grant commands from your own shell", refused)}
	}
	if sess != nil {
		peer.Close()
		return Response{Code: CodeInSession, Error: fmt.Sprintf("pid %d is inside a registered machine session, which acts on itself alone; run machine and grant commands from your own shell", pid)}
	}
	if _, unknown := s.Registry.RootOrUnknown(pid); unknown != nil {
		peer.Close()
		return Response{Code: CodeInSession, Error: fmt.Sprintf("pid %d may be inside a registered machine session: %v; run machine and grant commands from your own shell", pid, unknown)}
	}
	if peer.PID() != pid {
		peer.Close()
		return Response{Code: CodeUnidentified, Error: "the peer no longer matches the identified pid"}
	}
	peer.Close()
	compact, cred, err := s.Broker.launcherProof(method, url)
	if errors.Is(err, errNoCredential) {
		return Response{Code: CodeNoCredential, Error: s.Broker.noCredentialText()}
	}
	if err != nil {
		return Response{Code: CodeSign, Error: err.Error()}
	}
	return Response{OK: true, Proof: compact, CredentialID: cred.id,
		MachineIdentity: s.Broker.Identity != nil, IdentityStopped: s.Broker.identityStopped.Load()}
}

func operatorRoute(broker, method, url string) bool {
	path, ok := strings.CutPrefix(url, broker)
	if !ok {
		return false
	}
	switch path {
	case "/v1/operator/machines", "/v1/operator/grants":
		return method == http.MethodGet
	}
	if name, ok := strings.CutPrefix(path, "/v1/operator/containers/"); ok {
		return method == http.MethodPut && pathSegment(name)
	}
	if method != http.MethodPost {
		return false
	}
	for _, list := range []string{"/v1/operator/machines/", "/v1/operator/grants/"} {
		if id, ok := strings.CutPrefix(path, list); ok {
			id, ok = strings.CutSuffix(id, "/revoke")
			return ok && pathSegment(id)
		}
	}
	return false
}

func (s *Server) operatorRouteRefusal(url string) string {
	failed := "the call's method and route are none of them"
	if !strings.HasPrefix(url, s.Broker.URL.Raw()) {
		failed = "the call is to another address than this helper's broker (AGENT_SECRETS_URL may name another broker than the helper serves)"
	}
	return fmt.Sprintf("sign-launcher signs only GET %[1]s/v1/operator/machines, POST %[1]s/v1/operator/machines/{id}/revoke, GET %[1]s/v1/operator/grants, POST %[1]s/v1/operator/grants/{id}/revoke and PUT %[1]s/v1/operator/containers/{name}; %[2]s (the call's method and URL are not printed: the URL can end in an id a person typed)", s.Broker.URL, failed)
}

func pathSegment(seg string) bool {
	if strings.ContainsAny(seg, "/?#") {
		return false
	}
	raw, err := neturl.PathUnescape(seg)
	return err == nil && raw != "" && raw != "." && raw != ".." && !strings.Contains(raw, "/")
}

func (s *Server) unregister(ctx context.Context, peer *Peer, pid int) Response {
	sess, resp, ok := s.resolveDescendant(peer, pid, fmt.Sprintf("pid %d is not inside a registered machine session", pid))
	if !ok {
		return resp
	}
	s.retire(ctx, sess, "unregistered")
	return Response{OK: true, RuntimeID: sess.RuntimeID()}
}

func (s *Server) sessions() Response {
	return Response{OK: true, Sessions: sessionInfos(s.Registry.List())}
}

func sessionInfos(list []*Session) []SessionInfo {
	infos := make([]SessionInfo, 0, len(list))
	for _, sess := range list {
		infos = append(infos, sess.Info())
	}
	return infos
}

var drainingResponse = Response{Code: CodeDraining, Error: "the helper is restarting; retry"}

const DrainEndedMessage = "drain ended by itself: no restart came within its bound; taking new sessions again"

func (s *Server) drain() Response {
	live, drain := s.Registry.Drain()
	infos := sessionInfos(live)
	if drain != 0 {
		bound := s.drainBound()
		s.Log.Info("draining: refusing new sessions until restart", "bound", bound)
		end := func() {
			if s.Registry.EndDrain(drain) {
				s.Log.Warn(DrainEndedMessage, "bound", bound)
			}
		}
		if arm := s.drainTimer.Load(); arm != nil {
			(*arm)(bound, end)
		} else {
			s.clock().AfterFunc(bound, end)
		}
	}
	return Response{OK: true, Sessions: infos}
}

func (s *Server) login(ctx context.Context) Response {
	code, err := s.Broker.Login(ctx, s.Hostname)
	if err != nil {
		if outcomeUnknown(err) {
			return loginUnknown(mayHaveReachedCause(err))
		}
		return Response{Code: CodeLoginFailed, Error: err.Error()}
	}
	ls := s.Broker.LoginStatus()
	return Response{OK: true, Code: code, LoginState: ls.State, VerificationURI: ls.VerificationURI}
}

func (s *Server) loginStatus() Response {
	ls := s.Broker.LoginStatus()
	resp := Response{OK: true, Code: ls.Code, LoginState: ls.State, LoginReason: ls.Reason, CredentialHeld: ls.CredentialHeld, LoginRefused: ls.Refused, CredentialDropped: ls.Dropped,
		MachineIdentity: s.Broker.Identity != nil, IdentityStopped: s.Broker.identityStopped.Load()}
	if !ls.CredentialExpiresAt.IsZero() {
		resp.CredentialExpiresAt = ls.CredentialExpiresAt.UTC().Format(time.RFC3339)
	}
	return resp
}

func (s *Server) cannotEnrollText() string {
	return "session cannot enroll: the helper holds no launcher credential; " + cipherclient.Hint(s.Broker.noCredentialFailure())
}

func (s *Server) lacksCredential(err error) bool {
	return errors.Is(err, errNoCredential) && !s.Broker.HasCredential()
}

func sessionHeld(err error) bool {
	var be *BrokerError
	return errors.As(err, &be) && be.Status == http.StatusForbidden && be.Code == "SESSION_HELD"
}

// finalRefusal is a refusal of the broker's that no retry of an enrollment changes
// (finalEnrollRefusal): the session's last error reads reason, and the helper logs its line once
// and asks no more for the session under the identity the broker refused (awaitRename).
type finalRefusal struct {
	broker                *BrokerError
	reason, cause, remedy string
}

// line is what the helper logs for the refusal of a session named sessionID ("" for none): the
// cause, how much more the helper asks, and the remedy. A session with no name yet asks again if
// it is named (awaitRename), so its line does not say that the helper asks no more.
func (r *finalRefusal) line(sessionID string) string {
	asks := "The helper asks no more for this session"
	if sessionID == "" {
		asks = "The helper asks again only if this session is named, and then under that name"
	}
	return r.cause + ". " + asks + r.remedy
}

func (r *finalRefusal) Error() string { return r.broker.Error() }

func (r *finalRefusal) Unwrap() []error { return []error{r.broker, errFinal} }

// finalEnrollRefusal reports whether err is a refusal the broker answers again on every ask, so
// that no retry of the enrollment changes it: a restricted member's machine login (403
// RESTRICTED_MEMBER_ENROLLS_NOTHING), and, until the session takes another, its name, which
// breaks the broker's rule for one (400 SESSION_INVALID) or opens the prefix of a person's pod
// (400 SESSION_RESERVED).
func finalEnrollRefusal(err error) (*finalRefusal, bool) {
	var be *BrokerError
	if !errors.As(err, &be) {
		return nil, false
	}
	switch {
	case be.Status == http.StatusForbidden && be.Code == "RESTRICTED_MEMBER_ENROLLS_NOTHING":
		return &finalRefusal{broker: be, reason: be.Error(),
			cause: "session cannot enroll: the broker refuses every enrollment under this machine login, whose person Dispatch calls a restricted member, and releases no secret to that person's agents"}, true
	case be.Status == http.StatusBadRequest && (be.Code == "SESSION_INVALID" || be.Code == "SESSION_RESERVED"):
		return &finalRefusal{broker: be, reason: be.Error() + "; " + sessionNameRemedy,
			cause: "session cannot enroll: the broker refuses this session's name, and refuses it again until the session takes another", remedy: "; " + sessionNameRemedy}, true
	}
	return nil, false
}

// sessionNameRemedy is what a session the broker refused by its name does instead of waiting.
const sessionNameRemedy = "start the session again under a session id the broker's rule takes: agent-secrets register --session-id <name> --exec -- <agent>"

const (
	heldRetryCap   = time.Hour
	heldChangePoll = 30 * time.Second
)

func (s *Server) signedIn() string {
	if s.Broker.SignIns == nil {
		return ""
	}
	person, thumbprint, err := s.Broker.SignIns.SignedIn()
	if err != nil {
		return "unreadable: " + err.Error()
	}
	return person + "\x00" + thumbprint
}

func (s *Server) awaitHeldChange(ctx context.Context, sess *Session, wait time.Duration, installed <-chan struct{}, signedIn string) {
	c := s.clock()
	until := c.NewTimer(wait)
	defer until.Stop()
	for {
		poll := c.NewTimer(heldChangePoll)
		select {
		case <-poll.C():
			if s.signedIn() == signedIn && s.Broker.CredentialInstalled() == installed {
				continue
			}
		case <-sess.wakeCh():
			sess.wakeEnroll()
		case <-until.C():
		case <-installed:
		case <-sess.stop:
		case <-ctx.Done():
		}
		poll.Stop()
		return
	}
}

type sessionHeldUnder struct {
	operator string
	err      error
}

func (e *sessionHeldUnder) Error() string { return e.err.Error() }

func (e *sessionHeldUnder) Unwrap() error { return e.err }

func heldPrincipal(err error) (string, bool) {
	var refusal *sessionHeldUnder
	switch {
	case !errors.As(err, &refusal):
		return "", false
	case refusal.operator != "":
		return "the person " + refusal.operator, true
	default:
		return "this machine", true
	}
}

func (s *Server) enrollSessionKey(ctx context.Context, runtimeID, thumbprint string, sessionID *string, projects []string) Response {
	if runtimeID == "" || thumbprint == "" {
		return Response{Code: CodeBadRequest, Error: "enroll-session-key needs runtime_id and thumbprint"}
	}
	id, lease, err := s.Broker.EnrollSessionKey(ctx, runtimeID, thumbprint, sessionID, projects)
	if err != nil {
		if s.lacksCredential(err) {
			s.Log.Error(s.cannotEnrollText(), "runtime_id", runtimeID, "why", s.Broker.noCredentialReason())
		}
		if outcomeUnknown(err) {
			return enrollUnknown(mayHaveReachedCause(err))
		}
		return Response{Code: CodeEnrollFailed, Error: err.Error()}
	}
	return Response{OK: true, EnrollmentID: id, LeaseExpires: lease.UTC().Format(time.RFC3339Nano)}
}

func (s *Server) unenrollSessionKey(ctx context.Context, enrollmentID string) Response {
	if enrollmentID == "" {
		return Response{Code: CodeBadRequest, Error: "unenroll-session-key needs enrollment_id"}
	}
	if err := s.Broker.Revoke(ctx, enrollmentID); err != nil {
		if outcomeUnknown(err) {
			return unenrollUnknown(mayHaveReachedCause(err))
		}
		return Response{Code: CodeUnenrollFailed, Error: err.Error()}
	}
	return Response{OK: true}
}

func enrollUnknown(cause string) Response {
	return Response{Code: CodeEnrollUnknown, Error: "the outcome is unknown: " + cause + "; the broker may have made the enrollment; run the same enroll again: it answers the enrollment the broker made, if there is one"}
}

func unenrollUnknown(cause string) Response {
	return Response{Code: CodeUnenrollUnknown, Error: "the outcome is unknown: " + cause + "; the broker may have revoked the enrollment; it is safe to run the same unenroll again"}
}

func loginUnknown(cause string) Response {
	return Response{Code: CodeLoginFailed, Error: "the outcome is unknown: " + cause + "; no confirmation code was shown, so nobody can approve this login; it is safe to log in again: " + cipherclient.Hint(cipherclient.FailureNoMachineLogin)}
}

func mayHaveReachedCause(err error) string {
	return "the request may have reached the broker, but the helper did not get its result (" + err.Error() + ")"
}

func (s *Server) adopt(ctx context.Context, sess *Session) {
	go s.enrollLoop(ctx, sess)
	go s.watchExit(ctx, sess)
}

var errFinal = errors.New("no retry can mend this")

var errRenamed = fmt.Errorf("the session was renamed while it was enrolling: %w", errFinal)

var errRetired = fmt.Errorf("the session ended before it enrolled: %w", errFinal)

var errRefused = fmt.Errorf("the broker will not honour this enrollment: %w", errFinal)

func retryUntilStop(ctx context.Context, c clock.Clock, stop <-chan struct{}, wake, alsoWake func() <-chan struct{}, attempts int, start, maxDelay time.Duration, onFail func(attempt int, err error, delay time.Duration, retrying bool), try func() error) bool {
	delay := start
	for attempt := 1; attempts <= 0 || attempt <= attempts; attempt++ {
		var woken, alsoWoken <-chan struct{}
		if wake != nil {
			woken = wake()
		}
		if alsoWake != nil {
			alsoWoken = alsoWake()
		}
		err := try()
		if err == nil {
			return true
		}
		if errors.Is(err, errFinal) {
			onFail(attempt, err, 0, false)
			return false
		}
		retrying := attempts <= 0 || attempt < attempts
		onFail(attempt, err, delay, retrying)
		if !retrying {
			return false
		}
		select {
		case <-c.After(delay):
			delay = min(delay*2, maxDelay)
		case <-woken:
			delay = start
		case <-alsoWoken:
			delay = start
		case <-stop:
			return false
		case <-ctx.Done():
			return false
		}
	}
	return false
}

// enrollLoop enrolls sess and keeps its enrollment renewed until the session retires or ctx ends.
// Each pass reads the session's identity once and starts with no enrollment left to revoke: the
// pass revokes one first and reads again. Session.rename brings a new name and the enrollments
// it must revoke first in one step, so an enroll attempt that finds the pass's generation still
// holds has nothing left to revoke, and one that finds it moved starts a new pass.
func (s *Server) enrollLoop(ctx context.Context, sess *Session) {
	for {
		pass := sess.identity()
		if pass.LapsedID != "" {
			if !s.revokeLapsed(ctx, sess, pass.LapsedID) {
				return
			}
			sess.clearLapsedIf(pass.LapsedID)
			continue
		}
		if sess.retired() {
			return
		}
		if pass.EnrollmentID != "" && !pass.Confirmed {
			lease, outcome := s.confirmInherited(ctx, sess, pass)
			switch outcome {
			case confirmStopped:
				return
			case confirmMoved:
				continue
			case confirmKept:
				if !sess.setEnrolledAt(pass.EnrollmentID, pass.Generation) {
					continue
				}
				s.save()
				s.Log.Info("session kept the enrollment its record held; the broker still honours it",
					"runtime_id", pass.RuntimeID, "enrollment_id", pass.EnrollmentID)
				if !s.renewLoop(ctx, sess, lease, pass.Generation) {
					return
				}
				continue
			}
		}
		var id string
		var lease time.Time
		refused := false
		heldAs := ""
		heldDelay := time.Second
		var installed <-chan struct{}
		signedIn := ""
		enrolled := retryUntilStop(ctx, s.clock(), sess.stop, s.Broker.CredentialInstalled, sess.wakeCh, 0, time.Second, time.Minute, func(attempt int, err error, delay time.Duration, retrying bool) {
			if errors.Is(err, errRenamed) || errors.Is(err, errRetired) {
				return
			}
			var refusal *finalRefusal
			if errors.As(err, &refusal) {
				if !sess.refuseAt(refusal.reason, pass.Generation) {
					return
				}
				refused = true
				s.save()
				s.Log.Error(refusal.line(pass.SessionID), "runtime_id", pass.RuntimeID, "session_id", pass.SessionID, "code", refusal.broker.Code, "error", refusal.broker)
				return
			}
			sess.setError(err.Error())
			if principal, held := heldPrincipal(err); held {
				if principal != heldAs {
					heldAs, heldDelay = principal, time.Second
					s.Log.Error("session cannot enroll yet: the broker holds this session name for another principal, so it refuses the authority this box enrols under. This session signs nothing until it enrols; the person who holds the name signing in on this box (agent-secrets login) makes the next attempt theirs, and that one enrols, within two minutes of the sign-in",
						"runtime_id", sess.RuntimeID(), "session_id", sess.SessionID(), "held_by_other", true, "enrolling_as", principal, "in", heldDelay, "error", err)
				} else if heldDelay != heldRetryCap {
					heldDelay = heldRetryCap
					s.Log.Warn("session still cannot enroll: the broker refused this session name again under the same principal, so the helper asks again only when this box's machine login or sign-in changes, when the session is renamed, or an hour after it last asked",
						"runtime_id", sess.RuntimeID(), "session_id", sess.SessionID(), "enrolling_as", principal, "in", heldDelay)
				}
				if rest := heldDelay - delay; rest > 0 {
					s.awaitHeldChange(ctx, sess, rest, installed, signedIn)
				}
				return
			}
			if s.lacksCredential(err) {
				s.Log.Error(s.cannotEnrollText(), "runtime_id", sess.RuntimeID(), "why", s.Broker.noCredentialReason(), "in", delay)
				return
			}
			s.Log.Warn("enroll failed; retrying", "runtime_id", sess.RuntimeID(), "error", err, "in", delay)
		}, func() error {
			if sess.retired() {
				return errRetired
			}
			cur := sess.identity()
			if cur.Generation != pass.Generation {
				return errRenamed
			}
			var err error
			installed, signedIn = s.Broker.CredentialInstalled(), s.signedIn()
			id, lease, err = s.Broker.EnrollIdentity(ctx, cur)
			if refusal, final := finalEnrollRefusal(err); final {
				return refusal
			}
			return err
		})
		if !enrolled {
			if !awaitRename(ctx, sess, pass.Generation) {
				return
			}
			if refused {
				s.Log.Info("this session was named after the broker refused its old identity; enrolling it under its new name", "runtime_id", sess.RuntimeID())
			} else {
				s.Log.Info("this session was named while it was enrolling; starting again under its new name", "runtime_id", sess.RuntimeID())
			}
			continue
		}
		if !sess.setEnrolledAt(id, pass.Generation) {
			s.Log.Info("an enrollment arrived for a name this session no longer has; enrolling again under its new one",
				"runtime_id", sess.RuntimeID(), "enrollment_id", id)
			if !sess.adoptLapsed(id) {
				s.goRevoke(ctx, id)
			}
			continue
		}
		s.save()
		s.Log.Info("session enrolled", "runtime_id", sess.RuntimeID(), "enrollment_id", id)
		if !s.renewLoop(ctx, sess, lease, pass.Generation) {
			return
		}
	}
}

// awaitRename waits until the session is named past generation (Session.rename), and reports
// whether it was. An enroll pass at generation that ended without an enrollment calls it, whatever
// ended it: a rename during the pass has moved the generation already, so it answers at once; a
// refusal for good answers the identity the session asked under, so the session waits for a new
// name to enroll under. A session that retired, or a ctx that ended, makes it report false, even
// where the session was also named: no other pass runs for a session that has ended, and the
// retire keeps or revokes what the session holds (Server.retire). It reads the generation before
// it looks whether the session or ctx has ended, so an end that comes while it waits for that
// read makes it report false too.
func awaitRename(ctx context.Context, sess *Session, generation uint64) bool {
	for {
		moved := sess.identity().Generation != generation
		select {
		case <-sess.stop:
			return false
		case <-ctx.Done():
			return false
		default:
		}
		if moved {
			return true
		}
		select {
		case <-sess.wakeCh():
		case <-sess.stop:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

type confirmation int

const (
	confirmStopped confirmation = iota
	confirmKept
	confirmRefused
	confirmMoved
)

const DefaultFirstConfirmBound = 3 * time.Second

// confirmInherited proves that the broker still honours the enrollment an inherited identity
// arrived holding, by renewing it with that identity's own retained key.
//
// Only the broker ANSWERING and refusing means the row is no longer this session's, and only
// that justifies enrolling afresh: an enroll is matched on (launcher credential, runtime id), so
// a machine that has logged in again is handed a NEW enrollment, and the pending requests and
// grants of the one the session came back for end with it. A renew that did not reach the
// broker, or that the broker could not answer, says nothing about the row — so it is retried
// with the enroll's own backoff rather than read as a refusal. A single blip between a record
// and the broker must not cost the session the grants that record exists to keep.
//
// Every attempt that ends in an error ANSWERS the register that is waiting for this
// confirmation, though, whether the broker refused the row or never answered at all
// (Session.settleConfirm): the retry above lasts as long as the outage does, and a wait is for
// one attempt and not for the retries that follow it, the rule Session.confirmSettled states.
// The generation and enrollment-id guards make the call a no-op for a session that has been
// renamed under the renew, which is what errRenamed asks for: that register is waiting on the
// identity it has now, not on this one.
//
// The first attempt's renew runs under a bound of its own, DefaultFirstConfirmBound on the
// server's clock; every attempt after it runs under ctx alone, since only the first can have a
// register waiting on it. The bound expiring IS the "did not reach the broker" answer above:
// renewIdentity fails with its context's deadline, which is no ENROLLMENT_NOT_LIVE, so the failure
// settles the waiting register (Session.settleConfirm) and this loop retries on its own schedule,
// exactly as it does for a 503.
func (s *Server) confirmInherited(ctx context.Context, sess *Session, pass identity) (time.Time, confirmation) {
	var lease time.Time
	outcome := confirmStopped
	first := true
	kept := retryUntilStop(ctx, s.clock(), sess.stop, s.Broker.CredentialInstalled, nil, 0, time.Second, time.Minute, func(attempt int, err error, delay time.Duration, retrying bool) {
		sess.settleConfirm(pass.EnrollmentID, pass.Generation)
		switch {
		case errors.Is(err, errRenamed):
			outcome = confirmMoved
		case errors.Is(err, errRefused):
			outcome = confirmRefused
			s.Log.Info("the broker will not honour the enrollment this session's record held; the helper enrolls the session afresh if it has not ended",
				"runtime_id", pass.RuntimeID, "enrollment_id", pass.EnrollmentID, "error", err)
		default:
			s.Log.Warn("the renew that would keep the enrollment this session's record held did not reach the broker; retrying",
				"runtime_id", pass.RuntimeID, "enrollment_id", pass.EnrollmentID, "error", err, "in", delay)
		}
	}, func() error {
		if cur := sess.identity(); cur.Generation != pass.Generation || cur.EnrollmentID != pass.EnrollmentID {
			return errRenamed
		}
		renewCtx := ctx
		if first {
			first = false
			bounded, cancel := s.clock().WithTimeout(ctx, DefaultFirstConfirmBound)
			defer cancel()
			renewCtx = bounded
		}
		next, err := s.Broker.renewIdentity(renewCtx, pass)
		if err != nil {
			if _, ended := enrollmentNotLive(err); ended {
				return fmt.Errorf("%w (%w)", errRefused, err)
			}
			return err
		}
		lease = next
		return nil
	})
	if kept {
		return lease, confirmKept
	}
	return time.Time{}, outcome
}

func enrollmentNotLive(err error) (string, bool) {
	var be *BrokerError
	if !errors.As(err, &be) {
		return "", false
	}
	if be.Code == "ENROLLMENT_NOT_LIVE" || (be.Code == "PROOF_INVALID" && be.says("not live")) {
		return be.Code, true
	}
	return be.Code, false
}

func (s *Server) renewLoop(ctx context.Context, sess *Session, lease time.Time, generation uint64) bool {
	c := s.clock()
	for {
		interval := leasetime.HelperRenewAfter(lease.Sub(c.Now()), s.MinRenew)
		select {
		case <-c.After(interval):
		case <-sess.wakeCh():
			if sess.identity().Generation == generation {
				continue
			}
			return true
		case <-sess.stop:
			return false
		case <-ctx.Done():
			return false
		}
		next, renewed, err := s.Broker.Renew(ctx, sess)
		if code, ended := enrollmentNotLive(err); ended {
			id, applied := sess.markLapsedAt(renewed, "the broker refused this session's renew ("+code+"); enrolling again")
			if !applied {
				s.Log.Info("a renew was refused for an enrollment this session no longer holds; leaving its current one alone",
					"runtime_id", sess.RuntimeID(), "code", code, "enrollment_id", renewed.EnrollmentID)
				return true
			}
			s.Log.Warn("renew refused; revoking the lapsed enrollment before enrolling again", "runtime_id", sess.RuntimeID(), "code", code, "enrollment_id", id)
			return true
		}
		if err != nil {
			s.Log.Warn("renew failed; keeping the current lease", "runtime_id", sess.RuntimeID(), "error", err)
			continue
		}
		lease = next
	}
}

func (s *Server) revokeLapsed(ctx context.Context, sess *Session, id string) bool {
	revoked := retryUntilStop(ctx, s.clock(), sess.stop, s.Broker.CredentialInstalled, nil, 0, time.Second, time.Minute, func(attempt int, err error, delay time.Duration, retrying bool) {
		if s.lacksCredential(err) {
			s.Log.Error("session cannot enroll: revoking its lapsed enrollment first needs a launcher credential, and the helper holds none; "+cipherclient.Hint(s.Broker.noCredentialFailure()),
				"runtime_id", sess.RuntimeID(), "enrollment_id", id, "why", s.Broker.noCredentialReason(), "in", delay)
			return
		}
		s.Log.Warn("revoking the lapsed enrollment failed; retrying", "runtime_id", sess.RuntimeID(), "enrollment_id", id, "error", err, "in", delay)
	}, func() error { return s.revokeOnce(ctx, id) })
	if !revoked && ctx.Err() == nil {
		s.goRevoke(ctx, id)
	}
	return revoked
}

func (s *Server) revokeOnce(ctx context.Context, id string) error {
	err := s.Broker.Revoke(ctx, id)
	var be *BrokerError
	if errors.As(err, &be) && be.Status == http.StatusForbidden &&
		(be.Code == "OPERATOR_MISMATCH" || be.Code == "NOT_ENROLLING_CREDENTIAL") {
		s.Log.Warn("the enrollment belongs to another launcher credential; leaving it to its lease",
			"enrollment_id", id, "code", be.Code)
		return nil
	}
	return err
}

func (s *Server) watchExit(ctx context.Context, sess *Session) {
	if sess.peer == nil {
		return
	}
	defer sess.peer.Close()
	if !sess.peer.WaitExit(sess.stop) {
		return
	}
	s.retire(ctx, sess, "process exited")
}

const DefaultDormantGrace = 3 * time.Minute

func (s *Server) SetDormantGrace(d time.Duration) { s.dormantGraceNS.Store(int64(d)) }

func (s *Server) dormantGrace() time.Duration {
	if ns := s.dormantGraceNS.Load(); ns > 0 {
		return time.Duration(ns)
	}
	return DefaultDormantGrace
}

func (s *Server) SetDrainBound(d time.Duration) { s.drainBoundNS.Store(int64(d)) }

func (s *Server) drainBound() time.Duration {
	if ns := s.drainBoundNS.Load(); ns > 0 {
		return time.Duration(ns)
	}
	return DefaultDrainBound
}

func (s *Server) setDrainTimer(arm func(bound time.Duration, end func())) {
	if arm == nil {
		s.drainTimer.Store(nil)
		return
	}
	s.drainTimer.Store(&arm)
}

func (s *Server) retire(ctx context.Context, sess *Session, why string) {
	var cur identity
	park := s.dormantRecord(sess)
	retired := s.Registry.Retire(sess, func(read identity) (Record, bool) {
		cur = read
		return park(read)
	})
	if !retired {
		return
	}
	s.save()
	if cur.SessionID != "" {
		s.Log.Info("session retired; its identity is kept for it to come back to", "runtime_id", cur.RuntimeID, "why", why, "for", s.dormantGrace())
		return
	}
	for _, id := range nonEmpty(cur.EnrollmentID, cur.LapsedID) {
		s.goRevoke(ctx, id)
	}
	s.Log.Info("session retired", "runtime_id", cur.RuntimeID, "why", why)
}

func (s *Server) SweepDormant(ctx context.Context) {
	taken := s.Registry.ExpiredDormant(s.clock().Now().Add(-s.dormantGrace()))
	if len(taken) == 0 {
		return
	}
	changed := false
	for _, t := range taken {
		rec := t.Record
		if t.HadKey {
			s.Log.Info("a session did not come back; ending its enrollment", "runtime_id", rec.RuntimeID, "session_id", rec.SessionID, "enrollment_ids", rec.enrollments())
			changed = true
		}
		s.goCounted(func() { s.endDormant(ctx, rec, t.HadKey) })
	}
	if changed {
		s.save()
	}
}

func (s *Server) endDormant(ctx context.Context, rec Record, first bool) {
	var revoked []string
	for _, id := range rec.enrollments() {
		var ok bool
		if first {
			ok = s.tryRevoke(ctx, id, "revoke failed; the next dormant sweep tries again")
		} else {
			ok = s.revokeOnce(ctx, id) == nil
			if ok {
				s.Log.Info("a dormant sweep's retry revoked an enrollment", "runtime_id", rec.RuntimeID, "session_id", rec.SessionID, "enrollment_id", id)
			}
		}
		if ok {
			revoked = append(revoked, id)
		}
	}
	if s.Registry.EndedDormant(rec.SessionID, revoked) {
		s.save()
	}
}

func (s *Server) goRevoke(ctx context.Context, id string) {
	s.goCounted(func() { s.revoke(ctx, id) })
}

func (s *Server) goCounted(work func()) {
	s.revokesMu.Lock()
	if s.revokesInFlight == 0 {
		s.revokesIdle = make(chan struct{})
	}
	s.revokesInFlight++
	s.revokesMu.Unlock()
	go func() {
		defer func() {
			s.revokesMu.Lock()
			if s.revokesInFlight--; s.revokesInFlight == 0 {
				close(s.revokesIdle)
			}
			s.revokesMu.Unlock()
		}()
		work()
	}()
}

func (s *Server) SweepLoop(ctx context.Context, every time.Duration) {
	ticks := clock.NewTicker(s.clock(), every, false)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			if ctx.Err() != nil {
				return
			}
			ticks.Took()
			s.SweepDormant(ctx)
			ticks.Next()
		}
	}
}

func (s *Server) revoke(ctx context.Context, id string) {
	s.tryRevoke(ctx, id, "revoke failed; the lease lapses on its own")
}

func (s *Server) tryRevoke(ctx context.Context, id, gaveUp string) bool {
	return retryUntilStop(ctx, s.clock(), nil, nil, nil, 3, 2*time.Second, 2*time.Second, func(attempt int, err error, delay time.Duration, retrying bool) {
		if !retrying {
			s.Log.Warn(gaveUp, "enrollment_id", id, "error", err)
		}
	}, func() error { return s.revokeOnce(ctx, id) })
}

func (s *Server) save() {
	if err := s.Registry.Save(); err != nil {
		s.Log.Error("saving session records", "error", err)
	}
}

func (s *Server) Recover(ctx context.Context) {
	recs, err := LoadRecords(s.Registry.path)
	if err != nil {
		s.Log.Error("reading recorded sessions", "error", err)
		return
	}
	s.Registry.LoadDormant(recs)
	for _, rec := range recs {
		if rec.GoneAt != nil {
			continue
		}
		var peer *Peer
		alive := s.Registry.SameBoot(rec)
		if alive {
			peer, err = PinPID(rec.PID)
			alive = err == nil && peer.PID() == rec.PID
		}
		if alive {
			ticks, err := StartTicks(rec.PID)
			alive = err == nil && ticks == rec.StartTicks
		}
		if !alive {
			if peer != nil {
				peer.Close()
			}
			gone := s.clock().Now()
			rec.GoneAt = &gone
			if s.Registry.Park(rec) {
				s.Log.Info("recorded session is gone; its identity is kept for it to come back to", "runtime_id", rec.RuntimeID, "session_id", rec.SessionID, "for", s.dormantGrace())
				continue
			}
			s.Log.Info("recorded session is gone", "runtime_id", rec.RuntimeID)
			for _, id := range rec.enrollments() {
				s.goRevoke(ctx, id)
			}
			continue
		}
		key, err := rec.PrivateKey()
		if err != nil {
			s.Log.Warn("the recorded key of a live session could not be read; it is re-pinned with a fresh one and its previous grants are revoked", "runtime_id", rec.RuntimeID, "error", err)
			key = nil
		}
		sess, err := newSession(rec.PID, rec.StartTicks, rec.RuntimeID, rec.SessionID, key, peer)
		if err != nil {
			peer.Close()
			s.Log.Error("key generation", "runtime_id", rec.RuntimeID, "error", err)
			continue
		}
		sess.projects = rec.Projects
		if key != nil {
			if rec.EnrollmentID != "" {
				sess.inherit(rec.EnrollmentID)
			}
			orphans := takeLapsed(sess, nonEmpty(rec.LapsedEnrollmentID), false)
			s.Registry.Add(sess)
			s.Log.Info("session re-pinned after a restart with the key it had; it keeps its enrollment", "runtime_id", rec.RuntimeID, "enrollment_id", rec.EnrollmentID)
			s.adopt(ctx, sess)
			for _, id := range orphans {
				s.goRevoke(ctx, id)
			}
			continue
		}
		for _, id := range takeLapsed(sess, rec.enrollments(), rec.EnrollmentID != "") {
			s.goRevoke(ctx, id)
		}
		s.Registry.Add(sess)
		s.Log.Warn("session re-pinned after a restart with a fresh key; its previous grants are revoked", "runtime_id", rec.RuntimeID)
		s.adopt(ctx, sess)
	}
	s.save()
}
