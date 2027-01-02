package gateway

import (
	"path/filepath"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestStockSessionAdmission(t *testing.T) {
	t.Parallel()
	refused := func(t *testing.T, err error, detail string) {
		t.Helper()
		code, data := errorData(t, err)
		if code != -32602 || !strings.Contains(data.Detail, detail) {
			t.Fatalf("expected invalid parameters naming %q: %v", detail, err)
		}
	}
	t.Run("unconfigured_agent", func(t *testing.T) {
		t.Parallel()
		r := newRigWith(t, Options{StdioActor: event.Person(testOwner)}, sessionlog.Config{}, nil)
		c := r.dialStdio()
		c.initializePlain()
		_, err := c.conn.NewSession(r.ctx, acp.NewSessionRequest{Cwd: t.TempDir()})
		refused(t, err, "--agent")
	})
	t.Run("configured_agent_and_workspace", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()
		r := newRigWith(t, Options{Agent: "default", Executor: "local", LocalWorkdir: cwd, StdioActor: event.Person(testOwner)}, sessionlog.Config{}, nil)
		c := r.dialStdio()
		c.initializePlain()
		create := func(meta acp.Meta) sessionlog.Head {
			t.Helper()
			resp, err := c.conn.NewSession(r.ctx, acp.NewSessionRequest{Cwd: cwd, Meta: meta})
			if err != nil {
				t.Fatalf("a configured stock session was refused: %v", err)
			}
			head, err := r.log.Head(r.ctx, uuid.MustParse(string(resp.SessionId)))
			if err != nil {
				t.Fatal(err)
			}
			return head
		}
		if head := create(nil); head.Spec.Agent != "default" || head.Spec.Workspace == nil || head.Spec.Workspace.Dir != cwd || head.Spec.Workspace.ExecutorID != "local" {
			t.Fatalf("configured agent and cwd are not the session defaults: %+v", head.Spec)
		}
		var meta acp.Meta
		if err := meta.Set(legionacp.KeyWorkspace, nil); err != nil {
			t.Fatal(err)
		}
		if head := create(meta); head.Spec.Workspace != nil {
			t.Fatalf("workspace null did not keep the session unplaced: %+v", head.Spec)
		}
		_, err := c.conn.NewSession(r.ctx, acp.NewSessionRequest{Cwd: filepath.Join(cwd, "missing")})
		refused(t, err, "does not match executor")
	})
}
