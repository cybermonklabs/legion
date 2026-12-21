//go:build natslive

package main

import (
	"context"
	"fmt"
	"os"

	brokerstoretest "github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg"
)

// The relay rows of this build trade tokens with the real broker (relay_socket_live_test.go),
// whose store is a database of its own on the Postgres server BROKER_TEST_DATABASE_URL names
// (ciphertest.NewRig), and which skips a row where that variable is unset. init runs before
// TestMain.
func init() { withNatsliveServers = withBrokerServer }

// withBrokerServer runs run with BROKER_TEST_DATABASE_URL naming a Postgres server: the one it
// already names, or, where it is unset, as it is under Bazel, a container of testpg's image, by
// the tag its target loads it under (testpg.LoadedImage), started once for the binary and removed
// once run returns. Where that server cannot be started or removed the binary fails, so no broker
// row passes by skipping.
func withBrokerServer(run func() int) int {
	if os.Getenv(brokerstoretest.DatabaseURLEnv) != "" {
		return run()
	}
	image, err := testpg.LoadedImage()
	if err != nil {
		fmt.Fprintf(os.Stderr, "start the broker's Postgres: %v\n", err)
		return 1
	}
	server, err := testpg.StartContainer(context.Background(), image)
	if err != nil {
		fmt.Fprintf(os.Stderr, "start the broker's Postgres: %v\n", err)
		return 1
	}
	if err := os.Setenv(brokerstoretest.DatabaseURLEnv, server.URL); err != nil {
		fmt.Fprintf(os.Stderr, "name the broker's Postgres in %s: %v\n", brokerstoretest.DatabaseURLEnv, err)
		if err := server.Remove(); err != nil {
			fmt.Fprintf(os.Stderr, "remove the broker's Postgres %s: %v\n", server.ID, err)
		}
		return 1
	}
	code := run()
	if err := server.Remove(); err != nil {
		fmt.Fprintf(os.Stderr, "remove the broker's Postgres %s: %v\n", server.ID, err)
		if code == 0 {
			code = 1
		}
	}
	return code
}
