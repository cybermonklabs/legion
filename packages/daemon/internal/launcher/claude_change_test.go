package launcher

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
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

func fillButOnePage(t *testing.T, filler string) {
	t.Helper()
	if err := os.WriteFile(filler, make([]byte, 1<<20), 0o600); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("fill the small disk: %v, want %v", err, syscall.ENOSPC)
	}
	info, err := os.Stat(filler)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filler, info.Size()-int64(os.Getpagesize())); err != nil {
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
	fillButOnePage(t, filler)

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

func TestUnderAClaimATurnAddsNothingToASourceListThatIsOverItsLimit(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	over := fmt.Sprintf("{\"session\":%q}\n", strings.Repeat("s", ompsessions.KeeperSourcesMaxBytes-60)) +
		string(ompsessions.KeeperIncompleteSources(claudeSession))
	if len(over) <= ompsessions.KeeperSourcesMaxBytes {
		t.Fatalf("the list of %d bytes is within its limit", len(over))
	}
	first := r.keptEarlier("role-o", over)
	k := r.claimedKeeper("", "role-o", 2)
	r.opens(k)(claudeSession)
	r.save(k)
	if got := local(t, ompsessions.KeeperSourcesPath(first)); got != over {
		t.Errorf("once the next generation turned to the conversation the list on the disk is %d bytes, want the %d that it had", len(got), len(over))
	}
	r.wantList(first, over, "once the next generation turned to the conversation")
}

type silentClient struct{}

func (silentClient) Update(acpclient.Update) {}

func (silentClient) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, errors.New("nobody answers here")
}

func (silentClient) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}

type resumeHook struct {
	net.Conn
	hook func()
}

func (h resumeHook) Read(p []byte) (int, error) {
	n, err := h.Conn.Read(p)
	if bytes.Contains(p[:n], []byte(`"`+acp.AgentMethodSessionResume+`"`)) {
		h.hook()
	}
	return n, err
}

func scriptedAgent(t *testing.T, configDir string, hook func()) *acpclient.Conn {
	t.Helper()
	client, served := net.Pipe()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = (&agentruntest.Agent{ConfigDir: configDir}).Serve(resumeHook{served, hook})
	}()
	conn, err := acpclient.Connect(t.Context(), client, acpclient.Options{Client: acp.Implementation{Name: "test", Version: "1"}, Handler: silentClient{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		_ = served.Close()
		<-ended
	})
	return conn
}

func TestTheSavedSourcesOfAConversationAreOnTheDiskBeforeTheProgramOpensIt(t *testing.T) {
	t.Parallel()
	saved := keeperOrderSourceLine(1) + keeperOrderSourceLine(2)
	for _, tc := range []struct {
		name        string
		taken       bool
		found, want string
	}{
		{"while the launcher holds the claim", false, saved, saved + keeperOrderSourceLine(3)},
		{"after a later launcher took the claim", true, "", saved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRunKeeperRig(t)
			first := r.keptEarlier("role-p", saved)
			list, project := ompsessions.KeeperSourcesPath(first), filepath.Dir(first)
			if err := os.Remove(list); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(project, filepath.Join(filepath.Dir(project), "-scripted")); err != nil {
				t.Fatal(err)
			}
			k := r.claimedKeeper("", "role-p", 2)
			k.clock = clocktest.New(time.Now())
			if tc.taken {
				r.claimedKeeper("", "role-p", 3)
			}
			var found []byte
			conn := scriptedAgent(t, filepath.Join(r.state, agentConfigDir), func() {
				found, _ = os.ReadFile(list)
				if err := pluginWrites(list, keeperOrderSourceLine(3)); err != nil {
					t.Error(err)
				}
			})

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
			if err := testwait.Receive(t, "a run that opens a second conversation", opened); err != nil {
				t.Fatal(err)
			}
			k.finish(time.Now().Add(saveTimeout))
			if string(found) != tc.found {
				t.Errorf("the plugin's hook found the list %q when the program opened the conversation, want %q; the keeper logged %q", found, tc.found, r.log.String())
			}
			r.wantList(first, tc.want, "after the run")
		})
	}
}
