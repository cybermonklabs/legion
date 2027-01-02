// Command zzrun runs one ACP program behind the real hub, for a local look at Dispatch's page.
// Usage: zzrun <agent socket> <control socket> <dir> -- <program> <args>
package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/acphub"
)

type pipes struct {
	io.Reader
	io.WriteCloser
}

type runner struct {
	hub     *acphub.Hub
	session *acpclient.Session
}

func (r *runner) Stop(string) { _ = r.session.Cancel(context.Background()) }

func (r *runner) Update(update acpclient.Update) { r.hub.Update(update.Raw) }

func (r *runner) Permission(_ context.Context, asked acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(asked.Options[0].OptionId)}, nil
}

func (r *runner) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}

func main() {
	if err := run(os.Args[1], os.Args[2], os.Args[3], os.Args[5:]); err != nil {
		slog.Error("zzrun", "error", err)
		os.Exit(1)
	}
}

func run(socket, control, dir string, program []string) error {
	ctx := context.Background()
	r := &runner{}
	hub, err := acphub.New(dir, r, slog.Default())
	if err != nil {
		return err
	}
	r.hub = hub
	cmd := exec.Command(program[0], program[1:]...)
	cmd.Dir, cmd.Stderr = dir, os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	conn, err := acpclient.Connect(ctx, pipes{out, in}, acpclient.Options{
		Client: acp.Implementation{Name: "zzrun", Version: "0"}, Handler: r, Log: slog.Default(),
		Capabilities: capabilities(),
	})
	if err != nil {
		return err
	}
	if r.session, err = conn.New(ctx, acp.NewSessionRequest{Cwd: dir}); err != nil {
		return err
	}
	hub.Open(string(r.session.ID()), conn.Agent(), nil)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	go hub.Serve(ctx, listener)
	controls, err := net.Listen("unix", control)
	if err != nil {
		return err
	}
	slog.Info("zzrun is ready", "session", r.session.ID())
	http.HandleFunc("POST /prompt", func(w http.ResponseWriter, req *http.Request) {
		blocks := readBlocks(req.Body)
		message, turn := uuid.NewString(), uuid.NewString()
		hub.TurnStarted(turn, message)
		hub.Message(message, "person:"+req.URL.Query().Get("by"), blocks)
		answer, err := r.session.Prompt(ctx, acp.PromptRequest{Prompt: blocks})
		if err != nil {
			answer.StopReason = "_failed"
		}
		hub.TurnEnded(turn, message, answer.StopReason)
		_, _ = io.WriteString(w, string(answer.StopReason)+"\n")
	})
	http.HandleFunc("POST /steer", func(w http.ResponseWriter, req *http.Request) {
		blocks := readBlocks(req.Body)
		if err := r.session.Steer(ctx, blocks, nil); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		hub.Message(uuid.NewString(), "person:"+req.URL.Query().Get("by"), blocks)
	})
	http.HandleFunc("POST /stop", func(http.ResponseWriter, *http.Request) { r.Stop("") })
	return http.Serve(controls, nil)
}

func readBlocks(body io.Reader) []acp.ContentBlock {
	text, _ := io.ReadAll(body)
	var blocks []acp.ContentBlock
	if json.Unmarshal(text, &blocks) == nil {
		return blocks
	}
	return []acp.ContentBlock{acp.TextBlock(string(text))}
}

func capabilities() (made acp.ClientCapabilities) {
	_ = json.Unmarshal([]byte(os.Getenv("ACP_CAPS")), &made)
	return made
}
