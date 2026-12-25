package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const blockerMergeReadBudget = 2 * issueRead

var errBlockerMergeReadLimit = errors.New("blocker merge read reached its own deadline")

func (w *workflowRuntime) readBlockerMerges(ctx context.Context, keys []string, blockers map[string][]string, observe func(dispatch.Issue)) []record.BlockerMerge {
	if len(keys) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(githubrate.WithCaller(ctx, callerPullRequestReads), blockerMergeReadBudget)
	defer cancel()
	deadline, _ := ctx.Deadline()
	reads := make([]record.BlockerMerge, 0, len(keys))
	for i, key := range keys {
		now := time.Now()
		err := ctx.Err()
		if err == nil && !now.Before(deadline) {
			err = context.DeadlineExceeded
		}
		if err != nil {
			w.log.Warn("stopped reading blocker merges", "unread_blockers", len(keys)-i, "error", err)
			break
		}
		bounded := ctx
		var cancelRead context.CancelFunc
		if readDeadline := now.Add(issueRead); readDeadline.Before(deadline) {
			bounded, cancelRead = context.WithDeadlineCause(ctx, readDeadline, errBlockerMergeReadLimit)
		}
		read, err := w.readBlockerMerge(bounded, key, blockers[key], observe)
		if cancelRead != nil {
			cancelRead()
		}
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && bounded.Err() == context.DeadlineExceeded &&
				context.Cause(bounded) != errBlockerMergeReadLimit {
				w.log.Warn("stopped reading blocker merges", "unread_blockers", len(keys)-i, "error", err)
				break
			}
			w.log.Warn("cannot confirm a blocker's merge", "blocker", key, "error", err)
		}
		reads = append(reads, read)
	}
	return reads
}

func (w *workflowRuntime) readBlockerMerge(ctx context.Context, key string, dependents []string, observe func(dispatch.Issue)) (record.BlockerMerge, error) {
	read := record.BlockerMerge{Issue: key, ReadAt: w.clockNow()}
	evidence, err := w.blockerEvidence(ctx, key)
	if err != nil {
		return read, err
	}
	if evidence.Issue.Project == "" {
		return read, fmt.Errorf("blocker evidence for %s names no project", key)
	}
	issue := evidence.Issue
	observe(issue)
	read.Seq, read.Repo = issue.LastSeq, issue.ResolvedRepo
	read.CreatedAt, read.Reopened, read.LegionRun = evidence.CreatedAt, evidence.ReopenedAt, issue.HandedOver
	read.GenerationObserved = evidence.GenerationObserved
	read.GenerationClearedAt = evidence.GenerationClearedAt
	read.Generations = make([]record.BlockerGeneration, len(evidence.Generations))
	for i, generation := range evidence.Generations {
		read.Generations[i] = record.BlockerGeneration(generation)
	}
	if issue.Project == w.dispatchProject || !read.LegionRun {
		if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			local, err := w.recordStore.Issue(ctx, tx, key)
			if err != nil || local == nil {
				return err
			}
			read.LegionRun = true
			read.LocalGeneration = local.Generation
			read.ReadAt = w.clockNow()
			return readLocalBlockerGeneration(&read, local)
		}); err != nil {
			return read, err
		}
	}
	if partner, ok := w.renames().Partner(read.Repo); ok {
		read.Partner = partner.String()
	}
	for _, dependent := range evidence.Dependents {
		if _, asked := slices.BinarySearch(dependents, dependent.Key); asked {
			read.Dependents = append(read.Dependents, record.BlockerDependent(dependent))
		}
	}
	read.Plans = make([]record.BlockerPlan, len(evidence.Plans))
	for i, version := range evidence.Plans {
		tasks := make([]stepplan.Task, len(version.Tasks))
		needsKnown := true
		for j, task := range version.Tasks {
			tasks[j] = stepplan.Task{ID: task.ID, Needs: task.Needs}
			needsKnown = needsKnown && task.Needs != nil
		}
		read.Plans[i] = record.BlockerPlan{
			Generation: version.Generation, MadeAt: version.MadeAt, Merging: stepplan.Merging(tasks), NeedsKnown: needsKnown,
		}
	}
	read.Merges = make([]record.BlockerTaskMerge, len(evidence.Merges))
	for i, merge := range evidence.Merges {
		read.Merges[i] = record.BlockerTaskMerge(merge)
	}
	if err := w.readBlockerPulls(ctx, &read, evidence.PullRequests); err != nil {
		return read, err
	}
	read.Known = true
	return read, nil
}

func readLocalBlockerGeneration(read *record.BlockerMerge, local *record.Issue) error {
	if !record.OnNextChange(*local) || len(local.CloseWait) == 0 {
		return nil
	}
	change, err := record.DecodeWaitChange(local.CloseWait, local.Generation)
	if err != nil {
		return fmt.Errorf("read start of %s generation %d: %w", local.Key, local.Generation, err)
	}
	if change == nil || change.Since.IsZero() {
		return nil
	}
	for i := range read.Generations {
		generation := &read.Generations[i]
		if generation.Generation == change.Generation {
			if change.Since.Before(generation.StartedAt) {
				generation.StartedAt = change.Since
			}
			return nil
		}
	}
	read.Generations = append(read.Generations, record.BlockerGeneration{Generation: change.Generation, StartedAt: change.Since})
	return nil
}

