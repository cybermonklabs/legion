package cistore

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
)

func (s *Store) RecordSuiteEventHeld(ctx context.Context, observation contracts.SuiteEventObservation) ([]contracts.CIHead, error) {
	return s.recordHeld(ctx, observation.Owner, observation.Repo, observation.SHA, "", func(contracts.CIHead) func(*State) bool {
		return func(st *State) bool { return applySuiteEvent(st, observation) }
	})
}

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
		listed, err := s.recordsOnLeader(ctx, job.Owner, job.Repo, job.SHA)
		if err != nil {
			return err
		}
		heads = listed
	}
	return s.noteOnto(ctx, heads, note, mutate)
}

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

func (s *Store) noteHeld(ctx context.Context, owner, repo, sha, note string, mutate func(*State) bool) error {
	wait, cancel := s.clock.WithTimeout(ctx, RecordWait)
	_ = s.watcher.WaitReady(wait)
	cancel()
	if err := s.watcher.Servable(); err != nil {
		return err
	}
	return s.noteOnto(ctx, s.heldHeads(owner, repo, sha), note, mutate)
}

func (s *Store) noteOnto(ctx context.Context, heads []contracts.CIHead, note string, mutate func(*State) bool) error {
	for _, head := range heads {
		if _, err := s.updateWith(ctx, head.Owner, head.Repo, head.Number, head.SHA,
			&pendingMutation{mutate: s.marked(byHeld, mutate), note: note, heldOnly: true, done: make(chan combineOutcome, 1)}); err != nil {
			return err
		}
	}
	return nil
}
