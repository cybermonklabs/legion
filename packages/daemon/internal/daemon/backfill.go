package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func backfillRepositories(ctx context.Context, b repositoryBackfill) (left bool, err error) {
	left, err = fillRepositories(ctx, b)
	if err != nil {
		return left, err
	}
	unnamed, err := nameRepositories(ctx, b.pool, b.records, b.project, b.named, b.renames, b.reads, b.log)
	return left || unnamed, err
}

type repositoryBackfill struct {
	pool     *store.Pool
	records  record.Store
	client   dispatch.Client
	project  string
	stateDir string
	acts     paneActs
	named    *defaultBranches
	renames  ghrepo.Renames
	reads    repositoryReadBounds
	log      *slog.Logger
}

func leaveUnfilled(log *slog.Logger, retryIn time.Duration, key, repo, why string) {
	log.Warn("workflow backfill: a record is left as it is, without its repository columns, and the backfill tries it again",
		"issue", key, "repo", repo, "cause", why, "retryIn", retryIn.String())
}

func leaveUnnamed(log *slog.Logger, retryIn time.Duration, key, repo, why string) {
	log.Warn("workflow backfill: a record is left as it is, without GitHub's spelling of its repository, and the backfill tries it again",
		"issue", key, "repo", repo, "cause", why, "retryIn", retryIn.String())
}

func fillRepositories(ctx context.Context, b repositoryBackfill) (left bool, err error) {
	var unfilled []record.Issue
	var pulls map[string]record.PullRequest
	if err := store.TransactWith(ctx, b.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if unfilled, err = b.records.UnfilledIssues(ctx, tx, b.project); err != nil {
			return err
		}
		keys := make([]string, len(unfilled))
		for i, issue := range unfilled {
			keys[i] = issue.Key
		}
		pulls, err = b.records.PullRequestsOf(ctx, tx, keys)
		return err
	}); err != nil {
		return false, fmt.Errorf("read the records with no repository: %w", err)
	}
	if len(unfilled) == 0 {
		return false, nil
	}
	listed, err := b.client.ListIssues(ctx, b.project, nil)
	if err != nil {
		return true, fmt.Errorf("list Dispatch issues to fill the records with no repository: %w", err)
	}
	resolved := make(map[string]string, len(listed))
	for _, summary := range listed {
		resolved[summary.Key] = summary.ResolvedRepo
	}
	clones, err := b.acts.SharedClones(b.stateDir, paneuser.Entries{
		Log: b.log, Level: slog.LevelWarn,
		Message: "workflow backfill: an entry below the shared clones is no clone the backfill reads a repository's spelling from, so it passes over it and fills each record from the clones beside it. Look at it, and remove it if a pane left it (docs/deployment.md, \"Running panes as their own user\")",
		Summary: "workflow backfill: more entries below the shared clones are no clone than the backfill names with a line each, and it counts the rest here; it passes over every one of them and fills each record from the clones beside them. Look below the shared clones, and remove what a pane left there (docs/deployment.md, \"Running panes as their own user\")",
	})
	if err != nil {
		return true, err
	}
	type fill struct {
		key string
		filling
	}
	fills := make([]fill, 0, len(unfilled))
	for _, issue := range unfilled {
		if resolved[issue.Key] == "" {
			leaveUnfilled(b.log, b.reads.retry.Initial, issue.Key, "", "Dispatch resolves no repository for it: set its repository in Dispatch")
			left = true
			continue
		}
		repo, err := ghrepo.Parse("the repository Dispatch resolves "+issue.Key+" to", resolved[issue.Key])
		if err != nil {
			leaveUnfilled(b.log, b.reads.retry.Initial, issue.Key, resolved[issue.Key], err.Error())
			left = true
			continue
		}
		values, err := fillOf(ctx, issue, repo, pulls, clones, b.stateDir, b.named, b.renames, b.reads.attempt)
		if err != nil {
			leaveUnfilled(b.log, b.reads.retry.Initial, issue.Key, repo.String(), err.Error())
			left = true
			continue
		}
		fills = append(fills, fill{issue.Key, values})
	}
	if len(fills) == 0 {
		return left, nil
	}
	if err := store.TransactScoped(ctx, b.pool, "fill the records' repositories", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		for _, fill := range fills {
			if err := b.records.FillIssueRepository(ctx, tx, fill.key, fill.repo, fill.branch, fill.github.String()); err != nil {
				return err
			}
			pg.OnCommit(ctx, func() {
				b.log.Info("legion workflow backfill filled "+fill.key+" with "+fill.repo+"@"+fill.branch, "issue", fill.key, "repo", fill.repo,
					"defaultBranch", fill.branch, "githubRepo", fill.github.String())
			})
		}
		return nil
	}); err != nil {
		return true, err
	}
	return left, nil
}

