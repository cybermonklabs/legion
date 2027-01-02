package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
)

const oldSessionsCommand = "old-sessions"

func oldSessions(ctx context.Context, stdout, stderr io.Writer) int {
	st, database, code := commandStore(ctx, oldSessionsCommand, stderr)
	if st == nil {
		return code
	}
	defer st.Close()
	old, err := oauthstore.New(st.Pool).CountOldSessions(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: %v\n", oldSessionsCommand, database, err)
		return exitUnknown
	}
	fmt.Fprintf(stdout, "old sessions: %d\n", old.Sessions)
	fmt.Fprintf(stdout, "no principal: %d\n", old.NoPrincipal)
	fmt.Fprintf(stdout, "several principals, each counted below: %d\n", old.SeveralPrincipals)
	for _, kind := range []struct {
		name string
		kind oauthstore.PrincipalKind
	}{
		{"person", oauthstore.KindPerson},
		{"Dispatch sign-in", oauthstore.KindSignIn},
		{"machine", oauthstore.KindMachine},
		{"workflow", oauthstore.KindWorkflow},
		{"other", oauthstore.KindOther},
		{"service account", oauthstore.KindPod},
	} {
		fmt.Fprintf(stdout, "%s: %d\n", kind.name, old.ByKind[kind.kind])
	}
	for _, account := range slices.Sorted(maps.Keys(old.ByAccount)) {
		fmt.Fprintf(stdout, "  %s: %d\n", account, old.ByAccount[account])
	}
	return 0
}
