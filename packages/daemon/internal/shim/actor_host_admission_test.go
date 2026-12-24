package shim

import (
	"bufio"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestActorShimChecksHostAdmissionBeforeFreezing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	commands := make(chan string, 3)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadString('\n')
			commands <- line
			_ = json.NewEncoder(conn).Encode(map[string]any{"turn_running": line == "status\n", "background_jobs": 0})
			_ = conn.Close()
		}
	}()
	s := &shim{hostAdmission: path, admission: turnAdmission{idle: map[int]uint64{}}}
	result, _ := s.setAdmission(shimwire.LauncherAdmission{TransitionID: "t", Closed: true})
	if result.Error != "" || !result.Turn {
		t.Fatalf("launcher was not told about the host turn: %+v", result)
	}
	if len(commands) != 2 || <-commands != "close\n" || <-commands != "status\n" {
		t.Fatal("shim did not close host admission before reading turn status")
	}
}

func TestActorShimMissingHostRefusesSuspendWithoutStrandingShim(t *testing.T) {
	s := &shim{hostAdmission: filepath.Join(t.TempDir(), "absent.sock")}
	const transition = "transition"
	if got, _ := s.setAdmission(shimwire.LauncherAdmission{TransitionID: transition, Closed: true}); got.Error == "" {
		t.Fatal("a missing host socket was read as a quiet actor")
	}
	if got, _ := s.setAdmission(shimwire.LauncherAdmission{TransitionID: transition}); got.Error != "" || s.admission.closed != "" {
		t.Fatalf("an aborted close stranded the shim's gate: %+v", got)
	}
}
