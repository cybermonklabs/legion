package cistore

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
)

// NoteJobAttempt writes what a workflow_job delivery says of its job's place, the attempt of its
// suite's workflow run the job ran in, under the job's id (State.JobAttempts), onto every record
// the store holds of the job's commit, as RecordHeld writes a delivery that names no pull request:
// it makes no record, keeps each record's webhook mark, and answers kvwatch.ErrRefilling while the
// copy cannot be served. A job's attempt is no fact a settlement names, so the write moves neither
// the snapshot nor the quiet period; it lets a re-run suite count the job in its newest attempt
// (suitesWhole). A delivery of a commit the store holds no record of writes nothing, so a job all
// of whose deliveries came before the first record of its head is placed by none of them. At a
// record's bounds the note gives way as a commit status does (atBounds): the record stays as it
// was, a WARN line names the note, and the note answers no error.
func (s *Store) NoteJobAttempt(ctx context.Context, job contracts.JobAttempt) error {
	if job.JobID <= 0 || job.Attempt <= 0 {
		return nil
	}
	return s.noteHeld(ctx, job.Owner, job.Repo, job.SHA, fmt.Sprintf("job %d in attempt %d", job.JobID, job.Attempt), func(st *State) bool {
		if st.JobAttempts[job.JobID] == job.Attempt {
			return false
		}
		if st.JobAttempts == nil {
			st.JobAttempts = map[int64]int{}
		}
		st.JobAttempts[job.JobID] = job.Attempt
		return true
	})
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
	if observation.SuiteID == "" || observation.CheckRunID == 0 || observation.CheckRunID > math.MaxInt64 ||
		!contracts.GithubSuiteCanHold(observation.AppID) {
		return nil
	}
	id := int64(observation.CheckRunID)
	note := fmt.Sprintf("dropped run %d of suite %s", id, observation.SuiteID)
	mutate := func(st *State) bool {
		ids := st.DroppedRuns[observation.SuiteID]
		i, found := slices.BinarySearch(ids, id)
		if found {
			return false
		}
		if st.DroppedRuns == nil {
			st.DroppedRuns = map[string][]int64{}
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
// bucket does not hold, and keeps each record's webhook mark (byHeld). A note gives way at a
// record's bounds (pendingMutation.note), so no write answers bus.ErrTooLarge, and any other failed
// write is answered at once.
func (s *Store) noteHeld(ctx context.Context, owner, repo, sha, note string, mutate func(*State) bool) error {
	wait, cancel := s.clock.WithTimeout(ctx, RecordWait)
	_ = s.watcher.WaitReady(wait)
	cancel()
	if err := s.watcher.Servable(); err != nil {
		return err
	}
	for _, head := range s.heldHeads(owner, repo, sha) {
		if _, err := s.updateWith(ctx, head.Owner, head.Repo, head.Number, sha,
			&pendingMutation{mutate: s.marked(byHeld, mutate), note: note, heldOnly: true, done: make(chan combineOutcome, 1)}); err != nil {
			return err
		}
	}
	return nil
}
