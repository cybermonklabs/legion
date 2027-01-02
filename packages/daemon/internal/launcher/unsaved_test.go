package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func missesOf(k *claudeKeeper) *[]error {
	misses := &[]error{}
	k.told = func(missed error) { *misses = append(*misses, missed) }
	return misses
}

func wantLastMiss(t *testing.T, misses []error, when, want string) {
	t.Helper()
	if len(misses) == 0 {
		t.Fatalf("%s the keeper said nothing", when)
	}
	switch last := misses[len(misses)-1]; {
	case want == "" && last != nil:
		t.Fatalf("%s the keeper says that it could not save: %v, want everything saved", when, last)
	case want != "" && (last == nil || !strings.Contains(last.Error(), want)):
		t.Fatalf("%s the keeper says %v, want a failure that holds %q", when, last, want)
	}
}

func TestAKeeperSaysAfterEachPassWhetherTheConversationIsSaved(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.keeper("")
	misses := missesOf(k)
	opens := r.opens(k)
	file := r.file(claudeSession)
	write(t, file, "{\"n\":1}\n", time.Now())
	opens(claudeSession)
	r.save(k)
	wantLastMiss(t, *misses, "after the first save", "")

	appended := k.appendRow
	k.appendRow = func(context.Context, *ompsessions.Conn, string, int64, []byte, time.Time) error {
		return errors.New("the database takes no write")
	}
	r.save(k)
	wantLastMiss(t, *misses, "while the database takes no write and nothing is new", "")
	appendTo(t, file, "{\"n\":2}\n")
	r.save(k)
	wantLastMiss(t, *misses, "while the database takes no write", "the database takes no write")
	r.save(k)
	wantLastMiss(t, *misses, "at the next refusal", "the database takes no write")
	k.appendRow = appended
	r.save(k)
	wantLastMiss(t, *misses, "once the database takes writes again", "")

	appendTo(t, file, "{\"n\":3}\n")
	k.appendRow = func(_ context.Context, _ *ompsessions.Conn, path string, saved int64, _ []byte, _ time.Time) error {
		return &ompsessions.MovedError{Path: path, Saved: saved, Held: saved + 100}
	}
	r.save(k)
	k.appendRow = appended
	r.save(k)
	wantLastMiss(t, *misses, "for a conversation whose row another writer moved", file)
	k.stale = true
	r.save(k)
	wantLastMiss(t, *misses, "once a newer run keeps the conversation", "")
}

