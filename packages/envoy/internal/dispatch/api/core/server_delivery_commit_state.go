package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type ServerDeliveryCommitState struct {
	BeforeDeliveryCommit func(ctx context.Context, tx pgx.Tx, write DeliveryWrite) error `json:"-" dispatch:"private"`
	AfterDeliveryCommit  func(ctx context.Context, write DeliveryWrite)                  `json:"-" dispatch:"private"`
}

type DeliveryWrite struct {
	PostKind  string
	PostID    string
	IntentIDs []string
}
