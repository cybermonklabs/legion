package core

import (
	"context"
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func conversationSight(ctx context.Context, q Queryer, session string) (*bool, error) {
	viewer := ViewerFrom(ctx)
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

// conversationFilesSQL is the condition that keeps the files that the caller finds in session's conversation, "" for
// every one, and args with the argument that the condition adds.
func conversationFilesSQL(ctx context.Context, q Queryer, session, file string, args ...any) (string, []any, error) {
	sees, err := conversationSight(ctx, q, session)
	if err != nil || sees == nil {
		return "", args, err
	}
	if !*sees {
		return " and " + sentUnseenSQL(file), args, nil
	}
	ctx = asof.WithoutCut(ctx)
	var outsiders []string
	if err := store.AsOwnerIn(ctx, q, store.OwnerFindsOutsidersFiles, func(files store.Queryer) error {
		return files.QueryRow(ctx, outsidersFilesSQL, session).Scan(&outsiders)
	}); err != nil {
		return "", nil, fmt.Errorf("read which files of a conversation are an outsider's: %w", err)
	}
	args = append(args, outsiders)
	return " and " + exceptFilesSQL(file, len(args)), args, nil
}

const outsidersFilesSQL = `select coalesce(array_agg(file.id::text), '{}') from artifacts file
	join artifact_versions first on first.artifact_id = file.id and first.number = 1
	where file.session_id = $1 and first.writer_origin = '` + store.UnseenSessionOrigin + `'`

func exceptFilesSQL(file string, argument int) string {
	return file + ` <> all($` + strconv.Itoa(argument) + `::uuid[])`
}

func sentUnseenSQL(file string) string {
	return `exists (select from artifact_versions sent where sent.artifact_id = ` + file + `
			and sent.writer_origin in ('` + store.UnseenSessionOrigin + `', '` + store.AbsentSessionOrigin + `'))`
}

func messageOfListSQL(message, seen string) string {
	decided := message + ".recipient_decided"
	return "(" + seen + " is null or case when " + seen + " then " + decided + " is distinct from '" + store.RecipientUnseen + "'" +
		" else coalesce(" + decided + " in ('" + store.RecipientUnseen + "', '" + store.RecipientAbsent + "'), false) end)"
}
