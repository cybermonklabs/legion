package main

import (
	"context"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

// forgetHostedDomains runs `envoy-dispatch forget-hosted-domains`, the step of an intended change
// of the Workspace's domain that the boot's refusal names (checkSignInDomain): it clears every
// hosted domain people records (peoplestore.ForgetHostedDomains) and prints how many rows recorded one.
// The operator runs it with every Dispatch process stopped, once Google gives the new hd, so no
// process records the old domain again before each starts with the new one. It reads and writes
// no document, so it installs no block schema (openMigratedWithoutBlockSchema). It exits 0 once the
// domains are cleared, 2 on any argument, and 1 when the database cannot be opened or written.
func forgetHostedDomains(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintf(stderr, "forget-hosted-domains: unexpected argument %q; it takes none\n", args[0])
		return 2
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "forget-hosted-domains", databaseURL, stderr)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	forgot, err := peoplestore.ForgetHostedDomains(ctx, database.Pool)
	if err != nil {
		fmt.Fprintf(stderr, "forget-hosted-domains: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "forget-hosted-domains: cleared the hosted domain of %d people rows; start every Dispatch process with the new DISPATCH_SIGNIN_DOMAIN\n", forgot)
	return 0
}
