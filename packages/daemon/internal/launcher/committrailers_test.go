package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestEveryProgramsJJReadsTheCommitTrailersLastWhereTheRoleSeesThem(t *testing.T) {
	t.Parallel()
	m := agentManager(t)
	m.namespaced, m.cfg.roleFixedRoot, m.private = true, "/var/run/legion", shortTempDir(t)
	state := t.TempDir()
	dir := generationDir(m.private, 7)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "role.md"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	role := generationDir(filepath.Join("/var/run/legion", RolePrivateDir), 7)
	ours := filepath.Join(role, commitTrailersFile)
	for _, program := range []string{shimwire.AgentProgramClaudeCode, shimwire.AgentProgramCodex, shimwire.AgentProgramOhMyPi} {
		for _, tc := range []struct {
			name string
			env  []string
			want string
		}{
			{"a JJ_CONFIG of the start", []string{"JJ_CONFIG=/etc/jj/one.toml:/etc/jj/two"}, "/etc/jj/one.toml:/etc/jj/two:" + ours},
			{"no JJ_CONFIG", nil, state + "/.config/jj/config.toml:" + state + "/.jjconfig.toml:" + state + "/.config/jj/conf.d:" + ours},
			{"an XDG_CONFIG_HOME", []string{"XDG_CONFIG_HOME=/etc/xdg"}, "/etc/xdg/jj/config.toml:" + state + "/.jjconfig.toml:/etc/xdg/jj/conf.d:" + ours},
		} {
			env := append([]string{"HOME=" + state, "XDG_STATE_HOME=" + state, ompsessions.StorageVariable + "=" + ompsessions.SQLStorage}, tc.env...)
			_, started, err := m.agentSettings(shimwire.LauncherStart{Generation: 7, Argv: []string{"/opt/" + program}, Agent: &shimwire.LauncherAgentOrder{
				Program: program, Role: "tester", RoleTextFile: filepath.Join(role, "role.md"),
			}}, env, dir, "postgres://unused")
			if err != nil {
				t.Errorf("%s with %s: %v", program, tc.name, err)
				continue
			}
			if got := shimwire.EnvValue(started.Command().Environment, jjConfigVariable); got != tc.want {
				t.Errorf("%s with %s has the JJ_CONFIG %q, want %q", program, tc.name, got, tc.want)
			}
		}
	}
}

func TestTheCommitTrailersNameEachConversationThatTheProgramOpensAndFollowNoLinkOfTheRole(t *testing.T) {
	t.Parallel()
	m, command, env, _, active := agentOrder(t)
	realPrivate := shortTempDir(t)
	m.private = filepath.Join(testtmp.Dir(t, filepath.Join("r", shimwire.GenerationDir(999), ompsessions.SocketName)), "r")
	own, other := generationDir(realPrivate, command.Generation), generationDir(realPrivate, command.Generation+1)
	if err := errors.Join(os.Symlink(realPrivate, m.private), os.MkdirAll(own, 0o700), os.MkdirAll(other, 0o700),
		os.WriteFile(filepath.Join(own, "role.md"), []byte("role"), 0o600)); err != nil {
		t.Fatal(err)
	}
	said := &lockedBuffer{}
	m.stderr = said
	dir := generationDir(m.private, command.Generation)
	active.dir, command.Agent.RoleTextFile = dir, filepath.Join(dir, "role.md")
	const othersText = "the trailers of another generation\n"
	othersFile := filepath.Join(other, commitTrailersFile)
	if err := os.WriteFile(othersFile, []byte(othersText), 0o600); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	store := filepath.Join(work, ".jj", "repo")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(store); err == nil {
		store = resolved
	}
	env = append(env, "LEGION_ROLE=implementer", "LEGION_ISSUE_TRAILER=WIDGETS-42", "LEGION_WORKSPACE="+work, "JJ_EMAIL=implementer@example.invalid")
	file := filepath.Join(dir, commitTrailersFile)
	read := func(t *testing.T, conversation string) {
		t.Helper()
		text, err := os.ReadFile(file)
		if err != nil {
			t.Errorf("after the conversation %s opened: %v", conversation, err)
			return
		}
		for _, line := range []string{
			`commit_trailers = '"Omp-Session: ` + conversation + `\nLegion-Role: implementer"'`,
			`--when.repositories = ["` + store + `"]`,
			`commit_trailers = '"Omp-Session: ` + conversation + `\nLegion-Role: implementer\nDispatch: WIDGETS-42"'`,
		} {
			if !strings.Contains(string(text), line+"\n") {
				t.Errorf("after the conversation %s opened, the trailers hold no line %s:\n%s", conversation, line, text)
			}
		}
	}
	checked := make(chan struct{}, 1)
	m.cfg.runAgent = func(ctx context.Context, settings agentrun.Settings, _ agentrun.Program, host agentrun.Host, daemon agentrun.Daemon, _ agentrun.Dispatch) error {
		if got, want := shimwire.EnvValue(settings.Environment, jjConfigVariable), string(filepath.ListSeparator)+file; !strings.HasSuffix(got, want) {
			t.Errorf("the program has the JJ_CONFIG %q, want one that ends in %q", got, want)
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Errorf("the trailers are there before a conversation opened (%v)", err)
		}
		process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "exec sleep 60"}})
		if err != nil {
			return err
		}
		defer func() {
			end, done := context.WithTimeout(context.Background(), time.Second)
			defer done()
			_, _ = process.End(end), process.Close()
		}()
		daemon.Changed(agentrun.State{Conversation: "conversation-one"})
		read(t, "conversation-one")
		daemon.Changed(agentrun.State{Conversation: "conversation-one", Turn: "turn-1"})
		daemon.Changed(agentrun.State{Conversation: "conversation-two"})
		read(t, "conversation-two")
		if err := errors.Join(os.Rename(own, own+".moved"), os.Symlink(other, own)); err != nil {
			t.Error(err)
		}
		daemon.Changed(agentrun.State{Conversation: "conversation-three"})
		if text, err := os.ReadFile(othersFile); err != nil || string(text) != othersText {
			t.Errorf("after the role put a link to another generation in place of its own, that generation's trailers are %q (%v), want %q", text, err, othersText)
		}
		if !strings.Contains(said.String(), "its jj commits carry no trailers") {
			t.Errorf("the launcher logged no refusal of the role's link:\n%s", said.String())
		}
		checked <- struct{}{}
		<-ctx.Done()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := m.startAgentRun(ctx, command, env, dir, active, startMark{stopped: make(chan struct{})}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the runner's three conversations", checked)
	cancel()
	<-active.runEnded
}
