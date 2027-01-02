package agentrun

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/cybermonklabs/legion/packages/daemon/internal/acphub"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
	"github.com/cybermonklabs/legion/packages/envoy/acpclient"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

type deaf struct{}

func (deaf) Update(acpclient.Update) {}

func (deaf) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, nil
}

func (deaf) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}

type empty struct{ Program }

func (empty) Shows(string, []string) (Shown, error) { return Shown{}, nil }

func (empty) Size(blocks []acp.ContentBlock) int { return len(blocks) }

func (empty) Asks() bool { return false }

func TestATurnStoppedBeforeItsPromptLeavesTheMessage(t *testing.T) {
	t.Parallel()
	kept, err := journal.Open(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := kept.SetConversation(journal.Conversation{ID: "c-1"}); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	r := &runner{
		life: t.Context(), log: log, program: empty{}, journal: kept, changed: make(chan struct{}), messages: make(map[string]*message), unshown: make(map[string]*turn),
		settings: Settings{Saved: t.TempDir()},
		hub:      acphub.New(t.TempDir(), nil, log), commands: map[string]bool{"compact": true},
	}
	r.mu.Lock()
	if err := r.begin(journal.KindWork, "m-81", []acp.ContentBlock{acp.TextBlock("/compact")}); err != nil {
		t.Fatal(err)
	}
	stopped := r.turn
	r.messages["m-81"] = &message{turn: stopped}
	if err := kept.Stop(stopped.id); err != nil {
		t.Fatal(err)
	}
	stopped.stopped = true
	r.mu.Unlock()
	r.prompts.Wait()
	if _, err := r.saveNext(); err != nil {
		t.Fatal(err)
	}
	if stopped.sent || r.messages["m-81"] != nil {
		t.Error("a person stopped a turn before its prompt went out, and its message is still held: nobody can offer it again")
	}
	if r.hadPrompt(stopped, false) {
		t.Error("a person stopped a turn before its prompt went out, and its command counts as run")
	}
}

func TestLateStopReachesNoLaterTurn(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(r *runner, over, later *turn){
		"after the end is saved":               func(r *runner, over, later *turn) { close(over.done); r.turn, r.work = later, later },
		"while the answer is still on its way": func(r *runner, over, later *turn) { over.resulted, r.turn, r.work = true, over, later },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				agent := &agentruntest.Agent{ConfigDir: t.TempDir(), Play: func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					return turn.Hold()
				}}
				client, served := net.Pipe()
				go func() { _ = agent.Serve(served) }()
				conn, err := acpclient.Connect(t.Context(), client, acpclient.Options{Handler: deaf{}})
				if err != nil {
					t.Fatal(err)
				}
				session, err := conn.New(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
				if err != nil {
					t.Fatal(err)
				}
				over := &turn{id: "the turn that ended", sent: true, done: make(chan struct{})}
				later := &turn{id: "the turn after it", sent: true, done: make(chan struct{})}
				r := &runner{life: t.Context(), log: slog.New(slog.DiscardHandler)}
				set(r, over, later)
				stopped := make(chan struct{})
				go func() {
					defer close(stopped)
					_, _ = session.Prompt(t.Context(), acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("The next work.")}})
				}()
				synctest.Wait()

				r.cancel(session, over)
				synctest.Wait()
				select {
				case <-stopped:
					t.Error("a person stopped a turn, that turn ended, and its stop then ended the turn after it: the work of that one is lost")
				default:
				}
				_ = conn.Close()
				_ = served.Close()
				<-stopped
			})
		})
	}
}

func TestTheFirstAnswerToASavedRequestStays(t *testing.T) {
	t.Parallel()
	r := &runner{settings: Settings{Saved: t.TempDir()}}
	const key = "82c2ecde-ede4-40bb-809a-1b74efd152a2"
	at := time.Date(2026, 12, 30, 14, 0, 0, 0, time.UTC)
	name := filepath.Join(r.settings.Saved, key+launcherwire.SavedAnswerSuffix)
	if err := os.WriteFile(name, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, wantFirst := range []bool{true, false} {
		first, err := r.saveAnswer(key, launcherwire.SavedAnswer{Status: 409, Body: "{}", At: at.Add(time.Duration(i) * time.Second)})
		if err != nil || first != wantFirst {
			t.Fatalf("answer %d was the first: %t, %v; want %t", i+1, first, err, wantFirst)
		}
	}
	if kept, err := r.savedAnswer(key); err != nil || !kept.At.Equal(at) {
		t.Fatalf("the saved answer is of %s, %v; want the first one, of %s", kept.At, err, at)
	}
}
