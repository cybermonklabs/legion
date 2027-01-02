package sink

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	queueRunMax      = 30 * time.Second
	queueReadMax     = 10 * time.Second
	queuePage        = 100
	queueArgumentMax = 96 * 1024
	queueHeadUnits   = 8000
	queueFullStderr  = "Error: failed to queue session message: thread/queue/add failed: queue cannot contain more than 100 submissions (code -32600)\n"
)

// Command is one run of the Codex executable: its path, its arguments after the name, and its environment.
type Command struct {
	Path string
	Args []string
	Env  []string
}

// Exit is how a started command ended: its exit code (-1 when a signal ended it), the signal, and its output.
type Exit struct {
	Code   int
	Signal string
	Stdout string
	Stderr string
}

// Runner runs a command. It returns an error only when the command never started.
type Runner func(ctx context.Context, c Command) (Exit, error)

// RunCommand runs c as a child process and kills it with SIGKILL after 30 seconds or when ctx ends.
func RunCommand(ctx context.Context, c Command) (Exit, error) {
	ctx, cancel := context.WithTimeout(ctx, queueRunMax)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	cmd.Env = c.Env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return Exit{}, fmt.Errorf("could not run %s: %w", c.Path, err)
	}
	_ = cmd.Wait()
	exit := Exit{Code: -1, Stdout: stdout.String(), Stderr: stderr.String()}
	if cmd.ProcessState == nil {
		return exit, nil
	}
	exit.Code = cmd.ProcessState.ExitCode()
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		exit.Code, exit.Signal = -1, status.Signal().String()
	}
	return exit, nil
}

func outcomeOf(exit Exit, err error) string {
	switch {
	case err != nil:
		return "not-run"
	case exit.Code == 0 && exit.Signal == "":
		return "queued"
	case exit.Code == 1 && exit.Signal == "" && exit.Stdout == "" && exit.Stderr == queueFullStderr:
		return "refused"
	}
	return "unclear"
}

func tail(text string, runes int) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) <= runes {
		return text
	}
	cut := []rune(text)
	return string(cut[len(cut)-runes:])
}

func cutText(text string, units int) string {
	used := 0
	for at, r := range text {
		width := 1
		if r > 0xffff {
			width = 2
		}
		if used+width > units {
			return text[:at]
		}
		used += width
	}
	return text
}

func repeatEnding(text string) string {
	for _, line := range []string{repeatLine, legacyRepeatLine} {
		if strings.HasSuffix(text, "\n"+line) {
			return "\n" + line
		}
	}
	return ""
}

func fitArgument(text, dir string, now time.Time) (string, error) {
	if len(text) <= queueArgumentMax {
		return text, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("%d-%s.txt", now.UnixMilli(), randomHex(4)))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, writeErr := file.WriteString(text)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return "", err
	}
	return cutText(text, queueHeadUnits) + repeatEnding(text) + "\n\n[This message is " + strconv.Itoa(len(text)) + " bytes long; the whole of it is in " + path + ".]", nil
}

// Queued is one entry of a Codex thread's queue of user messages.
type Queued struct {
	ID       string
	ClientID string
	Text     string
}

// QueueReader lists the entries that Codex's queue holds for a thread.
type QueueReader func(ctx context.Context, thread string) ([]Queued, error)

func uuidV7Time(id string) (int64, bool) {
	if len(id) != 36 || id[14] != '7' || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return 0, false
	}
	at, err := strconv.ParseInt(id[:8]+id[9:13], 16, 64)
	return at, err == nil
}

func claimQueued(list []Queued, taken []bool, r run) int {
	for index, entry := range list {
		if at, dated := uuidV7Time(entry.ClientID); dated && !taken[index] && entry.Text == r.Text && at >= r.At && at <= r.At+runIDMax.Milliseconds() {
			return index
		}
	}
	for index, entry := range list {
		if _, dated := uuidV7Time(entry.ClientID); !dated && !taken[index] && entry.Text == r.Text {
			return index
		}
	}
	return -1
}

type rpcError struct {
	Message string `json:"message"`
}

