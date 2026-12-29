package main

import (
	"context"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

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
