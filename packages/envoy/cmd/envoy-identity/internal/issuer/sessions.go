package issuer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
)

const (
	registrationPath  = "/v1/oauth/exchange/pod-sessions"
	registrarLifetime = 5 * time.Minute
	maxAnswer         = 64 << 10
	maxRequest        = 4 << 10
)

var thumbprintShape = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// SessionRequest is the body of POST /v1/session-token on the issuer's socket: the session id a
// client trades under now, and the RFC 7638 SHA-256 thumbprint of the key it proves.
type SessionRequest struct {
	Session    string `json:"session"`
	Thumbprint string `json:"thumbprint"`
}

// SessionAnswer is the issuer's answer to a SessionRequest it served: the session's pod token, of
// the exchange's audience, the pod it is bound to, and when it expires.
type SessionAnswer struct {
	Token     string    `json:"token"`
	PodUID    string    `json:"pod_uid"`
	ExpiresAt time.Time `json:"expires_at"`
}

type pair struct {
	session, thumbprint string
}

type sessions struct {
	issuer                                                                                *issuer
	client                                                                                *http.Client
	logf                                                                                  func(format string, args ...any)
	broker, registrar, registrarAudience, account, registrationAudience, exchangeAudience string

	mu   sync.Mutex
	pods map[pair]string
}

type peerKey struct{}

func withPeer(ctx context.Context, conn net.Conn) context.Context {
	unix, ok := conn.(*net.UnixConn)
	if !ok {
		return ctx
	}
	raw, err := unix.SyscallConn()
	if err != nil {
		return ctx
	}
	var cred *syscall.Ucred
	_ = raw.Control(func(fd uintptr) {
		cred, _ = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if cred == nil {
		return ctx
	}
	return context.WithValue(ctx, peerKey{}, fmt.Sprintf("uid %d (pid %d)", cred.Uid, cred.Pid))
}

func peerOf(ctx context.Context) string {
	if peer, ok := ctx.Value(peerKey{}).(string); ok {
		return peer
	}
	return "a caller of unknown uid"
}

func (s *sessions) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/session-token", func(w http.ResponseWriter, r *http.Request) {
		var req SessionRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			http.Error(w, "the body is not {\"session\", \"thumbprint\"}: "+err.Error(), http.StatusBadRequest)
			return
		}
		if req.Session == "" || !thumbprintShape.MatchString(req.Thumbprint) {
			http.Error(w, "name the session and the RFC 7638 SHA-256 thumbprint of its key (43 base64url characters)", http.StatusBadRequest)
			return
		}
		peer := peerOf(r.Context())
		podUID, made := s.pod(pair{req.Session, req.Thumbprint})
		bound := pod{name: "session-" + podUID, uid: podUID}
		status, refusal, err := s.register(r.Context(), bound, req.Session, req.Thumbprint)
		switch {
		case err != nil:
			s.logf("session %s for %s: the auth service did not register it: %v", req.Session, peer, err)
			http.Error(w, "the auth service did not register the session: "+err.Error(), http.StatusBadGateway)
			return
		case status != http.StatusOK:
			s.logf("session %s for %s: the auth service refused its registration: %d %s", req.Session, peer, status, refusal)
			http.Error(w, "the auth service refused the session's registration: "+refusal, status)
			return
		}
		token, err := s.issuer.mint(s.exchangeAudience, s.account, &bound)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		what := "its pod"
		if made {
			what = "a new pod"
		}
		s.logf("minted session %s's token for %s, %s %s", req.Session, peer, what, podUID)
		writeJSON(w, http.StatusOK, SessionAnswer{Token: token, PodUID: podUID, ExpiresAt: s.issuer.clock.Now().Add(s.issuer.lifetime).UTC()})
	})
	return mux
}

func (s *sessions) pod(p pair) (uid string, made bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if uid, ok := s.pods[p]; ok {
		return uid, false
	}
	uid = uuid.NewString()
	s.pods[p] = uid
	return uid, true
}

func (s *sessions) register(ctx context.Context, bound pod, session, thumbprint string) (int, string, error) {
	podToken, err := s.issuer.mintFor(s.registrationAudience, s.account, &bound, registrarLifetime)
	if err != nil {
		return 0, "", err
	}
	registrar, err := s.issuer.mintFor(s.registrarAudience, s.registrar, nil, registrarLifetime)
	if err != nil {
		return 0, "", err
	}
	body, err := json.Marshal(map[string]string{"pod_token": podToken, "session": session, "thumbprint": thumbprint})
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(s.broker, "/")+registrationPath, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+registrar)
	res, err := s.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = res.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return 0, "", fmt.Errorf("read the auth service's answer: %w", err)
	}
	return res.StatusCode, strings.TrimSpace(string(answer)), nil
}

func listenSocket(path string) (net.Listener, error) {
	info, err := os.Lstat(path)
	switch {
	case err == nil && info.Mode()&os.ModeSocket == 0:
		return nil, fmt.Errorf("%s is there and is no socket; the issuer replaces only a socket there", path)
	case err == nil:
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove the socket an earlier start left at %s: %w", path, err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	previous := syscall.Umask(0o117)
	listener, err := net.Listen("unix", path)
	syscall.Umask(previous)
	return listener, err
}
