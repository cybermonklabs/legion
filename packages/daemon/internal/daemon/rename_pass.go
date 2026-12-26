package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const (
	renameTableLine   = "rename pass: wrote each configured rename's new name over its old one on the stored rows of a table"
	renameLeftLine    = "rename pass: left a configured rename's stored names as they are, since GitHub does not show its transfer yet; a later boot or pod end writes them once it does"
	renameKeptLine    = "rename pass: kept an issue's stored repository names as they are, since its workspace may still be under the old name"
	renameDeletedLine = "rename pass: deleted an issue's pull request row, since another issue's row holds the same pull request, its repository and number, under the new name"
	renameFailedLine  = "rename pass: the write of an issue's stored repository names failed; the next boot or pod end writes them again"
	renameUnreadLine  = "rename pass: the stored rows that name a rename's old name could not be read; the next boot or pod end reads them again"
)

type renamePass struct {
	pool        *store.Pool
	project     string
	renames     ghrepo.Renames
	transferred func(ctx context.Context, pair ghrepo.Rename) (to ghrepo.Repository, repositoryID int64, left string)
	keep        renameKeep
	written     func()
	log         *slog.Logger
}

type renameKeep func(issue string, names []string) string

const renameKeptVolume = "the runtime keeps its volume for the issue's next pod"

func bootKeep(rt runtime.Runtime, stateDir string) renameKeep {
	pods, ok := rt.(issuePods)
	if !ok {
		return workspaceKeep(stateDir)
	}
	return func(issue string, _ []string) string {
		if name, present := pods.IssueSandbox(issue); present {
			return "the runtime holds its Sandbox " + name
		}
		if pods.IssueKeepsVolume(issue, time.Now()) {
			return renameKeptVolume
		}
		pod, read := pods.IssuePod(issue)
		switch {
		case !read:
			return "the runtime cannot say whether it holds a pod of the issue"
		case pod != "":
			return "the runtime holds its pod " + pod
		}
		return ""
	}
}

func podEndKeep(rt runtime.Runtime, stateDir string) renameKeep {
	pods, ok := rt.(issuePods)
	if !ok {
		return workspaceKeep(stateDir)
	}
	return func(issue string, _ []string) string {
		if pods.IssueKeepsVolume(issue, time.Now()) {
			return renameKeptVolume
		}
		return ""
	}
}

func workspaceKeep(stateDir string) renameKeep {
	return func(issue string, names []string) string {
		for _, name := range names {
			repo, err := ghrepo.Parse("a name the rename pass reads", name)
			if err != nil {
				continue
			}
			dir, err := workspaceDir(stateDir, repo, issue)
			switch {
			case dir == "":
			case err == nil:
				return "its workspace directory " + dir + " is under the old name"
			case !errors.Is(err, fs.ErrNotExist):
				return fmt.Sprintf("its workspace directory %s under the old name cannot be read: %v", dir, err)
			}
		}
		return ""
	}
}

type renameTally struct {
	written, failed int
	left            map[string]int
}

