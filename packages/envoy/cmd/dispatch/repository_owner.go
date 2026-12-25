package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const repositoryOwnerUsage = "usage: envoy-dispatch repository-owner --check KEY | owner/name KEY | owner/name --clear"

func repositoryOwner(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, repositoryOwnerUsage)
		return 2
	}
	checking := args[0] == "--check"
	var normalized string
	if !checking {
		var err error
		normalized, err = store.NormalizeRepository(args[0])
		if err != nil {
			fmt.Fprintf(stderr, "repository-owner: %v\n", err)
			return 2
		}
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "repository-owner", databaseURL, stderr)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	if checking {
		rows, err := database.CheckRepositoryOwners(ctx, args[1])
		if err != nil {
			fmt.Fprintf(stderr, "repository-owner: %v\n", err)
			if errors.Is(err, store.ErrRepositoryProjectNotFound) {
				return 2
			}
			return 1
		}
		code := 0
		for _, row := range rows {
			owner := row.Project
			if owner == "" {
				owner = "unowned"
			}
			fmt.Fprintf(stdout, "%s\t%s\n", row.Repository, owner)
			if !row.Owned {
				code = 1
			}
		}
		return code
	}
	project := args[1]
	if project == "--clear" {
		project = ""
	}
	if err := database.SetRepositoryOwner(ctx, normalized, project, []byte(`{"kind":"system","id":"envoy-dispatch repository-owner"}`)); err != nil {
		fmt.Fprintf(stderr, "repository-owner: %v\n", err)
		if errors.Is(err, store.ErrRepositoryProjectNotFound) || errors.Is(err, store.ErrRepositoryOwnerPrivate) {
			return 2
		}
		return 1
	}
	owner := project
	if owner == "" {
		owner = "unowned"
	}
	fmt.Fprintf(stdout, "%s\t%s\n", normalized, owner)
	return 0
}
