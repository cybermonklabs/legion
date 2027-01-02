package singlenodetest_test

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/calloutinventory"
	"github.com/sjawhar/envoy/testnatscallout"
)

// signIn answers each sign-in at the setup's hub in place of the login program, with the keys that init
// made. It knows the tokens that it gave out, and no others.
type signIn struct {
	hub string
	log *logtest.Buffer

	mu       sync.Mutex
	accounts map[string]identity.Caller
}

func startSignIn(t *testing.T, hub, keys, services string) *signIn {
	t.Helper()
	listed, err := config.ParseNATSServices(services, identityboot.Settings{})
	require.NoError(t, err)
	protected, err := calloutinventory.Of(listed, nil)
	require.NoError(t, err)
	s := &signIn{hub: hub, log: &logtest.Buffer{}, accounts: map[string]identity.Caller{}}
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: []string{hub}, Services: listed, Protected: protected,
		SeedFile: filepath.Join(keys, "login.seed"), IssuerSeedFile: filepath.Join(keys, "issuer.seed"), XKeySeedFile: filepath.Join(keys, "xkey.seed"),
	}, natscallout.Deps{ServiceToken: s.verify, Log: slog.New(slog.NewTextHandler(s.log, nil)), Metrics: natscallout.NewMetrics(metrics.New())})
	require.NoError(t, err)
	t.Cleanup(service.Close)
	require.NoError(t, service.Ready(testnats.Context(t)), "%s", s.log)
	return s
}

func (s *signIn) verify(_ context.Context, token string) (identity.Caller, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	caller, known := s.accounts[token]
	if !known {
		return identity.Caller{}, errors.New("a token that the test did not give out")
	}
	return caller, nil
}

// token gives out a token of the service named name, an hour long.
func (s *signIn) token(t *testing.T, name string) string {
	t.Helper()
	account, now := "system:serviceaccount:envoy:"+name, time.Now().Truncate(time.Second)
	token, _ := testnatscallout.ServiceToken(t, account, now)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accounts[token] = identity.Caller{Account: identity.Account{Kind: "kubernetes", Address: account}, IssuedAt: now, Expiry: now.Add(time.Hour)}
	return token
}
