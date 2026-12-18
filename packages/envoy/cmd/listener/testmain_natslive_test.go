//go:build natslive

package main

import (
	"context"
	"fmt"
	"os"

	cipherstoretest "github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg"
)

// The relay socket's live rows run the real broker (ciphertest), whose store skips a test where
// BROKER_TEST_DATABASE_URL names no server, and listener_natslive_test names none: it loads
// testpg's image instead, so the binary starts one Postgres of it for all its tests.
func init() { withPostgres = ownPostgres }

// ownPostgres runs run with BROKER_TEST_DATABASE_URL naming one Postgres container of testpg's
// (testpg.Start) where it is unset, and removes the container once run has returned; where it is
// set it starts nothing. It leaves DISPATCH_TEST_DATABASE_URL as it finds it: no test of this
// build reads Dispatch's store, so with that variable unset, as listener_natslive_test leaves it,
// Dispatch's storetest.Run makes no template.
func ownPostgres(run func() int) int {
	if os.Getenv(cipherstoretest.DatabaseURLEnv) != "" {
		return run()
	}
	server, err := testpg.Start(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "start a Postgres for %s: %v\n", cipherstoretest.DatabaseURLEnv, err)
		return 1
	}
	code := 1
	if err := os.Setenv(cipherstoretest.DatabaseURLEnv, server.URL); err != nil {
		fmt.Fprintln(os.Stderr, err)
	} else {
		code = run()
	}
	if err := server.Stop(); err != nil {
		fmt.Fprintf(os.Stderr, "remove the broker's Postgres container: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	return code
}
