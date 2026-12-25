package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	ciReadDeadline        = 10 * time.Second
	ciHeadReadConcurrency = 8
	ciCheckRunPages       = 100
)

func (s *server) ciReadBound(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.ciReadHold != nil {
		return s.ciReadHold(ctx)
	}
	return s.clock().WithTimeout(ctx, ciReadDeadline)
}

func (d Deps) eventCIServing(ctx context.Context) (bool, error) {
	if !d.StagedCI {
		return true, nil
	}
	return cievents.Serving(ctx, d.Store.Pool)
}

type legacyCIRun struct {
	ciRun
	startedAt time.Time
}

// readLegacyCIRecord is the older CI mode's record of repo at head's commit: in the gate, the merge
// window's view where it is of head (either of its repositories, delivery.NewestHead.Names) at its
// commit; elsewhere repo's listing of check runs at the commit, which holds a fact where it holds a
// run of any asked check.
func (s *server) readLegacyCIRecord(ctx context.Context, head delivery.NewestHead, repo string, names map[string]struct{}, gate *ciGate) *ciRecord {
	record := &ciRecord{head: head}
	if gate != nil {
		snapshot := mergebot.LegacySnapshotChecks(ctx)
		record.unread = make(map[string]string, len(names))
		if snapshot.Head != head.HeadSHA || !head.Names(snapshot.Repo) {
			detail := fmt.Sprintf("Dispatch's merge window judged no view of %s at %s.", head.Repo, head.HeadSHA)
			for name := range names {
				record.unread[name] = detail
			}
			return record
		}
		record.legacyRuns = make(map[string]*legacyCIRun)
		view := fmt.Sprintf("The merge window's view of %s at %s", head.Repo, head.HeadSHA)
		for name := range names {
			if slices.Contains(snapshot.Statuses, name) {
				record.unread[name] = view + " holds a commit status named " + name + "; a check CI proves reads check runs alone."
				continue
			}
			var status, conclusion string
			switch {
			case slices.Contains(snapshot.Failed, name):
				status, conclusion = ciRunCompleted, "failure"
			case slices.Contains(snapshot.Running, name):
				status = "in_progress"
			case slices.Contains(snapshot.Successful, name):
				status, conclusion = ciRunCompleted, "success"
			default:
				record.unread[name] = view + " holds no check run named " + name + " that passed, failed or is running."
				continue
			}
			record.legacyRuns[name] = &legacyCIRun{ciRun: ciRun{name: name, status: status, conclusion: conclusion}}
		}
		record.legacyListingsRuns = true
		return record
	}
	listed := head
	listed.Repo = repo
	record.legacyRuns, record.legacyListingsRuns, record.legacyErr = s.readLegacyCIRuns(ctx, listed, names)
	return record
}

// legacyHoldsFact answers CIRecordRepo's question of a listing record: whether the repository's
// listing held any check run at the head, of any name (legacyListingsRuns), with a repository the
// App is not installed on, or whose installation is suspended, holding none; any other failed
// read answers its error, so the check reads unread.
func legacyHoldsFact(record *ciRecord) (bool, error) {
	if errors.Is(record.legacyErr, githubapp.ErrNoInstallation) || errors.Is(record.legacyErr, githubapp.ErrInstallationSuspended) {
		return false, nil
	}
	return record.legacyListingsRuns, record.legacyErr
}

// readLegacyCIRuns lists head's check runs at its commit in head.Repo: the newest run of each name
// in names, and whether the listing held any run at all, of any name.
func (s *server) readLegacyCIRuns(ctx context.Context, head delivery.NewestHead, names map[string]struct{}) (map[string]*legacyCIRun, bool, error) {
	owner, repo, err := refs.SplitGitHubRepo(head.Repo)
	if err != nil {
		return nil, false, fmt.Errorf("the pull request row's %w", err)
	}
	ctx, cancel := s.ciReadBound(ctx)
	defer cancel()
	call, done := delivery.GitHubCall(ctx)
	runs, held, err := s.scanLegacyCIRuns(call, owner, repo, head.HeadSHA, names)
	if err = done(err); err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, false, fmt.Errorf("no answer within %s: %w", ciReadDeadline, err)
	}
	return runs, held, err
}

func (s *server) scanLegacyCIRuns(ctx context.Context, owner, repo, sha string, names map[string]struct{}) (map[string]*legacyCIRun, bool, error) {
	token, err := s.deps.GitHub.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return nil, false, fmt.Errorf("mint an installation token: %w", err)
	}
	release, err := s.resultsCalls().take(ctx)
	if err != nil {
		return nil, false, err
	}
	defer release()
	newest := make(map[string]*legacyCIRun)
	held := false
	err = s.deps.GitHub.ScanCommitCheckRuns(ctx, token, owner, repo, sha, ciCheckRunPages, func(runs []github.CheckRun) {
		held = held || len(runs) > 0
		for i := range runs {
			r := &runs[i]
			name := r.GetName()
			if _, asked := names[name]; !asked {
				continue
			}
			started := r.GetStartedAt().Time
			if held := newest[name]; held != nil && !legacyCIRunReplaces(held, r.GetID(), started) {
				continue
			}
			newest[name] = &legacyCIRun{
				ciRun: ciRun{id: r.GetID(), name: name, status: r.GetStatus(), conclusion: r.GetConclusion(),
					completedAt: r.GetCompletedAt().Time, htmlURL: r.GetHTMLURL(), title: r.Output.GetTitle(), summary: r.Output.GetSummary(),
					app: ciApp{id: r.App.GetID(), slug: r.App.GetSlug()}},
				startedAt: started,
			}
		}
	})
	if errors.Is(err, githubapp.PageLimitError(ciCheckRunPages)) {
		return nil, false, fmt.Errorf("the check runs did not end within %d pages", ciCheckRunPages)
	}
	if err != nil {
		return nil, false, err
	}
	return newest, held, nil
}

func legacyCIRunReplaces(held *legacyCIRun, id int64, started time.Time) bool {
	if provesNothing, heldProvesNothing := legacyCIOKProvesNothing(held.name, started), legacyCIOKProvesNothing(held.name, held.startedAt); provesNothing != heldProvesNothing {
		return !provesNothing
	}
	return id > held.id
}

func legacyCIOKProvesNothing(name string, started time.Time) bool {
	return contracts.NamesCIOK(name) && !contracts.CIOKRunProves(started)
}

func legacyCIOKDetail(run *legacyCIRun, at string) string {
	if run.startedAt.IsZero() {
		return fmt.Sprintf("CI run %s at %s holds no start, so nothing shows it started before %s, from when ci-ok proves no check: a check names the job or the test target that proves it, and ci-ok, which judges every job of its run, names neither.",
			run.name, at, ciOKEvidenceEndText)
	}
	return fmt.Sprintf("CI run %s at %s started at %s, at or after %s, from when ci-ok proves no check: a check names the job or the test target that proves it, and ci-ok, which judges every job of its run, names neither.",
		run.name, at, run.startedAt.UTC().Format(time.RFC3339), ciOKEvidenceEndText)
}

func ciUnreadDetail(head delivery.NewestHead, err error) string {
	return fmt.Sprintf("GitHub could not be read for the check runs of %s at %s: %s.",
		head.Repo, head.HeadSHA, gitHubErrorText(err, false))
}
