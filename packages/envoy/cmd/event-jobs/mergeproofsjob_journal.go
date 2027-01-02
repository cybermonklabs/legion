package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

const mergeProofAttemptLimit = 3

type mergeProofAttempt struct {
	Count     int                     `json:"count"`
	Input     string                  `json:"input,omitempty"`
	Retryable bool                    `json:"retryable"`
	Reasons   []mergeProofSideReasons `json:"reasons,omitempty"`
}

type mergeProofSideReasons struct {
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
	Before  string `json:"before,omitempty"`
	After   string `json:"after,omitempty"`
}

func mergeProofRetryable(reason string) bool {
	switch reason {
	case leanEnvironmentUnavailable, leanTimedOut, leanReaderFailed:
		return true
	default:
		return false
	}
}

func (a mergeProofAttempt) countForInput(input string) int {
	if a.Input != input {
		return 0
	}
	return a.Count
}

func nextMergeProofAttempt(count int, input string, row mergeProofRow) mergeProofAttempt {
	attempt := mergeProofAttempt{Count: count + 1, Input: input}
	for _, file := range row.Files {
		if file.Reason != "" || file.beforeReason != "" || file.afterReason != "" {
			attempt.Reasons = append(attempt.Reasons, mergeProofSideReasons{
				OldPath: file.OldPath, NewPath: file.NewPath, Before: file.beforeReason, After: file.afterReason,
			})
		}
		attempt.Retryable = attempt.Retryable || mergeProofRetryable(file.Reason) ||
			mergeProofRetryable(file.beforeReason) || mergeProofRetryable(file.afterReason)
	}
	return attempt
}

type mergeProofPending struct {
	Source   mergeProofSource             `json:"source"`
	Quorum   int                          `json:"quorum"`
	Payload  []byte                       `json:"payload"`
	Attempts map[string]mergeProofAttempt `json:"attempts,omitempty"`
}

type mergeProofJournal struct {
	Version  int                          `json:"version"`
	Attempts map[string]mergeProofAttempt `json:"attempts"`
	Pending  *mergeProofPending           `json:"pending,omitempty"`

	path string
}

func openMergeProofJournal(workDir string, repositoryID uint64) (*mergeProofJournal, error) {
	path := filepath.Join(workDir, "merge-proofs-journal-"+strconv.FormatUint(repositoryID, 10)+".json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &mergeProofJournal{Version: 1, Attempts: map[string]mergeProofAttempt{}, path: path}, nil
	}
	if err != nil {
		return nil, err
	}
	var journal mergeProofJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		return nil, fmt.Errorf("decode proof journal: %w", err)
	}
	if journal.Version != 1 || journal.Attempts == nil {
		return nil, fmt.Errorf("invalid proof journal version or attempts in %s", path)
	}
	for sha, attempt := range journal.Attempts {
		if !commitid.Valid(sha) || attempt.Count < 1 || attempt.Count > mergeProofAttemptLimit {
			return nil, fmt.Errorf("invalid proof attempt for %q in %s", sha, path)
		}
	}
	journal.path = path
	return &journal, nil
}

func (j *mergeProofJournal) save() error {
	dir := filepath.Dir(j.path)
	tmp, err := os.CreateTemp(dir, ".merge-proofs-journal-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err := json.NewEncoder(tmp).Encode(j); err != nil {
		return err
	}
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), j.path); err != nil {
		return err
	}
	return j.syncDirectory()
}

func (j *mergeProofJournal) syncDirectory() error {
	return syncProofDirectory(filepath.Dir(j.path))
}

func syncProofDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (j *mergeProofJournal) commitPending() error {
	for sha, attempt := range j.Pending.Attempts {
		j.Attempts[sha] = attempt
	}
	j.Pending = nil
	return j.save()
}

type mergeProofJobLock struct{ *os.File }

func (lock *mergeProofJobLock) Close() error {
	// A concurrent fork can retain the descriptor until exec.
	return errors.Join(syscall.Flock(int(lock.Fd()), syscall.LOCK_UN), lock.File.Close())
}

func lockMergeProofJob(workDir string) (*mergeProofJobLock, error) {
	file, err := os.OpenFile(filepath.Join(workDir, "merge-proofs.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(fmt.Errorf("lock the merge proofs work directory: %w", err), file.Close())
	}
	return &mergeProofJobLock{File: file}, nil
}
