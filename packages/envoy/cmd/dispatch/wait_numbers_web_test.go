//go:build twobuild

package main

import (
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
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

const waitWebDrain = 15 * time.Second

type waitWeb struct {
	bun, helper string
}

type waitWebStderr struct {
	file      *os.File
	remaining int
}

func (s *waitWebStderr) Write(data []byte) (int, error) {
	n := min(len(data), s.remaining)
	if n > 0 {
		written, err := s.file.Write(data[:n])
		s.remaining -= written
		if err != nil {
			return written, err
		}
	}
	return len(data), nil
}

type waitWebPerson struct {
	mu       sync.Mutex
	ctx      context.Context
	deadline time.Time
	cancel   context.CancelFunc
	stdin    io.WriteCloser
	stdout   io.ReadCloser
	encoder  *json.Encoder
	decoder  *json.Decoder
	broken   error
}

type waitWebRequest struct {
	ID       string          `json:"id"`
	Key      string          `json:"key"`
	URL      string          `json:"url"`
	Login    string          `json:"login"`
	Method   string          `json:"method"`
	Path     string          `json:"path"`
	Body     json.RawMessage `json:"body"`
	Deadline int64           `json:"deadline"`
}

type waitWebResult struct {
	ID             string `json:"id"`
	Type           string `json:"type"`
	OK             bool   `json:"ok"`
	Status         int    `json:"status"`
	Code           string `json:"code"`
	Error          string `json:"error"`
	Attempts       int    `json:"attempts"`
	Timeouts       int    `json:"timeouts"`
	Refusals       int    `json:"refusals"`
	RefusedAfterMS int64  `json:"refusedAfterMs"`
}

func newWaitWeb(t *testing.T) *waitWeb {
	t.Helper()
	helper, declared := declaredCurrentFile(t, "DISPATCH_WAIT_NUMBERS_WEB")
	if !declared {
		t.Fatal("DISPATCH_WAIT_NUMBERS_WEB must name the declared web client helper")
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("find bun for the web client helper: %v", err)
	}
	return &waitWeb{bun: bun, helper: helper}
}

func (w *waitWeb) person(t *testing.T, ctx context.Context) *waitWebPerson {
	t.Helper()
	deadline, bounded := ctx.Deadline()
	failed := func(err error) *waitWebPerson {
		t.Helper()
		t.Errorf("prepare the web client helper: %v", err)
		return &waitWebPerson{ctx: ctx, deadline: deadline, broken: err}
	}
	if !bounded {
		deadline, bounded = testwait.GiveUpAt(t)
		if !bounded {
			return failed(errors.New("the web client helper needs a context deadline or a bounded test deadline"))
		}
		t.Logf("NUMBERS web helper has no context deadline; using testwait.GiveUpAt %s with %s for the last attempt to drain", deadline.Format(time.RFC3339Nano), waitWebDrain)
	}
	processCtx, cancel := context.WithDeadline(ctx, deadline)
	home := t.TempDir()
	stderr, err := os.Create(filepath.Join(home, "web-stderr.log"))
	if err != nil {
		cancel()
		return failed(fmt.Errorf("create stderr file: %w", err))
	}
	cmd := exec.CommandContext(processCtx, w.bun, w.helper)
	cmd.Dir = home
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0"}
	cmd.Stderr = &waitWebStderr{file: stderr, remaining: 64 << 10}
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		_ = stderr.Close()
		return failed(fmt.Errorf("open stdin: %w", err))
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = stdin.Close()
		_ = stderr.Close()
		return failed(fmt.Errorf("open stdout: %w", err))
	}
	if err := cmd.Start(); err != nil {
		cancel()
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return failed(fmt.Errorf("start process: %w", err))
	}
	p := &waitWebPerson{
		ctx: processCtx, deadline: deadline, cancel: cancel,
		stdin: stdin, stdout: stdout,
		encoder: json.NewEncoder(stdin), decoder: json.NewDecoder(stdout),
	}
	p.decoder.DisallowUnknownFields()
	closePipes := context.AfterFunc(processCtx, func() {
		_ = stdin.Close()
		_ = stdout.Close()
	})
	t.Cleanup(func() {
		_ = stdin.Close()
		err := cmd.Wait()
		closePipes()
		cancelled := processCtx.Err() != nil
		cancel()
		_ = stdout.Close()
		_ = stderr.Close()
		p.mu.Lock()
		broken := p.broken
		p.mu.Unlock()
		unexpected := broken != nil && !errors.Is(broken, context.Canceled) && !errors.Is(broken, context.DeadlineExceeded)
		if err == nil && !unexpected {
			return
		}
		var exit *exec.ExitError
		if !unexpected && cancelled && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &exit) && exit.ExitCode() == -1) {
			return
		}
		logged, readErr := os.ReadFile(stderr.Name())
		t.Errorf("web client helper failed: exit %v, transport %v; stderr %s (read error %v):\n%s", err, broken, stderr.Name(), readErr, logged)
	})
	return p
}

