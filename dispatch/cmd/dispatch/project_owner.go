package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store/projectowners"
	"github.com/cybermonklabs/legion/dispatch/poolguard"
)

var projectOwnerActor = model.Actor{Kind: "system", ID: "envoy-dispatch project-owner"}

var projectOwnerFallbackActor = model.Actor{Kind: "system", ID: "DISPATCH_PROJECT_OWNER_FALLBACK"}

func giveOwnerlessProject(broker *events.Broker) projectowners.OwnerGiver {
	return func(ctx context.Context, tx pgx.Tx, key, owner string) (func(), error) {
		event, err := access.GiveOwnerless(ctx, tx, broker, key, owner, projectOwnerFallbackActor)
		if err != nil || event.ID == 0 {
			return nil, err
		}
		return func() { broker.Committed(event) }, nil
	}
}

const projectOwnerUsage = "project-owner: give a project to another owner with `envoy-dispatch project-owner <KEY> <email>`, " +
	"where <email> is a full member who has signed in"

func giveProject(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, projectOwnerUsage)
		return 2
	}
	key, owner := args[0], args[1]
	broker, err := commandBroker(env)
	if err != nil {
		fmt.Fprintf(stderr, "project-owner: %v\n", err)
		return 1
	}
	database, ok := openMigrated(ctx, "project-owner", env.get("DATABASE_URL"), stderr)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "project-owner: begin: %v\n", err)
		return 1
	}
	defer tx.Rollback(ctx)
	given, event, err := access.SetOwner(ctx, tx, broker, key, owner, projectOwnerActor)
	if errors.Is(err, access.ErrProjectNotFound) {
		fmt.Fprintf(stderr, "project-owner: %v\n", err)
		return 2
	}
	if errors.Is(err, access.ErrOwnerNotAllowed) {
		fmt.Fprintf(stderr, "project-owner: %v: %s\n", err, owner)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "project-owner: %v\n", err)
		return 1
	}
	if err := tx.Commit(ctx); err != nil {
		fmt.Fprintf(stderr, "project-owner: commit: %v\n", err)
		return 1
	}
	if event.ID == 0 {
		fmt.Fprintf(stdout, "project-owner: project %s is owned by %s already; nothing written\n", given.Project, given.Owner)
		return 0
	}
	fmt.Fprintf(stdout, "project-owner: project %s is owned by %s (event %d)\n", given.Project, given.Owner, event.ID)
	return 0
}
