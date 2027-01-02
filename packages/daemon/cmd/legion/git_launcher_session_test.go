package main

import (
	"bufio"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

func serveLauncherStandIn(t *testing.T, name, session string, answers bool) (socket string, asked <-chan string) {
	t.Helper()
	socket = testtmp.Socket(t, name)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	requests, done, stopped := make(chan string, 8), make(chan struct{}), make(chan struct{})
	var held sync.WaitGroup
	t.Cleanup(func() {
		close(done)
		_ = listener.Close()
		<-stopped
		held.Wait()
	})
	go func() {
		defer close(stopped)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			held.Go(func() {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil {
					return
				}
				request, err := launcherwire.DecodeRequest(line)
				agent, ok := request.(launcherwire.AgentRequest)
				if err != nil || !ok {
					t.Errorf("the launcher's socket got %q (%v), want an agent request", line, err)
					return
				}
				requests <- agent.ID
				if !answers {
					<-done
					return
				}
				answer, err := json.Marshal(launcherwire.AgentIdentity{ID: agent.ID, Role: "implementer", Session: session, Saved: "/saved"})
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = conn.Write(append(answer, '\n'))
			})
		}
	}()
	return socket, requests
}

func TestGitWrapperTrailerAsksTheLauncherWhenNoPluginNamesTheSession(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	legion := trailerLegion(t)
	answering, _ := serveLauncherStandIn(t, "a", "launcher-session", true)
	silent, silentAsked := serveLauncherStandIn(t, "s", "", false)
	took := map[string]time.Duration{}
	for _, tc := range []struct {
		name  string
		env   []string
		lines []string
	}{
		{"a launcher that answers", []string{launcherwire.SocketVariable + "=" + answering, "LEGION_ROLE=implementer"},
			[]string{"Omp-Session: launcher-session", "Legion-Role: implementer"}},
		{"a plugin's session beside the launcher", []string{"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=dispatch-id", launcherwire.SocketVariable + "=" + answering, "LEGION_ROLE=implementer"},
			[]string{"Omp-Session: dispatch-id", "Legion-Role: implementer"}},
		{"a launcher that never answers", []string{launcherwire.SocketVariable + "=" + silent, "LEGION_ROLE=implementer"},
			[]string{"Legion-Role: implementer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := trailerRepo(t, git)
			began := time.Now()
			code, stderr := trailerCommit(t, legion, git, repo, trailerEnv(t, trailerPath(git), tc.env...), "", "commit", "--allow-empty", "-m", "seven")
			took[tc.name] = time.Since(began)
			if code != 0 {
				t.Fatalf("commit = %d: %s", code, stderr)
			}
			if got, want := trailerMessage(t, git, repo), "seven\n\n"+strings.Join(tc.lines, "\n")+"\n"; got != want {
				t.Fatalf("message = %q, want %q", got, want)
			}
		})
	}
	select {
	case <-silentAsked:
	default:
		t.Fatal("the launcher that never answers was never asked, so its case shows no bound")
	}
	if waited := took["a launcher that never answers"] - took["a launcher that answers"]; waited > launcherAnswerBound+3*time.Second {
		t.Errorf("a commit waited %s longer on a launcher that never answers than on one that answers, want at most the bound of %s", waited, launcherAnswerBound)
	}
}
