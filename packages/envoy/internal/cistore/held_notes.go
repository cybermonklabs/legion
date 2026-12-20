package cistore

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
)

// RecordSuiteEventHeld folds what a workflow run says of its check suite, an observation that names
// no pull request, into every record the store already holds of its commit, by RecordSuiteEvent's
// rules (applySuiteEvent) and RecordHeld's (recordHeld): it makes no record, keeps each record's
// webhook mark, and answers how many records it changed. The listener folds Dispatch's read of a
// workflow run so, which tells a record an attempt whose workflow_run delivery it missed.
func (s *Store) RecordSuiteEventHeld(ctx context.Context, observation contracts.SuiteEventObservation) (int, error) {
	heads, err := s.recordHeld(ctx, observation.Owner, observation.Repo, observation.SHA, "", func(contracts.CIHead) func(*State) bool {
		return func(st *State) bool { return applySuiteEvent(st, observation) }
	})
	return len(heads), err
}

// NoteJobAttempt writes what a workflow_job delivery says of a re-run job's place, the attempt of
// its suite's workflow run the job ran in, under the job's id (State.JobAttempts), onto every
// record the store holds of the job's commit, as RecordHeld writes a delivery that names no pull
// request: it keeps each record's webhook mark, and answers kvwatch.ErrRefilling while the copy
// cannot be served. A job's attempt is no fact a settlement names, so the write moves neither the
// snapshot nor the quiet period; it lets a re-run suite count the job in its newest attempt
// (suitesWhole). A job of attempt 1 is no write: the rule reads attempt 1 as a run placed nowhere.
// Where the store holds no record of the commit, the attempt is kept in the commit's pending entry,
// which a record of the commit takes in once it is made (notePending, takePendingJobs), and is then
// written onto every record the stream's leader holds of the commit by now (recordsOnLeader): one of
// the two places it on any record made while it ran. At a record's bounds the note gives way as a
// commit status does (atBounds): the record stays as it was, a WARN line names the note, and the
// note answers no error.
func (s *Store) NoteJobAttempt(ctx context.Context, job contracts.JobAttempt) error {
	if job.JobID == 0 || job.Attempt <= 1 {
		return nil
	}
	id := checkRunID(job.JobID)
	note := fmt.Sprintf("job %d in attempt %d", id, job.Attempt)
	mutate := func(st *State) bool {
		if st.JobAttempts[id] == job.Attempt {
			return false
		}
		if st.JobAttempts == nil {
			st.JobAttempts = map[checkRunID]int{}
		}
		st.JobAttempts[id] = job.Attempt
		return true
	}
	wait, cancel := s.clock.WithTimeout(ctx, RecordWait)
	_ = s.watcher.WaitReady(wait)
	cancel()
	if err := s.watcher.Servable(); err != nil {
		return err
	}
	heads := s.heldHeads(job.Owner, job.Repo, job.SHA)
	if len(heads) == 0 {
		if err := s.notePending(ctx, job); err != nil {
			return err
		}
		// A record another write made while the copy had not seen it yet, or after that write
		// read the pending entry, is on the leader by now: it takes the note from here.
		listed, err := s.recordsOnLeader(ctx, job.Owner, job.Repo, job.SHA)
		if err != nil {
			return err
		}
		heads = listed
	}
	return s.noteOnto(ctx, heads, note, mutate)
}

// NoteDroppedRun writes the id of a check run the webhook route did not record by the verdict rule
// (contracts.ReviewerVerdictDecision) under its suite (State.DroppedRuns), so the suite still
// counts the run (suitesWhole): onto the record of the run's pull request, made where there is
// none, or, for a run that names no pull request (Number empty), onto every record the store holds
// of its commit, as RecordHeld writes it. It keeps each record's webhook mark, moves neither the
// snapshot nor the quiet period, and gives way at a record's bounds as NoteJobAttempt does. A run
// that names no suite is no write, nor is one of an App whose suite cannot hold a head
// (contracts.GithubSuiteCanHold), which no suite the rule counts can hold.
func (s *Store) NoteDroppedRun(ctx context.Context, observation contracts.CIObservation) error {
	if observation.SuiteID == "" || observation.CheckRunID == 0 || !contracts.GithubSuiteCanHold(observation.AppID) {
		return nil
	}
	id := checkRunID(observation.CheckRunID)
	note := fmt.Sprintf("dropped run %d of suite %s", id, observation.SuiteID)
	mutate := func(st *State) bool {
		ids := st.DroppedRuns[observation.SuiteID]
		i, found := slices.BinarySearch(ids, id)
		if found {
			return false
		}
		if st.DroppedRuns == nil {
			st.DroppedRuns = map[string][]checkRunID{}
		}
		st.DroppedRuns[observation.SuiteID] = slices.Insert(slices.Clip(ids), i, id)
		return true
	}
	if observation.Number != "" {
		_, err := s.updateWith(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA,
			&pendingMutation{mutate: s.marked(byHeld, mutate), note: note, done: make(chan combineOutcome, 1)})
		return err
	}
	return s.noteHeld(ctx, observation.Owner, observation.Repo, observation.SHA, note, mutate)
}

// noteHeld writes the note mutate, named note, onto every record the store holds of owner/repo's
// commit sha, as recordHeld writes a held write: it waits within RecordWait for the copy's first
// read, refuses with kvwatch.ErrRefilling while the copy cannot be served, writes no record the
// bucket does not hold, and keeps each record's webhook mark (byHeld).
func (s *Store) noteHeld(ctx context.Context, owner, repo, sha, note string, mutate func(*State) bool) error {
	wait, cancel := s.clock.WithTimeout(ctx, RecordWait)
	_ = s.watcher.WaitReady(wait)
	cancel()
	if err := s.watcher.Servable(); err != nil {
		return err
	}
	return s.noteOnto(ctx, s.heldHeads(owner, repo, sha), note, mutate)
}

// noteOnto writes the note mutate, named note, onto the record of each of heads, a held write that
// makes no record. A note gives way at a record's bounds (pendingMutation.note), so no write answers
// bus.ErrTooLarge, and any other failed write is answered at once.
func (s *Store) noteOnto(ctx context.Context, heads []contracts.CIHead, note string, mutate func(*State) bool) error {
	for _, head := range heads {
		if _, err := s.updateWith(ctx, head.Owner, head.Repo, head.Number, head.SHA,
			&pendingMutation{mutate: s.marked(byHeld, mutate), note: note, heldOnly: true, done: make(chan combineOutcome, 1)}); err != nil {
			return err
		}
	}
	return nil
}
