//go:build linux

package executor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type fileStateCloseFeed struct {
	Log
	notices chan sessionlog.Notice
	ended   uuid.UUID
	gone    []uuid.UUID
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

func (f fileStateCloseFeed) EndedOrSetAside(_ context.Context, candidates []uuid.UUID) ([]uuid.UUID, error) {
	var gone []uuid.UUID
	for _, id := range candidates {
		if slices.Contains(f.gone, id) {
			gone = append(gone, id)
		}
	}
	return gone, nil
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
	e.followSessionEnds()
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

// The sessions a group-only executor told its notice are forgotten as each ends, is set aside or
// is found gone by the sweep after a missed notice; a session still live stays told.
func TestToldSessionsAreForgottenWhenTheyEndOrAreSetAside(t *testing.T) {
	ended, aside, missed, live := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	ctx, cancel := context.WithCancel(t.Context())
	feed := fileStateCloseFeed{notices: make(chan sessionlog.Notice, 2), gone: []uuid.UUID{missed}}
	e := &Executor{cfg: Config{Dir: t.TempDir(), Log: feed, Logf: t.Logf}, ctx: ctx,
		namespaceNotice: "group only", told: map[uuid.UUID]struct{}{}}
	t.Cleanup(func() { cancel(); e.wg.Wait() })
	for _, id := range []uuid.UUID{ended, aside, missed, live} {
		if !e.claimNamespaceNotice(id) || e.claimNamespaceNotice(id) {
			t.Fatalf("session %s was not told exactly once", id)
		}
	}
	told := func(id uuid.UUID) bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		_, ok := e.told[id]
		return ok
	}
	e.followSessionEnds()
	testwait.Eventually(t, "the startup sweep to forget a session whose end no notice announced", func() bool { return !told(missed) })
	feed.notices <- sessionlog.Notice{Session: ended, Ended: true}
	feed.notices <- sessionlog.Notice{Session: aside, StateChanged: true}
	testwait.Eventually(t, "the ended and set-aside sessions to be forgotten", func() bool { return !told(ended) && !told(aside) })
	if !told(live) {
		t.Fatal("a live session's told state was dropped")
	}
}

// When the private namespace probe fails, each session's model is told once, on its first tool
// result that the log keeps, with the notice labelled as the harness's: two sessions each get it,
// a second call in a session gets only its output, and a first result the log drops as a duplicate
// (the driver recorded may_have_run first) leaves the notice for the session's next result.
func TestAGroupOnlyExecutorTellsEachSessionOnce(t *testing.T) {
	r := newRig(t)
	_ = r.e.Close()
	wrapper := filepath.Join(t.TempDir(), ToolwrapName)
	script := "#!/bin/sh\nif [ \"$1\" = " + toolwrap.ModeProbeNamespace + " ]; then echo 'forced probe failure' >&2; exit 2; fi\nexec " + toolwrapBin + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r.toolwrap, r.namespaces = wrapper, true
	r.e = r.open()
	if r.e.namespaced || !strings.HasPrefix(r.e.namespaceNotice, "Only process-group cleanup is available on this executor: ") {
		t.Fatalf("the failed probe left namespaced %v, notice %q", r.e.namespaced, r.e.namespaceNotice)
	}
	notice := event.Content{Type: "text", Text: event.HarnessNotice(r.e.namespaceNotice)}
	other := r.log.session(t, r.work)
	content := func(sid uuid.UUID, call string) []event.Content {
		t.Helper()
		r.log.plan(t, sid, call)
		args, err := json.Marshal(shellArgs{Command: "echo " + call})
		if err != nil {
			t.Fatal(err)
		}
		run := command.Run{Session: sid, Call: call, Epoch: r.epoch, Name: "sh", Dir: r.work, Args: args, Env: map[string]string{"PATH": "/usr/bin:/bin"}}
		if err := r.e.Run(testwait.Context(t), run); err != nil {
			t.Fatal(err)
		}
		return testwait.Until(t, "the result of "+call, func() (event.ToolResult, bool) {
			res, _, ok := r.log.result(t, sid, call)
			return res, ok
		}).Result.Content
	}
	output := func(call string) event.Content { return event.Content{Type: "text", Text: call + "\n"} }
	dup := r.log.session(t, r.work)
	gate := filepath.Join(t.TempDir(), "gate")
	r.log.plan(t, dup, "lost")
	lostArgs, err := json.Marshal(shellArgs{Command: "while [ ! -e " + gate + " ]; do sleep 0.05; done; echo lost"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	if err := r.e.Run(ctx, command.Run{Session: dup, Call: "lost", Epoch: r.epoch, Name: "sh", Dir: r.work, Args: lostArgs,
		Env: map[string]string{"PATH": "/usr/bin:/bin"}}); err != nil {
		t.Fatal(err)
	}
	mayHaveRun, err := event.New(event.KindToolResult, event.AuthorDriver, event.ToolResult{CallID: "lost", Status: event.StatusMayHaveRun,
		Result: event.TextResult("the driver could not confirm the stop", true)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.log.Write(ctx, dup, r.epoch, mayHaveRun); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the executor to finish the call whose result the log already holds", func() (bool, bool) {
		_, err := os.Stat(recordPath(r.e.cfg.Dir, dup, "lost"))
		return true, errors.Is(err, os.ErrNotExist)
	})
	if res, _, _ := r.log.result(t, dup, "lost"); res.Status != event.StatusMayHaveRun {
		t.Fatalf("the log kept %+v for the lost call, want the driver's may_have_run", res)
	}
	for _, tc := range []struct {
		sid  uuid.UUID
		call string
		want []event.Content
	}{
		{r.sid, "first", []event.Content{output("first"), notice}},
		{r.sid, "second", []event.Content{output("second")}},
		{other, "other", []event.Content{output("other"), notice}},
		{dup, "after", []event.Content{output("after"), notice}},
	} {
		if got := content(tc.sid, tc.call); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s's result is %+v, want %+v", tc.call, got, tc.want)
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
	run := command.Run{Session: r.sid, Epoch: r.epoch, Call: call, Name: "write", Dir: r.work,
		Args: []byte(`{"path":"should-not-exist","content":"x"}`)}
	err := r.e.Run(testwait.Context(t), run)
	if !errors.Is(err, command.ErrNotStarted) || !strings.Contains(err.Error(), "model reply sequence") {
		t.Fatalf("file run without a reply: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.work, "should-not-exist")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused tool touched its target: %v", err)
	}
}
