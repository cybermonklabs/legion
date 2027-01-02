package hook

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	mutationPoll          = 10 * time.Millisecond
	releaseRetry          = 100 * time.Millisecond
	unreadableEntryMaxAge = 5000 * time.Millisecond
	sharedRecordTimeout   = 3000 * time.Millisecond
)

var (
	serverEntryName   = regexp.MustCompile(`^(\d+)\.json$`)
	serverTemporaries = regexp.MustCompile(`^\.\d+\.\d+\.tmp$`)
)

type serverEntry struct {
	seq     int
	pid     float64
	started *string
}

type processProbe struct {
	gone    func(pid float64) bool
	started func(pid int) (string, bool)
}

func validPid(pid float64) bool {
	return pid == math.Trunc(pid) && pid >= math.MinInt32 && pid <= math.MaxInt32
}

func killGone(pid float64) bool {
	return validPid(pid) && errors.Is(syscall.Kill(int(pid), 0), syscall.ESRCH)
}

func (r *Run) mutationProbe(ctx context.Context) processProbe {
	return processProbe{
		gone: func(pid float64) bool {
			if !validPid(pid) {
				return false
			}
			if err := syscall.Kill(int(pid), 0); err != nil {
				return errors.Is(err, syscall.ESRCH)
			}
			raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(int(pid)), "stat"))
			if err != nil {
				return false
			}
			text := string(raw)
			fields := strings.Split(text[min(strings.LastIndexByte(text, ')')+2, len(text)):], " ")
			return fields[0] == "Z" || fields[0] == "X"
		},
		started: func(pid int) (string, bool) {
			started, _ := r.ProcessStarted(ctx, pid, psTimeout)
			return started, started != ""
		},
	}
}

func (r *Run) deadlineProbe(ctx context.Context, readMs func() time.Duration) processProbe {
	read := map[int]string{}
	return processProbe{
		gone: killGone,
		started: func(pid int) (string, bool) {
			if known, ok := read[pid]; ok {
				return known, true
			}
			started, _ := r.ProcessStarted(ctx, pid, readMs())
			if started == "" {
				return "", false
			}
			read[pid] = started
			return started, true
		},
	}
}

func serverAlive(pid float64, started *string, probe processProbe) bool {
	if probe.gone(pid) {
		return false
	}
	if started == nil {
		return true
	}
	if pid != math.Trunc(pid) || pid < 0 || pid > math.MaxInt32 {
		return true
	}
	now, ok := probe.started(int(pid))
	return !ok || now == *started
}

func serverOf(text []byte) (*serverEntry, bool) {
	value, err := hookkit.DecodeJS(text)
	if err != nil {
		return nil, false
	}
	object, ok := value.(hookkit.Object)
	if !ok {
		return nil, false
	}
	pidValue, _ := object.Get("pid")
	pid, ok := pidValue.(float64)
	if !ok {
		return nil, false
	}
	entry := &serverEntry{pid: pid}
	if started, ok := object.Get("started"); ok {
		if text, ok := started.(string); ok {
			entry.started = &text
		}
	}
	return entry, true
}

type serverEntries struct {
	entries    []serverEntry
	publishing bool
	held       map[int]string
}

func readServerEntries(directory string, probe processProbe, mutation bool) (*serverEntries, error) {
	names, err := nodeReadDir(directory)
	if err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") {
			return &serverEntries{held: map[int]string{}}, nil
		}
		return nil, err
	}
	seen := &serverEntries{held: map[int]string{}}
	for _, name := range names {
		if !serverTemporaries.MatchString(name) {
			continue
		}
		text, err := nodeReadFile(filepath.Join(directory, name))
		if err != nil {
			if mutation && !hookkit.HasErrnoCode(err, "ENOENT") {
				return nil, err
			}
			seen.publishing = true
			break
		}
		if server, ok := serverOf(text); ok && serverAlive(server.pid, server.started, probe) {
			seen.publishing = true
			break
		}
	}
	for _, name := range names {
		match := serverEntryName.FindStringSubmatch(name)
		if match == nil {
			continue
		}
		seq, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}
		path := filepath.Join(directory, name)
		text, err := nodeReadFile(path)
		if err != nil {
			if mutation && !hookkit.HasErrnoCode(err, "ENOENT") {
				return nil, err
			}
			continue
		}
		server, ok := serverOf(text)
		if !ok {
			if mutation && seen.publishing {
				return nil, nil
			}
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			if time.Since(info.ModTime()) <= unreadableEntryMaxAge {
				return nil, nil
			}
			seen.held[seq] = string(text)
			continue
		}
		seen.held[seq] = string(text)
		server.seq = seq
		seen.entries = append(seen.entries, *server)
	}
	return seen, nil
}