func (p renamePass) run(ctx context.Context, keys []string) {
	pairs := p.renames.Pairs()
	if len(pairs) == 0 {
		return
	}
	tallies := make(map[record.RenameTable]*renameTally, len(record.RenameTables))
	for _, table := range record.RenameTables {
		tallies[table] = &renameTally{left: map[string]int{}}
	}
	named := false
	for _, pair := range pairs {
		from := pair.From.String()
		candidates, err := p.candidates(ctx, from, keys)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			p.log.Warn(renameUnreadLine, "from", from, "to", pair.To.String(), "error", err)
			continue
		}
		if len(candidates) == 0 {
			continue
		}
		named = true
		to, repositoryID, left := p.transferred(ctx, pair)
		if ctx.Err() != nil {
			return
		}
		if left != "" {
			p.log.Warn(renameLeftLine, "from", from, "to", pair.To.String(), "reason", left)
			continue
		}
		if candidates[0].Issue != "" {
			p.rename(ctx, record.RenameCandidate{}, from, to.String(), repositoryID, tallies)
		}
		for _, candidate := range candidates {
			if ctx.Err() != nil {
				return
			}
			p.rename(ctx, candidate, from, to.String(), repositoryID, tallies)
		}
	}
	if keys != nil && !named {
		return
	}
	for _, pair := range pairs {
		from := pair.From.String()
		left, err := p.candidates(ctx, from, nil)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			p.log.Warn(renameUnreadLine, "from", from, "to", pair.To.String(), "error", err)
			continue
		}
		for _, table := range record.RenameTables {
			tallies[table].left[from] = 0
		}
		for _, candidate := range left {
			for table, rows := range candidate.Rows {
				tallies[table].left[from] += rows
			}
		}
	}
	for _, table := range record.RenameTables {
		tally := tallies[table]
		p.log.Info(renameTableLine, "table", string(table), "written", tally.written, "failed", tally.failed, "left", tally.left)
	}
}

func (p renamePass) rename(ctx context.Context, candidate record.RenameCandidate, from, to string, repositoryID int64, tallies map[record.RenameTable]*renameTally) {
	names := candidate.Spellings
	if !slices.Contains(names, from) {
		names = append(slices.Clone(names), from)
	}
	var keep string
	if candidate.Issue != "" {
		keep = p.keep(candidate.Issue, names)
	}
	written, err := p.write(ctx, candidate, from, to, repositoryID, keep != "")
	if err != nil {
		p.log.Warn(renameFailedLine, "issue", candidate.Issue, "from", from, "to", to, "error", err)
		for table, rows := range candidate.Rows {
			tallies[table].failed += rows
		}
		return
	}
	if keep != "" {
		p.log.Info(renameKeptLine, "issue", candidate.Issue, "from", from, "to", to, "reason", keep)
	}
	for table, rows := range written.Rows {
		tallies[table].written += rows
	}
}

func (p renamePass) candidates(ctx context.Context, from string, keys []string) ([]record.RenameCandidate, error) {
	read, cancel := context.WithTimeout(ctx, bootTimeoutOf(ctx))
	defer cancel()
	var candidates []record.RenameCandidate
	err := store.TransactWith(read, p.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		candidates, err = record.RenameCandidates(ctx, tx, p.project, from, keys)
		return err
	})
	return candidates, err
}

func (p renamePass) write(ctx context.Context, candidate record.RenameCandidate, from, to string, repositoryID int64, keep bool) (record.RenameWrite, error) {
	issue := candidate.Issue
	attempt, cancel := context.WithTimeout(ctx, bootTimeoutOf(ctx))
	defer cancel()
	var written record.RenameWrite
	err := store.TransactScoped(attempt, p.pool, "rename "+issue+"'s repository", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		var witnessed bool
		if issue == "" {
			written, err = record.RenameFlowRepository(ctx, tx, p.project, from, to)
		} else {
			witnessed, err = record.RememberCloseCheckMergeRenames(ctx, tx, issue, from, to, repositoryID, candidate.Merges...)
			if err == nil && !keep {
				written, err = record.RenameIssueRepository(ctx, tx, issue, from, to)
			}
		}
		if err != nil {
			return err
		}
		wrote := witnessed || len(written.Deleted) > 0
		for _, rows := range written.Rows {
			wrote = wrote || rows > 0
		}
		if !wrote {
			return nil
		}
		deleted := written.Deleted
		pg.OnCommit(ctx, func() {
			for _, deleted := range deleted {
				p.log.Warn(renameDeletedLine, "issue", deleted.Issue, "kept", deleted.Holder, "repo", deleted.Repo, "to", deleted.To,
					"branch", deleted.Branch, "number", deleted.Number)
			}
			p.written()
		})
		return nil
	})
	return written, err
}

