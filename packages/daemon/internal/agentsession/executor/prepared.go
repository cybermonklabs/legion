//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// recordDirIDName is the file in the record directory that names it. It is written once and kept,
// so the same directory is the same directory across restarts, and a different one is a different
// record directory however it is mounted or named.
const recordDirIDName = "id"

// Prepared is an executor that has taken its directories and read what only it can read, but has
// not yet registered. It exists because registration needs facts that only the executor process
// can establish — the record directory's identity, the host it runs on, and the evidence it can
// actually produce — and the caller must not invent any of them.
//
// Prepared holds the directory locks from preparation until New transfers them, or Close releases
// them, so no second executor can take the same directories in between.
type Prepared struct {
	cfg         Config
	locks       []lockedDirectory
	recordDirID uuid.UUID
	hostRef     string
	pod         *sessionlog.PodPlacement
	evidence    string
	reasons     []string
	done        bool
}

// PrepareRegistration opens the executor's directories, takes their locks, and reads the facts a
// registration needs. It does not register and does not serve: the caller registers with
// Registration() and then calls New with the credential the log gave back.
func PrepareRegistration(ctx context.Context, cfg Config) (*Prepared, error) {
	settled, err := settleConfig(&cfg, runtime.GOOS)
	if err != nil {
		return nil, err
	}
	locks, err := lockDirs(settled...)
	if err != nil {
		return nil, err
	}
	prepared := &Prepared{cfg: cfg, locks: locks}
	release := func(err error) (*Prepared, error) {
		return nil, errors.Join(err, prepared.Close())
	}
	if prepared.recordDirID, err = recordDirectoryID(cfg.Dir); err != nil {
		return release(err)
	}
	if prepared.hostRef, prepared.pod, err = hostReference(); err != nil {
		return release(err)
	}
	prepared.evidence, prepared.reasons = evidenceKind(&cfg)
	return prepared, nil
}

// Registration is what the log must be told, every field read by this process. The caller passes
// it to RegisterExecutor unchanged.
func (p *Prepared) Registration() sessionlog.Registration {
	return sessionlog.Registration{
		Executor: sessionlog.Executor{
			ID: p.cfg.ID, URL: p.cfg.URL, Token: p.cfg.Token, Incarnation: uuid.New(),
		},
		HostRef:         p.hostRef,
		Evidence:        p.evidence,
		EvidenceReasons: p.reasons,
		RecordDirID:     p.recordDirID,
		Pod:             p.pod,
	}
}

// New starts the executor under the credential the log issued, taking over the prepared
// directories. The Prepared must not be used afterwards.
func (p *Prepared) New(credential sessionlog.ExecutorCredential) (*Executor, error) {
	if p.done {
		return nil, errors.New("executor: this preparation has already been used or released")
	}
	if credential.Incarnation == uuid.Nil {
		return nil, errors.New("executor: the credential names no incarnation")
	}
	if credential.ExecutorID != p.cfg.ID {
		return nil, fmt.Errorf("executor: the credential names executor %q, this one is %q", credential.ExecutorID, p.cfg.ID)
	}
	cfg := p.cfg
	cfg.Token = credential.Token
	e, err := newWithLocks(&cfg, p.locks)
	if err != nil {
		return nil, err
	}
	p.done = true
	e.BindRegistration(credential.Incarnation)
	return e, nil
}

// Close releases the prepared directories. It is safe after New, which has taken them over.
func (p *Prepared) Close() error {
	if p.done {
		return nil
	}
	p.done = true
	return closePreparedDirs(p.locks)
}

// recordDirectoryID reads the record directory's own identity, writing one the first time. It is
// what proves a restart found the same directory rather than a new one.
func recordDirectoryID(dir string) (uuid.UUID, error) {
	path := filepath.Join(dir, recordDirIDName)
	body, err := os.ReadFile(path)
	switch {
	case err == nil:
		id, err := uuid.Parse(strings.TrimSpace(string(body)))
		if err != nil {
			return uuid.Nil, fmt.Errorf("executor: the record directory's id file names no identity: %w", err)
		}
		return id, nil
	case !errors.Is(err, os.ErrNotExist):
		return uuid.Nil, fmt.Errorf("executor: read the record directory's id: %w", err)
	}
	id := uuid.New()
	if err := os.WriteFile(path, []byte(id.String()+"\n"), 0o600); err != nil {
		return uuid.Nil, fmt.Errorf("executor: write the record directory's id: %w", err)
	}
	return id, nil
}

// hostReference names the machine this executor runs on. In a pod it is the pod's own UID with
// the placement the log needs to verify the pod has gone; on a host it is the machine id with
// the kernel's boot id, so a reboot is a different host reference and a record from before it
// cannot be taken for one from after.
//
// A pod executor that can name only part of its placement is refused here rather than registered
// half-complete: the log requires the namespace and name for a pod host reference, and the
// container to match a termination message, so a partial registration cannot succeed and a
// refusal at preparation says why.
func hostReference() (string, *sessionlog.PodPlacement, error) {
	uid := strings.TrimSpace(os.Getenv("LEGION_POD_UID"))
	namespace := strings.TrimSpace(os.Getenv("LEGION_POD_NAMESPACE"))
	name := strings.TrimSpace(os.Getenv("LEGION_POD_NAME"))
	container := strings.TrimSpace(os.Getenv("LEGION_CONTAINER_NAME"))
	if uid != "" || namespace != "" || name != "" || container != "" {
		var missing []string
		for _, field := range []struct{ env, value string }{
			{"LEGION_POD_UID", uid}, {"LEGION_POD_NAMESPACE", namespace},
			{"LEGION_POD_NAME", name}, {"LEGION_CONTAINER_NAME", container},
		} {
			if field.value == "" {
				missing = append(missing, field.env)
			}
		}
		if len(missing) > 0 {
			return "", nil, fmt.Errorf("executor: this is a pod executor but names no %s, so its placement cannot be registered", strings.Join(missing, ", "))
		}
		return "pod:" + uid, &sessionlog.PodPlacement{Namespace: namespace, Name: name, Container: container}, nil
	}
	machine, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		return "", nil, fmt.Errorf("executor: read this machine's id: %w", err)
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", nil, fmt.Errorf("executor: read this boot's id: %w", err)
	}
	return "host:" + strings.TrimSpace(string(machine)) + ":" + strings.TrimSpace(string(boot)), nil, nil
}

// Evidence kinds an executor may register. These are the only two the log's table allows: a
// value it refuses would stop the executor before it serves, so they are named here rather than
// written as strings at the point of use.
const (
	// EvidenceReaper is group evidence from a delegated cgroup v2 subtree.
	EvidenceReaper = "reaper"
	// EvidenceFenceOnly is what an executor can say without such a subtree: only what its own
	// fence covers, with the reason recorded beside it.
	EvidenceFenceOnly = "fence_only"
)

// evidenceKind is the evidence this executor can actually produce, which is a fact about this
// process and never something a caller may assert.
func evidenceKind(cfg *Config) (string, []string) {
	if cfg.CgroupRoot == "" {
		return EvidenceFenceOnly, []string{"this executor has no delegated cgroup v2 subtree, so it can give no group evidence"}
	}
	if err := cgroupWritable(cfg.CgroupRoot); err != nil {
		return EvidenceFenceOnly, []string{err.Error()}
	}
	return EvidenceReaper, nil
}
