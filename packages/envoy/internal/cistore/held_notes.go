package cistore

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
)

// RecordSuiteEventHeld folds what a workflow run says of its check suite, an observation that names
// no pull request, into every record the store already holds of its commit, by RecordSuiteEvent's
// rules (applySuiteEvent) and RecordHeld's (recordHeldRecords): it makes no record and keeps each
// record's webhook mark.
func (s *Store) RecordSuiteEventHeld(ctx context.Context, observation contracts.SuiteEventObservation) ([]HeldRecord, error) {
	return s.recordHeldRecords(ctx, observation.Owner, observation.Repo, observation.SHA, "", observation.Repository, func(contracts.CIHead) func(*State) (bool, Decision) {
		return func(st *State) (bool, Decision) { return applySuiteEvent(st, observation) }
	})
}

// NoteJobAttempt writes what a workflow_job delivery says of a re-run job's place, the attempt of
// its suite's workflow run the job ran in, under the job's id (State.JobAttempts), onto every
// record the store holds of the job's commit, as RecordHeld writes a delivery that names no pull
// request: it keeps each record's webhook mark, and answers kvwatch.ErrRefilling while the copy
// cannot be served. Resolving current-attempt membership can change the reporting snapshot and
// restart settlement's quiet period. A job of attempt 1 is no write: while attempt 1 is the newest
// one known, the rule counts every run of the suite in it, and a run placed nowhere is replaced only
// where it started before the newest attempt.
// Where the store holds no record of the commit, the attempt is kept in the commit's pending entry,
// which a record of the commit takes in once it is made (notePending, takePendingJobs), and is then
// written onto every record the stream's leader holds of the commit by now (recordsOnLeader): one of
// the two places it on any record made while it ran. At a record's bounds the note gives way as a
// commit status does (atBounds): the record stays as it was, a WARN line names the note, and the
// note answers no error. A record already overflowed refuses a note that would change it
// (contracts.ErrCIRecordBound); the note still goes onto the commit's other records, and the
// refusals are answered once it has. It returns the strongest completed head decision, excluding
// pending-only staging and refusing records: a changed note, an applicable repeat, or no
// contribution.
func (s *Store) NoteJobAttempt(ctx context.Context, job contracts.JobAttempt) (Decision, error) {
	if job.JobID == 0 || job.Attempt <= 1 {
		return "", nil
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
		return "", err
	}
	heads := s.heldHeads(job.Owner, job.Repo, job.SHA)
	if len(heads) == 0 {
		if err := s.notePending(ctx, job); err != nil {
			return "", err
		}
		listed, err := s.recordsOnLeader(ctx, job.Owner, job.Repo, job.SHA)
		if err != nil {
			return "", err
		}
		heads = listed
	}
	return s.noteOnto(ctx, heads, note, contracts.RepositoryIDs{}, mutate)
}

// NoteDroppedRun writes the id of a check run the webhook route did not record by the verdict rule
// (contracts.ReviewerVerdictDecision) under its suite (State.DroppedRuns), so the suite still
// counts the run (heldInAttempt): onto the record of the run's pull request, made where there is
// none, or, for a run that names no pull request (Number empty), onto every record the store holds
// of its commit, as RecordHeld writes it. It keeps each record's webhook mark and gives way at the
// record's bounds as NoteJobAttempt does. Completing membership can change the reporting snapshot.
// A run that names no suite is no write, nor is one of an App whose suite cannot hold a head
// (contracts.GithubSuiteCanHold), which no suite the rule counts can hold. It returns completed
// head decisions as NoteJobAttempt does.
func (s *Store) NoteDroppedRun(ctx context.Context, observation contracts.CIObservation) (Decision, error) {
	if observation.SuiteID == "" || observation.CheckRunID == 0 || !contracts.GithubSuiteCanHold(observation.AppID) {
		return "", nil
	}
	id := checkRunID(observation.CheckRunID)
	note := fmt.Sprintf("dropped run %d of suite %s", id, observation.SuiteID)
	mutate := func(st *State) bool { return noteDropped(st, observation) }
	if observation.Number != "" {
		pending := s.noteMutation(note, false, observation.Repository, mutate)
		if _, err := s.updateWith(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, pending); err != nil {
			return "", err
		}
		return pending.decision, nil
	}
	return s.noteHeld(ctx, observation.Owner, observation.Repo, observation.SHA, note, observation.Repository, mutate)
}

func noteDropped(st *State, observation contracts.CIObservation) bool {
	id := checkRunID(observation.CheckRunID)
	if observation.SuiteID == "" || id == 0 || !contracts.GithubSuiteCanHold(observation.AppID) {
		return false
	}
	placed := observation.RunAttempt > 1 && st.JobAttempts[id] != observation.RunAttempt
	if placed {
		if st.JobAttempts == nil {
			st.JobAttempts = map[checkRunID]int{}
		}
		st.JobAttempts[id] = observation.RunAttempt
	}
	ids := st.DroppedRuns[observation.SuiteID]
	i, found := slices.BinarySearch(ids, id)
	if found {
		return placed
	}
	if st.DroppedRuns == nil {
		st.DroppedRuns = map[string][]checkRunID{}
	}
	st.DroppedRuns[observation.SuiteID] = slices.Insert(slices.Clip(ids), i, id)
	return true
}

func (s *Store) noteHeld(ctx context.Context, owner, repo, sha, note string, repository contracts.RepositoryIDs, mutate func(*State) bool) (Decision, error) {
	wait, cancel := s.clock.WithTimeout(ctx, RecordWait)
	_ = s.watcher.WaitReady(wait)
	cancel()
	if err := s.watcher.Servable(); err != nil {
		return "", err
	}
	return s.noteOnto(ctx, s.heldHeads(owner, repo, sha), note, repository, mutate)
}

func (s *Store) noteOnto(ctx context.Context, heads []contracts.CIHead, note string, repository contracts.RepositoryIDs, mutate func(*State) bool) (Decision, error) {
	var decision Decision
	var refused error
	for _, head := range heads {
		pending := s.noteMutation(note, true, repository, mutate)
		_, err := s.updateWith(ctx, head.Owner, head.Repo, head.Number, head.SHA, pending)
		if errors.Is(err, contracts.ErrCIRecordBound) {
			refused = withRefusal(refused, err)
			continue
		}
		if err != nil {
			return decision, err
		}
		if pending.decision != "" && (decision == "" || pending.decision != DecisionRepeat) {
			decision = pending.decision
		}
	}
	return decision, refused
}

func (s *Store) noteMutation(note string, heldOnly bool, repository contracts.RepositoryIDs, mutate func(*State) bool) *pendingMutation {
	pending := &pendingMutation{note: note, heldOnly: heldOnly, done: make(chan combineOutcome, 1)}
	pending.mutate = s.marked(byHeld, identified(repository, func(st *State) bool {
		changed := mutate(st)
		pending.decision = DecisionRepeat
		if changed {
			pending.decision = DecisionTransition
		}
		return changed
	}))
	return pending
}
