package oauthstore_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each registration of a session's name waits while another transaction gives the same name to somebody.
func TestTheRegistrationsOfANameTakeTurns(t *testing.T) {
	t.Parallel()
	const session = "example-session"
	for name, register := range map[string]func(*testing.T, *oauthstore.Store) error{
		"a pod's": func(t *testing.T, s *oauthstore.Store) error {
			_, err := s.RegisterPodSession(t.Context(), "example-registrar", serviceends.Origin{}, oauthstore.PodEvidence{Account: "example-account"}, "example-pod", session, "", 0)
			return err
		},
		"a pane's": func(t *testing.T, s *oauthstore.Store) error {
			_, err := s.RegisterPaneSession(t.Context(), oauthstore.PaneRegistrant{Machine: "example-machine", Person: "ada@example.com"}, session, "example-thumbprint", 1)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, pool := newStore(t)
			ctx := testwait.Context(t)
			giving, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = giving.Rollback(ctx) }()
			if err := s.LockSessionName(oauthstore.WithTx(ctx, giving), session); err != nil {
				t.Fatal(err)
			}
			registered := make(chan error, 1)
			go func() { registered <- register(t, s) }()
			storetest.AwaitLockWaiters(t, pool, giving, 1)
			if err := giving.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the registration to end", registered); err != nil {
				t.Errorf("the registration once the name's turn came: %v", err)
			}
		})
	}
}
