package secrets

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

type lateStore struct {
	start time.Time
	tries []time.Duration
}

func (s *lateStore) Seal(context.Context, []byte, []byte) ([]byte, error) {
	s.tries = append(s.tries, time.Since(s.start))
	if len(s.tries) < 3 {
		return nil, errors.New("the sealer does not answer")
	}
	return nil, nil
}

func (s *lateStore) Open(context.Context, []byte, []byte) ([]byte, error) {
	return nil, errors.New("nothing is stored")
}

func (s *lateStore) InTx(context.Context, func(secretstore.Tx) error) error { return nil }

func TestALateSlackStoreTriesEveryTwoSeconds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &lateStore{start: time.Now()}
		m := &SlackLogin{Chains: store, Sealer: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		m.storeLater(nil, "SLACK_LOGIN", slackChainKey{source: "source", seed: slackDigest("seed")}, "claim", slackPair{})
		time.Sleep(time.Hour)
		synctest.Wait()
		if want := []time.Duration{2 * time.Second, 4 * time.Second, 6 * time.Second}; !slices.Equal(store.tries, want) {
			t.Fatalf("the late store of a refreshed pair tried after %v, want %v", store.tries, want)
		}
	})
}
