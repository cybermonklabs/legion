package hooks

import (
	"context"
	"errors"
	"io"
	"math"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

// DeviceLoginRead names the read that a device login leaves to the detached reader.
const DeviceLoginRead = "the read with this machine's device login, which a process of its own makes,"

const (
	readerLockFile    = "answers-refresh.lock"
	readerOutcomeFile = "answers-refresh.json"
	readerPollMs      = 20
	readerLockStaleMs = 30_000
)

// ReaderRequest is a read that a hook leaves to the detached answers-refresh process. By is the end
// of the wait that the texts name, counted from this process's start; Until, when set, is the
// earlier moment the wait really stops, so the hook can exit by By. Since is the earliest
// finished_at (and, with OpenAsks, open_asks.started_at) that counts. Started, when set, is told the
// pid of the reader this hook started; Pause, when set, gives the pause before the next look at the
// outcome, from the time since this process's start.
type ReaderRequest struct {
	Session     string
	Cwd         string
	DispatchURL string
	What        string
	DeviceLogin bool
	By          time.Duration
	Until       time.Duration
	Since       time.Time
	OpenAsks    bool
	Started     func(pid int)
	Pause       func(now time.Duration) time.Duration
}

// ReaderOutcome is answers-refresh.json as the plugins' ReaderOutcome schema reads it. Snapshot is
// kit.Undefined when the file has no snapshot, nil when it holds null, and the decoded snapshot
// otherwise. OpenAsks is nil when the file has no open-asks read or holds null.
type ReaderOutcome struct {
	FinishedAt  float64
	DispatchURL *string
	Text        *string
	Notice      *string
	Snapshot    any
	Reason      *string
	OpenAsks    *ReaderOpenAsks
}

// ReaderOpenAsks is the open-asks read that answers-refresh.json holds: a Snapshot with its AsOf, or
// the Failure text.
type ReaderOpenAsks struct {
	Snapshot  any
	AsOf      *string
	Failure   *string
	StartedAt float64
}

// AwaitReader is awaitReader: it starts the detached answers-refresh once its lock is free and waits
// until By for an outcome that counts. It gives the outcome, or the reason there is none.
func AwaitReader(ctx context.Context, run *Invocation, request ReaderRequest) (*ReaderOutcome, string) {
	directory, err := run.SessionDirectory(request.Session)
	if err != nil {
		return nil, run.Held.MessageFor(err)
	}
	lock := filepath.Join(directory, readerLockFile)
	file := filepath.Join(directory, readerOutcomeFile)
	since := answersEpochMs(request.Since)
	byMs := answersMs(request.By)
	untilMs := byMs
	if request.Until > 0 {
		untilMs = answersMs(request.Until)
	}
	ownStarted := false
	for {
		if !ownStarted {
			held, err := readerLockHeld(run, lock)
			if err != nil {
				return nil, run.Held.MessageFor(err)
			}
			if !held {
				ownStarted = true
				pid, started, err := readerStartWithin(ctx, run, request, untilMs)
				if err != nil {
					return nil, run.Held.MessageFor(err)
				}
				if started && pid == 0 {
					return nil, "the process that reads in this hook's place did not start"
				}
				if started && request.Started != nil {
					request.Started(pid)
				}
			}
		}
		if outcome := readerReadOutcome(file, since); outcome != nil {
			if outcome.DispatchURL == nil || *outcome.DispatchURL != request.DispatchURL {
				read := "no Dispatch"
				if outcome.DispatchURL != nil {
					read = kit.URLForText(*outcome.DispatchURL, "another Dispatch URL")
				}
				return nil, "the refresher read " + read + ", not the Dispatch envoy.json names now"
			}
			if !request.OpenAsks || outcome.OpenAsks == nil || outcome.OpenAsks.StartedAt >= since {
				return outcome, ""
			}
		}
		now := run.SinceStart()
		if answersRound(untilMs-answersMs(now)) <= 0 {
			return nil, request.What + " had not finished " + kit.FormatJSNumber(answersRound(byMs)) + " ms after the hook started"
		}
		pause := time.Duration(math.Min(readerPollMs, untilMs-answersMs(now)) * float64(time.Millisecond))
		if request.Pause != nil {
			pause = request.Pause(now)
		}
		select {
		case <-ctx.Done():
			return nil, run.Held.MessageFor(ctx.Err())
		case <-time.After(pause):
		}
	}
}

func readerStartWithin(ctx context.Context, run *Invocation, request ReaderRequest, byMs float64) (int, bool, error) {
	type started struct {
		pid int
		err error
	}
	done := make(chan started, 1)
	go func() {
		pid, err := readerStart(ctx, run, request)
		done <- started{pid, err}
	}()
	wait := math.Max(0, byMs-answersMs(run.SinceStart()))
	timer := time.NewTimer(answersDuration(wait))
	defer timer.Stop()
	select {
	case got := <-done:
		return got.pid, true, got.err
	case <-timer.C:
		return 0, false, nil
	}
}

func readerArgs(duty, session, cwd string, host Host) []string {
	return []string{"hook", duty, "--host", string(host), "--", session, cwd}
}

func readerCommand(run *Invocation, args []string) (*exec.Cmd, error) {
	if len(run.Self) == 0 {
		return nil, errors.New("agent-host cannot name its own executable, so it cannot start a reader")
	}
	cmd := exec.Command(run.Self[0], append(append([]string(nil), run.Self[1:]...), args...)...)
	cmd.Env = run.Environ()
	return cmd, nil
}

func readerStart(ctx context.Context, run *Invocation, request ReaderRequest) (int, error) {
	if !request.DeviceLogin {
		return readerStartDetached(run, readerArgs("answers-refresh", request.Session, request.Cwd, run.Host))
	}
	cmd, err := readerCommand(run, readerArgs("answers-refresh-start", request.Session, request.Cwd, run.Host))
	if err != nil {
		return 0, err
	}
	output, err := cmd.Output()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return 0, err
	}
	pid := readerNumber(string(output))
	if !readerSafeInteger(pid) || pid <= 0 {
		return 0, nil
	}
	return int(pid), nil
}