type filling struct {
	repo, branch string
	github       ghrepo.Repository
}

func fillOf(ctx context.Context, issue record.Issue, repo ghrepo.Repository, pulls map[string]record.PullRequest, clones []workspace.Workspace,
	stateDir string, named *defaultBranches, renames ghrepo.Renames, attempt time.Duration) (filling, error) {
	read, err := backfillRead(ctx, named, repo, attempt)
	if err != nil {
		return filling{}, err
	}
	spelling := read.Name.String()
	var spelled []string
	for _, clone := range clones {
		if strings.EqualFold(clone.Repo.String(), repo.String()) {
			spelling = clone.Repo.String()
			spelled = append(spelled, clone.Clone)
		}
	}
	if len(spelled) > 1 {
		return filling{}, fmt.Errorf("two shared clones spell %s (%s): remove the one no issue works in", repo, strings.Join(spelled, ", "))
	}
	if !renames.Same(spelling, read.Name.String()) {
		return filling{}, fmt.Errorf("GitHub renamed %s to %s, and the shared clone %s still has the old name: set the repository of %s in Dispatch to %s, or remove that clone if no issue works in it",
			repo, read.Name, spelled[0], issue.Key, read.Name)
	}
	if pull, ok := pulls[issue.Key]; ok && !renames.Same(pull.Repo, repo.String()) && !renames.Same(pull.Repo, read.Name.String()) {
		return filling{}, fmt.Errorf("Dispatch resolves it to %s, but its pull request #%d is on %s: set the issue's repository in Dispatch to %s (dispatch issue-update --issue %s --repo %s)",
			repo, pull.Number, pull.Repo, pull.Repo, issue.Key, pull.Repo)
	}
	workspaces := issueWorkspaces(stateDir, issue.Key)
	if dir, in, ok := workspaceElsewhere(workspaces, repo, read.Name, renames); ok {
		return filling{}, fmt.Errorf("Dispatch resolves it to %s, but its workspace %s is in %s: set the issue's repository in Dispatch to %s (dispatch issue-update --issue %s --repo %s)",
			repo, dir, in, in, issue.Key, in)
	}
	return filling{repo: spelling, branch: read.DefaultBranch, github: recordedSpelling(renames, spelling, read.Name)}, nil
}

func (w *workflowRuntime) backfillLater(ctx context.Context) {
	left, err := backfillRepositories(ctx, repositoryBackfill{
		pool: w.pool, records: backfillRecords{Store: w.records, w: w}, client: w.dispatch, project: w.dispatchProject, stateDir: w.stateDir,
		acts: w.acts, named: w.defaultBranches, renames: w.repositories.renames, reads: w.reads(), log: w.log,
	})
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("workflow backfill: the records without their repository columns were not read, listed or written, so the backfill tries them again",
				"retryIn", w.reads().retry.Initial.String(), "error", err)
		}
		return
	}
	w.backfillPending.Store(left)
}

type backfillRecords struct {
	record.Store
	w *workflowRuntime
}

func (r backfillRecords) FillIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, defaultBranch, githubRepo string) error {
	if err := r.Store.FillIssueRepository(ctx, tx, key, repo, defaultBranch, githubRepo); err != nil {
		return err
	}
	return r.w.hearBackfilled(ctx, githubRepo)
}

func (r backfillRecords) NameIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, githubRepo string) error {
	if err := r.Store.NameIssueRepository(ctx, tx, key, repo, githubRepo); err != nil {
		return err
	}
	return r.w.hearBackfilled(ctx, githubRepo)
}