func currentOwner(directory string, probe processProbe, mutation bool) (*serverEntry, error) {
	seen, err := readServerEntries(directory, probe, mutation)
	if err != nil || seen == nil {
		return nil, err
	}
	var owner *serverEntry
	for i := range seen.entries {
		entry := seen.entries[i]
		if !serverAlive(entry.pid, entry.started, probe) {
			continue
		}
		if owner == nil || entry.seq < owner.seq {
			owner = &entry
		}
	}
	if owner == nil || !seen.publishing {
		return owner, nil
	}
	for seq := 1; seq < owner.seq; seq++ {
		text, ok := seen.held[seq]
		if !ok {
			return nil, nil
		}
		now, err := os.ReadFile(filepath.Join(directory, strconv.Itoa(seq)+".json"))
		if err != nil || string(now) != text {
			return nil, nil
		}
	}
	return owner, nil
}

func sameEntry(a, b *serverEntry) bool {
	return a != nil && b != nil && a.seq == b.seq && a.pid == b.pid && equalOptional(a.started, b.started)
}

func registerServer(directory string, pid int, started *string) (*serverEntry, error) {
	if err := hookkit.MkdirAllMode(directory, 0o700); err != nil {
		return nil, err
	}
	temporary := filepath.Join(directory, "."+strconv.Itoa(pid)+"."+strconv.FormatInt(time.Now().UnixNano(), 10)+".tmp")
	text := []byte(hookkit.StringifyValue(hookkit.Object{{Key: "pid", Value: pid}, {Key: "started", Value: nullable(started)}}))
	defer func() { _ = os.Remove(temporary) }()
	if err := nodeWriteFile(temporary, text, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600); err != nil {
		return nil, err
	}
	names, err := nodeReadDir(directory)
	if err != nil {
		return nil, err
	}
	seq := 0
	for _, name := range names {
		if match := serverEntryName.FindStringSubmatch(name); match != nil {
			if taken, err := strconv.Atoi(match[1]); err == nil && taken > seq {
				seq = taken
			}
		}
	}
	seq++
	linkRefused := false
	for {
		target := filepath.Join(directory, strconv.Itoa(seq)+".json")
		var err error
		if !linkRefused {
			err = os.Link(temporary, target)
			if err != nil && (errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EXDEV)) {
				linkRefused = true
			} else if err != nil {
				err = hookkit.NodeError(err, "link", temporary, target)
			}
		}
		if linkRefused {
			err = nodeWriteFile(target, text, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		}
		if err == nil {
			return &serverEntry{seq: seq, pid: float64(pid), started: started}, nil
		}
		if !hookkit.HasErrnoCode(err, "EEXIST") {
			return nil, err
		}
		seq++
	}
}

func releaseMutationTicket(directory string, self *serverEntry) error {
	file := filepath.Join(directory, strconv.Itoa(self.seq)+".json")
	text, err := nodeReadFile(file)
	if err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") {
			return nil
		}
		return err
	}
	if named, ok := serverOf(text); ok && named.pid == self.pid && equalOptional(named.started, self.started) {
		return hookkit.RemoveForce(file)
	}
	return nil
}

var errMutationGate = errors.New("the shared-record gate was not acquired")

func (r *Run) withSharedCodexMutation(ctx context.Context, directory string, deadline time.Time, mutate func() error) error {
	if !time.Now().Before(deadline) {
		return errMutationGate
	}
	var own *string
	if started, _ := r.ProcessStarted(ctx, os.Getpid(), psTimeout); started != "" {
		own = &started
	}
	self, err := registerServer(directory, os.Getpid(), own)
	if err != nil {
		return err
	}
	defer func() {
		if err := releaseMutationTicket(directory, self); err != nil {
			r.ErrRaw("envoy-channel: could not release the shared Codex mutation ticket in " + directory + ": " + hookkit.MessageFor(err) + ". Retrying release.\n")
			go func() {
				for {
					time.Sleep(releaseRetry)
					if releaseMutationTicket(directory, self) == nil {
						return
					}
				}
			}()
		}
	}()
	probe := r.mutationProbe(ctx)
	for {
		if !time.Now().Before(deadline) {
			return errMutationGate
		}
		owner, err := currentOwner(directory, probe, true)
		if err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return errMutationGate
		}
		if sameEntry(owner, self) {
			return mutate()
		}
		wait := min(mutationPoll, time.Until(deadline))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		if wait < mutationPoll {
			return errMutationGate
		}
	}
}

func acceptingCodexOwner(directory string, probe processProbe) (*serverEntry, error) {
	owner, err := currentOwner(directory, probe, false)
	if err != nil || owner == nil {
		return nil, err
	}
	stopping := filepath.Join(directory, strconv.Itoa(owner.seq)+"."+hookkit.FormatJSNumber(owner.pid)+".stopping")
	if err := nodeAccess(stopping); err == nil {
		return nil, nil
	} else if !hookkit.HasErrnoCode(err, "ENOENT") {
		return nil, err
	}
	current, err := currentOwner(directory, probe, false)
	if err != nil {
		return nil, err
	}
	if sameEntry(current, owner) {
		return owner, nil
	}
	return nil, nil
}
