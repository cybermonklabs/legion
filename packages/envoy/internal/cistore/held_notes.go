package cistore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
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
// request: it finds the records as RecordHeld does, and keeps each record's webhook mark. A job's
// attempt is no fact a settlement names, so the write moves neither the snapshot nor the quiet
// period; it lets a re-run suite count the job in its newest attempt (suitesWhole). A job of
// attempt 1 is no write: the rule reads attempt 1 as a run placed nowhere.
// Nor is a job a record's trim dropped, at or below the trimmed_through of the suite its workflow
// run (job.RunID) or its check suite (job.SuiteID) names, so a late note cannot put it back.
// Where it finds no record of the commit to write, the attempt is kept in the commit's pending entry,
// which a record of the commit takes in once it is made (notePending, takePendingJobs), and is then
// written onto every record the stream's leader holds of the commit by now (recordsOnLeader): one of
// the two places it on any record made while it ran. At a record's bounds the note gives way as a
// commit status does (atBounds): the record stays as it was, a WARN line names the note, and the
// note answers no error. A record already overflowed refuses a note that would change it
// (contracts.ErrCIRecordBound); the note still goes onto the commit's other records.
// A pending entry or a record that the leader lists and does not read stops no other record
// from taking the note: the first unread error is answered before those bound refusals once
// the others hold it, so the delivery comes again (UnreadBesideRefusal). The recordsOnLeader scan returns an
// unread error beside the healthy heads; its own error comes with no heads and ends the note.
// A new login can show that the bucket was made anew after the note began, and the pending entry can then
// be gone with the old one. The note answers an error, so the delivery comes again.
// It returns the strongest completed head decision, excluding pending-only staging and
// refusing records: a changed note, an applicable repeat, or no contribution.
func (s *Store) NoteJobAttempt(ctx context.Context, job contracts.JobAttempt) (Decision, error) {
	if job.JobID == 0 || job.Attempt <= 1 {
		return "", nil
	}
	id := checkRunID(job.JobID)
	note := fmt.Sprintf("job %d in attempt %d", id, job.Attempt)
	mutate := func(st *State) bool {
		if st.trimmedRun(job.SuiteID, id) {
			return false
		}
		if job.RunID != "" {
			for idOfSuite, facts := range st.SuiteFacts {
				if facts.RunID == job.RunID && st.trimmedRun(idOfSuite, id) {
					return false
				}
			}
		}
		if st.JobAttempts[id] == job.Attempt {
			return false
		}
		if st.JobAttempts == nil {
			st.JobAttempts = map[checkRunID]int{}
		}
		st.JobAttempts[id] = job.Attempt
		return true
	}
	heads, unread, err := s.headsOfCommit(ctx, job.Owner, job.Repo, job.SHA)
	if err != nil {
		return "", err
	}
	if len(heads) == 0 {
		reads := s.newBucketReads()
		state, err := readAcrossRewatches(ctx, reads, func(kv bus.KeyValue) (bus.StreamState, error) { return kv.ReadLeadersState(ctx) })
		if err != nil {
			return "", err
		}
		reads.made = state.Created
		pendingErr := s.notePending(ctx, job)
		if pendingErr != nil && !errors.Is(pendingErr, bus.ErrUnreadableSubject) {
			return "", pendingErr
		}
		heads, unread, err = s.recordsOnLeader(ctx, reads, job.Owner, job.Repo, job.SHA)
		if err != nil {
			return "", err
		}
		unread = cmp.Or(pendingErr, unread)
	}
	return s.noteOnto(ctx, heads, unread, note, contracts.RepositoryIDs{}, mutate)
}

// NoteDroppedRun writes the id of a check run the webhook route did not record by the verdict rule
// (contracts.ReviewerVerdictDecision) under its suite (State.DroppedRuns), so the suite still
// counts the run (suitesWhole): onto the record of the run's pull request, made where there is
// none, or, for a run that names no pull request (Number empty), onto every record the store holds
// of its commit, as RecordHeld writes it. It keeps each record's webhook mark, moves neither the
// snapshot nor the quiet period, and gives way at a record's bounds as NoteJobAttempt does. A run
// that names no suite is no write, nor is one of an App whose suite cannot hold a head
// (contracts.GithubSuiteCanHold), which no suite the rule counts can hold. It returns completed
// head decisions as NoteJobAttempt does.
func (s *Store) NoteDroppedRun(ctx context.Context, observation contracts.CIObservation) (Decision, error) {
	if observation.SuiteID == "" || observation.CheckRunID == 0 || !contracts.GithubSuiteCanHold(observation.AppID) {
		return "", nil
	}
	note := fmt.Sprintf("dropped run %d of suite %s", observation.CheckRunID, observation.SuiteID)
	mutate := func(st *State) bool { return st.noteDroppedRun(observation) }
	if observation.Number != "" {
		pending := s.noteMutation(note, false, observation.Repository, mutate)
		if _, err := s.updateWith(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, pending); err != nil {
			return "", err
		}
		return pending.decision, nil
	}
	return s.noteHeld(ctx, observation.Owner, observation.Repo, observation.SHA, note, observation.Repository, mutate)
}

func (st *State) noteDroppedRun(observation contracts.CIObservation) bool {
	id := checkRunID(observation.CheckRunID)
	if observation.SuiteID == "" || id == 0 || !contracts.GithubSuiteCanHold(observation.AppID) || st.trimmedRun(observation.SuiteID, id) {
		return false
	}
	changed := false
	if observation.RunAttempt > 1 && st.JobAttempts[id] < observation.RunAttempt {
		if st.JobAttempts == nil {
			st.JobAttempts = map[checkRunID]int{}
		}
		st.JobAttempts[id] = observation.RunAttempt
		changed = true
	}
	ids := st.DroppedRuns[observation.SuiteID]
	i, found := slices.BinarySearch(ids, id)
	if found {
		return changed
	}
	if st.DroppedRuns == nil {
		st.DroppedRuns = map[string][]checkRunID{}
	}
	st.DroppedRuns[observation.SuiteID] = slices.Insert(slices.Clip(ids), i, id)
	return true
}

func (s *Store) noteHeld(ctx context.Context, owner, repo, sha, note string, repository contracts.RepositoryIDs, mutate func(*State) bool) (Decision, error) {
	heads, unread, err := s.headsOfCommit(ctx, owner, repo, sha)
	if err != nil {
		return "", err
	}
	return s.noteOnto(ctx, heads, unread, note, repository, mutate)
}

func (s *Store) noteOnto(ctx context.Context, heads []contracts.CIHead, unread error, note string, repository contracts.RepositoryIDs, mutate func(*State) bool) (Decision, error) {
	var decision Decision
	var refused error
	for _, head := range heads {
		pending := s.noteMutation(note, true, repository, mutate)
		_, err := s.updateWith(ctx, head.Owner, head.Repo, head.Number, head.SHA, pending)
		if errors.Is(err, bus.ErrUnreadableSubject) {
			unread = cmp.Or(unread, err)
			continue
		}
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
	return decision, heldAnswer(unread, refused)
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
