package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	workflowplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) readBlockerMerges(ctx context.Context, keys []string, observed []intake.IssueStatus) []record.BlockerMerge {
	if len(keys) == 0 {
		return nil
	}
	statuses := make(map[string]intake.IssueStatus, len(observed))
	for _, issue := range observed {
		statuses[issue.Key] = issue
	}
	var reads []record.BlockerMerge
	for _, key := range keys {
		seen, ok := statuses[key]
		if !ok {
			reads = append(reads, record.BlockerMerge{Issue: key, ReadAt: w.clockNow()})
			continue
		}
		if seen.Status == record.DoneStatus {
			continue
		}
		bounded, cancel := context.WithTimeout(ctx, issueRead)
		read, err := w.readBlockerMerge(bounded, seen)
		cancel()
		if err != nil {
			w.log.Warn("cannot confirm a blocker's merge", "issue", key, "error", err)
		}
		reads = append(reads, read)
	}
	return reads
}

func (w *workflowRuntime) readBlockerMerge(ctx context.Context, seen intake.IssueStatus) (record.BlockerMerge, error) {
	read := record.BlockerMerge{Issue: seen.Key, Seq: seen.Seq, ReadAt: w.clockNow()}
	evidence, err := w.blockerEvidence(ctx, seen.Key)
	if err != nil {
		return read, err
	}
	issue := evidence.Issue
	if issue.LastSeq != seen.Seq || issue.Status != seen.Status {
		return read, fmt.Errorf("Dispatch changed during the read: %s at sequence %d, then %s at %d", seen.Status, seen.Seq, issue.Status, issue.LastSeq)
	}
	read.Repo = issue.ResolvedRepo
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		local, err := w.recordStore.Issue(ctx, tx, seen.Key)
		if err != nil || local == nil {
			return err
		}
		read.LocalGeneration = &local.Generation
		if w.renames().Left(local.Repo, read.Repo) {
			return fmt.Errorf("the recorded and resolved repositories differ")
		}
		stored, err := w.recordStore.Plan(ctx, tx, local.Key, local.Generation)
		if err != nil {
			return err
		}
		if stored != nil {
			read.LocalPlanVersion = &stored.Version.Version
			read.Planned = plannedBlockerBranches(stored.Tasks)
		} else if evidence.Plan != nil || issue.HandedOver {
			read.Planned = []string{}
		}
		pulls, err := w.recordStore.PullRequestSetsOf(ctx, tx, []string{local.Key})
		if err != nil {
			return err
		}
		for _, pull := range pulls[local.Key] {
			evidence.PullRequests = append(evidence.PullRequests, dispatch.BlockerPull{Repo: pull.Repo, Number: pull.Number})
		}
		return nil
	}); err != nil {
		return read, err
	}
	hasLocalRecord := read.LocalGeneration != nil
	if !hasLocalRecord && issue.HandedOver && evidence.Plan == nil {
		return read, fmt.Errorf("the blocker has no readable selected Legion plan")
	}
	if partner, ok := w.renames().Partner(read.Repo); ok {
		read.Partner = partner.String()
	}
	for _, link := range issue.Links {
		if repo, number, ok := pullRequestOfLink(link.URL); ok {
			evidence.PullRequests = append(evidence.PullRequests, dispatch.BlockerPull{Repo: repo, Number: number})
		}
	}
	seenPulls := make(map[pullRead]record.BlockerPull, len(evidence.PullRequests))
	branches := make(map[string]string)
	ambiguous := make(map[string]bool)
	var hasMerge bool
	for _, candidate := range evidence.PullRequests {
		if candidate.Repo == "" || candidate.Number <= 0 {
			return read, fmt.Errorf("Dispatch names an incomplete pull request")
		}
		id := pullReadOf(candidate.Repo, candidate.Number)
		pull, fetched := seenPulls[id]
		if !fetched {
			pull = w.readBlockerPull(ctx, candidate)
			seenPulls[id] = pull
			read.Pulls = append(read.Pulls, pull)
			hasMerge = hasMerge || pull.State == record.PullRequestMerged
		}
		if hasLocalRecord || candidate.Task == "" || pull.Branch == "" || !w.renames().Same(pull.Repo, read.Repo) || !strings.EqualFold(pull.HeadRepo, pull.Repo) {
			continue
		}
		if previous := branches[candidate.Task]; previous != "" && previous != pull.Branch {
			ambiguous[candidate.Task] = true
		}
		branches[candidate.Task] = pull.Branch
	}
	if !hasLocalRecord && evidence.Plan != nil {
		tasks := make([]workflowplan.Task, 0, len(evidence.Plan))
		read.Planned = []string{}
		for _, task := range evidence.Plan {
			if task.Needs == nil {
				return read, fmt.Errorf("the selected task %q has no recorded needs", task.ID)
			}
			tasks = append(tasks, workflowplan.Task{ID: task.ID, Needs: *task.Needs})
		}
		for _, task := range workflowplan.Merging(tasks) {
			if ambiguous[task] {
				return read, fmt.Errorf("the selected task %q has more than one branch", task)
			}
			read.Planned = append(read.Planned, branches[task])
		}
	}
	if !hasMerge {
		return read, nil
	}
	if err := w.readOtherOpenBlockerPulls(ctx, &read); err != nil {
		return read, err
	}
	read.ReopenedAt, err = w.readBlockerHistory(ctx, issue)
	read.HistoryKnown = err == nil
	return read, err
}

