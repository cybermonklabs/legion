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

type pastWait struct {
	ask, person string
}

// knownPastWaits says of which past asks a reader may know the waiting person now. Its zero value
// knows no one, so a read that never decided it leaves every person out.
type knownPastWaits struct {
	everyone bool
	asks     map[string]bool
}

func (known knownPastWaits) has(ask string) bool { return known.everyone || known.asks[ask] }

func (s *server) leaveOutPastWaitingOn(ctx context.Context, asks []model.Ask, at func(int) string) error {
	viewer, limited := restrictedPersonViewer(ctx)
	if _, past := asof.CutFrom(ctx); !past || !limited || len(asks) == 0 {
		return nil
	}
	waits := make([]pastWait, len(asks))
	for index := range asks {
		waits[index] = pastWait{asks[index].ID, asks[index].WaitingOnPerson}
	}
	known, err := readKnownPastWaits(asof.WithoutCut(ctx), s.deps.Store.Pool, viewer, waits)
	if err != nil {
		return err
	}
	leaveOutUnknownWaits(ctx, known, asks, at)
	return nil
}

func leaveOutUnknownWaits(ctx context.Context, known knownPastWaits, asks []model.Ask, at func(int) string) {
	for index := range asks {
		if asks[index].WaitingOnPerson != "" && !known.has(asks[index].ID) {
			leaveOut(ctx, at(index)+"/waiting_on_person")
		}
	}
}

// readKnownPastWaits asks who is named in each ask's project now, not at the cut. Its statements
// name each table by its schema, since a transaction at a cut binds every statement sent on it
// (asof.Bind): a bare name would read the past there, and these read the present in the
// transaction's own snapshot.
func readKnownPastWaits(ctx context.Context, q queryer, viewer model.Viewer, waits []pastWait) (knownPastWaits, error) {
	if viewer.Open {
		return knownPastWaits{everyone: true}, nil
	}
	ids := make([]string, 0, len(waits))
	for _, wait := range waits {
		if wait.person != "" {
			ids = append(ids, wait.ask)
		}
	}
	if len(ids) == 0 {
		return knownPastWaits{}, nil
	}
	rows, err := q.Query(ctx, `
		select a.id::text, coalesce(`+inboxsql.AskOwnerProject+`, '')
		from public.asks a
		left join public.issues i on i.key = a.issue_key
		left join public.artifacts ar on ar.id = a.artifact_id
		where a.id = any($1::uuid[])
	`, ids)
	if err != nil {
		return knownPastWaits{}, fmt.Errorf("read the current projects of past asks: %w", err)
	}
	type scope struct{ id, project string }
	projects, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (scope, error) {
		var item scope
		err := row.Scan(&item.id, &item.project)
		return item, err
	})
	if err != nil {
		return knownPastWaits{}, fmt.Errorf("read the current projects of past asks: %w", err)
	}
	byID := make(map[string]string, len(projects))
	for _, item := range projects {
		byID[item.id] = item.project
	}
	filter := namedPeopleFilter{ctx: ctx, q: q, viewer: viewer}
	known := knownPastWaits{asks: make(map[string]bool, len(ids))}
	for _, wait := range waits {
		if wait.person == "" {
			continue
		}
		names, err := filter.names(byID[wait.ask])
		if err != nil {
			return knownPastWaits{}, err
		}
		_, known.asks[wait.ask] = slices.BinarySearch(names, wait.person)
	}
	return known, nil
}

// readPastWaits reads the asks open at the cut that ctx carries with the person each waited on:
// those that waited on person, or on anyone where it is empty.
func readPastWaits(ctx context.Context, q queryer, person string) ([]pastWait, error) {
	rows, err := q.Query(ctx, `
		select a.id::text, `+inboxsql.AskedOfPersonExpression+` as waiting_on_person
		from asks a`+inboxsql.AskedOfPersonJoins+`
		where `+inboxsql.InboxOpenAsk+` and `+inboxsql.AskedOfPersonExpression+` is not null
		  and ($1::text = '' or `+inboxsql.AskedOfPersonExpression+` = $1::text)
	`, person)
	if err != nil {
		return nil, fmt.Errorf("read whom the open asks waited on at the cut: %w", err)
	}
	waits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pastWait, error) {
		var wait pastWait
		err := row.Scan(&wait.ask, &wait.person)
		return wait, err
	})
	if err != nil {
		return nil, fmt.Errorf("read whom the open asks waited on at the cut: %w", err)
	}
	return waits, nil
}
