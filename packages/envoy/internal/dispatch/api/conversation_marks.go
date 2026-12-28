package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The list of a session has two sides. The session, and a reader who may see it, get what was sent to it by writers who
// saw it. A reader who may not see it gets what was sent by writers who did not, as for an id that nobody has. What was
// sent while no session had the id stands on both sides.

// conversationSight is whether the caller of ctx may see session, and nil where no row is hidden from them, since they
// then get both sides. Unlike sessionToRead it runs on q, so a transaction can ask it. A limited member gets one answer
// for a hidden session and for an id that nobody has.
func conversationSight(ctx context.Context, q queryer, session string) (*bool, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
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

// conversationFilesSQL is what a statement adds to its condition on session to read the caller's side of the session's
// files. file is the SQL of a file's id. It is empty for a caller from whom no row is hidden.
func conversationFilesSQL(ctx context.Context, q queryer, session, file string) (string, error) {
	sees, err := conversationSight(ctx, q, session)
	if err != nil || sees == nil {
		return "", err
	}
	return " and " + fileOfListSQL(file, *sees), nil
}

func fileOfListSQL(file string, sees bool) string {
	sent := `exists (select from artifact_versions first where first.artifact_id = ` + file + ` and first.number = 1
			and (starts_with(first.writer_origin, '` + store.UnseenSessionOrigin + `')`
	if sees {
		return "not " + sent + "))"
	}
	return sent + ` or starts_with(first.writer_origin, '` + store.AbsentSessionOrigin + `')))`
}

// messageOfListSQL keeps the messages of the reader's side. message is the alias of a row of messages that is addressed
// to a session. seen is the SQL of a boolean: whether the reader may see that session, or null for a reader from whom no
// row is hidden, who gets both sides.
func messageOfListSQL(message, seen string) string {
	decided := message + ".recipient_decided"
	return "(" + seen + " is null or case when " + seen + " then " + decided + " is distinct from '" + store.RecipientUnseen + "'" +
		" else coalesce(" + decided + " in ('" + store.RecipientUnseen + "', '" + store.RecipientAbsent + "'), false) end)"
}
