package workflow

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const strandedRoleRunBatchSize = 200

const StrandedReleaseWake = 10 * time.Minute

const ArchitectGateWake = 90 * time.Minute

type ReleasedWake struct {
	Claim   claim.Token
	ClockAt time.Time
	Stuck   bool
}

func strandedReleaseWakes(wakes []ReleasedWake, now time.Time) map[claim.Token]bool {
	woken := make(map[claim.Token]bool, len(wakes))
	for _, wake := range wakes {
		if !wake.Stuck && now.Sub(wake.ClockAt) <= StrandedReleaseWake {
			continue
		}
		woken[wake.Claim] = true
	}
	return woken
}

func Stranded(ctx context.Context, tx pgx.Tx, s record.Store, project string, steps []record.DesignStep, claims []supervise.Claim, wakes []ReleasedWake, now time.Time) ([]supervise.Claim, error) {
	woken := strandedReleaseWakes(wakes, now)
	issues, err := s.Issues(ctx, tx)
	if err != nil {
		return nil, err
	}
	recorded := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		recorded[issue.Key] = issue
	}
	running, err := record.ReadRunningRoots(ctx, tx, s, project, issues, steps)
	if err != nil {
		return nil, err
	}
	var keys []string
	seen := make(map[string]bool, len(claims))
	for _, c := range claims {
		if mayStrand(c) && c.Role != claim.RoleArchitect && !seen[c.Issue] {
			seen[c.Issue] = true
			keys = append(keys, c.Issue)
		}
	}
	latestRuns, err := s.Runs(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		claim   supervise.Claim
		issue   record.Issue
		root    record.Issue
		current phase.Phase
	}
	candidates := make([]candidate, 0, len(claims))
	stopped := map[string]stoppedStep{}
	for _, c := range claims {
		if !mayStrand(c) {
			continue
		}
		issue, ok := recorded[c.Issue]
		if !ok {
			continue
		}
		root, ok := recorded[issue.Tree]
		if !ok || root.AwaitingPerson() {
			continue
		}
		if _, runs := running[root.Key]; !runs {
			continue
		}
		if c.Released() && !woken[c.Token] {
			continue
		}
		if c.ProjectReleased() {
			continue
		}
		var current phase.Phase
		switch {
		case claim.IsTreeArchitect(c.Role, issue.Key, issue.Tree):
		case c.Role != claim.RoleArchitect:
			if c.State == supervise.StateSuspended && c.SuspendedBy.ByRule() {
				continue
			}
			step, works, err := strandedStep(ctx, tx, s, issue, c, latestRuns, stopped)
			if err != nil {
				return nil, err
			}
			if !works {
				continue
			}
			current = issue.Phase
			if issue.Hold == nil && !step.Held && step.Phase != "" {
				current = step.Phase
			}
		default:
			continue
		}
		candidates = append(candidates, candidate{claim: c, issue: issue, root: root, current: current})
	}

	var stranded []supervise.Claim
	for start := 0; start < len(candidates); start += strandedRoleRunBatchSize {
		end := min(start+strandedRoleRunBatchSize, len(candidates))
		batch := candidates[start:end]
		keys := make([]record.RoleRunKey, len(batch))
		for i, candidate := range batch {
			keys[i] = record.RunKey(candidate.claim.Token, candidate.issue, candidate.claim.Role)
		}
		runs, err := s.RoleRuns(ctx, tx, keys)
		if err != nil {
			return nil, err
		}
		for _, candidate := range batch {
			run := runs[candidate.claim.Token]
			if candidate.claim.RuleHolds() || StartFor(run, candidate.root, candidate.issue.GenerationOf("start", candidate.claim.Role), candidate.current) {
				stranded = append(stranded, candidate.claim)
			}
		}
	}
	slices.SortFunc(stranded, func(a, b supervise.Claim) int {
		return cmp.Or(cmp.Compare(a.Issue, b.Issue), cmp.Compare(a.Role, b.Role), cmp.Compare(a.Token, b.Token))
	})
	return stranded, nil
}

func mayStrand(c supervise.Claim) bool {
	return c.State == supervise.StateSuspended || c.State == supervise.StateFailed || c.State == supervise.StateRetired
}

func WorksItsRolesStep(c supervise.Claim, issue record.Issue, step record.RunningStep, runs []record.Run) bool {
	run, ran := record.RunOfStep(runs, issue.Key, step)
	if ran && run.Ref.Generation() != issue.Generation {
		ran = false
	}
	worker, err := record.RunWorker(c.Project, c.Issue, step.Role, run, ran)
	return err == nil && worker == c.Token
}

type stoppedStep struct {
	step record.RunningStep
	ok   bool
}

func strandedStep(ctx context.Context, tx pgx.Tx, s record.Store, issue record.Issue, c supervise.Claim,
	runs []record.Run, stopped map[string]stoppedStep) (record.RunningStep, bool, error) {
	for _, step := range issue.Running {
		if WorksItsRolesStep(c, issue, step, runs) {
			return step, true, nil
		}
	}
	read, seen := stopped[issue.Key]
	if !seen {
		step, ok, err := s.StoppedStep(ctx, tx, issue, "")
		if err != nil {
			return record.RunningStep{}, false, err
		}
		read = stoppedStep{step: step, ok: ok}
		stopped[issue.Key] = read
	}
	if !read.ok || !WorksItsRolesStep(c, issue, read.step, runs) {
		return record.RunningStep{}, false, nil
	}
	return read.step, true, nil
}
