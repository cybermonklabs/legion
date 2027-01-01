//go:build !testhooks

package core

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

func (TestHooks) skipsStoredRoster() bool { return false }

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

func (*serverTestHooks) AfterIssueLoadForAPI(context.Context, string) {}

func (*serverTestHooks) RunAfterControllerAdmitted(context.Context) {}

func (*serverTestHooks) RunAfterRepeatFoundInFlight() {}

func (*serverTestHooks) RunAfterKeptSuccessWithheld(*http.Request) {}

func (*serverTestHooks) RunAfterStatusChangeStep(context.Context, int) {}

func (*serverTestHooks) RunBeforeUpgradeWait() {}

func (*serverTestHooks) RunAfterRoomReadStart() {}

func (*serverTestHooks) RunAfterRoomReadAnswer() {}

func (*serverTestHooks) RunAfterHeartbeatCheck() {}

func (*Server) aroundNewIssueSettings(read func(context.Context) (NewIssueSettings, error)) func(context.Context) (NewIssueSettings, error) {
	return read
}
