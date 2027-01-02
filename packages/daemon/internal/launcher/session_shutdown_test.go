package launcher

import (
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const launcherTermDialerEnv = "LEGION_LAUNCHER_TEST_TERM_DIALER"

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestLauncherTermDialer(t *testing.T) {
	if os.Getenv(launcherTermDialerEnv) != "1" {
		return
	}
	terms := make(chan os.Signal, 1)
	signal.Notify(terms, syscall.SIGTERM, syscall.SIGINT)
	if err := os.WriteFile(os.Getenv("LEGION_LAUNCHER_READY"), []byte("ready"), 0o600); err != nil {
		os.Exit(2)
	}
	<-terms
	seen := "served"
	conn, err := net.Dial("unix", os.Getenv("LEGION_LAUNCHER_SOCKET"))
	if err != nil {
		seen = "refused: " + err.Error()
	} else {
		_ = conn.Close()
	}
	resultFile := os.Getenv("LEGION_LAUNCHER_RESULT")
	if err := os.WriteFile(resultFile+".tmp", []byte(seen), 0o600); err != nil {
		os.Exit(3)
	}
	if err := os.Rename(resultFile+".tmp", resultFile); err != nil {
		os.Exit(4)
	}
	exitHelper(t)
}

func TestASessionDatabaseServesItsChildThroughTheChildsShutdownGrace(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"daemon stop", "container shutdown"} {
		t.Run(how, func(t *testing.T) {
			dialer := &sessionDialer{addr: idleUpstream(t)}
			g := newSessionRig(t, Config{SessionDatabase: testDatabase, SessionDialer: dialer.build, StopGrace: 5 * time.Second})
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			scratch := t.TempDir()
			ready, result := filepath.Join(scratch, "ready"), filepath.Join(scratch, "result")
			start := shimwire.LauncherStart{
				ID: "start-1", Generation: 1, Argv: append(append([]string{self}, reentry(t, "TestLauncherTermDialer")...), "--"),
				Env: []string{launcherTermDialerEnv + "=1", "LEGION_LAUNCHER_READY=" + ready, "LEGION_LAUNCHER_RESULT=" + result,
					"LEGION_LAUNCHER_SOCKET=" + filepath.Join(g.generationDir(1), ompsessions.SocketName),
					ompsessions.StorageVariable + "=" + ompsessions.SQLStorage},
				Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramOhMyPi, Executable: self},
			}
			if got := g.start(start); !got.OK {
				t.Fatalf("start result = %#v", got)
			}
			waitForFile(t, ready)
			if how == "daemon stop" {
				g.stop(1)
			} else {
				g.cancel()
			}
			waitForFile(t, result)
			body, err := os.ReadFile(result)
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != "served" {
				t.Fatalf("after the %s, the child's shutdown-time connection to its session socket was %s; want it served until the child exits", how, body)
			}
		})
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		_, err := os.Stat(path)
		return err == nil
	}) {
		t.Fatalf("%s never appeared", path)
	}
}
