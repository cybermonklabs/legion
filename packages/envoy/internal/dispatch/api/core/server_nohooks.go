//go:build !testhooks

package core

import (
	"context"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"net/http"
)

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

// Serves is true for every route of the production build, which declares no test hook.
func (TestHooks) Serves(routing.TestHookMark) bool { return true }

func (TestHooks) BeforeSearchForAPI(context.Context, *store.Store) error { return nil }

type serverTestHooks struct{}

func (*serverTestHooks) RunBeforeDeliveryCommit(context.Context, pgx.Tx, DeliveryWrite) error {
	return nil
}

func (*serverTestHooks) RunBeforeCommentCommit(context.Context, *docs.Ledger, pgx.Tx, string, *[]string) error {
	return nil
}

func (*serverTestHooks) BeforeMessageCommit(context.Context, pgx.Tx, model.Message, []string) error {
	return nil
}

func (*serverTestHooks) AfterDeliveryCommitForAPI(context.Context, DeliveryWrite) {}

func (*serverTestHooks) RunAfterControllerAdmitted(context.Context) {}

func (*serverTestHooks) RunAfterRepeatFoundInFlight() {}

func (*serverTestHooks) RunAfterKeptSuccessWithheld(*http.Request) {}

func (*serverTestHooks) afterDecodedWriteStep() {}

func (*serverTestHooks) RunBeforeUpgradeWait() {}

func (*serverTestHooks) RunAfterRoomReadStart() {}

func (*serverTestHooks) RunAfterRoomReadAnswer() {}

func (*serverTestHooks) RunAfterHeartbeatCheck() {}
