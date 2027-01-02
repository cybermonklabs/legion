package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/legionacp"
)

type harnessProvenanceReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type mcpCallParams struct {
	Meta map[string]any
}

func (c mcpCallParams) metaString(key string) string {
	value, _ := c.Meta[key].(string)
	return value
}

func (s *server) mcpProvenance(ctx context.Context, caller mcpCaller, c mcpCallParams) (int, error) {
	session, err := uuid.Parse(c.metaString(legionacp.KeySessionID))
	if err != nil || session == uuid.Nil {
		return http.StatusUnauthorized, errors.New("the tool call must name its session")
	}
	root, err := uuid.Parse(c.metaString(legionacp.KeyRootSessionID))
	if err != nil || root == uuid.Nil {
		return http.StatusUnauthorized, errors.New("the tool call must name its root session")
	}
	if caller.run != nil && (session != caller.run.Session || root != caller.run.Session) {
		return http.StatusUnauthorized, errors.New("the grant belongs to a different harness session")
	}
	call := c.metaString(legionacp.KeyToolCallID)
	var actualRoot uuid.UUID
	var forkSource *uuid.UUID
	var oneTurn, started bool
	err = s.deps.HarnessReader.QueryRow(ctx, `select sess.root_id, sess.fork_session, sess.one_turn,
		exists (select 1 from events where session_id = sess.id and call_id = $2 and kind = 'tool_started' and epoch = sess.lease_epoch)
		from sessions sess where sess.id = $1`, session, call).Scan(&actualRoot, &forkSource, &oneTurn, &started)
	if errors.Is(err, pgx.ErrNoRows) {
		return http.StatusUnauthorized, errors.New("the tool call's harness session does not exist")
	}
	if err != nil {
		return http.StatusServiceUnavailable, fmt.Errorf("read harness provenance: %w", err)
	}
	if root != actualRoot {
		return http.StatusUnauthorized, errors.New("the tool call names the wrong harness root")
	}
	if caller.run == nil && caller.session != session && !(oneTurn && forkSource != nil && *forkSource == caller.session) {
		return http.StatusUnauthorized, errors.New("the credential does not belong to the tool call's session or its one-turn answer fork")
	}
	if call == "" || !started {
		return http.StatusConflict, errors.New("the tool call has no committed start in the current harness lease epoch")
	}
	return 0, nil
}