func TestAKeeperThatCannotReachTheDatabaseSaysSoOnlyWhenTurnsAreUnsaved(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	command := r.order("")
	command.Claim = "legion-acme-208-tester"
	k, err := agentKeeper(command, r.env, "", r.log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k.close)
	k.own(command.Claim, command.Generation, "launcher-1")
	if err := k.open(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	misses := missesOf(k)
	opens := r.opens(k)
	file := r.file(claudeSession)
	write(t, file, "{\"n\":1}\n", time.Now())
	opens(claudeSession)
	r.save(k)
	wantLastMiss(t, *misses, "after the first save", "")

	reachable := k.sessions.dsnFile
	k.sessions.dsnFile = filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(k.sessions.dsnFile, []byte("postgres://legion@127.0.0.1:1/away?connect_timeout=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	closeSessions(k.conn)
	r.save(k)
	wantLastMiss(t, *misses, "while the database is away and the agent rests", "")
	appendTo(t, file, "{\"n\":2}\n")
	r.save(k)
	wantLastMiss(t, *misses, "while the database is away and the agent works", "127.0.0.1")
	opens(nextClaudeSession)
	r.save(k)
	wantLastMiss(t, *misses, "while the database is away and the agent opened a new conversation", "127.0.0.1")
	k.sessions.dsnFile = reachable
	r.save(k)
	wantLastMiss(t, *misses, "once the database is back", "")
	r.wantRow(file, "{\"n\":1}\n{\"n\":2}\n", "once the database is back")
}

func TestTheKeeperOfCodexSaysThatTheConversationIsNotSaved(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.codexKeeper("", 1)
	misses := missesOf(k)
	rollout := filepath.Join(r.state, codexHomeDir, "sessions", "2026", "12", "31", "rollout-2026-12-31T00-41-25-"+codexThread+".jsonl")
	r.opens(k)(codexThread)
	write(t, rollout, "{\"n\":1}\n", time.Now())
	r.save(k)
	wantLastMiss(t, *misses, "after the first save", "")
	appended := k.appendRow
	k.appendRow = func(context.Context, *ompsessions.Conn, string, int64, []byte, time.Time) error {
		return errors.New("the database takes no write")
	}
	appendTo(t, rollout, "{\"n\":2}\n")
	r.save(k)
	wantLastMiss(t, *misses, "while the database takes no write", "the database takes no write")
	k.appendRow = appended
	r.save(k)
	wantLastMiss(t, *misses, "once the database takes writes again", "")
}

func TestAResumedConversationThatIsSavedIsNotUnsavedWhileTheStoreIsAway(t *testing.T) {
	t.Parallel()
	const saved = "{\"n\":1}\n"
	r := newRunKeeperRig(t)
	claim := "legion-acme-208-tester"
	first := r.claimedKeeper("", claim, 1)
	opens := r.opens(first)
	file := r.file(claudeSession)
	write(t, file, saved, time.Now())
	opens(claudeSession)
	r.save(first)
	r.wantRow(file, saved, "before the resume")
	first.close()

	k := r.claimedKeeper(claudeSession, claim, 2)
	misses := missesOf(k)
	k.sessions.dsnFile = filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(k.sessions.dsnFile, []byte("postgres://legion@127.0.0.1:1/away?connect_timeout=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	closeSessions(k.conn)
	r.save(k)
	wantLastMiss(t, *misses, "while the store is away and the resumed agent rests", "")
	write(t, file, "{\"n\":2}\n", time.Now().Add(time.Second))
	r.save(k)
	wantLastMiss(t, *misses, "after the resumed agent wrote other content of the same length", "127.0.0.1")
	appendTo(t, file, "{\"n\":2}\n")
	r.save(k)
	wantLastMiss(t, *misses, "while the store is away and the resumed agent works", "127.0.0.1")
}

func TestTheLastSaveOfARunSaysThatItsConversationIsNotSaved(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	k := r.keeper("")
	k.quit, k.done = make(chan struct{}), make(chan struct{})
	close(k.done)
	out := &lockedBuffer{}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, writer: shimwire.NewWriter(out), stderr: &lockedBuffer{}, cfg: Config{StopGrace: time.Minute}}
	program := exec.Command("/bin/true")
	if err := program.Start(); err != nil {
		t.Fatal(err)
	}
	active := &child{generation: 9, pid: program.Process.Pid, process: program.Process, dir: t.TempDir(), done: make(chan struct{}), keeper: k,
		agentRun: &shimwire.LauncherAgent{Session: "ses-1", Conversation: "ses-1"}}
	m.child = active
	since := time.Date(2026, 12, 31, 19, 0, 0, 0, time.UTC)
	k.told = func(error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		active.unsaved = &shimwire.LauncherUnsaved{Since: since, Error: "the store takes no write"}
		active.agentRun = &shimwire.LauncherAgent{Session: "ses-1", Conversation: "ses-1", Unsaved: active.unsaved}
	}

	m.wait(program, active)

	states := decodeStates(t, out.String())
	told := slices.ContainsFunc(states, func(state shimwire.LauncherState) bool {
		return state.Child != nil && state.Child.Agent != nil && state.Child.Agent.Unsaved != nil && state.Child.Agent.Unsaved.Since.Equal(since)
	})
	if last := states[len(states)-1]; !told || last.Child != nil || last.LastExit == nil {
		t.Errorf("the launcher said %+v, want that the conversation is not saved, and then the exit", states)
	}
}

func TestTheLauncherTellsOfAnUnsavedConversationAfterAMinuteAndOfItsEnd(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	keeper := r.keeper("")
	file := r.file(claudeSession)
	began := time.Now().UTC()
	write(t, file, "{\"n\":1}\n", began)
	out := &lockedBuffer{}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, writer: shimwire.NewWriter(out)}
	m.child = &child{generation: 9, pid: 42, keeper: keeper}
	daemon := &agentDaemon{m: m, generation: 9, active: m.child}
	states := 0
	next := func(what string) *shimwire.LauncherUnsaved {
		t.Helper()
		testwait.Eventually(t, what, func() bool { return strings.Count(out.String(), "\n") > states })
		last := decodeStates(t, out.String())[states].Child
		states++
		if last == nil || last.Agent == nil {
			t.Fatalf("%s: the state is %#v, want one with the conversation", what, last)
		}
		return last.Agent.Unsaved
	}
	saveAt := func(at time.Time, tells bool) {
		t.Helper()
		before := m.child.agentRun
		keeper.told = func(err error) { m.conversationMissed(m.child, err, at) }
		r.save(keeper)
		if told := m.child.agentRun != before; told != tells {
			t.Fatalf("at %s the launcher tells of a change = %t, want %t", at.Format(time.TimeOnly), told, tells)
		}
	}
	daemon.Changed(agentrun.State{Conversation: claudeSession})
	if unsaved := next("the state of the open conversation"); unsaved != nil {
		t.Fatalf("a saved conversation is told as unsaved: %+v", unsaved)
	}
	saveAt(began, false)
	r.wantRow(file, "{\"n\":1}\n", "before taking storage away")
	dsn := keeper.sessions.dsnFile
	away := filepath.Join(t.TempDir(), "unavailable-session-dsn")
	failSaves := func() {
		keeper.sessions.dsnFile = away
		closeSessions(keeper.conn)
	}
	appendTo(t, file, "{\"n\":2}\n")
	failSaves()
	began = began.Add(time.Minute)
	saveAt(began, false)
	saveAt(began.Add(59*time.Second), false)
	saveAt(began.Add(time.Minute), true)
	unsaved := next("the state after a minute of refusals")
	if unsaved == nil || !unsaved.Since.Equal(began) || !strings.Contains(unsaved.Error, "read the database URL file: it does not exist") {
		t.Fatalf("after a minute the state says %+v, want the save error since %s", unsaved, began)
	}
	saveAt(began.Add(2*time.Minute), false)
	daemon.Changed(agentrun.State{Conversation: claudeSession, Turn: "turn-2"})
	if again := next("the state of the next turn"); again == nil || !again.Since.Equal(began) {
		t.Fatalf("the state of the next turn says %+v, want the same refusals since %s", again, began)
	}
	keeper.sessions.dsnFile = dsn
	saveAt(began.Add(3*time.Minute), true)
	if saved := next("the state once the conversation is saved"); saved != nil {
		t.Fatalf("the conversation is saved, and the state says %+v", saved)
	}
	r.wantRow(file, "{\"n\":1}\n{\"n\":2}\n", "after restoring storage")

	appendTo(t, file, "{\"n\":3}\n")
	failSaves()
	began = began.Add(4 * time.Minute)
	saveAt(began, false)
	saveAt(began.Add(time.Minute), true)
	if again := next("the state after a second outage"); again == nil || !again.Since.Equal(began) {
		t.Fatalf("the state after the second outage says %+v, want refusals since %s", again, began)
	}
}
