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

// setMemberKind registers an email or changes its kind through the same write as the admin API,
// writing limited-members to the bucket envoy_private_projects before it commits where the kind
// changes, as the server does (commandBucket).
func setMemberKind(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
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
	database, ok := openMigrated(ctx, "member-kind", env.get("DATABASE_URL"), stderr)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	bucket, closeBus, err := commandBucket("member-kind", env, database.Pool)
	if err != nil {
		fmt.Fprintf(stderr, "member-kind: %v\n", err)
		return 1
	}
	defer closeBus()
	ctx = store.WithTransactionTracking(ctx)
	var member model.Member
	var changed bool
	if err := access.WriteWithBucket(ctx, database.Pool.Begin, bucket, func(tx pgx.Tx, write *access.BucketWrite) error {
		var err error
		member, changed, err = access.SetMemberKind(ctx, tx, write, email, kind)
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
