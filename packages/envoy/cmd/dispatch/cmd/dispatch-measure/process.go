//go:build testhooks

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	coverageFillStartedLine    = `msg="dispatch embedqueue: coverage counts fill started"`
	coverageFilledLine         = `msg="dispatch embedqueue: coverage counts filled"`
	coverageFillFailedLine     = `level=ERROR msg="dispatch embedqueue: coverage counts fill failed; it runs again later"`
	coverageRecountStartedLine = `msg="dispatch embedqueue: coverage counts recount started"`
	coverageRecountedLine      = `msg="dispatch embedqueue: coverage counts recounted"`
	coverageRecountFailedLine  = `level=ERROR msg="dispatch embedqueue: coverage counts recount failed; it runs again later"`

	fillLengthStartWithin = 2 * time.Minute
	fillLengthEndMargin   = 2 * time.Minute
)

type countsStart struct {
	listened   time.Time
	sinceStart int64
	timeout    time.Duration
	elapsed    time.Duration
	ended      time.Time
}

func (s countsStart) endedAfterListening() time.Duration { return s.ended.Sub(s.listened) }

type serverOptions struct {
	binary, databaseURL string
	budget              int
	fillTimeout         time.Duration
}

type serverProcess struct {
	cmd  *exec.Cmd
	port string
	done chan struct{}
	exit error // Published when done closes, after all output has arrived.

	mu     sync.Mutex
	output bytes.Buffer
}

func (p *serverProcess) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.output.Write(b)
}

func (p *serverProcess) findLog(patterns ...string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	data := p.output.Bytes()
	for _, pattern := range patterns {
		at := bytes.Index(data, []byte(pattern))
		if at < 0 {
			continue
		}
		end := bytes.IndexByte(data[at:], '\n')
		if end < 0 {
			continue
		}
		start := bytes.LastIndexByte(data[:at], '\n') + 1
		return string(data[start : at+end])
	}
	return ""
}

func doServe(home string, options serverOptions) (*serverProcess, error) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, fmt.Errorf("reserve a loopback listen socket: %w", err)
	}
	defer listener.Close()
	file, err := listener.File()
	if err != nil {
		return nil, fmt.Errorf("duplicate the loopback listen socket for Dispatch: %w", err)
	}
	defer file.Close()
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	cmd := exec.Command(options.binary)
	cmd.Dir = home
	cmd.ExtraFiles = []*os.File{file}
	cmd.WaitDelay = 5 * time.Second
	// The measurement never inherits an operator's credentials or deployment configuration.
	cmd.Env = []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + options.databaseURL,
		"DISPATCH_AGENT_TOKEN=shutdown-test-token",
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT=" + port,
		"DISPATCH_LISTEN_FD=3",
		"DISPATCH_WEB_DIST=" + home,
		"DISPATCH_TEST_HOOKS=1",
		"DISPATCH_TEST_HORIZON_STALL_AFTER=250ms",
		"DISPATCH_TEST_HORIZON_WARN_EVERY=250ms",
		"DISPATCH_NATS_DISABLED=1",
	}
	if options.budget > 0 {
		cmd.Env = append(cmd.Env, "DISPATCH_TEST_POOL_BUDGET="+strconv.Itoa(options.budget))
	}
	if options.fillTimeout > 0 {
		cmd.Env = append(cmd.Env, coverageFillTimeoutHook+"="+options.fillTimeout.String())
	}
	process := &serverProcess{cmd: cmd, port: port, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = process, process
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", options.binary, err)
	}
	go func() {
		process.exit = cmd.Wait()
		close(process.done)
	}()
	return process, nil
}

// stop waits for a clean SIGTERM shutdown even after the measurement's context has expired.
func (p *serverProcess) stop() error {
	select {
	case <-p.done:
		return fmt.Errorf("Dispatch exited before SIGTERM: %v", p.exit)
	default:
	}
	signalErr := p.cmd.Process.Signal(syscall.SIGTERM)
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	select {
	case <-p.done:
		if signalErr != nil || p.exit != nil {
			return fmt.Errorf("stop Dispatch with SIGTERM: %w", errors.Join(signalErr, p.exit))
		}
		return nil
	case <-timer.C:
		_ = p.cmd.Process.Kill()
		<-p.done
		return errors.New("Dispatch did not stop within one minute of SIGTERM and was killed")
	}
}

