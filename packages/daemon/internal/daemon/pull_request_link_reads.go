package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type linkRead struct {
	fact    intake.PullRequestLinkReadDone
	eventID string
}

func (w *workflowRuntime) readLinkedPullRequest(ctx context.Context, issue, repo string, number int) (linkRead, error) {
	return w.readLink(ctx, issue, repo, number, w.linkUnserved)
}

func (w *workflowRuntime) readLink(ctx context.Context, issue, repo string, number int, unserved func(context.Context, ghrepo.Repository) (string, error)) (linkRead, error) {
	parsed, err := ghrepo.Parse("the repository of a linked pull request", repo)
	if err != nil {
		return linkRead{}, err
	}
	detail, err := unserved(ctx, parsed)
	if err != nil {
		return linkRead{}, err
	}
	if detail != "" {
		fact, eventID := intake.LinkUnserved(w.dispatchProject, issue, repo, number, detail)
		return linkRead{fact: fact, eventID: eventID}, nil
	}
	github, _, err := w.servedClient(ctx, parsed)
	if err != nil {
		return linkRead{}, err
	}
	at, err := w.streamAt(ctx)
	if err != nil {
		return linkRead{}, fmt.Errorf("read the stream's position before the read of the linked pull request %s#%d: %w", repo, number, err)
	}
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	var pull githubrest.PullRequest
	err = github.Get(bounded, fmt.Sprintf("/pulls/%d", number), &pull)
	if githubAnswered(err, http.StatusNotFound) {
		fact, eventID := intake.LinkNotFound(w.dispatchProject, issue, repo, number)
		return linkRead{fact: fact, eventID: eventID}, nil
	}
	if err != nil {
		return linkRead{}, fmt.Errorf("read the linked pull request %s#%d: %w", repo, number, err)
	}
	if w.consumers != nil {
		w.consumers.SetLinkRepository(repo, number, pull.BaseRepository(), pull.Head.Ref)
	}
	if spelled, err := ghrepo.Parse("the repository of a linked pull request's head", pull.HeadRepository()); err == nil && spelled.String() != repo &&
		(strings.EqualFold(spelled.String(), repo) ||
			strings.EqualFold(spelled.String(), pull.BaseRepository()) && !w.repositories.renames.Same(spelled.String(), repo)) {
		w.hearGitHubSpelling(ctx, spelled)
	}
	fact, eventID := intake.LinkRead(w.dispatchProject, issue, repo, pull)
	fact.StreamAt = at
	return linkRead{fact: fact, eventID: eventID}, nil
}

func (w *workflowRuntime) hearGitHubSpelling(ctx context.Context, repo ghrepo.Repository) {
	spelledAs := func(held *[]ghrepo.Repository) bool {
		return held != nil && slices.Contains(*held, repo)
	}
	if spelledAs(w.heard.Load()) {
		return
	}
	w.heardMu.Lock()
	defer w.heardMu.Unlock()
	held := w.heard.Load()
	if spelledAs(held) {
		return
	}
	named := map[string]ghrepo.Repository{}
	if held != nil {
		for _, name := range *held {
			named[strings.ToLower(name.String())] = name
		}
	}
	named[strings.ToLower(repo.String())] = repo
	heard := sortedRepositories(named)
	update, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.callBounds().attempt)
	defer cancel()
	if err := w.updateSubscription(update, heard); err != nil {
		w.heardMissed = append(w.heardMissed, repo)
		w.heardPending.Store(true)
		wake(w.heardWake)
		w.log.Warn("workflow: GitHub intake was not told GitHub's spelling of a linked repository, so the refresher publishes the whole heard set again",
			"repo", repo.String(), "error", err)
		return
	}
	w.heard.Store(&heard)
	w.log.Info("legion workflow hears a linked repository under GitHub's spelling", "repo", repo.String(), "heard", repositoryNames(heard))
}

