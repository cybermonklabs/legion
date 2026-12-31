package journal

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
)

func written(t *testing.T, j *Journal) string {
	t.Helper()
	data, err := json.Marshal(j.state)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func copyOf(t *testing.T, dir string) string {
	t.Helper()
	copied := filepath.Join(t.TempDir(), "agent")
	if err := os.CopyFS(copied, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	return copied
}

type killed struct {
	step    string
	dir     string
	renamed bool
}

type killer struct {
	t     *testing.T
	dir   string
	disk  disk
	steps []string
	kills []killed
}

func (k *killer) kill(step string, renamed bool) {
	k.t.Helper()
	k.kills = append(k.kills, killed{step: step, dir: copyOf(k.t, k.dir), renamed: renamed})
}

func (k *killer) watched() disk {
	renamed := false
	return disk{
		create: func(dir *os.File) (*os.File, error) {
			renamed = false
			k.kill("before the temporary file", renamed)
			file, err := k.disk.create(dir)
			k.steps = append(k.steps, "create")
			k.kill("after the temporary file", renamed)
			return file, err
		},
		sync: func(file *os.File) error {
			info, err := file.Stat()
			if err != nil {
				return err
			}
			step := "sync the file"
			if info.IsDir() {
				step = "sync the directory"
			}
			k.kill("before: "+step, renamed)
			err = k.disk.sync(file)
			k.steps = append(k.steps, step)
			k.kill("after: "+step, renamed)
			return err
		},
		rename: func(dir *os.File, from, to string) error {
			err := k.disk.rename(dir, from, to)
			k.steps = append(k.steps, "rename")
			renamed = true
			k.kill("after the rename", renamed)
			return err
		},
	}
}

func noSync(*os.File) error { return nil }

func TestAKillAtEachStepOfASaveLeavesTheStateBeforeOrAfterTheChange(t *testing.T) {
	t.Parallel()
	at := start
	now := func() time.Time { at = at.Add(time.Second); return at }
	dir := t.TempDir()
	j, err := Open(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	j.disk.sync = noSync
	k := &killer{t: t, dir: dir, disk: j.disk}
	j.disk = k.watched()

	var turn, first string
	begin := func(kind Kind, message string) func() error {
		return func() error {
			begun, err := j.BeginTurn(kind, message, "", 0, false)
			turn = begun.ID
			return err
		}
	}
	end := func(ending Ending, keys ...string) func() error {
		return func() error { _, err := j.EndTurn(turn, ending, keys); return err }
	}
	busy := func(message string) func() error {
		return func() error { _, err := j.Busy(message); return err }
	}
	changes := []struct {
		name string
		do   func() error
	}{
		{"NewRun", func() error { return j.NewRun("run-1") }},
		{"SetConversation", func() error { return j.SetConversation(Conversation{ID: "conversation-1", Directory: "/work"}) }},
		{"BeginTurn for a message", begin(KindWork, "message-1")},
		{"Shown", func() error { return j.Shown(turn, "message-1") }},
		{"SetWantsTask", j.SetWantsTask},
		{"SetLaunch", func() error { return j.SetLaunch(launch(1)) }},
		{"Busy", busy("message-2")},
		{"Read", func() error { return j.Read(turn, "message-2") }},
		{"EndTurn completed", func() error { first = turn; return end(Ending{Reason: launcherwire.EndReasonCompleted}, "report-1")() }},
		{"BeginTurn without a message", begin(KindWork, "")},
		{"EndTurn failed", end(Ending{Reason: launcherwire.EndReasonFailed, NextTry: start.Add(time.Hour)})},
		{"BeginTurn of the program", begin(KindProgram, "")},
		{"Busy before the stop", busy("message-3")},
		{"Stop", func() error { return j.Stop(turn) }},
		{"EndTurn stopped", end(Ending{Reason: launcherwire.EndReasonCompleted})},
		{"BeginTurn of the program after the stop", begin(KindProgram, "")},
		{"Settle", func() error { return j.Settle(turn) }},
		{"EndTurn settled", end(Ending{Reason: launcherwire.EndReasonFailed})},
		{"BeginSettled", func() error { begun, err := j.BeginSettled(); turn = begun.ID; return err }},
		{"EndTurn settled from its start", end(Ending{Reason: launcherwire.EndReasonInterrupted})},
		{"Confirm", func() error { return j.Confirm(first) }},
		{"ClearLaunch", j.ClearLaunch},
		{"NewRun again", func() error { return j.NewRun("run-2") }},
	}
	kills := 0
	for _, change := range changes {
		before := written(t, j)
		k.steps, k.kills = nil, nil
		if err := change.do(); err != nil {
			t.Fatalf("%s: %v", change.name, err)
		}
		after := written(t, j)
		if before == after {
			t.Errorf("%s changed nothing", change.name)
		}
		if want := []string{"create", "sync the file", "rename", "sync the directory"}; !slices.Equal(k.steps, want) {
			t.Errorf("%s took the steps %q, want one save with the steps %q", change.name, k.steps, want)
		}
		k.kill("after the method returned", true)
		for _, kill := range k.kills {
			kills++
			want, which := before, "before"
			if kill.renamed {
				want, which = after, "after"
			}
			opened, err := Open(kill.dir, now)
			if err != nil {
				t.Errorf("%s, killed %s: open: %v", change.name, kill.step, err)
				continue
			}
			if got := written(t, opened); got != want {
				t.Errorf("%s, killed %s:\n got %s\nwant the state %s the change:\n     %s", change.name, kill.step, got, which, want)
			}
			if left := names(t, kill.dir); slices.ContainsFunc(left, func(name string) bool { return name != fileName && name != lockName }) {
				t.Errorf("%s, killed %s: the directory has %q after the open", change.name, kill.step, left)
			}
			if err := opened.Close(); err != nil {
				t.Errorf("%s, killed %s: close: %v", change.name, kill.step, err)
			}
		}
	}
	if want := len(changes) * 8; kills != want {
		t.Errorf("the test killed %d times, want %d", kills, want)
	}
}

func TestAKillAroundEndTurnLeavesEachKeyInOneEnd(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.end(r.begin(""), launcherwire.EndReasonCompleted, "a")
	turn := r.begin("")
	k := &killer{t: t, dir: r.dir, disk: r.disk}
	r.disk = k.watched()
	r.end(turn, launcherwire.EndReasonCompleted, "a", "b")
	k.kill("after EndTurn returned", true)
	if len(k.kills) != 8 {
		t.Errorf("the test killed %d times, want 8", len(k.kills))
	}
	for _, kill := range k.kills {
		next := &rig{t: t, dir: kill.dir, at: start}
		next.reopen()
		if _, open := next.OpenTurn(); open == kill.renamed {
			t.Errorf("killed %s: the turn is open: %v", kill.step, open)
		} else if open {
			next.end(turn, launcherwire.EndReasonInterrupted, "a", "b")
		}
		next.end(next.begin(""), launcherwire.EndReasonCompleted, "a", "b", "c")
		next.reopen()
		var keys []string
		for _, end := range next.Unconfirmed() {
			keys = append(keys, end.Saved...)
		}
		if !slices.Equal(keys, []string{"a", "b", "c"}) {
			t.Errorf("killed %s: the ends have the keys %q, want each one once", kill.step, keys)
		}
		next.must(next.Close())
	}
}

func TestAFailedSaveChangesNothingInMemory(t *testing.T) {
	t.Parallel()
	failure := errors.New("the disk is full")
	steps := map[string]func(*disk){
		"create": func(d *disk) { d.create = func(*os.File) (*os.File, error) { return nil, failure } },
		"sync the file": func(d *disk) {
			d.sync = func(*os.File) error { return failure }
		},
		"rename": func(d *disk) { d.rename = func(*os.File, string, string) error { return failure } },
	}
	for step, fail := range steps {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.must(r.SetLaunch(launch(1)))
			turn := r.begin("message-1")
			before, working := written(t, r.Journal), r.disk
			fail(&r.disk)
			if _, err := r.EndTurn(turn, Ending{Reason: launcherwire.EndReasonCompleted}, []string{"report-1"}); !errors.Is(err, failure) {
				t.Errorf("EndTurn = %v, want the error of the disk", err)
			}
			if err := r.SetLaunch(launch(2)); !errors.Is(err, failure) {
				t.Errorf("SetLaunch = %v, want the error of the disk", err)
			}
			if after := written(t, r.Journal); after != before {
				t.Errorf("after the failed saves:\n got %s\nwant %s", after, before)
			}
			if left := names(t, r.dir); !slices.Equal(left, []string{lockName, fileName}) {
				t.Errorf("after the failed saves the directory has %q", left)
			}
			r.disk = working
			r.must(r.SetLaunch(launch(1)))
			r.reopen()
			if after := written(t, r.Journal); after != before {
				t.Errorf("opened after a save that repeats the state in memory:\n got %s\nwant %s", after, before)
			}
		})
	}
}

func TestAChangeCountsWhenOnlyTheSyncOfItsDirectoryFails(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	failure := errors.New("the directory cannot be synced")
	fails, saves, synced := true, 0, 0
	r.disk.create = func(dir *os.File) (*os.File, error) { saves++; return createPrivate(dir) }
	r.disk.sync = func(file *os.File) error {
		info, err := file.Stat()
		switch {
		case err != nil || !info.IsDir():
			return err
		case fails:
			return failure
		}
		synced++
		return nil
	}
	check := func(change string, err error) {
		t.Helper()
		if !errors.Is(err, ErrNotSynced) || !errors.Is(err, failure) {
			t.Errorf("%s = %v, want ErrNotSynced with the error of the disk", change, err)
		}
		restarted, err := Open(copyOf(t, r.dir), time.Now)
		r.must(err)
		if memory, disk := written(t, r.Journal), written(t, restarted); memory != disk {
			t.Errorf("%s is on the disk and not in the journal:\n     the disk has %s\nthe journal has %s", change, disk, memory)
		}
		r.must(restarted.Close())
	}
	turn, err := r.BeginTurn(KindWork, "message-1", "", 0, false)
	check("BeginTurn", err)
	if open, _ := r.OpenTurn(); turn.ID == "" || open.ID != turn.ID {
		t.Errorf("BeginTurn gave the turn %q, and the open turn is %q", turn.ID, open.ID)
	}
	busy, err := r.Busy("message-2")
	check("Busy", err)
	if busy != turn.ID {
		t.Errorf("Busy gave the turn %q, want %q", busy, turn.ID)
	}
	end, err := r.EndTurn(turn.ID, Ending{Reason: launcherwire.EndReasonFailed, NextTry: start.Add(time.Hour)}, []string{"report-1"})
	check("EndTurn", err)
	if !errors.Is(err, ErrNoNewTry) || end.Turn != turn.ID || end.Number != 1 {
		t.Errorf("EndTurn = %+v, %v, want end 1 of %q with ErrNoNewTry too", end, err, turn.ID)
	}
	if saves != 3 {
		t.Errorf("the journal saved %d times for 3 changes", saves)
	}

	check("SetLaunch", r.SetLaunch(launch(1)))
	fails = false
	if err := r.SetLaunch(launch(1)); err != nil || synced != 1 {
		t.Errorf("the same SetLaunch again = %v after %d syncs of the directory, want nil after one", err, synced)
	}
}

func TestAnEmptyJournalIsPrivateOnTheRealDisk(t *testing.T) {
	t.Parallel()
	shared := t.TempDir()
	if err := os.Chmod(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{shared, filepath.Join(shared, "agent")} {
		j, err := Open(dir, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		if got := written(t, j); got != `{"v":1}` {
			t.Errorf("a new journal is %s", got)
		}
		if err := j.NewRun("run-1"); err != nil {
			t.Fatal(err)
		}
		for path, want := range map[string]fs.FileMode{dir: 0o700, filepath.Join(dir, fileName): 0o600, filepath.Join(dir, lockName): 0o600} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != want {
				t.Errorf("the mode of %s is %o, want %o", path, got, want)
			}
		}
	}
}

func TestOpenSyncsTheParentAlsoAfterAnOpenThatCouldNot(t *testing.T) {
	t.Parallel()
	for how, end := range map[string]string{"a plain path": "", "a slash at the end": "/"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			parent := t.TempDir()
			failure := errors.New("the parent cannot be synced")
			fails := true
			var synced []string
			openIt := func() (*Journal, error) {
				return open(filepath.Join(parent, "agent")+end, time.Now, syscall.Flock, func(directory *os.File) error {
					if fails {
						return failure
					}
					synced = append(synced, directory.Name())
					return nil
				})
			}
			if _, err := openIt(); !errors.Is(err, failure) {
				t.Fatalf("Open = %v, want the error of the sync", err)
			}
			fails = false
			j, err := openIt()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(synced, []string{parent}) {
				t.Errorf("the next Open synced %q before it returned, want the parent %q", synced, parent)
			}
			if err := j.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOpenRefusesAnEmptyPath(t *testing.T) {
	t.Chdir(t.TempDir())
	if _, err := Open("", time.Now); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Open of an empty path = %v, want an error that says it does not exist", err)
	}
	if made := names(t, "."); len(made) != 0 {
		t.Errorf("Open of an empty path made %q in the current directory", made)
	}
}

func TestOpenRefusesAFileThatItCannotRead(t *testing.T) {
	t.Parallel()
	files := map[string]func(path string) error{
		"not JSON":        func(path string) error { return os.WriteFile(path, []byte("{\"v\":1"), 0o600) },
		"empty":           func(path string) error { return os.WriteFile(path, nil, 0o600) },
		"null":            func(path string) error { return os.WriteFile(path, []byte("null"), 0o600) },
		"no version":      func(path string) error { return os.WriteFile(path, []byte("{}"), 0o600) },
		"another version": func(path string) error { return os.WriteFile(path, []byte("{\"v\":2}"), 0o600) },
		"a directory":     func(path string) error { return os.Mkdir(path, 0o700) },
	}
	for name, write := range files {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, fileName)
			if err := write(path); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				_, err := Open(dir, time.Now)
				if err == nil || !strings.Contains(err.Error(), path) || errors.Is(err, ErrInUse) {
					t.Errorf("Open = %v, want an error of the file that names %s", err, path)
				}
				if says := err != nil && strings.Contains(err.Error(), ForAPerson); says != (name != "another version") {
					t.Errorf("Open = %v, which says what a person has to do: %t, want %t", err, says, !says)
				}
			}
		})
	}
}

