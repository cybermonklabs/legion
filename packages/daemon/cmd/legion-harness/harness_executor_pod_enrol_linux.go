package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/tunnel"
)

const (
	// enrolmentIDFile is the file beside the key that names its enrolment, the name a launcher
	// writes for the same purpose, so a container restart in the same pod finds it and needs no
	// second relay.
	enrolmentIDFile = "enrollment"
	// keygenBound bounds agent-secrets keygen, which only generates and writes one key.
	keygenBound = 30 * time.Second
	// renewDelay is the wait before the lease renewer starts again after it ended.
	renewDelay = 5 * time.Second
	// renewRefusedExit is agent-secrets renew's exit status when the broker refuses the enrolment
	// for good; starting it again would only be refused again.
	renewRefusedExit = 76
	// podTokenBytes bounds the projected token read; a projected service account token is a few
	// KiB.
	podTokenBytes = 64 << 10
)

// prepareEnrolmentDir makes dir the private directory the pod's key lives in. A missing one is
// made 0700. An existing one with group or other bits is a pod volume as the kubelet makes it, open
// to every user of the pod and to the pod's fsGroup; it is narrowed to 0700 only while it holds no
// key and no enrolment, since a secret written while it was open may have been read already.
func prepareEnrolmentDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("--enrollment-dir %q is not an absolute path", dir)
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("--enrollment-dir: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("--enrollment-dir: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("--enrollment-dir %s is not a directory", dir)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("--enrollment-dir %s is not owned by this process's user", dir)
	}
	if info.Mode()&(fs.ModePerm|fs.ModeSetgid|fs.ModeSetuid|fs.ModeSticky) == 0o700 {
		return nil
	}
	for _, name := range []string{cipherclient.RoleKeyFile, enrolmentIDFile} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("--enrollment-dir %s is open to other users (mode %s) and already holds %s", dir, info.Mode(), name)
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("--enrollment-dir: narrow %s to 0700: %w", dir, err)
	}
	return nil
}

// keyEnrolment is the pod key's enrolment. It answers the log link's enrolment hello until the
// harness relays an enrolment ID, and keeps that ID beside the key.
type keyEnrolment struct {
	dir        string
	tokenFile  string
	thumbprint string

	mu       sync.Mutex
	id       string
	enrolled chan struct{}
}

var _ tunnel.Enrolment = (*keyEnrolment)(nil)

// openEnrolment finds the key and its enrolment in dir, or generates a key with agent-secrets when
// either is missing. A stale enrolment file is removed first: it would name the key keygen
// replaces.
func openEnrolment(ctx context.Context, agentSecrets, dir, tokenFile string) (*keyEnrolment, error) {
	e := &keyEnrolment{dir: dir, tokenFile: tokenFile, enrolled: make(chan struct{})}
	id, err := readEnrolmentID(dir)
	if err != nil {
		return nil, err
	}
	if _, keyErr := os.Lstat(filepath.Join(dir, cipherclient.RoleKeyFile)); keyErr == nil && id != "" {
		e.id = id
		close(e.enrolled)
		return e, nil
	} else if keyErr != nil && !errors.Is(keyErr, fs.ErrNotExist) {
		return nil, fmt.Errorf("the enrolment key: %w", keyErr)
	}
	if err := os.Remove(filepath.Join(dir, enrolmentIDFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("remove the enrolment of a key that is gone: %w", err)
	}
	if e.thumbprint, err = keygen(ctx, agentSecrets, dir); err != nil {
		return nil, err
	}
	return e, nil
}

func readEnrolmentID(dir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, enrolmentIDFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("read the key's enrolment: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}

// keygen runs agent-secrets keygen --out dir and answers the thumbprint it prints.
func keygen(ctx context.Context, agentSecrets, dir string) (string, error) {
	bounded, cancel := context.WithTimeout(ctx, keygenBound)
	defer cancel()
	var printed, said bytes.Buffer
	cmd := exec.CommandContext(bounded, agentSecrets, "keygen", "--out", dir)
	cmd.Stdout, cmd.Stderr = &printed, &said
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("agent-secrets keygen --out %s: %w: %s", dir, err, strings.TrimSpace(said.String()))
	}
	thumbprint := strings.TrimSpace(printed.String())
	if thumbprint == "" || strings.ContainsAny(thumbprint, " \t\r\n") {
		return "", fmt.Errorf("agent-secrets keygen --out %s printed no single thumbprint: %q", dir, printed.String())
	}
	return thumbprint, nil
}

// Pending answers the thumbprint and the pod's projected token until the key is enrolled. The
// token is read at each call: the kubelet replaces it before it expires.
func (e *keyEnrolment) Pending() (tunnel.Enrol, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.id != "" {
		return tunnel.Enrol{}, false, nil
	}
	token, err := readPodToken(e.tokenFile)
	if err != nil {
		return tunnel.Enrol{}, false, err
	}
	return tunnel.Enrol{Thumbprint: e.thumbprint, PodToken: token}, true, nil
}

// Enrolled keeps the enrolment ID beside the key, written whole or not at all.
func (e *keyEnrolment) Enrolled(id string) error {
	if id == "" || strings.ContainsAny(id, " \t\r\n/") {
		return fmt.Errorf("the harness relayed an enrolment ID that is not one: %q", id)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.id != "" {
		if e.id == id {
			return nil
		}
		return fmt.Errorf("the key is enrolled as %s already, not %s", e.id, id)
	}
	if err := writeAtomic(e.dir, enrolmentIDFile, id+"\n"); err != nil {
		return err
	}
	e.id = id
	close(e.enrolled)
	return nil
}

// ID answers the enrolment ID once the key is enrolled.
func (e *keyEnrolment) ID() (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.id, e.id != ""
}

func readPodToken(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read the pod's projected token: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, podTokenBytes+1))
	if err != nil {
		return "", fmt.Errorf("read the pod's projected token: %w", err)
	}
	if len(raw) > podTokenBytes {
		return "", fmt.Errorf("the pod's projected token %s is longer than %d bytes", path, podTokenBytes)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("the pod's projected token %s is empty", path)
	}
	return token, nil
}

// writeAtomic writes name in dir through a synced temporary file and a rename, so a reader finds
// the old content or the new, never part of it.
func writeAtomic(dir, name, content string) (err error) {
	f, err := os.CreateTemp(dir, "."+name+".tmp.")
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	_, err = f.WriteString(content)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}

// renewer keeps the pod key's broker lease alive once the key is enrolled, as a launcher does: it
// runs agent-secrets renew, starts it again after renewDelay when it ends, and stops for good when
// the broker refused the enrolment.
type renewer struct {
	agentSecrets string
	broker       string
	dir          string
	tokenFile    string
	delay        time.Duration
	logger       *slog.Logger
}

func (r renewer) run(ctx context.Context, enrolled <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-enrolled:
	}
	for ctx.Err() == nil {
		cmd := exec.CommandContext(ctx, r.agentSecrets, "renew", "--pod-token-file", r.tokenFile)
		cmd.Env = append(os.Environ(), cipherclient.BrokerURLVar+"="+r.broker, cipherclient.KeyDirVar+"="+r.dir)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		err := cmd.Run()
		if ctx.Err() != nil {
			return
		}
		if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == renewRefusedExit {
			r.logger.Error("the broker refused the pod key's enrolment for good; its lease is no longer renewed", "exit", renewRefusedExit)
			return
		}
		r.logger.Warn("the pod key's lease renewer ended; starting it again", "error", err, "after", r.delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.delay):
		}
	}
}