func (w *workflowRuntime) linkUnserved(ctx context.Context, repo ghrepo.Repository) (string, error) {
	served := w.repositories.serving(repo)
	answer, err := w.prepareName(ctx, served, repo, nil, false)
	if err != nil {
		return "", err
	}
	if len(answer.missing) != 0 {
		return appauth.NotInstalledOn(answer.missing, served.String()), nil
	}
	if answer.readError != "" {
		return "", errors.New(answer.readError)
	}
	if answer.webhookError != nil {
		return "", answer.webhookError
	}
	return answer.webhookApp, nil
}

func unservedOnce(check func(context.Context, ghrepo.Repository) (string, error)) func(context.Context, ghrepo.Repository) (string, error) {
	var mu sync.Mutex
	answers := map[string]string{}
	return func(ctx context.Context, repo ghrepo.Repository) (string, error) {
		key := strings.ToLower(repo.String())
		mu.Lock()
		detail, known := answers[key]
		mu.Unlock()
		if known {
			return detail, nil
		}
		detail, err := check(ctx, repo)
		if err != nil {
			return "", err
		}
		mu.Lock()
		answers[key] = detail
		mu.Unlock()
		return detail, nil
	}
}

func (r *outbox) pullRequestLinkRead(ctx context.Context, row record.OutboxRow, payload record.PullRequestLinkRead) error {
	if r.readLinkedPullRequest == nil {
		return errors.New("linked pull request read executor has no read of a pull request from GitHub")
	}
	read, err := r.readLinkedPullRequest(ctx, row.Issue, payload.Repo, payload.Number)
	if err != nil {
		return err
	}
	read.fact.Cleared = payload.Cleared
	eventID := fmt.Sprintf("%s:row-%d", read.eventID, row.ID)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", eventID, read.fact, r.handlers...); err != nil {
		return fmt.Errorf("apply the read of %s's linked pull request %s#%d: %w", row.Issue, payload.Repo, payload.Number, err)
	}
	if r.linkHead != nil && read.fact.Branch != "" {
		r.linkHead(payload.Repo, payload.Number, read.fact.BaseRepo, read.fact.Branch)
	}
	return nil
}

func (w *workflowRuntime) loadLinksAtBoot(ctx context.Context) error {
	var linked []intake.LinkedPullRequest
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		links, err := w.records.PullRequestLinksWithRows(ctx, tx)
		if err != nil {
			return err
		}
		for _, link := range links {
			if !link.Refused.OutOfSet() {
				linked = append(linked, intake.LinkedPullRequest{Issue: link.Issue, Repo: link.Repo, Number: link.Number, Branch: link.RowBranch})
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the links of the issues to pull requests: %w", err)
	}
	w.consumers.LoadLinks(linked)
	return nil
}

func (w *workflowRuntime) linksTaken(ctx context.Context, issue string, links []record.PullRequestLink) {
	if !pg.CommitScoped(ctx) {
		return
	}
	named := make([]intake.PullRequestLink, len(links))
	for at, link := range links {
		named[at] = intake.PullRequestLink{Repo: link.Repo, Number: link.Number}
	}
	pg.OnCommit(ctx, func() {
		if w.consumers != nil {
			w.consumers.ReplaceLinks(issue, named)
		}
		for _, link := range named {
			repo, err := ghrepo.Parse("the repository of a linked pull request", link.Repo)
			if err != nil {
				w.log.Warn("workflow: a link names a repository GitHub intake cannot hear", "issue", issue, "repo", link.Repo, "error", err)
				continue
			}
			w.repositories.addLive(repo)
			w.cacheRepository(repo)
			w.hearOrPend(ctx, repo)
		}
	})
}

func (w *workflowRuntime) setLinkHead(repo string, number int, answered, branch string) {
	if w.consumers != nil {
		w.consumers.SetLinkHead(repo, number, branch)
		w.consumers.SetLinkRepository(repo, number, answered, branch)
	}
}

const bootLinksBound = 2 * time.Minute

func (w *workflowRuntime) readLinksAtBoot(ctx context.Context) *intake.BootLinks {
	if w.dispatch == nil {
		return nil
	}
	var issues []record.Issue
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issues, err = w.records.LiveIssues(ctx, tx, w.dispatchProject)
		return err
	}); err != nil {
		w.log.Warn("workflow: the boot could not list the issues whose links to pull requests it reads; the links stand as the record holds them", "error", err)
		return nil
	}
	issues = slices.DeleteFunc(issues, func(issue record.Issue) bool { return !record.InWorkflow(issue) })
	ctx = githubrate.WithCaller(ctx, callerBootLinks)
	bounded, cancel := context.WithTimeout(ctx, bootLinksBound)
	defer cancel()
	unserved := unservedOnce(w.linkUnserved)
	read := make([]issueLinksAtBoot, len(issues))
	var group errgroup.Group
	group.SetLimit(repositoryReads)
	for at, issue := range issues {
		group.Go(func() error {
			read[at] = w.readIssueLinksAtBoot(ctx, bounded, issue.Key, unserved)
			return nil
		})
	}
	_ = group.Wait()
	boot := intake.BootLinks{Issues: map[string]intake.IssueLinks{}}
	var unreached []string
	for at, links := range read {
		switch {
		case links.unreached:
			unreached = append(unreached, issues[at].Key)
		case links.known:
			boot.Issues[issues[at].Key] = links.links
			boot.Reads = append(boot.Reads, links.reads...)
		}
	}
	if len(unreached) > 0 && ctx.Err() == nil {
		w.log.Warn("workflow: the boot's read of the pull requests the issues link ran out of its bound; the issues it did not reach keep the links the record holds",
			"bound", bootLinksBound, "next", unreached[0], "unreached", len(unreached))
	}
	if len(boot.Issues) == 0 {
		return nil
	}
	return &boot
}

