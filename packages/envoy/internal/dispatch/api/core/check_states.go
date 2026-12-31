package core

import (
	"context"

	"fmt"

	"slices"
	"strings"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type CheckStatesSchedule struct {
	MinGap, Retry, RetryMax time.Duration `json:"-" dispatch:"private"`
	Batch, Rounds, Part     int           `json:"-" dispatch:"private"`
}

type CheckStatesHooks struct {
	AfterMarks   func(issue string) `json:"-" dispatch:"private"`
	AfterCompute func(issue string) `json:"-" dispatch:"private"`
	AfterPart    func(issue string) `json:"-" dispatch:"private"`
	Woken        duty.WokenHooks    `json:"-" dispatch:"private"`
}

type CheckStateSubject struct {
	Repo, Head   string                  `json:"-" dispatch:"private"`
	PullRequests []checkStatePullRequest `json:"-" dispatch:"private"`
	Current      bool                    `json:"-" dispatch:"private"`
}

func CheckStateSubjects(ctx context.Context, q Queryer, heads []delivery.AttributedHead) ([]CheckStateSubject, error) {
	type subjectKey struct{ repo, head string }
	grouped := map[subjectKey]*CheckStateSubject{}
	var order []subjectKey
	add := func(repo, head string, pr CheckStatePullRequest) {
		key := subjectKey{strings.ToLower(repo), head}
		subject, held := grouped[key]
		if !held {
			subject = &CheckStateSubject{Repo: key.repo, Head: key.head}
			grouped[key] = subject
			order = append(order, key)
		}
		if slices.ContainsFunc(subject.PullRequests, func(held CheckStatePullRequest) bool {
			return held.Number == pr.Number && strings.EqualFold(held.RowRepo, pr.RowRepo)
		}) {
			return
		}
		subject.PullRequests = append(subject.PullRequests, pr)
		subject.Current = subject.Current || !pr.IsFormer
	}
	var repos, branches, rowRepos, headRefs []string
	var numbers []int
	for _, head := range heads {
		if head.Open {
			branch, rowRepo := head.ApplicabilityBranch(), head.Repo
			var scoped *delivery.ScopedCIReads
			if len(head.CIReadWholeScope) > 0 {
				reads := head.CIReadWholeScope
				scoped = &reads
			}
			add(head.CommitRepo(), head.HeadSHA, CheckStatePullRequest{Number: head.Number, Branch: branch, HeadRef: head.HeadRef, RowRepo: rowRepo,
				WholeRead: head.CIReadWholeSHA, WholeAsks: head.CIReadWholeAsks, OrdinaryRepo: ciOrdinaryRepo(head), ScopedReads: scoped,
				OutsideMain: head.OutsideMain})
			repos, numbers = append(repos, head.CommitRepo()), append(numbers, head.Number)
			branches, rowRepos, headRefs = append(branches, branch), append(rowRepos, rowRepo), append(headRefs, head.HeadRef)
		}
	}
	if len(repos) > 0 {
		rows, err := q.Query(ctx, `
			with pulls as (
				select p.repo, p.number, p.branch, p.row_repo, p.head_ref, check_states_repo_spellings(p.row_repo) as spellings
				from unnest($1::text[], $2::int[], $3::text[], $4::text[], $5::text[]) as p (repo, number, branch, row_repo, head_ref)
			)
			select p.repo, p.number, f.head_sha, p.branch, p.row_repo, p.head_ref
			from pulls p
			join pull_request_former_heads f on lower(f.repo) = any(p.spellings) and f.number = p.number
			cross join lateral (
				select max(greatest(h.closed_at, h.opened_at)) as cutoff
				from pull_request_heads h where lower(h.repo) = any(p.spellings) and h.number = p.number
			) lifetime
			where lifetime.cutoff is null or (f.event_at is not null and f.event_at > lifetime.cutoff)
			order by p.repo, p.number, f.head_sha`, repos, numbers, branches, rowRepos, headRefs)
		if err != nil {
			return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
		}
		type former struct {
			repo, head, branch, rowRepo, headRef string
			number                               int
		}
		formers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (former, error) {
			var f former
			return f, row.Scan(&f.repo, &f.number, &f.head, &f.branch, &f.rowRepo, &f.headRef)
		})
		if err != nil {
			return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
		}
		for _, f := range formers {
			add(f.repo, f.head, CheckStatePullRequest{Number: f.number, Branch: f.branch, HeadRef: f.headRef, RowRepo: f.rowRepo, IsFormer: true})
		}
	}
	slices.SortFunc(order, func(a, b subjectKey) int {
		if byRepo := strings.Compare(a.repo, b.repo); byRepo != 0 {
			return byRepo
		}
		return strings.Compare(a.head, b.head)
	})
	subjects := make([]CheckStateSubject, 0, len(order))
	for _, key := range order {
		subject := grouped[key]
		slices.SortStableFunc(subject.PullRequests, func(a, b CheckStatePullRequest) int {
			return a.Number - b.Number
		})
		subjects = append(subjects, *subject)
	}
	return subjects, nil
}

func ReadReviewCIEvidence(ctx context.Context, q store.Queryer, repo, head string) (workflowstore.ReviewCIEvidence, error) {
	held, err := cievents.ReadEvidence(ctx, q, repo, head)
	return workflowstore.ReviewCIEvidence(held), err
}
