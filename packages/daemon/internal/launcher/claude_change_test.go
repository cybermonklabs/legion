package launcher

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func pluginWrites(list, entry string) error {
	file, err := os.OpenFile(list, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(entry)
	return errors.Join(err, file.Close())
}

type openedProgram struct {
	agentrun.Program
	hook func()
}

func (p openedProgram) Open(context.Context, *acpclient.Conn, string, bool) (*acpclient.Session, error) {
	p.hook()
	return nil, nil
}

func (r *runKeeperRig) programOpens(k *claudeKeeper, conversation string, hook func()) error {
	k.clock = clocktest.New(time.Now())
	go k.run()
	_, err := keptProgram{openedProgram{hook: hook}, k}.Open(r.t.Context(), nil, conversation, false)
	return err
}

func (r *runKeeperRig) listOnDisk(transcript string) string {
	r.t.Helper()
	list, err := os.ReadFile(ompsessions.KeeperSourcesPath(transcript))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.t.Error(err)
	}
	return string(list)
}

func (r *runKeeperRig) loseDatabase(k *claudeKeeper) (comesBack func()) {
	r.t.Helper()
	file := shimwire.EnvValue(r.env, ompsessions.DSNFileVariable)
	dsn := local(r.t, file)
	write(r.t, file, "postgres://legion@127.0.0.1:1/none?sslmode=disable&connect_timeout=1\n", time.Now())
	if err := k.conn.Close(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	return func() { write(r.t, file, dsn, time.Now()) }
}

func smallDisk(t *testing.T) string {
	t.Helper()
	requireUserNamespaces(t)
	holder := exec.Command("unshare", "-Urm", "sh", "-c", `mount -t tmpfs -o size=64k tmpfs "$1" && cd "$1" && echo mounted && exec sleep 600`, "_", t.TempDir())
	said, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	holder.Stderr = log
	t.Cleanup(pgDiskHolder(t, holder))
	if line, err := bufio.NewReader(said).ReadString('\n'); err != nil {
		t.Fatalf("mount a small disk: it said %q (%v) and %s", line, err, log)
	}
	return fmt.Sprintf("/proc/%d/cwd", holder.Process.Pid)
}

func fillAllBut(t *testing.T, filler string, free int64) {
	t.Helper()
	if err := os.WriteFile(filler, make([]byte, 1<<20), 0o600); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("fill the small disk: %v, want %v", err, syscall.ENOSPC)
	}
	info, err := os.Stat(filler)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filler, info.Size()-free); err != nil {
		t.Fatal(err)
	}
}

