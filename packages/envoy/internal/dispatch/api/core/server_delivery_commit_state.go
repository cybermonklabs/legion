package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type ServerDeliveryCommitState struct {
	BeforeDeliveryCommit func(ctx context.Context, tx pgx.Tx, write DeliveryWrite) error
	AfterDeliveryCommit  func(ctx context.Context, write DeliveryWrite)
}

type DeliveryWrite struct {
	PostKind  string
	PostID    string
	IntentIDs []string
}
