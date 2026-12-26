package api

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"strings"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/oidc"
)

// WorkerTLSConfig names one projected worker identity and a separate chat credential source.
// Neither the public API verifier nor any server model credential belongs here.
type WorkerTLSConfig struct {
	Issuer    string
	Audience  string
	Namespace string
	Account   string
	ChatToken func(context.Context) (string, error)
}

type privateWorker struct {
	verifier                  *oidc.LazyVerifier
	issuer, audience, subject string
	chatToken                 func(context.Context) (string, error)
}

func (s *server) listenWorkerTLS(listener net.Listener, cert tls.Certificate, cfg WorkerTLSConfig) (*AgentListener, error) {
	if cfg.Issuer == "" || cfg.Audience == "" || cfg.Namespace == "" || cfg.Account == "" ||
		strings.ContainsAny(cfg.Namespace+cfg.Account, ":/ \t\r\n") || cfg.ChatToken == nil {
		return nil, errors.New("the private worker listener needs an issuer, audience, namespace, account and scoped chat credential source")
	}
	if err := oidc.IssuerRefusal("DISPATCH_AGENT_OIDC_ISSUER", cfg.Issuer); err != nil {
		return nil, err
	}
	if len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		return nil, errors.New("the private worker listener needs a TLS certificate and key")
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(s.lifetime))
	a := &AgentListener{s: s, listener: tls.NewListener(listener, &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
	}), ctx: ctx, cancel: cancel, closed: make(chan struct{}), slots: make(chan struct{}, goingCallSlots),
		private: &privateWorker{
			verifier: oidc.NewLazyVerifier(cfg.Issuer, cfg.Audience), issuer: cfg.Issuer, audience: cfg.Audience,
			subject: "system:serviceaccount:" + cfg.Namespace + ":" + cfg.Account, chatToken: cfg.ChatToken,
		},
	}
	go a.accept()
	return a, nil
}

func (p *privateWorker) verify(ctx context.Context, token string) bool {
	if token == "" {
		return false
	}
	claims, err := p.verifier.Verify(ctx, token)
	return err == nil && claims.Issuer == p.issuer && claims.Subject == p.subject &&
		len(claims.Audience) == 1 && claims.Audience[0] == p.audience
}

func (a *AgentListener) chat(ctx context.Context, req agentwire.Lease) (agentwire.ChatAnswer, *agentwire.Error) {
	if a.private == nil {
		return agentwire.ChatAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "chat authorization requires the private worker endpoint")
	}
	leased := req.Run != "" || req.LeaseToken != ""
	authority := agentwire.CallRequest{Run: req.Run, LeaseToken: req.LeaseToken}
	if leased {
		if refusal := goingRunID(req.Run, req.LeaseToken); refusal != nil {
			return agentwire.ChatAnswer{}, refusal
		}
		if _, refusal := a.authorizeWorker(ctx, authority); refusal != nil {
			return agentwire.ChatAnswer{}, refusal
		}
	}
	token, err := a.private.chatToken(ctx)
	if err != nil || token == "" {
		return agentwire.ChatAnswer{}, goingAgentRefusal(agentwire.CodeCallFailed, "the worker chat credential is unavailable")
	}
	if leased {
		if _, refusal := a.authorizeWorker(ctx, authority); refusal != nil {
			return agentwire.ChatAnswer{}, refusal
		}
	}
	return agentwire.ChatAnswer{Token: token}, nil
}
