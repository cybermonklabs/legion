package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
