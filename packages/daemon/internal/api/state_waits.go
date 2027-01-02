package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *server) readsNativeTaskWaits(r *http.Request) bool {
	return s.pool != nil && s.contractsFor(r).strip >= entryNumber(nativeTaskWaitReadContract)
}

func (s *server) includeStandingTaskWaits(r *http.Request, ctx context.Context, issues map[string]Issue, key string) {
	if len(issues) == 0 || !s.readsNativeTaskWaits(r) {
		return
	}
	var keys []string
	if key != "" {
		keys = []string{key}
	} else {
		var err error
		keys, err = s.projectTaskWaitCandidates(ctx)
		if err != nil {
			for key, issue := range issues {
				issue.TaskWaitsUnavailable = true
				issues[key] = issue
			}
			s.logRequestFailure(r, err, "api: read standing task wait candidates failed")
			return
		}
	}
	reader, _ := s.dispatch.(dispatch.WorkflowSnapshotReader)
	if err := s.readStandingTaskWaits(ctx, reader, issues, keys); err != nil {
		s.logRequestFailure(r, err, "api: read standing task waits failed")
	}
}

func (s *server) projectTaskWaitCandidates(ctx context.Context) ([]string, error) {
	reader, ok := s.dispatch.(interface {
		TaskWaitCandidates(context.Context, string) ([]string, error)
	})
	if !ok {
		return nil, fmt.Errorf("no Dispatch task wait candidate reader is configured")
	}
	return reader.TaskWaitCandidates(ctx, s.dispatchProject)
}

func (s *server) readStandingTaskWaits(ctx context.Context, reader dispatch.WorkflowSnapshotReader, issues map[string]Issue, keys []string) error {
	keys = slices.DeleteFunc(keys, func(key string) bool {
		_, visible := issues[key]
		return !visible
	})
	results := make([]Issue, len(keys))
	var reads errgroup.Group
	// Parallel Dispatch reads share a request context that can hold only one local database connection.
	var project sync.Mutex
	reads.SetLimit(8)
	for i, key := range keys {
		reads.Go(func() error {
			issue := issues[key]
			var err error
			if reader == nil {
				err = fmt.Errorf("no Dispatch workflow reader is configured")
			} else {
				var snapshot dispatch.WorkflowSnapshot
				snapshot, err = reader.WorkflowSnapshot(ctx, key)
				if err == nil {
					project.Lock()
					err = s.addNativeTaskWaits(ctx, &issue, snapshot)
					project.Unlock()
				}
			}
			if err != nil {
				issue.TaskWaitsUnavailable = true
				err = fmt.Errorf("read the task waits of %s: %w", key, err)
			}
			results[i] = issue
			return err
		})
	}
	err := reads.Wait()
	for i, key := range keys {
		issues[key] = results[i]
	}
	return err
}

func (s *server) addNativeTaskWaits(ctx context.Context, issue *Issue, snapshot dispatch.WorkflowSnapshot) error {
	if snapshot.Issue != issue.Key {
		return fmt.Errorf("Dispatch returned another issue's task waits for %s", issue.Key)
	}
	if snapshot.People == nil {
		return fmt.Errorf("Dispatch returned no task wait read for %s", issue.Key)
	}
	ids := make(map[string]bool, len(issue.Waits))
	for _, wait := range issue.Waits {
		ids[wait.ID] = true
	}
	issue.Waits = issue.Waits[:len(issue.Waits):len(issue.Waits)]
	for _, visible := range snapshot.People.Waits {
		wait := visible.TaskWait
		if wait != nil && wait.EndReason == "interrupted" {
			if ended, found, err := store.TaskWaitLaunch(ctx, s.pool, issue.Key, wait.Task, wait.Attempt, wait.Launch); err == nil && found {
				issue.Waits = slices.DeleteFunc(slices.Clone(issue.Waits), func(kept *WaitView) bool { return kept.Claim == ended.Claim })
			}
		}
		if wait == nil || !visible.Current || ids[wait.ID] {
			continue
		}
		launch, found, err := store.TaskWaitLaunch(ctx, s.pool, issue.Key, wait.Task, wait.Attempt, wait.Launch)
		if err != nil {
			return err
		}
		if !found || launch.Session != wait.Session || launch.Claim == "" {
			issue.TaskWaitsUnavailable = true
			continue
		}
		declarer, held, err := s.taskWaitClaim(ctx, launch.Claim)
		if err != nil {
			return err
		}
		if !held {
			issue.TaskWaitsUnavailable = true
			continue
		}
		ids[wait.ID] = true
		issue.Waits = append(issue.Waits, &WaitView{ID: wait.ID, Issue: issue.Key, Kind: "task", Claim: launch.Claim,
			Generation: declarer.ServingRun(), Task: wait.Task, TaskAttempt: wait.Attempt, TaskLaunch: wait.Launch,
			WaitingOn: cmp.Or(wait.ShownWaitingOn, report.WaitReasonWithheld), WakeAt: wait.WakeAt.UTC(), DeclaredAt: wait.DeclaredAt.UTC()})
	}
	return nil
}

func (s *server) taskWaitClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	if s.supervisor == nil {
		return supervise.Claim{}, false, nil
	}
	if m, supervised := s.supervisor.Machine(token); supervised {
		return m.Claim(), true, nil
	}
	return s.supervisor.ClaimOfProject(ctx, token)
}

// TaskLaunchClaimView names the claim that ran one launch of a task of the issue, so a reader that has the task's waits from
// Dispatch can name the claim of each.
type TaskLaunchClaimView struct {
	Task    string      `json:"task"`
	Attempt string      `json:"attempt"`
	Launch  uint64      `json:"launch"`
	Session string      `json:"session"`
	Claim   claim.Token `json:"claim"`
}

func (s *server) includeTaskLaunchClaims(r *http.Request, ctx context.Context, issue *Issue) {
	if !s.readsNativeTaskWaits(r) {
		return
	}
	claims, err := s.taskLaunchClaims(ctx, issue.Key)
	if err != nil {
		s.logRequestFailure(r, err, "api: read task launch claims failed")
		return
	}
	issue.TaskLaunchClaims = claims
}

func (s *server) taskLaunchClaims(ctx context.Context, key string) ([]TaskLaunchClaimView, error) {
	launches, err := store.TaskWaitLaunchesOf(ctx, s.pool, key)
	if err != nil {
		return nil, err
	}
	claims := []TaskLaunchClaimView{}
	held := map[claim.Token]bool{}
	for _, launch := range launches {
		known, read := held[launch.Claim]
		if !read {
			if _, known, err = s.taskWaitClaim(ctx, launch.Claim); err != nil {
				return nil, err
			}
			held[launch.Claim] = known
		}
		if known {
			claims = append(claims, TaskLaunchClaimView{Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch,
				Session: launch.Session, Claim: launch.Claim})
		}
	}
	return claims, nil
}
