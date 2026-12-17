package store_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// TestASlackLoginChainIsSeededOnceAndReplacedUnderItsLock: the first use of a chain stores its
// seed and reads it; a later use reads the stored chain, whatever seed it brings; what a use
// answers replaces the chain, nil leaves it, and a use that fails stores nothing and its error is
// the one returned. Another chain of the same source, and the same chain of another source, are
// rows of their own.
func TestASlackLoginChainIsSeededOnceAndReplacedUnderItsLock(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	read := func(source, chain string, seed []byte, answer []byte, fail error) []byte {
		t.Helper()
		var got []byte
		err := st.WithSlackLoginChain(ctx, source, chain, seed, func(sealed []byte) ([]byte, error) {
			got = bytes.Clone(sealed)
			return answer, fail
		})
		if !errors.Is(err, fail) {
			t.Fatalf("WithSlackLoginChain(%s, %s) = %v; want %v", source, chain, err, fail)
		}
		return got
	}
	if got := read("SLACK_LOGIN", "chain-a", []byte("seed-a"), nil, nil); string(got) != "seed-a" {
		t.Fatalf("the first use read %q; want the seed it stored", got)
	}
	if got := read("SLACK_LOGIN", "chain-a", []byte("seed-b"), []byte("refreshed"), nil); string(got) != "seed-a" {
		t.Fatalf("the second use read %q; want the stored chain, not its own seed", got)
	}
	refused := errors.New("Slack refused the refresh")
	if got := read("SLACK_LOGIN", "chain-a", []byte("seed-a"), []byte("never stored"), refused); string(got) != "refreshed" {
		t.Fatalf("the third use read %q; want what the second stored", got)
	}
	if got := read("SLACK_LOGIN", "chain-a", []byte("seed-a"), nil, nil); string(got) != "refreshed" {
		t.Fatalf("after a failed use the chain reads %q; want it as it was", got)
	}
	if got := read("SLACK_LOGIN", "chain-b", []byte("seed-c"), nil, nil); string(got) != "seed-c" {
		t.Fatalf("another chain of the source read %q; want its own seed", got)
	}
	if got := read("OTHER_LOGIN", "chain-a", []byte("seed-d"), nil, nil); string(got) != "seed-d" {
		t.Fatalf("the chain under another source read %q; want its own seed", got)
	}
}

// TestASlackLoginChainsUseWaitsForTheOneBeforeIt: while one use of a chain runs - as a refresh at
// Slack does - a second use of the same chain, on another connection as another broker process
// holds, waits on the chain's row and reads what the first stored once it commits; a use of
// another chain waits on nothing. Two broker pods therefore make one refresh between them.
func TestASlackLoginChainsUseWaitsForTheOneBeforeIt(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte) ([]byte, error) { return nil, nil }); err != nil {
		t.Fatalf("seed the chain: %v", err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte) ([]byte, error) {
			close(entered)
			<-release
			return []byte("first's refresh"), nil
		})
	}()
	select {
	case <-entered:
	case err := <-first:
		t.Fatalf("the first use ended before it read the chain: %v", err)
	}
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-b", []byte("seed-b"), func([]byte) ([]byte, error) { return nil, nil }); err != nil {
		t.Fatalf("a use of another chain while the first runs: %v", err)
	}
	second, secondEnded := make(chan []byte, 1), make(chan error, 1)
	go func() {
		secondEnded <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func(sealed []byte) ([]byte, error) {
			second <- bytes.Clone(sealed)
			return nil, nil
		})
	}()
	testwait.Until(t, "the second use to wait on the chain's row", func() (int, bool) {
		var waiting int
		if err := st.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("transactionid")).Scan(&waiting); err != nil {
			t.Fatalf("read the lock waiters: %v", err)
		}
		return waiting, waiting == 1
	})
	select {
	case got := <-second:
		t.Fatalf("the second use read %q while the first still ran; want it to wait", got)
	default:
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("the first use: %v", err)
	}
	if got := <-second; string(got) != "first's refresh" {
		t.Fatalf("the second use read %q; want what the first stored", got)
	}
	if err := <-secondEnded; err != nil {
		t.Fatalf("the second use: %v", err)
	}
}