func readerStartDetached(run *Invocation, args []string) (int, error) {
	cmd, err := readerCommand(run, args)
	if err != nil {
		return 0, err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	return pid, nil
}

func readerLockHeld(run *Invocation, lock string) (bool, error) {
	info, err := os.Stat(lock)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, kit.NodeError(err, "stat", lock, "")
	}
	raw, err := readerLockText(lock)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	age := float64(run.Now().UnixMilli()) - answersEpochMs(info.ModTime())
	if age > readerLockStaleMs {
		return false, nil
	}
	pid := readerNumber(raw)
	if !readerSafeInteger(pid) || pid <= 0 || pid > math.MaxInt32 {
		return true, nil
	}
	return !errors.Is(syscall.Kill(int(pid), 0), syscall.ESRCH), nil
}

func readerLockText(lock string) (string, error) {
	file, err := os.Open(lock)
	if err != nil {
		return "", kit.NodeError(err, "open", lock, "")
	}
	defer file.Close()
	raw, err := io.ReadAll(file)
	if err != nil {
		return "", kit.NodeError(err, "read", "", "")
	}
	return string(raw), nil
}

func readerTakeLock(run *Invocation, lock string) (bool, error) {
	for range 2 {
		file, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_TRUNC, 0o600)
		if err == nil {
			_, writeErr := file.WriteString(strconv.Itoa(os.Getpid()))
			closeErr := file.Close()
			if writeErr != nil {
				return false, kit.NodeError(writeErr, "write", "", "")
			}
			if closeErr != nil {
				return false, kit.NodeError(closeErr, "close", "", "")
			}
			return true, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return false, kit.NodeError(err, "open", lock, "")
		}
		held, err := readerLockHeld(run, lock)
		if err != nil {
			return false, err
		}
		if held {
			return false, nil
		}
		if err := kit.RemoveForce(lock); err != nil {
			return false, err
		}
	}
	return false, nil
}