func (w *workflowRuntime) readOtherOpenBlockerPulls(ctx context.Context, read *record.BlockerMerge) error {
	type branchRef struct{ repo, branch string }
	var refs []branchRef
	if read.Planned != nil {
		if slices.Contains(read.Planned, "") {
			return nil
		}
		for _, branch := range read.Planned {
			refs = append(refs, branchRef{read.Repo, branch})
		}
	} else {
		for _, pull := range read.Pulls {
			ref := branchRef{pull.Repo, pull.Branch}
			if pull.State == record.PullRequestMerged && pull.Repo != "" && pull.Branch != "" && !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
	}
	for _, ref := range refs {
		repo, err := ghrepo.Parse("blocker's repository", ref.repo)
		if err != nil {
			return err
		}
		github, served, err := w.servedClient(ctx, repo)
		if err != nil {
			return err
		}
		query := url.Values{"head": {served.Owner() + ":" + ref.branch}, "state": {"open"}}
		open, err := githubrest.GetPages[githubrest.PullRequest](ctx, github, "/pulls?"+query.Encode())
		if err != nil {
			return err
		}
		for _, pull := range open {
			read.Pulls = append(read.Pulls, record.BlockerPull{
				Repo: pull.BaseRepository(), HeadRepo: pull.HeadRepository(), Branch: pull.Head.Ref, State: record.PullRequestOpen,
			})
		}
	}
	return nil
}

func plannedBlockerBranches(tasks []record.PlanTask) []string {
	inputs := make([]workflowplan.Task, len(tasks))
	branches := make(map[string]string, len(tasks))
	for i := range tasks {
		task := &tasks[i]
		inputs[i] = task.Block()
		branches[task.Task] = task.Branch
	}
	planned := make([]string, 0, len(tasks))
	for _, task := range workflowplan.Merging(inputs) {
		planned = append(planned, branches[task])
	}
	return planned
}

func (w *workflowRuntime) readBlockerPull(ctx context.Context, candidate dispatch.BlockerPull) record.BlockerPull {
	read := record.BlockerPull{Repo: candidate.Repo}
	repo, err := ghrepo.Parse("blocker's pull request repository", candidate.Repo)
	if err != nil {
		return read
	}
	github, served, err := w.servedClient(ctx, repo)
	if err != nil {
		return read
	}
	var pull githubrest.PullRequest
	if err := github.Get(ctx, fmt.Sprintf("/pulls/%d", candidate.Number), &pull); err != nil || pull.Number != candidate.Number {
		return read
	}
	if pull.BaseRepository() == "" || !strings.EqualFold(pull.BaseRepository(), served.String()) {
		return read
	}
	read.Repo, read.HeadRepo, read.Branch, read.Base = pull.BaseRepository(), pull.HeadRepository(), pull.Head.Ref, pull.Base.Ref
	switch {
	case pull.State == "open":
		read.State = record.PullRequestOpen
	case pull.State == "closed" && pull.IsMerged():
		read.State = record.PullRequestMerged
		if pull.MergedAt != nil {
			read.MergedAt = pull.MergedAt.UTC()
		}
		if branch, err := w.defaultBranches.Named(ctx, served); err == nil {
			read.DefaultBranch = branch.DefaultBranch
		}
	case pull.State == "closed":
		read.State = record.PullRequestClosed
	}
	return read
}

func (w *workflowRuntime) readBlockerHistory(ctx context.Context, issue dispatch.Issue) (time.Time, error) {
	var events []json.RawMessage
	var after int64
	for range 20 {
		page, err := w.dispatch.EventsPage(ctx, issue.Key, after)
		if err != nil {
			return time.Time{}, err
		}
		events = append(events, page.Events...)
		if page.Last >= issue.LastSeq || !page.More {
			return intake.BlockerReopenedAt(events, issue.Key, issue.LastSeq, issue.Status)
		}
		after = page.Last
	}
	return time.Time{}, fmt.Errorf("blocker %s's history exceeds 20 pages", issue.Key)
}
