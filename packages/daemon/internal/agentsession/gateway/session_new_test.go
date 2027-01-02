package gateway

import (
	"context"
	"errors"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type noLoadLog struct{ Log }

func (noLoadLog) Load(context.Context, uuid.UUID) (sessionlog.Snapshot, error) {
	return sessionlog.Snapshot{}, errors.New("creation must not load the conversation")
}

func TestNewSessionUsesOnlyHead(t *testing.T) {
	t.Parallel()
	opts := Options{Agent: "default", Executor: "local", StdioActor: event.Person(testOwner)}
	r := newRigWith(t, opts, sessionlog.Config{}, func(_ *rig, log Log) Log { return noLoadLog{log} })
	c := r.dialStdio()
	c.initialize()
	req := acp.NewSessionRequest{Cwd: "/work", McpServers: []acp.McpServer{}}
	if err := req.Meta.Set(legionacp.KeyDeliveryID, "same-session"); err != nil {
		t.Fatal(err)
	}
	first, err := c.conn.NewSession(c.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	input, err := event.New(event.KindInput, event.AuthorGateway, event.Input{DeliveryID: "history-1", Source: event.SourceACP, Items: []event.Item{event.Text(event.RoleUser, "stored history")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.log.AppendInput(r.ctx, uuid.MustParse(string(first.SessionId)), event.Person(testOwner), input, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	again, err := c.conn.NewSession(c.ctx, req)
	if err != nil || first.SessionId != again.SessionId {
		t.Fatalf("repeated new session = %q, %v; first %q", again.SessionId, err, first.SessionId)
	}
}