func TestARefusalSaysWhatAPersonHasToDoOnlyWhenWhatLiesAtThePathIsTheCause(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		says bool
	}{
		"content that cannot be read as a journal": {errors.New("unexpected end of JSON input"), true},
		"a file where a directory belongs":         {&fs.PathError{Op: "open", Path: "/state/agent", Err: syscall.ENOTDIR}, true},
		"a directory where a file belongs":         {&fs.PathError{Op: "remove", Path: "/state/agent", Err: syscall.EISDIR}, true},
		"no permission":                            {&fs.PathError{Op: "open", Path: "/state/agent", Err: syscall.EACCES}, false},
		"a full disk":                              {&fs.PathError{Op: "mkdir", Path: "/state/agent", Err: syscall.ENOSPC}, false},
		"a disk that cannot be read":               {&fs.PathError{Op: "read", Path: "/state/agent", Err: syscall.EIO}, false},
		"a disk that takes no change":              {&fs.PathError{Op: "mkdir", Path: "/state/agent", Err: syscall.EROFS}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := Refusal(tc.err)
			if says := strings.Contains(err.Error(), ForAPerson); !errors.Is(err, tc.err) || says != tc.says {
				t.Errorf("Refusal = %v, which says what a person has to do: %t, want %t", err, says, tc.says)
			}
		})
	}
	dir := t.TempDir()
	full := &fs.PathError{Op: "sync", Path: dir, Err: syscall.ENOSPC}
	_, err := open(dir, time.Now, syscall.Flock, func(*os.File) error { return full })
	if !errors.Is(err, full) || strings.Contains(err.Error(), ForAPerson) {
		t.Errorf("Open on a full disk = %v, want its error without what a person has to do", err)
	}
}

