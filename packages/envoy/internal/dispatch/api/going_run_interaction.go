package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// goingRunAuthor is the author of a turn's interaction node: the person going_runs.author_login
// names. The row is the authority for who owns the turn, whatever credential started it and
// whether any grant still stands, so a finished turn's node is recovered from the row alone.
func goingRunAuthor(login string) model.Actor {
	return graphstore.AgentRunAuthor(login)
}

// writeGoingRunInteraction writes, in tx, the interaction node of one turn of a conversation
// (graphstore.AgentInteractionFacts): source going_runs, its conversation's id, its project and
// its author, and none of the person's words or the turn's frames.
func writeGoingRunInteraction(ctx context.Context, tx pgx.Tx, id, login, project, conversation string, at time.Time) error {
	nodes, tuples := graphstore.AgentInteractionFacts(graphstore.AgentInteraction{
		ID: id, Author: goingRunAuthor(login), Project: project, Conversation: conversation, At: at,
	})
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		return fmt.Errorf("write the interaction of agent run %s: %w", id, err)
	}
	return nil
}

// ensureGoingRunInteraction writes the node of a turn an older command-bar build recorded with
// none, from its going_runs row. Its caller holds that row (claimGoingRun, repairGoingRunInteraction
// or sweepGoingConversation), so two writers of one turn's node queue there and the second finds
// the node. An existing node is read, never locked or written here: the sweep takes existing nodes
// before run rows, so a writer holding a run row must not wait on one. A missing node is this
// transaction's own until it commits, as graphstore.WriteRun's is for a short answer.
func ensureGoingRunInteraction(ctx context.Context, tx pgx.Tx, id string) error {
	var login, project, conversation string
	var at time.Time
	err := tx.QueryRow(ctx, `
		select r.author_login, coalesce(r.context->>'project', ''), coalesce(r.conversation_id, r.id)::text, r.created_at
		from going_runs r
		where r.id = $1::uuid and r.state is not null
		  and not exists (select 1 from graph_nodes n where n.kind = $2 and n.id = r.id::text)
	`, id, graphstore.KindInteraction).Scan(&login, &project, &conversation, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the interaction owed by agent run %s: %w", id, err)
	}
	return writeGoingRunInteraction(ctx, tx, id, login, project, conversation, at)
}

// repairGoingRunInteraction writes the node of a turn an older build recorded with none, before
// History's Undo of that turn sends a reverse write naming it, which no claim of this build
// repairs for a turn that has ended. It takes the turn's going_runs row `for no key update`, the
// lock a claim's update takes, and then writes the node as the row names it
// (ensureGoingRunInteraction). The transaction is its own and none of the keyed press's work, so
// it takes no commit step the request's context carries (store.WithoutBeforeCommit).
func (s *server) repairGoingRunInteraction(ctx context.Context, run string) error {
	ctx = store.WithoutBeforeCommit(ctx)
	tx, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the repair of run %s's interaction: %w", run, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select 1 from going_runs where id = $1::uuid for no key update`, run); err != nil {
		return fmt.Errorf("lock run %s: %w", run, err)
	}
	if err := ensureGoingRunInteraction(ctx, tx, run); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// sweepGoingConversation marks every turn's node gone and removes the conversation in the same
// transaction. It takes the start path's person lock without waiting, then existing interaction
// nodes before run rows, as the graph frame path does, also without waiting. Claims take run
// rows before the person lock; SKIP LOCKED therefore abandons a held conversation instead of
// waiting on a claim or on a writer that must commit against its run. No graph history is deleted.
func sweepGoingConversation(ctx context.Context, pool *store.Pool, conversation, login string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var locked bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtextextended('going_runs:' || $1, 0))`, login).Scan(&locked); err != nil || !locked {
		return err
	}
	rows, err := tx.Query(ctx, `
		select id::text from going_runs where coalesce(conversation_id, id) = $1::uuid order by id
	`, conversation)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return err
	}
	for _, id := range ids {
		taken, err := tx.Exec(ctx, goingRunNodeTaken, graphstore.KindInteraction, id)
		if err != nil {
			return err
		}
		if taken.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from graph_nodes where kind = $1 and id = $2)`,
				graphstore.KindInteraction, id).Scan(&exists); err != nil || exists {
				return err
			}
		}
	}
	rows, err = tx.Query(ctx, `
		select id::text from going_runs where coalesce(conversation_id, id) = $1::uuid
		order by id for update skip locked
	`, conversation)
	if err != nil {
		return err
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(ids, held) {
		return err
	}
	var expired bool
	if err := tx.QueryRow(ctx, `
		select max(created_at) < now() - make_interval(secs => $2)
		from going_runs where coalesce(conversation_id, id) = $1::uuid
	`, conversation, goingRunsKept.Seconds()).Scan(&expired); err != nil || !expired {
		return err
	}
	var nodes []graphstore.Node
	for _, id := range ids {
		if err := ensureGoingRunInteraction(ctx, tx, id); err != nil {
			return err
		}
		node, exists, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, tx, graphstore.KindInteraction, id)
		if err != nil {
			return err
		}
		if exists && node.State != graphstore.StateGone {
			nodes = append(nodes, node)
		}
	}
	if _, err := graphstore.WriteState(ctx, tx, nodes, graphstore.StateGone, time.Now().UTC(), goingSweepActor); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from going_runs where id = any($1::uuid[])`, ids); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