func readerReadOutcome(file string, since float64) *ReaderOutcome {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	value, err := answersParseFile(raw)
	if err != nil {
		return nil
	}
	outcome, ok := readerOutcomeOfValue(value)
	if !ok || outcome.FinishedAt < since {
		return nil
	}
	return outcome
}

func readerNullableString(object kit.Object, key string, optional bool) (*string, bool) {
	value, present := object.Get(key)
	switch v := value.(type) {
	case string:
		return &v, true
	case nil:
		return nil, present || optional
	}
	return nil, false
}

func readerOutcomeOfValue(value any) (*ReaderOutcome, bool) {
	object, ok := value.(kit.Object)
	if !ok {
		return nil, false
	}
	finished, ok := readerFiniteNumber(answerField(object, "finished_at"))
	if !ok {
		return nil, false
	}
	outcome := &ReaderOutcome{FinishedAt: finished, Snapshot: kit.Undefined}
	if outcome.DispatchURL, ok = readerNullableString(object, "dispatch_url", false); !ok {
		return nil, false
	}
	if outcome.Text, ok = readerNullableString(object, "text", false); !ok {
		return nil, false
	}
	switch snapshot := answerField(object, "snapshot"); {
	case snapshot == kit.Undefined:
	case snapshot == nil:
		outcome.Snapshot = nil
	default:
		if _, ok := answersSnapshotOf(snapshot); !ok {
			return nil, false
		}
		outcome.Snapshot = snapshot
	}
	if outcome.Reason, ok = readerNullableString(object, "reason", true); !ok {
		return nil, false
	}
	if outcome.Notice, ok = readerNullableString(object, "notice", true); !ok {
		return nil, false
	}
	switch asks := answerField(object, "open_asks"); {
	case asks == kit.Undefined || asks == nil:
	default:
		read, ok := readerOpenAsksOf(asks)
		if !ok {
			return nil, false
		}
		outcome.OpenAsks = read
	}
	return outcome, true
}

func readerOpenAsksOf(value any) (*ReaderOpenAsks, bool) {
	object, ok := value.(kit.Object)
	if !ok {
		return nil, false
	}
	startedAt, startedOK := readerFiniteNumber(answerField(object, "started_at"))
	snapshot := answerField(object, "snapshot")
	if snapshotObject, isObject := snapshot.(kit.Object); isObject && startedOK {
		if _, isList := answerField(snapshotObject, "asks").([]any); isList {
			if asOf, ok := readerNullableString(object, "as_of", false); ok {
				return &ReaderOpenAsks{Snapshot: snapshot, AsOf: asOf, StartedAt: startedAt}, true
			}
		}
	}
	if failure, ok := answerField(object, "failure").(string); ok && startedOK {
		return &ReaderOpenAsks{Failure: &failure, StartedAt: startedAt}, true
	}
	return nil, false
}

func readerFiniteNumber(value any) (float64, bool) {
	number, ok := value.(float64)
	return number, ok && !math.IsInf(number, 0) && !math.IsNaN(number)
}

func readerNumber(text string) float64 {
	trimmed := answersTrim(text)
	if trimmed == "" {
		return 0
	}
	lower := strings.ToLower(trimmed)
	for prefix, base := range map[string]int{"0x": 16, "0o": 8, "0b": 2} {
		if strings.HasPrefix(lower, prefix) {
			digits := trimmed[2:]
			if digits == "" || strings.ContainsAny(digits, "+-_") {
				return math.NaN()
			}
			n, ok := new(big.Int).SetString(digits, base)
			if !ok {
				return math.NaN()
			}
			f, _ := new(big.Float).SetInt(n).Float64()
			return f
		}
	}
	switch trimmed {
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	for _, r := range trimmed {
		if !(r >= '0' && r <= '9' || r == '.' || r == 'e' || r == 'E' || r == '+' || r == '-') {
			return math.NaN()
		}
	}
	n, err := strconv.ParseFloat(trimmed, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return math.NaN()
	}
	return n
}

func readerSafeInteger(n float64) bool {
	return !math.IsNaN(n) && !math.IsInf(n, 0) && n == math.Trunc(n) && math.Abs(n) <= 1<<53-1
}