func TestAJournalIsOpenOnceUntilItIsClosed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for run := range 3 {
		if _, err := Open(r.dir, time.Now); !errors.Is(err, ErrInUse) || strings.Contains(err.Error(), ForAPerson) {
			t.Fatalf("run %d: Open of a journal that is open = %v, want ErrInUse, and nothing that a person has to do", run, err)
		}
		r.end(r.begin(""), launcherwire.EndReasonCompleted)
		closed := r.Journal
		r.reopen()
		if ends := r.Unconfirmed(); len(ends) != run+1 {
			t.Errorf("run %d: the journal has %d ends after Close and Open, want %d", run, len(ends), run+1)
		}
		if err := closed.SetLaunch(launch(1)); !errors.Is(err, os.ErrClosed) {
			t.Errorf("run %d: SetLaunch after Close = %v, want os.ErrClosed", run, err)
		}
		if err := closed.Close(); err != nil {
			t.Errorf("run %d: a second Close = %v", run, err)
		}
	}
	r.reopen()
	if got, has := r.Launch(); has {
		t.Errorf("a journal that was closed wrote the launch %+v", got)
	}
}

func TestCloseGivesTheLockBackWhileAChildStarts(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	forked, err := syscall.Dup(int(r.lock.Fd()))
	r.must(err)
	defer func() { r.must(syscall.Close(forked)) }()
	r.must(r.Close())
	if _, err := Open(r.dir, time.Now); err != nil {
		t.Errorf("Open after Close, while a child that is not yet its own program has the file = %v", err)
	}
}

