package workspace

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
)

const GitWorktreeSocket = "/legion/.git-worktrees.sock"
const GitWorktreeRPCMaxRequest = 8 << 10

func VirtualGitWorktreeName(primary, id string) string { return primary + ".git-" + id }

func isVirtualGitWorktreeName(primary, name string) bool {
	id, ok := strings.CutPrefix(name, VirtualGitWorktreeName(primary, ""))
	if !ok || len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

var ErrGitWorktreeBrokerUnavailable = errors.New("the virtual worktree broker is unavailable")
var ErrGitWorktreeCapacity = errors.New("the pod has reached its virtual worktree limit")

type GitWorktreeRecord struct {
	ID     string `json:"id"`
	Alias  string `json:"alias"`
	Mount  string `json:"mount"`
	Commit string `json:"commit"`
}

type GitWorktreeRequest struct {
	Operation string `json:"operation"`
	Commit    string `json:"commit,omitempty"`
	Alias     string `json:"alias,omitempty"`
	ID        string `json:"id,omitempty"`
}

type GitWorktreeReply struct {
	Trees []GitWorktreeRecord `json:"trees,omitempty"`
	Error string              `json:"error,omitempty"`
}

func CallGitWorktrees(ctx context.Context, request GitWorktreeRequest) ([]GitWorktreeRecord, error) {
	var dial net.Dialer
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dial.DialContext(ctx, "unix", GitWorktreeSocket)
	}, DisableKeepAlives: true}
	client := &http.Client{Transport: transport}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://worktrees/", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	answer, err := client.Do(req)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return nil, ErrGitWorktreeBrokerUnavailable
	}
	if err != nil {
		return nil, err
	}
	defer answer.Body.Close()
	var reply GitWorktreeReply
	if err := json.NewDecoder(io.LimitReader(answer.Body, 1<<20)).Decode(&reply); err != nil {
		return nil, fmt.Errorf("read the virtual worktree broker's answer: %w", err)
	}
	switch answer.StatusCode {
	case http.StatusOK:
		return reply.Trees, nil
	case http.StatusConflict:
		return nil, ErrGitWorktreeCapacity
	default:
		return nil, fmt.Errorf("virtual worktree: %s", reply.Error)
	}
}