type issueLinksAtBoot struct {
	unreached, known bool
	links            intake.IssueLinks
	reads            []intake.PullRequestLinkReadDone
}

func (w *workflowRuntime) readIssueLinksAtBoot(ctx, bounded context.Context, issue string, unserved func(context.Context, ghrepo.Repository) (string, error)) issueLinksAtBoot {
	if bounded.Err() != nil {
		return issueLinksAtBoot{unreached: true}
	}
	detail, err := w.dispatch.IssueRow(bounded, issue)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("workflow: the boot could not read an issue's links to pull requests from Dispatch; they stand as the record holds them",
				"issue", issue, "error", err)
		}
		return issueLinksAtBoot{}
	}
	given, known := intake.DetailLinks(detail)
	if !known {
		return issueLinksAtBoot{}
	}
	links := issueLinksAtBoot{known: true, links: intake.IssueLinks{Seq: detail.LastSeq, Links: given}}
	for _, link := range given {
		read, err := w.readLink(bounded, issue, link.Repo, link.Number, unserved)
		if err != nil {
			if ctx.Err() == nil {
				w.log.Warn("workflow: the boot could not read a linked pull request; its read is queued in the outbox",
					"issue", issue, "pullRequest", fmt.Sprintf("%s#%d", link.Repo, link.Number), "error", err)
			}
			continue
		}
		links.reads = append(links.reads, read.fact)
	}
	return links
}

func (w *workflowRuntime) linkRepositories(ctx context.Context, tx pgx.Tx) (map[string]ghrepo.Repository, error) {
	links, err := w.records.PullRequestLinksWithRows(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("read the repositories the links of the issues name: %w", err)
	}
	named := map[string]ghrepo.Repository{}
	for _, link := range links {
		if link.Refused.OutOfSet() {
			continue
		}
		repo, err := ghrepo.Parse("the repository of a link of "+link.Issue, cmp.Or(link.RowRepo, link.Repo))
		if err != nil {
			w.log.Warn("workflow: a link names a repository GitHub intake cannot hear", "issue", link.Issue, "repo", link.Repo, "error", err)
			continue
		}
		if held, seen := named[strings.ToLower(repo.String())]; !seen || held.String() == strings.ToLower(held.String()) {
			named[strings.ToLower(repo.String())] = repo
		}
	}
	return named, nil
}
