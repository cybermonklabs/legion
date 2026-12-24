package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type fileStateCloseFeed struct {
	Log
	notices chan sessionlog.Notice
	ended   uuid.UUID
}

func (f fileStateCloseFeed) Follow(context.Context, string) (<-chan sessionlog.Notice, error) {
	return f.notices, nil
}

func (f fileStateCloseFeed) EndedFileSessions(_ context.Context, candidates []uuid.UUID) ([]uuid.UUID, error) {
	for _, id := range candidates {
		if id == f.ended {
			return []uuid.UUID{id}, nil
		}
	}
	return nil, nil
}

func TestFileStateCleanupCatchesPastAndLiveSessionEnds(t *testing.T) {
	state := t.TempDir()
	past, live := uuid.New(), uuid.New()
	path := func(id uuid.UUID) string { return filepath.Join(sessionDir(state, id), toolwrap.FileState) }
	for _, id := range []uuid.UUID{past, live} {
		if err := os.MkdirAll(path(id), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(recordPath(state, id, "call"), []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	feed := fileStateCloseFeed{notices: make(chan sessionlog.Notice, 1), ended: past}
	e := &Executor{cfg: Config{Dir: state, Log: feed, Logf: t.Logf}, ctx: ctx}
	t.Cleanup(func() { cancel(); e.wg.Wait() })
	e.startFileStateCleanup()
	testwait.Eventually(t, "closed session state removed on startup", func() bool {
		_, err := os.Stat(path(past))
		return os.IsNotExist(err)
	})
	if _, err := os.Stat(path(live)); err != nil {
		t.Fatalf("open session state was removed: %v", err)
	}
	feed.notices <- sessionlog.Notice{Session: live, Ended: true}
	testwait.Eventually(t, "closed session state removed on notice", func() bool {
		_, err := os.Stat(path(live))
		return os.IsNotExist(err)
	})
	for _, id := range []uuid.UUID{past, live} {
		if data, err := os.ReadFile(recordPath(state, id, "call")); err != nil || string(data) != "keep" {
			t.Fatalf("file state cleanup removed a call record: %q %v", data, err)
		}
	}
}

func TestFileReceiptAppendDoesNotClaimADuplicateResult(t *testing.T) {
	r := newRig(t)
	ctx := testwait.Context(t)
	makeResult := func(call string, author event.Author, status event.ResultStatus) event.Event {
		t.Helper()
		ev, err := event.New(event.KindToolResult, author, event.ToolResult{CallID: call, Status: status,
			Result: event.TextResult("result", status != event.StatusOK)})
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	r.log.plan(t, r.sid, "first")
	seq, err := r.log.AppendFileResult(ctx, r.sid, makeResult("first", event.AuthorExecutor, event.StatusOK))
	if err != nil || seq <= 0 {
		t.Fatalf("newly committed file result: %d %v", seq, err)
	}
	r.log.plan(t, r.sid, "uncertain")
	if _, err := r.log.Write(ctx, r.sid, r.epoch, makeResult("uncertain", event.AuthorDriver, event.StatusMayHaveRun)); err != nil {
		t.Fatal(err)
	}
	seq, err = r.log.AppendFileResult(ctx, r.sid, makeResult("uncertain", event.AuthorExecutor, event.StatusOK))
	if err != nil || seq != 0 {
		t.Fatalf("duplicate result must not get a success receipt: %d %v", seq, err)
	}
}

func TestFileRunRequiresModelReplySequence(t *testing.T) {
	r := newRig(t)
	const call = "missing-reply"
	r.log.plan(t, r.sid, call)
	run := Run{Session: r.sid, Epoch: r.epoch, Call: call, Name: "write", Dir: r.work,
		Args: []byte(`{"path":"should-not-exist","content":"x"}`)}
	err := r.e.Run(testwait.Context(t), run)
	if !errors.Is(err, ErrNotStarted) || !strings.Contains(err.Error(), "model reply sequence") {
		t.Fatalf("file run without a reply: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.work, "should-not-exist")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused tool touched its target: %v", err)
	}
}