func (w *workflowRuntime) readBlockerPulls(ctx context.Context, read *record.BlockerMerge, attributedOrLinked []dispatch.BlockerPull) error {
	if len(read.Merges) == 0 && len(attributedOrLinked) == 0 {
		return nil
	}
	read.Pulls = make([]record.BlockerPull, 0, len(read.Merges)+len(attributedOrLinked))
	seen := make(map[pullRead]int, cap(read.Pulls))
	clients := make(map[string]githubrest.Client)
	type branchRef struct{ repo, head string }
	branches := make(map[branchRef]ghrepo.Repository)
	add := func(name string, number int, fromMerge bool) error {
		repo, err := ghrepo.Parse("blocker's pull request repository", name)
		if err != nil {
			return err
		}
		served := w.repositories.serving(repo)
		id := pullReadOf(served.String(), number)
		if index, ok := seen[id]; ok {
			read.Pulls[index].Attributed = read.Pulls[index].Attributed || !fromMerge
			return nil
		}
		github, ok := clients[id.repo]
		if !ok {
			github, err = implementClient(ctx, w.tokens, w.githubAPI, served)
			if err != nil {
				return fmt.Errorf("mint the implement App token for %s: %w", served.Owner(), err)
			}
			github = github.WithETags(w.etags)
			clients[id.repo] = github
		}
		pull, err := w.readBlockerPull(ctx, github, served, number)
		if err != nil {
			return fmt.Errorf("read pull request %s#%d: %w", name, number, err)
		}
		pull.Attributed = !fromMerge
		seen[id] = len(read.Pulls)
		read.Pulls = append(read.Pulls, pull)
		if fromMerge && pull.Branch != "" && read.RequiresPlan() {
			branches[branchRef{id.repo, pull.Branch}] = served
		}
		return nil
	}
	for _, merge := range read.Merges {
		if err := add(merge.Repo, merge.Number, true); err != nil {
			return err
		}
	}
	for _, pull := range attributedOrLinked {
		if err := add(pull.Repo, pull.Number, false); err != nil {
			return err
		}
	}
	for ref, repo := range branches {
		listed, err := clients[ref.repo].PullRequestCandidatesOn(ctx, repo.Owner(), ref.head, "all")
		if err != nil {
			return fmt.Errorf("list pull requests on %s:%s: %w", repo, ref.head, err)
		}
		for i := range listed {
			pull := blockerPullOf(&listed[i])
			if pull.Repo == "" {
				pull.Repo = repo.String()
			}
			read.Pulls = append(read.Pulls, pull)
		}
	}
	return nil
}

func (w *workflowRuntime) readBlockerPull(ctx context.Context, github githubrest.Client, served ghrepo.Repository, number int) (record.BlockerPull, error) {
	var pull githubrest.PullRequest
	if err := github.Get(ctx, fmt.Sprintf("/pulls/%d", number), &pull); err != nil {
		return record.BlockerPull{}, err
	}
	read := blockerPullOf(&pull)
	if read.Number != number || !strings.EqualFold(read.Repo, served.String()) || read.Base == "" || read.CreatedAt.IsZero() {
		return record.BlockerPull{}, fmt.Errorf("incomplete or mismatched GitHub answer")
	}
	if read.State == "" || read.State != record.PullRequestOpen && read.ClosedAt.IsZero() {
		return record.BlockerPull{}, fmt.Errorf("GitHub did not give an open or closed pull request with complete times")
	}
	if read.State == record.PullRequestMerged && read.MergedAt.IsZero() {
		return record.BlockerPull{}, fmt.Errorf("GitHub did not say when it merged")
	}
	branch, err := w.defaultBranches.Named(ctx, served)
	if err != nil {
		return record.BlockerPull{}, err
	}
	read.DefaultBranch = branch.DefaultBranch
	return read, nil
}

func blockerPullOf(pull *githubrest.PullRequest) record.BlockerPull {
	read := record.BlockerPull{
		Repo: pull.BaseRepository(), Number: pull.Number, HeadRepo: pull.HeadRepository(), Branch: pull.Head.Ref,
		Base: pull.Base.Ref, CreatedAt: pull.CreatedAt,
	}
	switch {
	case pull.State == "open":
		read.State = record.PullRequestOpen
	case pull.State == "closed" && pull.IsMerged():
		read.State = record.PullRequestMerged
	case pull.State == "closed":
		read.State = record.PullRequestClosed
	}
	if pull.ClosedAt != nil {
		read.ClosedAt = pull.ClosedAt.UTC()
	}
	if pull.MergedAt != nil {
		read.MergedAt = pull.MergedAt.UTC()
	}
	return read
}

const issueRead = 30 * time.Second

type pullRead struct {
	repo   string
	number int
}

func pullReadOf(repo string, number int) pullRead {
	return pullRead{repo: strings.ToLower(repo), number: number}
}

func implementClient(ctx context.Context, tokens appauth.Tokens, githubAPI string, repository ghrepo.Repository) (githubrest.Client, error) {
	lease, err := tokens.Token(ctx, appauth.Implement, repository.Owner())
	if err != nil {
		return githubrest.Client{}, err
	}
	return githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(githubAPI, repository), Scope: implementScope(repository)}, nil
}

func implementScope(repository ghrepo.Repository) string {
	return "implement write " + strings.ToLower(repository.Owner())
}
