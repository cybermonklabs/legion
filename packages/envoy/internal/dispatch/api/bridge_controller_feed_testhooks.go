//go:build testhooks

package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ControllerFeedPartForTest = controllerFeedPart

type CreatePriorityInputForTest = apiissues.CreatePriorityInputForTest

type IssueStatusWriteInputForTest = apiissues.IssueStatusWriteInputForTest

type PatchIssueV2InputForTest = apiissues.PatchIssueV2Input

type PatchPriorityInputForTest = apiissues.PatchPriorityInputForTest

func ServerMoveThreadReadInForTest(v *server, ctx context.Context, tx pgx.Tx, actor model.Actor, threadID, readThrough string) (*model.Event, error) {
	return apiinbox.ServerMoveThreadReadInForTest(&apiinbox.Server{Server: v.Server}, ctx, tx, actor, threadID, readThrough)
}
