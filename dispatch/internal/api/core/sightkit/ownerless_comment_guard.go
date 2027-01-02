package sightkit

import (
	"context"

	"fmt"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func OwnerlessCommentRefusal(id string) error {
	return wirekit.Errorf(apicode.ThreadForbidden, "comment %s has no issue and no document, and no route of this server answers such a comment", id)
}

var ErrLaterPost = wirekit.Errorf(apicode.RecoveryUnreadable,
	"this server does not read this post: send the request again, and a server that reads it can answer")

func MissingMessageRefusal(ctx context.Context, q wirekit.Queryer, id string, missing error) (refusal, err error) {
	later, err := namesLaterPost(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if later {
		return ErrLaterPost, nil
	}
	return missing, nil
}

func namesLaterPost(ctx context.Context, q wirekit.Queryer, requested string) (bool, error) {
	id, ok := access.CanonicalID(requested)
	if !ok {
		return false, nil
	}
	var later bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from public.comments c where c.id = $1 and `+model.OwnerlessCommentSQL("c")+`)
		   and not exists (select 1 from public.messages m where m.id = $1)
	`, id).Scan(&later); err != nil {
		return false, fmt.Errorf("read whether %s is a post of a later build: %w", id, err)
	}
	return later, nil
}

type CommentBodyCheckKey struct{}
