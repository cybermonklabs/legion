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

func (c *conn) ListSessions(ctx context.Context, req acp.ListSessionsRequest) (_ acp.ListSessionsResponse, err error) {
	defer c.asRefusal(&err)
	var resp acp.ListSessionsResponse
	actor, err := c.actorOf(req.Meta)
	if err != nil {
		return resp, actorError("", actor, err)
	}
	var dir string
	if req.Cwd != nil {
		if !filepath.IsAbs(*req.Cwd) {
			return resp, invalidParams("session/list cwd must be absolute")
		}
		dir = filepath.Clean(*req.Cwd)
	}
	var cursor *sessionlog.SessionCursor
	if req.Cursor != nil {
		b, err := base64.RawURLEncoding.DecodeString(*req.Cursor)
		if err != nil {
			return resp, invalidParams("invalid session/list cursor")
		}
		ts, id, _ := strings.Cut(string(b), " ")
		at, timeErr := time.Parse(time.RFC3339Nano, ts)
		sid, idErr := uuid.Parse(id)
		if timeErr != nil || idErr != nil {
			return resp, invalidParams("invalid session/list cursor")
		}
		cursor = &sessionlog.SessionCursor{At: at, ID: sid}
	}
	entries, err := c.g.log.ListSessions(ctx, actor, dir, cursor)
	if err != nil {
		return resp, logError(uuid.Nil, err)
	}
	if len(entries) > sessionlog.SessionPageSize {
		entries = entries[:sessionlog.SessionPageSize]
		last := entries[len(entries)-1]
		resp.NextCursor = acp.Ptr(base64.RawURLEncoding.EncodeToString([]byte(last.At.Format(time.RFC3339Nano) + " " + last.ID.String())))
	}
	resp.Sessions = make([]acp.SessionInfo, 0, len(entries))
	for _, entry := range entries {
		info := acp.SessionInfo{SessionId: acp.SessionId(entry.ID.String()), Cwd: entry.Dir, UpdatedAt: acp.Ptr(entry.At.UTC().Format(time.RFC3339Nano))}
		if entry.Title != "" {
			info.Title = acp.Ptr(entry.Title)
		}
		if err := info.Meta.Set(legionacp.KeyAgent, entry.Agent); err != nil {
			return resp, err
		}
		if err := info.Meta.Set(legionacp.KeyState, entry.State); err != nil {
			return resp, err
		}
		resp.Sessions = append(resp.Sessions, info)
	}
	return resp, nil
}

func (c *conn) ResumeSession(ctx context.Context, req acp.ResumeSessionRequest) (_ acp.ResumeSessionResponse, err error) {
	defer c.asRefusal(&err)
	var resp acp.ResumeSessionResponse
	actor, err := c.actorOf(req.Meta)
	if err != nil {
		return resp, actorError(string(req.SessionId), actor, err)
	}
	sid, err := sessionID(req.SessionId)
	if err != nil {
		return resp, err
	}
	if err := c.g.log.Permit(ctx, sid, actor, access.Read); err != nil {
		return resp, logError(sid, err)
	}
	h, err := c.g.log.Head(ctx, sid)
	if err != nil {
		return resp, logError(sid, err)
	}
	if h.Spec.Parent != nil {
		return resp, invalidParams("session/resume cannot attach to a subagent")
	}
	if err := refuseAttachMCP(req.McpServers); err != nil {
		return resp, err
	}
	if !c.optedIn() {
		if err := c.advertiseCommands(ctx, sid); err != nil {
			return resp, err
		}
	}
	if err := c.attachSubagents(ctx, sid, actor, "", true); err != nil {
		return resp, err
	}
	c.streamFor(sid, h.HeadSeq+1, actor, uuid.Nil)
	return resp, nil
}
