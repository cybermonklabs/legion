package gateway

import (
	"context"
	"encoding/base64"
	"path/filepath"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func (c *conn) ListSessions(ctx context.Context, params acp.ListSessionsRequest) (_ acp.ListSessionsResponse, err error) {
	defer c.asRefusal(&err)
	actor, err := c.ownActor(params.Meta, acp.AgentMethodSessionList)
	if err != nil {
		return acp.ListSessionsResponse{}, actorError("", actor, err)
	}
	var dir string
	if params.Cwd != nil && *params.Cwd != "" {
		dir = *params.Cwd
		if !filepath.IsAbs(dir) {
			return acp.ListSessionsResponse{}, invalidParams("session/list cwd %q is not an absolute path", dir)
		}
	}
	var before *sessionlog.SessionCursor
	if params.Cursor != nil && *params.Cursor != "" {
		cursor, err := decodeCursor(*params.Cursor)
		if err != nil {
			return acp.ListSessionsResponse{}, err
		}
		before = &cursor
	}
	page, err := c.g.log.ListSessions(ctx, actor, dir, before)
	if err != nil {
		return acp.ListSessionsResponse{}, logError(uuid.Nil, err)
	}
	resp := acp.ListSessionsResponse{Sessions: make([]acp.SessionInfo, 0, len(page.Entries))}
	for _, entry := range page.Entries {
		info := acp.SessionInfo{
			SessionId: acp.SessionId(entry.ID.String()),
			Cwd:       entry.Dir,
			UpdatedAt: acp.Ptr(entry.At.UTC().Format(time.RFC3339Nano)),
		}
		if entry.Title != "" {
			info.Title = acp.Ptr(entry.Title)
		}
		if err := info.Meta.Set(legionacp.KeyAgent, entry.Agent); err != nil {
			return acp.ListSessionsResponse{}, err
		}
		if err := info.Meta.Set(legionacp.KeyState, string(entry.State)); err != nil {
			return acp.ListSessionsResponse{}, err
		}
		resp.Sessions = append(resp.Sessions, info)
	}
	if page.Next != nil {
		resp.NextCursor = acp.Ptr(encodeCursor(*page.Next))
	}
	return resp, nil
}

func (c *conn) ResumeSession(ctx context.Context, params acp.ResumeSessionRequest) (_ acp.ResumeSessionResponse, err error) {
	defer c.asRefusal(&err)
	actor, err := c.ownActor(params.Meta, acp.AgentMethodSessionResume)
	if err != nil {
		return acp.ResumeSessionResponse{}, actorError(string(params.SessionId), actor, err)
	}
	sid, err := sessionID(params.SessionId)
	if err != nil {
		return acp.ResumeSessionResponse{}, err
	}
	if err := c.g.log.Permit(ctx, sid, actor, access.Read); err != nil {
		return acp.ResumeSessionResponse{}, logError(sid, err)
	}
	if err := refuseClientServers(params.McpServers); err != nil {
		return acp.ResumeSessionResponse{}, err
	}
	h, err := c.g.log.Head(ctx, sid)
	if err != nil && h.QuarantineReason == "" {
		return acp.ResumeSessionResponse{}, logError(sid, err)
	}
	if parent := h.Spec.Parent; parent != nil {
		return acp.ResumeSessionResponse{}, childRefusal(acp.AgentMethodSessionResume, sid, *parent)
	}
	var answerID string
	if err := metaValue(params.Meta, keyAnswerID, &answerID); err != nil {
		return acp.ResumeSessionResponse{}, err
	}
	ended := h.State == sessionlog.StateEnded
	c.afterAnswer(answerID, func() {
		if err := c.resumed(sid, h.HeadSeq+1, ended); err != nil {
			c.g.opts.Logger.Warn("gateway: announce a resumed session", "session", sid, "error", err)
		}
	})
	return acp.ResumeSessionResponse{}, nil
}

func (c *conn) resumed(sid uuid.UUID, next int64, ended bool) error {
	if err := c.advertiseCommands(c.ctx, sid); err != nil {
		return err
	}
	if err := c.announceChildren(c.ctx, sid, false); err != nil {
		return err
	}
	if !ended {
		c.stream(sid, next)
	}
	return nil
}

func encodeCursor(cursor sessionlog.SessionCursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(cursor.At.UTC().Format(time.RFC3339Nano) + " " + cursor.ID.String()))
}

func decodeCursor(text string) (sessionlog.SessionCursor, error) {
	refused := invalidParams("session/list cursor %q is not one this harness gave", text)
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		return sessionlog.SessionCursor{}, refused
	}
	at, id, ok := strings.Cut(string(raw), " ")
	if !ok {
		return sessionlog.SessionCursor{}, refused
	}
	var cursor sessionlog.SessionCursor
	if cursor.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
		return sessionlog.SessionCursor{}, refused
	}
	if cursor.ID, err = uuid.Parse(id); err != nil {
		return sessionlog.SessionCursor{}, refused
	}
	return cursor, nil
}
