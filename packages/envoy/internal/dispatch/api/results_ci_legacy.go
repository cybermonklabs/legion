package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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

type legacyCIHead struct {
	runs    map[string]*legacyCIRun
	err     error
	skipped bool
	unread  map[string]string
}

type legacyCIRun struct {
	ciRun
	startedAt time.Time
}

func (s *server) readLegacyCIHeads(ctx context.Context, heads []delivery.NewestHead, names map[string]struct{}, gate *ciGate, ordinaryHeads map[ciHeadKey]bool) []legacyCIHead {
	reads := make([]legacyCIHead, len(heads))
	if gate != nil {
		snapshot := mergebot.LegacySnapshotChecks(ctx)
		for i, head := range heads {
			if gate.skips(gate.at, head) {
				reads[i].skipped = true
				continue
			}
			reads[i].unread = make(map[string]string, len(names))
			if snapshot.Head != head.HeadSHA || !strings.EqualFold(snapshot.Repo, head.Repo) {
				detail := fmt.Sprintf("Dispatch's merge window judged no view of %s at %s.", head.Repo, head.HeadSHA)
				for name := range names {
					reads[i].unread[name] = detail
				}
				continue
			}
			reads[i].runs = make(map[string]*legacyCIRun)
			view := fmt.Sprintf("The merge window's view of %s at %s", head.Repo, head.HeadSHA)
			for name := range names {
				var status, conclusion string
				switch {
				case slices.Contains(snapshot.Statuses, name):
					status, conclusion = snapshotJobState(snapshot.Runs, name)
					if status == "" {
						reads[i].unread[name] = view + " holds a commit status named " + name + "; a check CI proves reads check runs alone."
						continue
					}
				case slices.Contains(snapshot.Failed, name):
					status, conclusion = ciRunCompleted, "failure"
				case slices.Contains(snapshot.Running, name):
					status = "in_progress"
				case slices.Contains(snapshot.Successful, name):
					status, conclusion = ciRunCompleted, "success"
				default:
					reads[i].unread[name] = view + " holds no check run named " + name + " that passed, failed or is running."
					continue
				}
				reads[i].runs[name] = &legacyCIRun{ciRun: ciRun{name: name, status: status, conclusion: conclusion}}
			}
		}
		return reads
	}
	ctx, cancel := s.ciReadBound(ctx)
	defer cancel()
	group, readCtx := errgroup.WithContext(ctx)
	group.SetLimit(ciHeadReadConcurrency)
	for i, head := range heads {
		if !ordinaryHeads[ciHeadKeyOf(head.Repo, head.HeadSHA)] {
			continue
		}
		group.Go(func() error {
			reads[i].runs, reads[i].err = s.readLegacyCIRuns(readCtx, head, names)
			return nil
		})
	}
	_ = group.Wait()
	return reads
}

func snapshotJobState(runs []mergewindow.CheckRun, name string) (status, conclusion string) {
	var passed, unproved bool
	for _, run := range runs {
		if run.Name != name {
			continue
		}
		switch class := cievidence.Conclusion(run.Conclusion).Class(); {
		case run.Failed || class == cievidence.ClassFail || class == cievidence.ClassCancelled:
			return ciRunCompleted, "failure"
		case class == cievidence.ClassNotCompleted:
			status = "in_progress"
		case class == cievidence.ClassPass:
			passed = true
		default:
			unproved = true
		}
	}
	if status == "" && passed && !unproved {
		return ciRunCompleted, "success"
	}
	return status, ""
}

func (s *server) readLegacyCIRuns(ctx context.Context, head delivery.NewestHead, names map[string]struct{}) (map[string]*legacyCIRun, error) {
	owner, repo, err := refs.SplitGitHubRepo(head.Repo)
	if err != nil {
		return nil, fmt.Errorf("the pull request row's %w", err)
	}
	ctx, cancel := s.ciReadBound(ctx)
	defer cancel()
	call, done := delivery.GitHubCall(ctx)
	runs, err := s.scanLegacyCIRuns(call, owner, repo, head.HeadSHA, names)
	if err = done(err); err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("no answer within %s: %w", ciReadDeadline, err)
	}
	return runs, err
}

func (s *server) scanLegacyCIRuns(ctx context.Context, owner, repo, sha string, names map[string]struct{}) (map[string]*legacyCIRun, error) {
	token, err := s.deps.GitHub.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return nil, fmt.Errorf("mint an installation token: %w", err)
	}
	release, err := s.resultsCalls().take(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	newest := make(map[string]*legacyCIRun)
	err = s.deps.GitHub.ScanCommitCheckRuns(ctx, token, owner, repo, sha, ciCheckRunPages, func(runs []github.CheckRun) {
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
		return nil, fmt.Errorf("the check runs did not end within %d pages", ciCheckRunPages)
	}
	if err != nil {
		return nil, err
	}
	return newest, nil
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