func (w *workflowRuntime) renames() ghrepo.Renames {
	if w.repositories == nil {
		return ghrepo.Renames{}
	}
	return w.repositories.renames
}

func (w *workflowRuntime) renamePass(keep renameKeep) renamePass {
	log := w.log
	if log == nil {
		log = slog.Default()
	}
	return renamePass{pool: w.pool, project: w.dispatchProject, renames: w.renames(), transferred: w.renameTransfer, keep: keep, written: w.wakeLive, log: log}
}

func (w *workflowRuntime) renameTransfer(ctx context.Context, pair ghrepo.Rename) (ghrepo.Repository, int64, string) {
	var unread []ghrepo.Repository
	for _, name := range []ghrepo.Repository{pair.From, pair.To} {
		if !w.repositories.entryOf(name.String()).answered() {
			unread = append(unread, name)
		}
	}
	w.readPairNames(ctx, unread)
	unanswered := func(name ghrepo.Repository, held repositoryEntry) string {
		why := "GitHub has not answered both role Apps' installation reads of " + name.String()
		if held.readError != "" {
			why += ": " + held.readError
		}
		return why
	}
	from, to := w.repositories.entryOf(pair.From.String()), w.repositories.entryOf(pair.To.String())
	switch {
	case !to.answered():
		return ghrepo.Repository{}, 0, unanswered(pair.To, to)
	case !from.answered():
		return ghrepo.Repository{}, 0, unanswered(pair.From, from)
	case !to.served():
		return ghrepo.Repository{}, 0, appauth.NotInstalledOn(to.missing(), pair.To.String())
	case len(from.missing()) != len(appauth.Roles):
		return ghrepo.Repository{}, 0, stillInstalledOn(from.appInstallations, pair.From.String())
	}
	read, cancel := context.WithTimeout(ctx, w.reads().attempt)
	defer cancel()
	github, err := implementClient(read, w.tokens, w.githubAPI, pair.To)
	if err != nil {
		return ghrepo.Repository{}, 0, fmt.Sprintf("the implement App token on %s could not be read: %s", pair.To, storetext.FarSideError(err.Error()))
	}
	github.API = githubrest.RepositoryAPI(w.githubAPI, pair.From)
	var repository struct {
		FullName string `json:"full_name"`
		ID       int64  `json:"id"`
	}
	redirected, err := github.GetOnOrigin(read, "", &repository)
	if err != nil {
		return ghrepo.Repository{}, 0, fmt.Sprintf("GitHub's exact old name %s could not be read with the implement App on %s: %s",
			pair.From, pair.To, storetext.FarSideError(err.Error()))
	}
	if !redirected || !strings.EqualFold(repository.FullName, pair.To.String()) {
		return ghrepo.Repository{}, 0, fmt.Sprintf("GitHub did not redirect %s to %s", pair.From, pair.To)
	}
	spelled, err := ghrepo.Parse("the repository GitHub redirected to", repository.FullName)
	if err != nil {
		return ghrepo.Repository{}, 0, err.Error()
	}
	return spelled, repository.ID, ""
}

func stillInstalledOn(apps appInstallations, from string) string {
	var installed []appauth.AppRole
	for _, role := range appauth.Roles {
		if apps.of(role).installed {
			installed = append(installed, role)
		}
	}
	return appauth.AppsAre(installed, "still installed on "+from)
}

func (w *workflowRuntime) renameAtBoot(ctx context.Context, rt runtime.Runtime) {
	w.renamePass(bootKeep(rt, w.stateDir)).run(githubrate.WithCaller(ctx, callerBootRename), nil)
}

func (w *workflowRuntime) podEndsOn(rt runtime.Runtime) func(context.Context, []string) {
	pass := w.renamePass(podEndKeep(rt, w.stateDir))
	return func(ctx context.Context, issues []string) {
		for _, issue := range issues {
			w.dropLaunchedRepository(issue)
		}
		pass.run(ctx, issues)
	}
}
