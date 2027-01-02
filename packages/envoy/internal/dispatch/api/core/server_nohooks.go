//go:build !testhooks

package core

import (
	"context"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"net/http"
)

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

// On reports whether the server serves its test hooks, which no server of the production build does.
func (TestHooks) On() bool { return false }

// OpensServesAbove reports whether the server opens the writes that make a check serve a
// requirement of an issue above its own, which no server of the production build does
// (conversationnodes.OpenServesAbove).
func (TestHooks) OpensServesAbove() bool { return false }

type serverTestHooks struct{}

func (*serverTestHooks) RunBeforeDeliveryCommit(context.Context, pgx.Tx, DeliveryWrite) error {
	return nil
}

func (*serverTestHooks) RunBeforeCommentCommit(context.Context, *docs.Ledger, pgx.Tx, string, *[]string) error {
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
