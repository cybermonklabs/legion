package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/redact"
)

const oldSessionsCommand = "old-sessions"

func oldSessions(ctx context.Context, stdout, stderr io.Writer) int {
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", oldSessionsCommand, err)
		return 2
	}
	database := "BROKER_DATABASE_URL " + redact.URL(cfg.DatabaseURL)
	st, err := openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: %v\n", oldSessionsCommand, database, err)
		return exitUnknown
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