func (p *waitWebPerson) request(ctx context.Context, request waitWebRequest) (result waitWebResult, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	requestCtx := ctx
	cancel := func() {}
	if !p.deadline.IsZero() {
		requestCtx, cancel = context.WithDeadline(ctx, p.deadline)
	}
	defer cancel()
	if p.broken != nil {
		_ = clock.Real().Sleep(requestCtx, time.Second)
		return result, p.broken
	}
	if err := requestCtx.Err(); err != nil {
		return result, err
	}
	if err := p.ctx.Err(); err != nil {
		return result, err
	}
	deadline, _ := requestCtx.Deadline()
	request.Deadline = deadline.Add(-waitWebDrain).UnixMilli()
	stopOnCancel := context.AfterFunc(requestCtx, func() {
		p.cancel()
		_ = p.stdin.Close()
		_ = p.stdout.Close()
	})
	defer stopOnCancel()
	defer func() {
		if err == nil {
			return
		}
		if requestCtx.Err() != nil {
			err = fmt.Errorf("%w: %v", requestCtx.Err(), err)
		}
		p.broken = err
		p.cancel()
		_ = p.stdin.Close()
		_ = p.stdout.Close()
	}()
	if err := p.encoder.Encode(request); err != nil {
		return result, fmt.Errorf("encode web request: %w", err)
	}
	if err := p.decoder.Decode(&result); err != nil {
		return result, fmt.Errorf("decode web result: %w", err)
	}
	if result.ID != request.ID || result.Type != "result" {
		return result, fmt.Errorf("web result has id %q and type %q; want id %q and type result", result.ID, result.Type, request.ID)
	}
	return result, nil
}

func (d *waitDrive) webWrite(ctx context.Context, p *waitWebPerson, server *waitServer, group, kind string, from time.Time, issue *waitIssue, effect, method, path, body string) bool {
	write := waitWrite{
		server: server.name, group: group, kind: kind, from: from,
		login: dispatchTestLogin, issue: issue.key, effect: effect,
		outcome: "no answer",
	}
	defer func() {
		write.took = time.Since(from)
		d.mu.Lock()
		d.writes = append(d.writes, write)
		d.mu.Unlock()
	}()
	key, err := uuid.NewV7()
	if err != nil {
		write.outcome += ": make write key: " + err.Error()
		write.keyError = err.Error()
		return false
	}
	write.key = key.String()
	request := waitWebRequest{
		ID: write.key, Key: write.key, URL: server.url(""), Login: write.login,
		Method: method, Path: path,
	}
	if err := json.Unmarshal([]byte(body), &request.Body); err != nil {
		write.outcome += ": parse request body: " + err.Error()
		return false
	}
	result, err := p.request(ctx, request)
	if err != nil {
		write.outcome += ": " + err.Error()
		write.stopped = ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
		return false
	}
	write.attempts, write.timeouts, write.refusals = result.Attempts, result.Timeouts, result.Refusals
	write.refusedAfter = time.Duration(result.RefusedAfterMS) * time.Millisecond
	write.clientOK = result.OK
	write.definitiveRefusal = !result.OK && result.Status == 429 && result.Code == "EDIT_QUEUE_FULL"
	write.stopped = !result.OK && (ctx.Err() != nil || strings.Contains(result.Error, "SendStoppedError"))
	if result.Status != 0 {
		write.outcome = strings.TrimSpace(strconv.Itoa(result.Status) + " " + result.Code)
	}
	if !result.OK {
		reason := result.Error
		if reason == "" {
			reason = "web client helper reported failure without an error"
		}
		write.outcome += ": " + reason
	}
	return result.OK
}
