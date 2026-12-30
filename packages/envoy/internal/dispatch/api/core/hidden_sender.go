package core

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// HiddenSenderText says in a route's description which session it takes no message from.
const HiddenSenderText = " A session that has a project which its credential does not see sends none, whoever it addresses: 403 SESSION_PROJECT_HIDDEN."

// RefuseSenderOfHiddenProject refuses a message of a session whose own project its credential does not see. No list of
// hidden agents names a session to itself, so none of them can answer this.
func RefuseSenderOfHiddenProject(ctx context.Context, q store.Queryer, sender model.Actor) error {
	if sender.Act == nil || !sender.Act.SessionProven || !ViewerHidesRows(ctx) {
		return nil
	}
	var hidden bool
	if err := q.QueryRow(ctx, `
		select exists (select from public.dispatch_agent_standings(array[$1]::text[], array[null]::text[]) where standing = $2)
	`, sender.Act.Session, store.AgentHidden).Scan(&hidden); err != nil {
		return fmt.Errorf("read whether the session sees its own project: %w", err)
	}
	if hidden {
		return Errorf(apicode.SessionProjectHidden,
			"this session belongs to a project that its credential no longer sees, so it sends no direct message and no broadcast; start a new session to send this")
	}
	return nil
}
