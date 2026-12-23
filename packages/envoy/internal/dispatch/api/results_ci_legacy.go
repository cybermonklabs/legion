package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (d Deps) eventCIServing(ctx context.Context) (bool, error) {
	if !d.StagedCI {
		return true, nil
	}
	return cievents.Serving(ctx, d.Store.Pool)
}

type legacyCIHead struct {
	runs map[string]*ciRun
	err error
	skipped bool
	unread map[string]bool
}

// readLegacyCIHeads keeps the previous release's GitHub result read and the merge gate's
// snapshot-only result read. A missing snapshot never triggers a GitHub listing.
func (s *server) readLegacyCIHeads(ctx context.Context, heads []delivery.NewestHead, names map[string]struct{}, gate *ciGate) []legacyCIHead {
	reads := make([]legacyCIHead, len(heads))
	if gate != nil {
		snapshot := mergebot.LegacySnapshotChecks(ctx)
		for i, head := range heads {
			if gate.skips(gate.at, head) {
				reads[i].skipped = true
				continue
			}
			reads[i].runs = make(map[string]*ciRun)
			reads[i].unread = make(map[string]bool)
			for name := range names {
				if snapshot.Head != head.HeadSHA || !strings.EqualFold(snapshot.Repo, head.Repo) || slices.Contains(snapshot.Statuses, name) {
					reads[i].unread[name] = true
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
					reads[i].unread[name] = true
					continue
				}
				reads[i].runs[name] = &ciRun{name: name, status: status, conclusion: conclusion}
			}
		}
		return reads
	}
	ctx, cancel := s.clock().WithTimeout(ctx, 10*time.Second)
	defer cancel()
	group, readCtx := errgroup.WithContext(ctx)
	group.SetLimit(8)
	for i, head := range heads {
		group.Go(func() error {
			reads[i].runs, reads[i].err = s.readLegacyCIRuns(readCtx, head, names)
			return nil
		})
	}
	_ = group.Wait()
	return reads
}

func (s *server) readLegacyCIRuns(ctx context.Context, head delivery.NewestHead, names map[string]struct{}) (map[string]*ciRun, error) {
	owner, repo, err := refs.SplitGitHubRepo(head.Repo)
	if err != nil {
		return nil, err
	}
	token, err := s.deps.GitHub.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return nil, fmt.Errorf("mint an installation token: %w", err)
	}
	newest := make(map[string]*ciRun)
	err = s.deps.GitHub.ScanCommitCheckRuns(ctx, token, owner, repo, head.HeadSHA, 100, func(runs []github.CheckRun) {
		for i := range runs {
			r := &runs[i]
			name := r.GetName()
			if _, asked := names[name]; !asked || (contracts.NamesCIOK(name) && !contracts.CIOKRunProves(r.GetStartedAt().Time)) {
				continue
			}
			if held := newest[name]; held != nil && held.id >= r.GetID() {
				continue
			}
			newest[name] = &ciRun{id: r.GetID(), name: name, status: r.GetStatus(), conclusion: r.GetConclusion(),
				completedAt: r.GetCompletedAt().Time, htmlURL: r.GetHTMLURL(), title: r.Output.GetTitle(), summary: r.Output.GetSummary(),
				app: ciApp{id: r.App.GetID(), slug: r.App.GetSlug()}}
		}
	})
	return newest, err
}