const holderVariable = "JOURNAL_TEST_HOLDER"

func TestHolderHelper(t *testing.T) {
	t.Parallel()
	dir := os.Getenv(holderVariable)
	if dir == "" {
		return
	}
	j, err := Open(dir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	agent := exec.Command("cat")
	agent.Stdin, agent.Stdout = os.Stdin, os.Stdout
	if err := errors.Join(agent.Run(), j.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestTheLockEndsWithTheLauncherAndNotWithItsChild(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.must(r.Close())
	self, err := os.Executable()
	r.must(err)
	stdin, toAgent, err := os.Pipe()
	r.must(err)
	defer func() { r.must(toAgent.Close()) }()
	fromAgent, stdout, err := os.Pipe()
	r.must(err)
	defer func() { r.must(fromAgent.Close()) }()
	launcher := exec.Command(self, "-test.run=^TestHolderHelper$")
	launcher.Env = append(os.Environ(), holderVariable+"="+r.dir, "TEST_TOTAL_SHARDS=")
	launcher.Stdin, launcher.Stdout = stdin, stdout
	r.must(launcher.Start())
	r.must(errors.Join(stdin.Close(), stdout.Close()))
	answers := bufio.NewReader(fromAgent)
	agentAnswers := func(when string) {
		t.Helper()
		if _, err := toAgent.WriteString(when + "\n"); err != nil {
			t.Fatal(err)
		}
		if answer, err := answers.ReadString('\n'); answer != when+"\n" {
			t.Fatalf("the agent answered %q, %v, want %q", answer, err, when)
		}
	}
	agentAnswers("the launcher runs")
	if _, err := Open(r.dir, time.Now); !errors.Is(err, ErrInUse) {
		t.Errorf("Open while another launcher has the journal open = %v, want ErrInUse", err)
	}
	r.must(launcher.Process.Kill())
	if err := launcher.Wait(); err == nil {
		t.Error("the launcher ended before it was killed")
	}
	agentAnswers("the launcher is dead")
	next, err := Open(r.dir, time.Now)
	if err != nil {
		t.Fatalf("Open while the agent of a dead launcher lives = %v", err)
	}
	if !next.Locked() {
		t.Error("the next launcher holds no lock")
	}
	agentAnswers("the next launcher runs")
}

func TestAFileSystemWithoutLocksIsNotHidden(t *testing.T) {
	t.Parallel()
	for _, refusal := range []error{syscall.ENOLCK, syscall.ENOSYS, syscall.EOPNOTSUPP} {
		j, err := open(t.TempDir(), time.Now, func(int, int) error { return refusal }, noSync)
		if err != nil {
			t.Errorf("Open where a lock gives %q = %v, want a journal", refusal, err)
			continue
		}
		if j.Locked() {
			t.Errorf("Locked is true where a lock gives %q", refusal)
		}
		if err := errors.Join(j.NewRun("run-1"), j.Close()); err != nil {
			t.Errorf("NewRun and Close where a lock gives %q = %v", refusal, err)
		}
	}
	if _, err := open(t.TempDir(), time.Now, func(int, int) error { return syscall.EIO }, noSync); !errors.Is(err, syscall.EIO) {
		t.Errorf("Open where a lock fails = %v, want the error of the lock", err)
	}
	if r := newRig(t); !r.Locked() {
		t.Error("Locked is false on a file system with locks")
	}
}

func TestAJournalThatAnEarlierReleaseWroteOpens(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"state.json": `{"v":1,"conversation":{"id":"conversation-1","cwd":"/work"},` +
			`"launch":{"issue":"TEST-1","task":"implement","attempt":"attempt-1","launch":1,"binding_id":"binding-1"}}`,
		"state.json.new":        `{"v":1`,
		"state.json.new.A7":     `{"v":1`,
		"state.json.newer-copy": `{"v":1}`,
		"lock":                  "",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	j, err := Open(dir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if got, has := j.Launch(); !has || got != launch(1) {
		t.Errorf("the journal has the launch %+v, %t; want %+v", got, has, launch(1))
	}
	kept := []string{lockName, fileName, "state.json.newer-copy"}
	if left := names(t, dir); !slices.Equal(left, kept) {
		t.Errorf("after the open the directory has %q, want only what a save left behind removed", left)
	}
	if err := j.SetLaunch(launch(2)); err != nil {
		t.Fatal(err)
	}
	if left := names(t, dir); !slices.Equal(left, kept) {
		t.Errorf("after a save the directory has %q", left)
	}
}
