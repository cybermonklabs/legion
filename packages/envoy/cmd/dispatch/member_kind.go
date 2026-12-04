package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const memberKindUsage = "usage: envoy-dispatch member-kind <email> <full|limited>"

// setMemberKind registers an email or changes its kind through the same write as the admin API.
func setMemberKind(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, memberKindUsage)
		return 2
	}
	email, err := access.PersonPrincipal(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "member-kind: %v\n", err)
		return 2
	}
	kind, err := access.ParseMemberKind(args[1])
	if err != nil {
		fmt.Fprintf(stderr, "member-kind: %v\n", err)
		return 2
	}
	database, ok := openMigrated(ctx, "member-kind", databaseURL, stderr)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	ctx = store.WithTransactionTracking(ctx)
	var member model.Member
	var changed bool
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var err error
		member, changed, err = access.SetMemberKind(ctx, tx, email, kind)
		return err
	}); err != nil {
		fmt.Fprintf(stderr, "member-kind: %v\n", err)
		if errors.Is(err, access.ErrMemberOwns) {
			return 2
		}
		return 1
	}
	if !changed {
		fmt.Fprintf(stdout, "member-kind: %s is already %s; nothing written\n", member.Email, member.MemberKind)
		return 0
	}
	fmt.Fprintf(stdout, "member-kind: set %s to %s\n", member.Email, member.MemberKind)
	return 0
}
