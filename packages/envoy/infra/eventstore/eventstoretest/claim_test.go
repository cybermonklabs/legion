//go:build linux && !android

package eventstoretest_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/eventstore/eventstoretest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASecondClaimantOfTheKeeperAddressesWaitsForTheFirst(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "claims")
	first, err := eventstoretest.ClaimKeeperHosts(t.Context(), dir, os.Getpid(), nil)
	require.NoError(t, err)
	waited := make(chan int, 1)
	claimed := make(chan error, 1)
	var second func()
	go func() {
		release, err := eventstoretest.ClaimKeeperHosts(t.Context(), dir, os.Getppid(), func(_ string, holder int) { waited <- holder })
		second = release
		claimed <- err
	}()
	require.Equal(t, os.Getpid(), testwait.Receive(t, "the second claimant to name the process it waits for", waited))
	select {
	case err := <-claimed:
		t.Fatalf("the second claimant returned while the first held every address: %v", err)
	default:
	}
	first()
	require.NoError(t, testwait.Receive(t, "the second claimant to claim once the first released", claimed))
	second()

	held, err := eventstoretest.ClaimKeeperHosts(t.Context(), dir, os.Getpid(), nil)
	require.NoError(t, err)
	defer held()
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = eventstoretest.ClaimKeeperHosts(ended, dir, os.Getppid(), nil)
	require.ErrorContains(t, err, "is still held by process "+strconv.Itoa(os.Getpid()))
	require.ErrorIs(t, err, context.Canceled)
}
