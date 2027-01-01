//go:build testhooks

package api

import (
	"context"
	"sync"

	pgx "github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerPublishForTest = (*server).Publish

var ServerQueueApprovalReviewsForTest = func(s *server, ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifact model.Artifact, request *model.AskApproval, document model.AskApprovalDocument, state string, actor model.Actor, reason *string, askID *string) (*model.ArtifactReview, []*model.Event, error) {
	return documentkit.Of(s.Server).QueueApprovalReviews(ctx, tx, ledger, artifact, request, document, state, actor, reason, askID)
}

var ServerReadLegionBoardForTest = (*server).ReadLegionBoard

func ServerSlowWritesForTest(v *server) *sync.Map { return &v.Hooks.SlowWrites }

var ServerRouteLayersForTest = (*server).routeLayers
