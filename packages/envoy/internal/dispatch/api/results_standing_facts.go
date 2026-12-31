package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type standingFacts struct {
	server *server
	opened map[string]bool
}

func (f *standingFacts) hidingViewer(ctx context.Context) (model.Viewer, bool, error) {
	viewer, err := f.server.RequestViewer(ctx)
	return viewer, err == nil && !access.SeesEveryRow(viewer), err
}

var openedRepositoriesQuery = `with ` + store.RepositoryOpeningSQL("$1::text[]") + `
	select distinct regexp_replace(repository, '\.git$', '') from opening where project = any($2::text[])`

const unclosedRepositoriesQuery = `select repo from unnest($1::text[]) repo
	where not (repo = any((select public.dispatch_viewer_closed_repositories())::text[]))`

func (f *standingFacts) learnOpened(ctx context.Context, q store.Queryer, viewer model.Viewer, repos []string) error {
	var asked, names []string
	for _, repo := range repos {
		key := refs.RepoKey(repo)
		if _, known := f.opened[key]; known || slices.Contains(asked, key) {
			continue
		}
		asked, names = append(asked, key), append(names, key, key+".git")
	}
	if len(asked) == 0 {
		return nil
	}
	var (
		rows pgx.Rows
		err  error
	)
	if viewer.Open {
		rows, err = q.Query(ctx, unclosedRepositoriesQuery, asked)
	} else {
		rows, err = q.Query(ctx, openedRepositoriesQuery, names, viewer.Sees)
	}
	if err != nil {
		return fmt.Errorf("read which repositories the caller's checks judge as owner: %w", err)
	}
	opened, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read which repositories the caller's checks judge as owner: %w", err)
	}
	if f.opened == nil {
		f.opened = make(map[string]bool, len(asked))
	}
	for _, key := range asked {
		f.opened[key] = slices.Contains(opened, key)
	}
	return nil
}

func (f *standingFacts) opens(repo string) bool { return f.opened[refs.RepoKey(repo)] }

func (f *standingFacts) covers(ctx context.Context, q store.Queryer, repo string) (bool, error) {
	viewer, hides, err := f.hidingViewer(ctx)
	if err != nil || !hides {
		return false, err
	}
	err = f.learnOpened(ctx, q, viewer, []string{repo})
	return err == nil && f.opens(repo), err
}
