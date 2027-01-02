package hook

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchsettings"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	refreshReadMs          = 12_000
	refreshOpenAsksWait    = 10 * time.Second
	refreshDeviceLoginFile = "AGENT_SECRETS_DEVICE_LOGIN_FILE"
	refreshLoginLockBytes  = 64 * 1024
)

func init() {
	register(Duty{
		Name:   "answers-refresh",
		Short:  "Read people's answers in a process of its own for the answers hook: answers-refresh -- <session> <cwd>",
		Hosts:  []Host{Claude, Codex},
		Hidden: true,
		Run:    runAnswersRefresh,
	})
	register(Duty{
		Name:   "answers-refresh-start",
		Short:  "Start answers-refresh outside this process tree and print its pid",
		Hosts:  []Host{Claude, Codex},
		Hidden: true,
		Run:    runAnswersRefreshStart,
	})
}

func refreshArguments(run *Run) (string, string, error) {
	if len(run.Args) < 2 {
		return "", "", errors.New("session-hook: answers-refresh takes a session id and a directory")
	}
	return run.Args[0], run.Args[1], nil
}

func runAnswersRefreshStart(_ context.Context, run *Run) int {
	session, cwd, err := refreshArguments(run)
	if err != nil {
		return run.Crash(err)
	}
	pid, err := readerStartDetached(run, readerArgs("answers-refresh", session, cwd, run.Host))
	if err != nil {
		return run.Crash(err)
	}
	run.OutRaw(strconv.Itoa(pid))
	return 0
}

func runAnswersRefresh(ctx context.Context, run *Run) int {
	session, cwd, err := refreshArguments(run)
	if err != nil {
		return run.Crash(err)
	}
	terms := make(chan os.Signal, 1)
	signal.Notify(terms, syscall.SIGTERM)
	defer signal.Stop(terms)
	go func() {
		for range terms {
			if !refreshHoldsLoginLock(run) {
				os.Exit(143)
			}
		}
	}()
	if err := answersRefresh(ctx, run, session, cwd); err != nil {
		run.Err("envoy: answers-refresh: " + run.Held.MessageFor(err) + "\n")
	}
	for refreshHoldsLoginLock(run) {
		time.Sleep(100 * time.Millisecond)
	}
	return 0
}

func answersRefresh(ctx context.Context, run *Run, session, cwd string) error {
	directory, err := run.SessionDirectory(session)
	if err != nil {
		return err
	}
	if err := hookkit.MkdirAllMode(directory, 0o700); err != nil {
		return err
	}
	lock := filepath.Join(directory, readerLockFile)
	taken, err := readerTakeLock(run, lock)
	if err != nil || !taken {
		return err
	}
	defer func() { _ = hookkit.RemoveForce(lock) }()
	env := run.SettingsEnv()
	file := dispatchsettings.SessionConfigFile(string(run.Host), env)
	options := dispatchsettings.Options{Cwd: cwd, Session: session, Held: &run.Held, Stderr: run.Held.Writer(run.Stderr)}
	var dispatchURL any
	if url, ok := dispatchsettings.ResolveURL(ctx, file, env, options); ok {
		dispatchURL = url
	}
	dispatch := dispatchsettings.Resolve(ctx, file, env, options).Dispatch
	process := &answersProcess{run: run}
	var openAsks any
	var wg sync.WaitGroup
	if dispatch.Enabled && dispatch.Broker != nil && dispatch.Broker.DeviceLogin {
		wg.Add(1)
		go func() {
			defer wg.Done()
			openAsks = refreshOpenAsks(ctx, run, dispatch, session)
		}()
	}
	read := process.readSessionAnswers(ctx, answersReadOptions{
		session:         session,
		dispatch:        dispatch,
		deadlineMs:      refreshReadMs,
		includeSnapshot: true,
	})
	wg.Wait()
	defer process.close()
	outcome := hookkit.Object{
		{Key: "finished_at", Value: float64(run.Now().UnixMilli())},
		{Key: "dispatch_url", Value: dispatchURL},
		{Key: "text", Value: refreshNullable(read.text)},
		{Key: "notice", Value: refreshNullable(read.notice)},
		{Key: "snapshot", Value: nil},
		{Key: "reason", Value: refreshNullable(read.reason)},
		{Key: "open_asks", Value: openAsks},
	}
	if read.snapshot != nil {
		outcome[4].Value = read.snapshot.value()
	}
	return refreshWriteAtomically(filepath.Join(directory, readerOutcomeFile), hookkit.StringifyValue(outcome))
}

func refreshNullable(text *string) any {
	if text == nil {
		return nil
	}
	return *text
}

func refreshOpenAsks(ctx context.Context, run *Run, dispatch dispatchsettings.Settings, session string) any {
	startedAt := float64(run.Now().UnixMilli())
	read := ReadOpenAsks(ctx, run, dispatch, session, refreshOpenAsksWait, answersUserAgent)
	if read.Reason != "" {
		return hookkit.Object{{Key: "failure", Value: read.Reason}, {Key: "started_at", Value: startedAt}}
	}
	var asOf any
	if read.AsOf != nil {
		asOf = *read.AsOf
	}
	return hookkit.Object{{Key: "snapshot", Value: read.Snapshot}, {Key: "as_of", Value: asOf}, {Key: "started_at", Value: startedAt}}
}

func refreshWriteAtomically(path, text string) error {
	temporary := path + "." + strconv.Itoa(os.Getpid()) + "." + hookkit.RandomUUID() + ".tmp"
	if err := os.WriteFile(temporary, []byte(text), 0o600); err != nil {
		_ = os.Remove(temporary)
		return hookkit.NodeError(err, "open", temporary, "")
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return hookkit.NodeError(err, "rename", temporary, path)
	}
	return nil
}

func refreshHoldsLoginLock(run *Run) bool {
	path := strings.TrimSpace(run.Env(refreshDeviceLoginFile))
	if path == "" {
		home := strings.TrimSpace(run.Env("HOME"))
		if home == "" {
			return false
		}
		path = filepath.Join(home, ".config", "legion", "device-login.json")
	}
	file, err := os.OpenFile(path+".lock", os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	buffer := make([]byte, refreshLoginLockBytes)
	n, _ := file.Read(buffer)
	return strings.HasPrefix(string(buffer[:n]), strconv.Itoa(os.Getpid())+" ")
}
