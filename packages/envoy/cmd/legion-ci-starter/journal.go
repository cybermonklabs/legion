package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const maxJournalBytes = 2 * maxWireBytes

type journal struct {
	dir       string
	submitted map[logicalRequest]string
}

type logicalRequest struct {
	repository, run, actor                       int64
	request, ref, tested, base, evidence, labels string
}

func requestKeys(request delivery.AdmittedServiceCIRequest) []logicalRequest {
	keys := []logicalRequest{{repository: request.RepositoryID, run: request.RunID}}
	if request.Mode == "exact-target" && request.ActorID > 0 && request.RequestID != "" {
		keys = append(keys, logicalRequest{
			repository: request.RepositoryID, actor: request.ActorID, request: request.RequestID, ref: request.Ref,
			tested: request.TestedSHA, base: request.BaseSHA,
			evidence: request.TargetEvidence, labels: request.LabelsSHA256,
		})
	}
	return keys
}

func (j *journal) rememberSubmission(entry *attempt) {
	if !entry.SubmitStarted {
		return
	}
	for _, key := range requestKeys(entry.Request) {
		if j.submitted[key] == "" {
			j.submitted[key] = entry.AttemptID
		}
	}
}

func (j *journal) original(entry *attempt) (*attempt, error) {
	for _, key := range requestKeys(entry.Request) {
		if id := j.submitted[key]; id != "" && id != entry.AttemptID {
			original, err := j.read(id + ".json")
			return &original, err
		}
	}
	return nil, nil
}

func openJournal(dir string) (*journal, func(), error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, nil, errors.New("attempt journal must be a private directory")
	}
	lock, err := os.OpenFile(filepath.Join(dir, "starter.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, nil, fmt.Errorf("claim the attempt journal: %w", err)
	}
	j := &journal{dir: dir, submitted: make(map[logicalRequest]string)}
	entries, err := j.entries()
	if err != nil {
		_ = lock.Close()
		return nil, nil, err
	}
	slices.SortFunc(entries, func(a, b attempt) int {
		return cmp.Or(a.Request.StartedAt.Compare(b.Request.StartedAt),
			cmp.Compare(a.Request.RunID, b.Request.RunID), cmp.Compare(a.Request.RunAttempt, b.Request.RunAttempt),
			cmp.Compare(a.Request.JobID, b.Request.JobID))
	})
	for i := range entries {
		j.rememberSubmission(&entries[i])
	}
	return j, func() { _ = lock.Close() }, nil
}

func (j *journal) entries() ([]attempt, error) {
	files, err := os.ReadDir(j.dir)
	if err != nil {
		return nil, err
	}
	var entries []attempt
	for _, file := range files {
		name := file.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		entry, err := j.read(name)
		if err != nil {
			return nil, fmt.Errorf("read persisted CI attempt %s: %w", name, err)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (j *journal) read(name string) (attempt, error) {
	var entry attempt
	input, err := os.Open(filepath.Join(j.dir, name))
	if err != nil {
		return entry, err
	}
	defer input.Close()
	data, err := io.ReadAll(io.LimitReader(input, maxJournalBytes+1))
	if err != nil {
		return entry, err
	}
	if len(data) > maxJournalBytes {
		return entry, errors.New("attempt journal entry exceeds its size limit")
	}
	if err := json.Unmarshal(data, &entry); err != nil {
		return entry, err
	}
	if entry.AttemptID != attemptID(entry.Request.RunID, entry.Request.RunAttempt, entry.Request.JobID) || name != entry.AttemptID+".json" {
		return entry, errors.New("attempt journal filename does not match its contents")
	}
	return entry, nil
}

func (j *journal) save(entry *attempt) error {
	if entry.AttemptID != attemptID(entry.Request.RunID, entry.Request.RunAttempt, entry.Request.JobID) {
		return errors.New("cannot persist a mismatched CI attempt")
	}
	body, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	if len(body) > maxJournalBytes {
		return errors.New("attempt journal entry exceeds its size limit")
	}
	out, err := os.CreateTemp(j.dir, "attempt-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	_, writeErr := out.Write(body)
	if err := errors.Join(writeErr, out.Sync(), out.Close()); err != nil {
		return err
	}
	if err := os.Rename(out.Name(), filepath.Join(j.dir, entry.AttemptID+".json")); err != nil {
		return err
	}
	j.rememberSubmission(entry)
	dir, err := os.Open(j.dir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
