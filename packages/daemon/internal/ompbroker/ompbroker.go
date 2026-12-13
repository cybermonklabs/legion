// Package ompbroker ends Oh My Pi named services that a tmux claim's process started through the
// shared worker-daemon broker. Those services run outside the pane's process group, so a pane stop
// cannot end them.
package ompbroker

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const BrokerArg = "__omp_worker_daemon_broker"

const pollInterval = 20 * time.Millisecond

// Claim identifies a claim by its boot-token file. The path includes the claim token and stays
// correct for numbered and re-roled agents, where LEGION_ROLE does not name the token slot.
type Claim struct {
	BootTokenFile string
	Through       uint64
}

type Ended struct {
	Pid        int
	Generation uint64
	Broker     int
	Killed     bool
}

func End(c Claim, grace time.Duration) ([]Ended, error) {
	if c.BootTokenFile == "" || c.Through == 0 {
		return nil, errors.New("ompbroker: a claim needs its boot-token file and generation bound")
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	brokers := map[int]bool{}
	var ended []Ended
	var errs []error
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		fields := statFields(pid)
		if len(fields) < 3 || fields[0] == "Z" {
			continue
		}
		ppid, _ := strconv.Atoi(fields[1])
		broker, known := brokers[ppid]
		if !known {
			broker = hasArg(ppid, BrokerArg)
			brokers[ppid] = broker
		}
		if ppid <= 1 || !broker {
			continue
		}
		env := environ(pid)
		generation, err := strconv.ParseUint(env["LEGION_GENERATION"], 10, 64)
		if err != nil || env["LEGION_BOOT_TOKEN_FILE"] != c.BootTokenFile || generation == 0 || generation > c.Through {
			continue
		}
		pgid, _ := strconv.Atoi(fields[2])
		killed, err := endProcess(pid, pgid == pid, grace)
		if err != nil {
			errs = append(errs, fmt.Errorf("end Oh My Pi service %d started by broker %d: %w", pid, ppid, err))
		}
		ended = append(ended, Ended{Pid: pid, Generation: generation, Broker: ppid, Killed: killed})
	}
	return ended, errors.Join(errs...)
}

func environ(pid int) map[string]string {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
	env := map[string]string{}
	if err != nil {
		return env
	}
	for _, entry := range bytes.Split(raw, []byte{0}) {
		if name, value, ok := strings.Cut(string(entry), "="); ok {
			env[name] = value
		}
	}
	return env
}

func hasArg(pid int, arg string) bool {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return false
	}
	for _, field := range bytes.Split(raw, []byte{0}) {
		if string(field) == arg {
			return true
		}
	}
	return false
}

func statFields(pid int) []string {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return nil
	}
	text := string(raw)
	end := strings.LastIndexByte(text, ')')
	if end < 0 {
		return nil
	}
	return strings.Fields(text[end+1:])
}

func alive(pid int) bool {
	fields := statFields(pid)
	return len(fields) > 0 && fields[0] != "Z" && fields[0] != "X"
}

func endProcess(pid int, group bool, grace time.Duration) (bool, error) {
	target := pid
	if group {
		target = -pid
	}
	if err := syscall.Kill(target, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return false, err
	}
	for deadline := time.Now().Add(grace); time.Now().Before(deadline); time.Sleep(pollInterval) {
		if !alive(pid) {
			return false, nil
		}
	}
	if err := syscall.Kill(target, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return true, err
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(pollInterval) {
		if !alive(pid) {
			return true, nil
		}
	}
	return true, fmt.Errorf("pid %d still runs after SIGKILL", pid)
}