func measureStart(ctx context.Context, options serverOptions, start, run, started, ended, failed string) (reading countsStart, loggedFill bool, err error) {
	if err := ctx.Err(); err != nil {
		return reading, false, err
	}
	home, err := os.MkdirTemp("", "dispatch-coverage-measure-")
	if err != nil {
		return reading, false, fmt.Errorf("create Dispatch's temporary home: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(home)) }()
	process, err := doServe(home, options)
	if err != nil {
		return reading, false, fmt.Errorf("%s: %w", start, err)
	}
	defer func() {
		err = errors.Join(err, process.stop())
		loggedFill = process.findLog(coverageFillStartedLine, coverageFilledLine, coverageFillFailedLine) != ""
		if err != nil {
			err = fmt.Errorf("%s: %w\nDispatch's output:\n%s", start, err, process.output.String())
		}
	}()
	reading, err = process.readCountsStart(ctx, run, started, ended, failed)
	return reading, false, err
}

func (p *serverProcess) readCountsStart(ctx context.Context, run, started, ended, failed string) (countsStart, error) {
	var read countsStart
	listened, err := p.awaitLog(ctx, "its listening line", `msg="dispatch: listening" addr=127.0.0.1:`+p.port)
	if err != nil {
		return read, err
	}
	if err := p.awaitHealthy(ctx); err != nil {
		return read, err
	}
	if read.listened, err = logTime(listened); err != nil {
		return read, err
	}
	if read.sinceStart, err = logMilliseconds(listened, "since_start_ms"); err != nil {
		return read, err
	}
	startCtx, cancel := context.WithTimeout(ctx, fillLengthStartWithin)
	defer cancel()
	runStart, err := p.awaitLog(startCtx, "the "+run+" start", started, failed)
	if err != nil {
		return read, err
	}
	if strings.Contains(runStart, failed) {
		return read, fmt.Errorf("the %s failed before it logged its start: %s", run, runStart)
	}
	timeout := logField(runStart, "timeout")
	if read.timeout, err = time.ParseDuration(timeout); err != nil || read.timeout <= 0 {
		return read, fmt.Errorf("the %s's start line names no positive timeout: %s", run, runStart)
	}
	endCtx, cancel := context.WithTimeout(ctx, read.timeout+fillLengthEndMargin)
	defer cancel()
	runEnd, err := p.awaitLog(endCtx, "the "+run+" end", failed, ended)
	if err != nil {
		return read, err
	}
	if strings.Contains(runEnd, failed) {
		reached := ""
		if strings.Contains(runEnd, "timed_out=true") || strings.Contains(runEnd, "deadline exceeded") || store.TextNamesSQLState(runEnd, pgerrcode.QueryCanceled) {
			reached = " and reached its timeout"
		}
		return read, fmt.Errorf("the %s failed%s: %s", run, reached, runEnd)
	}
	ms, err := logMilliseconds(runEnd, "elapsed_ms")
	if err != nil {
		return read, err
	}
	read.elapsed = time.Duration(ms) * time.Millisecond
	read.ended, err = logTime(runEnd)
	return read, err
}

// awaitLog checks patterns in priority order, so a failed run wins over a later retry's success.
func (p *serverProcess) awaitLog(ctx context.Context, what string, patterns ...string) (string, error) {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if line := p.findLog(patterns...); line != "" {
			return line, nil
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("wait for %s: %w", what, ctx.Err())
		case <-p.done:
			if line := p.findLog(patterns...); line != "" {
				return line, nil
			}
			return "", fmt.Errorf("Dispatch exited before it logged %s: %v", what, p.exit)
		case <-tick.C:
		}
	}
}

func (p *serverProcess) awaitHealthy(ctx context.Context) error {
	transport := &http.Transport{DisableKeepAlives: true}
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	url := "http://127.0.0.1:" + p.port + "/healthz"
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				select {
				case <-p.done:
					return fmt.Errorf("Dispatch exited before it became healthy: %v", p.exit)
				default:
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for Dispatch's /healthz: %w", ctx.Err())
		case <-p.done:
			return fmt.Errorf("Dispatch exited before it became healthy: %v", p.exit)
		case <-tick.C:
		}
	}
}

// These fields of Dispatch's slog text output are unquoted and contain no spaces.
func logField(line, key string) string {
	for field := range strings.FieldsSeq(line) {
		if value, ok := strings.CutPrefix(field, key+"="); ok {
			return value
		}
	}
	return ""
}

func logTime(line string) (time.Time, error) {
	value := logField(line, "time")
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("a line names no valid time: %s", line)
	}
	return at, nil
}

func logMilliseconds(line, key string) (int64, error) {
	value := logField(line, key)
	ms, err := strconv.ParseInt(value, 10, 64)
	if err != nil || ms < 0 {
		return 0, fmt.Errorf("a line names no nonnegative %s: %s", key, line)
	}
	return ms, nil
}