func (w *workflowRuntime) hearBackfilled(ctx context.Context, spelled string) error {
	repo, err := ghrepo.Parse("GitHub's spelling of the repository the backfill wrote on a record", spelled)
	if err != nil {
		return err
	}
	pg.OnCommit(ctx, func() {
		w.hearOrPend(ctx, repo)
		if partner, paired := w.repositories.renames.Partner(repo.String()); paired {
			w.hearOrPend(ctx, partner)
		}
		w.wakeLive()
	})
	return nil
}

func issueWorkspaces(stateDir, issue string) map[string]string {
	root := workspace.WorkspaceRoot(stateDir)
	issue = strings.ToLower(issue)
	workspaces := map[string]string{}
	owners, _ := os.ReadDir(root)
	for _, owner := range owners {
		ownerDir := filepath.Join(root, owner.Name())
		repos, _ := os.ReadDir(ownerDir)
		for _, repo := range repos {
			repoDir := filepath.Join(ownerDir, repo.Name())
			entries, _ := os.ReadDir(repoDir)
			for _, entry := range entries {
				if name := entry.Name(); name == issue {
					workspaces[owner.Name()+"/"+repo.Name()] = filepath.Join(repoDir, name)
				}
			}
		}
	}
	return workspaces
}

func workspaceElsewhere(workspaces map[string]string, resolved, named ghrepo.Repository, renames ghrepo.Renames) (dir, in string, ok bool) {
	for repo, dir := range workspaces {
		if !renames.Same(repo, resolved.String()) && !renames.Same(repo, named.String()) {
			return dir, repo, true
		}
	}
	return "", "", false
}

func recordedSpelling(renames ghrepo.Renames, recorded string, github ghrepo.Repository) ghrepo.Repository {
	if partner, paired := renames.Partner(github.String()); paired && strings.EqualFold(partner.String(), recorded) {
		return partner
	}
	return github
}

func nameRepositories(ctx context.Context, pool *store.Pool, records record.Store, project string, named *defaultBranches, renames ghrepo.Renames, reads repositoryReadBounds, log *slog.Logger) (left bool, err error) {
	var unnamed []record.Issue
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		unnamed, err = records.UnnamedIssues(ctx, tx, project)
		return err
	}); err != nil {
		return false, fmt.Errorf("read the records with no GitHub spelling of their repository: %w", err)
	}
	names := make(map[string]ghrepo.Repository, len(unnamed))
	for _, issue := range unnamed {
		repo, err := issue.Repository()
		if err != nil {
			leaveUnnamed(log, reads.retry.Initial, issue.Key, issue.Repo, err.Error())
			left = true
			continue
		}
		read, err := backfillRead(ctx, named, repo, reads.attempt)
		if err != nil {
			leaveUnnamed(log, reads.retry.Initial, issue.Key, issue.Repo, err.Error())
			left = true
			continue
		}
		if !renames.Same(read.Name.String(), issue.Repo) {
			leaveUnnamed(log, reads.retry.Initial, issue.Key, issue.Repo, fmt.Sprintf("GitHub renamed %s to %s, and a record keeps its repository name unless a pair of repository_renames names both; only a pre-release build of this daemon leaves a record with no GitHub spelling, so recreate that build's database",
				issue.Repo, read.Name))
			left = true
			continue
		}
		names[issue.Key] = recordedSpelling(renames, issue.Repo, read.Name)
	}
	if len(names) == 0 {
		return left, nil
	}
	if err := store.TransactScoped(ctx, pool, "name the records' repositories", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range unnamed {
			name, ok := names[issue.Key]
			if !ok {
				continue
			}
			if err := records.NameIssueRepository(ctx, tx, issue.Key, issue.Repo, name.String()); err != nil {
				return err
			}
			pg.OnCommit(ctx, func() {
				log.Info("legion workflow backfill named "+issue.Key+"'s repository "+issue.Repo+" as GitHub spells it, "+name.String(),
					"issue", issue.Key, "repo", issue.Repo, "githubRepo", name.String())
			})
		}
		return nil
	}); err != nil {
		return true, err
	}
	return left, nil
}
