package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// leaveOutPastWaitingOn keeps historical content bounded by the reader's present name set.
// A former default does not become nameable just because a past view computes it again.
func leaveOutPastWaitingOn[T any](s *server, ctx context.Context, asks []T, wait func(T) (id, person string), at func(int) string) error {
	viewer, limited := restrictedPersonViewer(ctx)
	if _, past := asof.CutFrom(ctx); !past || !limited || len(asks) == 0 {
		return nil
	}
	ids := make([]string, 0, len(asks))
	for _, ask := range asks {
		if id, person := wait(ask); person != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	current := asof.WithoutCut(ctx)
	pool := s.deps.Store.Pool
	rows, err := pool.Query(current, `
		select a.id::text, coalesce(`+inboxsql.AskOwnerProject+`, '')
		from asks a`+inboxsql.AskedOfPersonJoins+`
		where a.id = any($1::uuid[])
	`, ids)
	if err != nil {
		return fmt.Errorf("read the current projects of past asks: %w", err)
	}
	type scope struct{ id, project string }
	projects, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (scope, error) {
		var item scope
		err := row.Scan(&item.id, &item.project)
		return item, err
	})
	if err != nil {
		return fmt.Errorf("read the current projects of past asks: %w", err)
	}
	byID := make(map[string]string, len(projects))
	for _, item := range projects {
		byID[item.id] = item.project
	}
	filter := namedPeopleFilter{ctx: current, q: pool, viewer: viewer}
	for index, ask := range asks {
		id, person := wait(ask)
		if person == "" {
			continue
		}
		names, err := filter.names(byID[id])
		if err != nil {
			return err
		}
		if _, visible := slices.BinarySearch(names, person); !visible {
			leaveOut(ctx, at(index)+"/waiting_on_person")
		}
	}
	return nil
}

func pastAskWaitingOn(ask model.Ask) (string, string) {
	return ask.ID, ask.WaitingOnPerson
}

func pastAskV2WaitingOn(ask askV2) (string, string) {
	return pastAskWaitingOn(ask.Ask)
}