func TestUnderAClaimATurnGoesOnWhenTheSavedSourcesDoNotFitOnTheDiskAndTheNextOneCompletesThem(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	project := filepath.Dir(r.file(claudeSession))
	if err := os.MkdirAll(filepath.Dir(project), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(smallDisk(t), project); err != nil {
		t.Fatal(err)
	}
	var saved string
	for n := range 3 {
		saved += fmt.Sprintf("{\"session\":\"session-%d\",\"complete\":true,\"sources\":[%q]}\n", n, strings.Repeat("s", 3000))
	}
	first := r.keptEarlier("role-n", saved)
	list := ompsessions.KeeperSourcesPath(first)
	if err := os.Remove(list); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(r.state, agentConfigDir, "legion-phase-stall-"+claudeSession+".json")
	write(t, record, `{"count":1}`, time.Now())
	filler := filepath.Join(project, "filler")
	fillAllBut(t, filler, int64(os.Getpagesize()))

	k := r.claimedKeeper("", "role-n", 2)
	r.opens(k)(claudeSession)
	r.save(k)
	if cut := local(t, list); cut == "" || strings.HasSuffix(cut, "\n") || !strings.HasPrefix(saved, cut) {
		t.Fatalf("the full disk took %d bytes of the list, want a beginning of it that ends inside an entry; the keeper logged %q", len(cut), r.log.String())
	}
	if got := strings.TrimSpace(r.row(record)); got != `{"count":1}` {
		t.Errorf("after the failed write the table holds the conversation's record %q, want it saved; the keeper logged %q", got, r.log.String())
	}
	if log := r.log.String(); !strings.Contains(log, list) || !strings.Contains(log, syscall.ENOSPC.Error()) {
		t.Errorf("the keeper logged %q, want the list and why it could not be written", log)
	}
	marked := saved + string(ompsessions.KeeperIncompleteSources(claudeSession))
	r.wantList(first, marked, "after the failed write")

	if err := os.Remove(filler); err != nil {
		t.Fatal(err)
	}
	k = r.claimedKeeper("", "role-n", 3)
	r.opens(k)(claudeSession)
	r.save(k)
	if got := local(t, list); got != marked {
		t.Errorf("once the disk had room again the list on it is %d bytes, want all %d of the saved one", len(got), len(marked))
	}
}

func TestUnderAClaimASourceListThatTakesNoMarkIsTakenAwayBeforeTheProgramOpensTheConversation(t *testing.T) {
	t.Parallel()
	const cut = `{"session":"session-1","complete":`
	entry := func(source int) string {
		return fmt.Sprintf("%strue,\"sources\":[%q]}\n", cut, strings.Repeat("s", source))
	}
	known := entry(os.Getpagesize() - len(entry(0)))
	saved := known + keeperOrderSourceLine(2)
	for _, tc := range []struct {
		name, local string
		away        bool
	}{
		{"the disk takes nothing", known, false},
		{"the disk takes only the end of the cut line", known[:len(known)-1], false},
		{"the database does not answer", known, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRunKeeperRig(t)
			project := filepath.Dir(r.file(claudeSession))
			if err := os.MkdirAll(filepath.Dir(project), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(smallDisk(t), project); err != nil {
				t.Fatal(err)
			}
			first := r.keptEarlier("role-q", saved)
			list, filler := ompsessions.KeeperSourcesPath(first), filepath.Join(project, "filler")
			write(t, list, tc.local, time.Now())
			fillAllBut(t, filler, 0)
			k, comesBack := r.claimedKeeper("", "role-q", 2), func() {}
			if tc.away {
				comesBack = r.loseDatabase(k)
			}
			var found string
			if err := r.programOpens(k, claudeSession, func() {
				found = r.listOnDisk(first)
				if err := errors.Join(os.Remove(filler), os.WriteFile(list, []byte(cut), 0o600)); err != nil {
					t.Error(err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			comesBack()
			k.finish(time.Now().Add(saveTimeout))
			if found != "" {
				t.Errorf("the program found a list of %d bytes that lacks a saved entry and does not say so, want none; the keeper logged %q", len(found), r.log.String())
			}
			if got := r.listOnDisk(first); got != cut {
				t.Errorf("the keeper made %d bytes of the entry that the plugin did not finish, want its %d", len(got), len(cut))
			}
			r.wantList(first, saved+string(ompsessions.KeeperIncompleteSources(claudeSession)), "after the run")
		})
	}
}

func TestUnderAClaimAConversationWhoseSourceListTakesNoMarkAndStaysIsNotOpened(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	saved := keeperOrderSourceLine(1) + keeperOrderSourceLine(2)
	first := r.keptEarlier("role-r", saved)
	list := ompsessions.KeeperSourcesPath(first)
	if err := os.Remove(list); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(list, "file"), "", time.Now())
	k := r.claimedKeeper("", "role-r", 2)
	opened := false
	err := r.programOpens(k, claudeSession, func() { opened = true })
	k.finish(time.Now().Add(saveTimeout))
	if opened || err == nil || !strings.Contains(err.Error(), list) {
		t.Errorf("the program opened the conversation: %t, with the error %v; want an error that names %s and no opening", opened, err, list)
	}
	r.wantList(first, saved+string(ompsessions.KeeperIncompleteSources(claudeSession)), "after the refusal")
}

func TestUnderAClaimATurnToASavedConversationPutsItsListBackAlsoWithoutItsDirectory(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	saved := keeperOrderSourceLine(1) + keeperOrderSourceLine(2)
	first := r.keptEarlier("role-s", saved)
	if err := os.RemoveAll(filepath.Dir(first)); err != nil {
		t.Fatal(err)
	}
	k := r.claimedKeeper("", "role-s", 2)
	r.opens(k)(claudeSession)
	r.save(k)
	if got := r.listOnDisk(first); got != saved {
		t.Errorf("once the next generation turned to the conversation the disk holds the list %q, want %q; the keeper logged %q", got, saved, r.log.String())
	}
	r.wantList(first, saved, "once the next generation turned to the conversation")
}

func TestUnderAClaimATurnToAConversationWhoseListIsWholeDoesNotReadItsTranscript(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	saved := keeperOrderSourceLine(1) + keeperOrderSourceLine(2)
	first := r.keptEarlier("role-t", saved)
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(first, 0o700); err != nil {
		t.Fatal(err)
	}
	k := r.claimedKeeper("", "role-t", 2)
	r.opens(k)(claudeSession)
	r.save(k)
	if log := r.log.String(); strings.Contains(log, "could not put") {
		t.Errorf("the keeper logged %q, want no word of a list that lacks nothing", log)
	}
	r.wantList(first, saved, "once the next generation turned to the conversation")
}

func TestTheSavedSourcesOfAConversationAreOnTheDiskBeforeTheProgramOpensIt(t *testing.T) {
	t.Parallel()
	const cut = `{"session":"session-1","complete":`
	known, saved, added := keeperOrderSourceLine(1), keeperOrderSourceLine(1)+keeperOrderSourceLine(2), keeperOrderSourceLine(3)
	mark := string(ompsessions.KeeperIncompleteSources(claudeSession))
	for _, tc := range []struct {
		name, local          string
		taken, away          bool
		adds                 string
		refused              error
		found, disk, savedAs string
	}{
		{name: "while the launcher holds the claim",
			adds: added, found: saved, disk: saved + added, savedAs: saved + added},
		{name: "after a later launcher took the claim", local: known, taken: true,
			refused: ompsessions.ErrStaleKeeper, disk: known, savedAs: saved},
		{name: "while the database does not answer", local: known, away: true,
			adds: added, found: known + mark, disk: known + mark + added, savedAs: saved + mark + added},
		{name: "while the database does not answer and the last entry is cut", local: saved[:len(saved)-9], away: true,
			found: saved[:len(saved)-9], disk: saved[:len(saved)-9], savedAs: saved + mark},
		{name: "while the database does not answer and there is no list", away: true,
			adds: cut, found: mark, disk: mark + cut, savedAs: saved + mark},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRunKeeperRig(t)
			first := r.keptEarlier("role-p", saved)
			list, project := ompsessions.KeeperSourcesPath(first), filepath.Dir(first)
			if err := os.Remove(list); err != nil {
				t.Fatal(err)
			}
			if tc.local != "" {
				write(t, list, tc.local, time.Now())
			}
			if err := os.Symlink(project, filepath.Join(filepath.Dir(project), "-scripted")); err != nil {
				t.Fatal(err)
			}
			k, comesBack := r.claimedKeeper("", "role-p", 2), func() {}
			k.clock = clocktest.New(time.Now())
			if tc.taken {
				r.claimedKeeper("", "role-p", 3)
			}
			if tc.away {
				comesBack = r.loseDatabase(k)
			}
			var found string
			agent := &agentruntest.Agent{ConfigDir: filepath.Join(r.state, agentConfigDir), Hook: func(string) {
				found = r.listOnDisk(first)
				if tc.adds != "" {
					if err := pluginWrites(list, tc.adds); err != nil {
						t.Error(err)
					}
				}
			}}
			conn := agent.Connect(t)

			m, command, env, dir, active := agentOrder(t)
			active.keeper = k
			opened := make(chan error, 1)
			m.runAgent = func(ctx context.Context, _ agentrun.Settings, program agentrun.Program, _ agentrun.Host, daemon agentrun.Daemon) error {
				close(active.agentSpawned)
				for _, conversation := range []string{"", claudeSession} {
					session, err := program.Open(ctx, conn, conversation, false)
					if err != nil {
						opened <- err
						return err
					}
					daemon.Changed(agentrun.State{Conversation: string(session.ID())})
				}
				opened <- nil
				return nil
			}
			if err := m.startAgentRun(t.Context(), command, append(env, "XDG_STATE_HOME="+r.state), dir, active, startMark{stopped: make(chan struct{})}); err != nil {
				t.Fatal(err)
			}
			go k.run()
			if err := testwait.Receive(t, "a run that opens a second conversation", opened); !errors.Is(err, tc.refused) {
				t.Errorf("the run opened the second conversation with the error %v, want %v", err, tc.refused)
			}
			comesBack()
			k.finish(time.Now().Add(saveTimeout))
			if found != tc.found {
				t.Errorf("the plugin's hook found the list %q when the program opened the conversation, want %q; the keeper logged %q", found, tc.found, r.log.String())
			}
			if got := r.listOnDisk(first); got != tc.disk {
				t.Errorf("after the run the disk holds the list %q, want %q; the keeper logged %q", got, tc.disk, r.log.String())
			}
			r.wantList(first, tc.savedAs, "after the run")
		})
	}
}