type rpcAnswer struct {
	ID     *int            `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type queuePageAnswer struct {
	Data []struct {
		ID       *string `json:"id"`
		ClientID *string `json:"clientUserMessageId"`
		Input    []struct {
			Text *string `json:"text"`
		} `json:"input"`
	} `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

// AppServerQueue reads a thread's queue through `codex app-server`, started with env for each read.
func AppServerQueue(executable string, env []string) QueueReader {
	return func(ctx context.Context, thread string) ([]Queued, error) {
		ctx, cancel := context.WithTimeout(ctx, queueReadMax)
		defer cancel()
		cmd := exec.CommandContext(ctx, executable, "app-server", "--disable", "plugins", "--disable", "hooks")
		cmd.Env = env
		cmd.WaitDelay = time.Second
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		stderr := &lockedBuffer{}
		cmd.Stderr = stderr
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("could not run %s app-server: %w", executable, err)
		}
		defer func() {
			_ = stdin.Close()
			_ = cmd.Process.Signal(syscall.SIGTERM)
			_ = cmd.Wait()
		}()
		server := &appServer{in: stdin, out: bufio.NewReader(stdout), stderr: stderr, ctx: ctx}
		if _, err := server.call("initialize", map[string]any{
			"clientInfo":   map[string]any{"name": "agent-host-codex-queue", "version": "1"},
			"capabilities": map[string]any{"experimentalApi": true},
		}); err != nil {
			return nil, err
		}
		if err := server.send(map[string]any{"jsonrpc": "2.0", "method": "initialized"}); err != nil {
			return nil, err
		}
		var queued []Queued
		var cursor *string
		for {
			params := map[string]any{"threadId": thread, "limit": queuePage}
			if cursor != nil {
				params["cursor"] = *cursor
			}
			result, err := server.call("thread/queue/list", params)
			if err != nil {
				var refused *refusal
				if errors.As(err, &refused) && (refused.message == "thread not found: "+thread ||
					strings.HasSuffix(refused.message, "no rollout found for thread id "+thread) ||
					strings.HasPrefix(refused.message, "session "+thread+" is archived.")) {
					return []Queued{}, nil
				}
				return nil, err
			}
			var page queuePageAnswer
			if err := json.Unmarshal(result, &page); err != nil {
				return nil, fmt.Errorf("thread/queue/list: %w", err)
			}
			for _, entry := range page.Data {
				if entry.ID == nil {
					return nil, errors.New("thread/queue/list: an entry has no id")
				}
				var text strings.Builder
				for _, part := range entry.Input {
					if part.Text != nil {
						text.WriteString(*part.Text)
					}
				}
				each := Queued{ID: *entry.ID, Text: text.String()}
				if entry.ClientID != nil {
					each.ClientID = *entry.ClientID
				}
				queued = append(queued, each)
			}
			if page.NextCursor == nil {
				return queued, nil
			}
			cursor = page.NextCursor
		}
	}
}

type refusal struct {
	method  string
	message string
}

func (r *refusal) Error() string { return r.method + ": " + r.message }

type lockedBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.data.Len() > 64*1024 {
		b.data.Reset()
	}
	return b.data.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

type appServer struct {
	in     io.Writer
	out    *bufio.Reader
	stderr *lockedBuffer
	ctx    context.Context
	next   int
}

func (a *appServer) send(message map[string]any) error {
	line, err := json.Marshal(message)
	if err != nil {
		return err
	}
	_, err = a.in.Write(append(line, '\n'))
	return err
}

func (a *appServer) call(method string, params any) (json.RawMessage, error) {
	a.next++
	id := a.next
	if err := a.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, a.failed(method, err)
	}
	for {
		line, err := a.out.ReadBytes('\n')
		if err != nil {
			return nil, a.failed(method, err)
		}
		var answer rpcAnswer
		if json.Unmarshal(line, &answer) != nil || answer.Method != "" || answer.ID == nil || *answer.ID != id {
			continue
		}
		if answer.Error != nil {
			return nil, &refusal{method: method, message: answer.Error.Message}
		}
		return answer.Result, nil
	}
}

func (a *appServer) failed(method string, err error) error {
	if a.ctx.Err() != nil {
		return fmt.Errorf("%s had no answer after %d ms", method, queueReadMax.Milliseconds())
	}
	return fmt.Errorf("%s: app-server ended before answering (%w): %s", method, err, tail(a.stderr.String(), 500))
}
