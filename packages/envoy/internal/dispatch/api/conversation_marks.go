package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var conversationWaitsStatement = `select coalesce(public.session_use_judging() and ` + access.SessionClause("$1::text", "$2") + `
	and public.session_use_waits($1::text, 'uses', clock_timestamp()) is not null, false)`

// conversationWaits is whether the caller sees session while a use of it can still be missing. A file that the caller
// puts into its conversation then takes the mark of the session, which the caller does not pass.
func conversationWaits(ctx context.Context, tx pgx.Tx, session string) (waits bool, err error) {
	viewer := viewerFrom(ctx)
	if access.SeesEveryRow(viewer) {
		return false, nil
	}
	err = store.AsOwnerIn(ctx, tx, store.OwnerStoresWaitingFile, func(q store.Queryer) error {
		return q.QueryRow(ctx, conversationWaitsStatement, session, access.VisibilityArgument(viewer)).Scan(&waits)
	})
	if err != nil {
		return false, fmt.Errorf("read whether a conversation waits for the uses of its session: %w", err)
	}
	return waits, nil
}

func writeConversationFile(ctx context.Context, tx pgx.Tx, waits bool, write func(pgx.Tx) error) error {
	if !waits {
		return write(tx)
	}
	return store.AsOwner(ctx, tx, store.OwnerStoresWaitingFile, write)
}

func conversationSight(ctx context.Context, q queryer, session string) (*bool, error) {
	viewer := viewerFrom(ctx)
	if access.SeesEveryRow(viewer) {
		return nil, nil
	}
	if viewer.Session == session {
		return new(true), nil
	}
	var sees bool
	if err := q.QueryRow(asof.WithoutCut(ctx), sightSessionStatement, session, access.VisibilityArgument(viewer)).Scan(&sees); err != nil {
		return nil, fmt.Errorf("read whether the caller sees the session of a conversation: %w", err)
	}
	return &sees, nil
}

func conversationFilesSQL(ctx context.Context, q queryer, session, file string) (string, error) {
	sees, err := conversationSight(ctx, q, session)
	if err != nil || sees == nil {
		return "", err
	}
	return " and " + fileOfListSQL(file, *sees), nil
}

func fileOfListSQL(file string, sees bool) string {
	if sees {
		return `not exists (select from artifact_versions first where first.artifact_id = ` + file + ` and first.number = 1
			and first.writer_origin = '` + store.UnseenSessionOrigin + `')`
	}
	return `exists (select from artifact_versions sent where sent.artifact_id = ` + file + `
			and sent.writer_origin in ('` + store.UnseenSessionOrigin + `', '` + store.AbsentSessionOrigin + `'))`
}

func messageOfListSQL(message, seen string) string {
	decided := message + ".recipient_decided"
	return "(" + seen + " is null or case when " + seen + " then " + decided + " is distinct from '" + store.RecipientUnseen + "'" +
		" else coalesce(" + decided + " in ('" + store.RecipientUnseen + "', '" + store.RecipientAbsent + "'), false) end)"
}
