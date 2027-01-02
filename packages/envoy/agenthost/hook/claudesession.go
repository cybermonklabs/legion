package hook

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	handoffTicksPerSecond = 100
	handoffClockSlackMs   = 2000
)

type servedKind int

const (
	servedUnknown servedKind = iota
	servedNothing
	servedSession
)

type servedBefore struct {
	kind servedKind
	id   string
}

func recordClaudeSession(ctx context.Context, run *Run, input openAsksInput) {
	pluginData, ok := run.ConfiguredEnv("CLAUDE_PLUGIN_DATA")
	if !ok {
		keepClaudeSources(ctx, run, input, servedBefore{kind: servedUnknown})
		return
	}
	ppid := run.Getppid()
	handoff := filepath.Join(pluginData, "sessions", strconv.Itoa(ppid), "session-id")
	previous := servedBefore{kind: servedUnknown}
	isFork := input.Source != nil && *input.Source == "fork"
	if before, err := run.takeSessionHandoff(handoff, ppid, input.SessionID, isFork); err != nil {
		run.Warnf("could not record the session id — %s", hookkit.MessageFor(err))
	} else {
		previous = before
	}
	keepClaudeSources(ctx, run, input, previous)
	if input.TranscriptPath != nil {
		now := run.Now()
		_ = os.Chtimes(handoff, now, now)
	}
}

func (r *Run) takeSessionHandoff(file string, claudePid int, session string, isFork bool) (servedBefore, error) {
	before := r.servedBefore(file, claudePid)
	if err := writeSessionHandoff(file, session, isFork); err != nil {
		if removeErr := removeFileForce(file); removeErr != nil {
			return before, removeErr
		}
		return before, err
	}
	return before, nil
}

func (r *Run) servedBefore(file string, claudePid int) servedBefore {
	info, err := os.Stat(file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return servedBefore{kind: servedNothing}
		}
		return servedBefore{kind: servedUnknown}
	}
	id, named, err := readSessionHandoff(file)
	if err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") {
			return servedBefore{kind: servedNothing}
		}
		return servedBefore{kind: servedUnknown}
	}
	ticks, ok := r.ProcStarted(claudePid)
	if !ok || !named {
		return servedBefore{kind: servedUnknown}
	}
	var info2 syscall.Sysinfo_t
	if err := syscall.Sysinfo(&info2); err != nil {
		return servedBefore{kind: servedUnknown}
	}
	now := float64(r.Now().UnixMilli())
	started := now - float64(info2.Uptime)*1000 + hookkit.StringToNumber(ticks)/handoffTicksPerSecond*1000
	written := float64(info.ModTime().UnixNano()) / 1e6
	if written+handoffClockSlackMs < started {
		return servedBefore{kind: servedNothing}
	}
	return servedBefore{kind: servedSession, id: id}
}

func writeSessionHandoff(file, session string, isFork bool) error {
	next := hookkit.TrimJS(session)
	source, named, err := readSessionHandoff(file)
	if err != nil {
		return err
	}
	forkedFrom := filepath.Join(filepath.Dir(file), "forked-from")
	if !named || source != next {
		if isFork && named {
			earlier, err := readForkedFrom(forkedFrom, source)
			if err != nil {
				return err
			}
			lines := append([]string{next, source}, earlier...)
			if err := hookkit.WriteAtomicStateFile(forkedFrom, []byte(strings.Join(lines, "\n")+"\n")); err != nil {
				return err
			}
		} else if err := removeFileForce(forkedFrom); err != nil {
			return err
		}
	}
	return hookkit.WriteAtomicStateFile(file, []byte(next+"\n"))
}

func readForkedFrom(forkedFrom, session string) ([]string, error) {
	raw, err := readFileNode(forkedFrom)
	if err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") {
			return nil, nil
		}
		return nil, err
	}
	lines := strings.Split(hookkit.TrimJS(string(raw)), "\n")
	if lines[0] != session {
		return nil, nil
	}
	return lines[1:], nil
}

func readSessionHandoff(file string) (string, bool, error) {
	raw, err := readFileNode(file)
	if err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") {
			return "", false, nil
		}
		return "", false, err
	}
	id := hookkit.TrimJS(string(raw))
	return id, id != "", nil
}

func readFileNode(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, hookkit.NodeError(err, "open", path, "")
	}
	defer file.Close()
	raw, err := io.ReadAll(file)
	if err != nil {
		return nil, hookkit.NodeError(err, "read", "", "")
	}
	return raw, nil
}

func removeFileForce(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return hookkit.NodeError(err, "rm", path, "")
	}
	if info.IsDir() {
		return &JSError{Class: "SystemError", Message: "Path is a directory: rm returned EISDIR (is a directory) " + path}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return hookkit.NodeError(err, "rm", path, "")
	}
	return nil
}
