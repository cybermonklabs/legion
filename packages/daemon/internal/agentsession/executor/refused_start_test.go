//go:build linux

package executor

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type refuseToolStarted struct{ Log }

func (l refuseToolStarted) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	if len(evs) == 1 && evs[0].Kind == event.KindToolStarted {
		return nil, sessionlog.ErrFenced
	}
	return l.Log.Write(ctx, sid, epoch, evs...)
}

func TestARefusedToolStartedRunsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	_ = r.e.Close()
	cfg := r.e.cfg
	cfg.Log = refuseToolStarted{Log: r.log}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	inc, err := r.log.RegisterExecutor(testwait.Context(t), sessionlog.Registration{
		Executor:    sessionlog.Executor{ID: cfg.ID, URL: "http://127.0.0.1:1", Token: "test", Incarnation: uuid.New()},
		HostRef:     "rig-host",
		Evidence:    "reaper",
		RecordDirID: uuid.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.BindRegistration(inc)
	r.e = e
	mark := filepath.Join(t.TempDir(), "refused-ran")
	err = r.e.Run(testwait.Context(t), r.command("refused", shellArgs{Command: "touch " + mark}))
	if !errors.Is(err, command.ErrNotStarted) {
		t.Errorf("Run with its tool_started refused answered %v, want ErrNotStarted", err)
	}
	if testwait.Holds(time.Second, testwait.Poll, func() bool { return fileExists(mark) }) {
		t.Fatal("the tool ran although its tool_started was refused")
	}
}
