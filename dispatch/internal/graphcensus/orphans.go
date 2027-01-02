package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

var SweepActor = model.Actor{Kind: "system", ID: "dispatch-block-index"}

// OrphanedDocumentNodes answers the first limit nodes of documents that hold no row though their
// issue does, in the order of their addresses. Hardly any node is one, so the read passes the node
// of every document: it walks them in steps (store.KeysetStep), and a node orphaned behind the
// walk's place is the next walk's to find. A step probes each node's row and, only where there is
// none, its issue. As joins, these conditions let the planner read a whole table for each step.
func OrphanedDocumentNodes(ctx context.Context, q store.Queryer, limit int) ([]string, error) {
	return orphanedDocumentNodes(ctx, q, limit, documentWalkRows)
}

func orphanedDocumentNodes(ctx context.Context, q store.Queryer, limit, walkRows int) ([]string, error) {
	var orphaned []string
	for after := ""; ; {
		through, more, err := store.KeysetStep(ctx, q, walkRows,
			`select id as key from graph_nodes where kind = '`+graphstore.KindArtifact+`' and id > $1 order by id`, after)
		if err != nil {
			return nil, fmt.Errorf("read the next document nodes of the walk: %w", err)
		}
		if through == "" {
			return orphaned, nil
		}
		rows, err := q.Query(ctx, orphanedDocumentStep, after, through)
		if err != nil {
			return nil, fmt.Errorf("read the orphaned document nodes: %w", err)
		}
		step, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("read the orphaned document nodes: %w", err)
		}
		orphaned = append(orphaned, step...)
		if len(orphaned) >= limit || !more {
			return orphaned[:min(len(orphaned), limit)], nil
		}
		after = through
	}
}

var orphanedDocumentStep = `
	select n.id from graph_nodes n
	where n.kind = '` + graphstore.KindArtifact + `' and n.id > $1 and n.id <= $2 and ` + orphanedDocumentNode("n") + `
	order by n.id`

func orphanedDocumentNode(n string) string {
	return n + `.state <> '` + graphstore.StateGone + `' and coalesce(
		(select false from artifacts a where a.ref_key = ` + n + `.id limit 1),
		(select true from issues i where i.key = split_part(` + n + `.id, '/', 1) limit 1),
		false)`
}

var ErrNotOrphaned = errors.New("the node is not an orphaned document's")

func StateOrphanedGone(ctx context.Context, database *store.Store, ref string) error {
	issue, _, found := strings.Cut(ref, "/")
	if !found {
		return fmt.Errorf("%w: %s holds no issue key", ErrNotOrphaned, ref)
	}
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var isIssue bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, issue).Scan(&isIssue); err != nil {
			return fmt.Errorf("read the issue of %s: %w", ref, err)
		}
		if !isIssue {
			return fmt.Errorf("%w: %s is no issue's document", ErrNotOrphaned, ref)
		}
		owners := events.OwnerRows{}
		owners.Add(issue, "")
		if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
			return err
		}
		var state string
		switch err := tx.QueryRow(ctx, `select state from graph_nodes where kind = $1 and id = $2 for update`,
			graphstore.KindArtifact, ref).Scan(&state); {
		case errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("%w: the store holds no node %s", ErrNotOrphaned, ref)
		case err != nil:
			return fmt.Errorf("lock the node of %s: %w", ref, err)
		case state == graphstore.StateGone:
			return fmt.Errorf("%w: the node of %s is gone", ErrNotOrphaned, ref)
		}
		if stands, err := ObjectRowStands(ctx, tx, graphstore.KindArtifact, ref); err != nil {
			return err
		} else if stands {
			return fmt.Errorf("%w: a row stands at %s", ErrNotOrphaned, ref)
		}
		node, _, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, graphstore.KindArtifact, ref)
		if err != nil {
			return err
		}
		removal := graphstore.NoEvent
		if err := tx.QueryRow(ctx, `
			select coalesce(max(id), $3) from events
			where issue_key = $1 and type = 'artifact.removed' and payload->'artifact'->>'ref_key' = $2
		`, issue, ref, graphstore.NoEvent).Scan(&removal); err != nil {
			return fmt.Errorf("read the removal event of %s: %w", ref, err)
		}
		removedAt, err := graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, ref)
		if err != nil {
			return err
		}
		gone := graphstore.ArtifactNode(ref, node.Project, sessionParty(node.Parties), SweepActor, removedAt)
		gone.State = graphstore.StateGone
		uncaused := graphstore.PlanUncaused([]graphstore.Node{gone}, nil)
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, uncaused)
			return nil
		}); err != nil {
			return fmt.Errorf("state the orphaned node of %s gone: %w", ref, err)
		}
		return graphstore.Caused(ctx, tx, uncaused, removal)
	})
}

var staleLenses = `
	select ` + graphstore.NodeColumnsOf(`stale`) + `, i.key
	from graph_nodes stale
	cross join lateral (
		` + refs.CurrentFarEndSQL(`'`+graphstore.KindLens+`'`, `stale.id`, graphstore.TuplePartOf) + `
	) placed
	join issues i on i.key = split_part(split_part(placed.to_id, '#', 1), '/', 1)
	where stale.kind = '` + graphstore.KindLens + `' and stale.state <> '` + graphstore.StateGone + `'
	  and stale.attributes->>'` + graphstore.AttributeArtifactID + `' is not null
	  and ` + refs.StaleSQL(`'`+graphstore.KindLens+`'`, `stale.id`) + `
	order by stale.id`

func readStaleLenses(ctx context.Context, tx pgx.Tx) (lenses []graphstore.Node, issues []string, err error) {
	rows, err := tx.Query(ctx, staleLenses)
	if err != nil {
		return nil, nil, fmt.Errorf("read the stale lenses: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var issue string
		lens, err := graphstore.ScanNode[graphstore.LensAttributes](rows, &issue)
		if err != nil {
			return nil, nil, fmt.Errorf("read the stale lenses: %w", err)
		}
		lenses, issues = append(lenses, lens), append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the stale lenses: %w", err)
	}
	return lenses, issues, nil
}

func StateStaleLensesGone(ctx context.Context, database *store.Store) (int, error) {
	var stated int
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, issues, err := readStaleLenses(ctx, tx)
		if err != nil || len(issues) == 0 {
			return err
		}
		owners, locked := events.OwnerRows{}, map[string]bool{}
		for _, issue := range issues {
			owners.Add(issue, "")
			locked[issue] = true
		}
		if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
			return err
		}
		lenses, issues, err := readStaleLenses(ctx, tx)
		if err != nil {
			return err
		}
		var at time.Time
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
			return fmt.Errorf("read the time of the stale lenses' gone: %w", err)
		}
		kept := lenses[:0]
		for index, lens := range lenses {
			if locked[issues[index]] {
				kept = append(kept, lens)
			}
		}
		gone, err := graphstore.WriteState(ctx, tx, kept, graphstore.StateGone, at.UTC(), SweepActor)
		if err != nil {
			return fmt.Errorf("state the nodes of %d stale lenses gone: %w", len(kept), err)
		}
		stated = len(gone)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return stated, nil
}

func sessionParty(parties []string) string {
	for _, party := range parties {
		if session, ok := strings.CutPrefix(party, "session:"); ok {
			return session
		}
	}
	return ""
}
