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

type checkStateOpenPull struct {
	repo            string
	number          int
	branch, rowRepo string
}

type checkStateFormer struct {
	pull checkStateOpenPull
	head string
}

func checkStateOpenPulls(heads []delivery.AttributedHead) []checkStateOpenPull {
	var pulls []checkStateOpenPull
	for _, head := range heads {
		if head.Open {
			pulls = append(pulls, checkStateOpenPull{repo: head.Repo, number: head.Number, branch: head.ApplicabilityBranch(), rowRepo: head.RowRepo()})
		}
	}
	return pulls
}

func formerHeadsSQL(pulls string) string {
	return `with pulls as (
			select p.repo, p.number, p.branch, p.row_repo, check_states_repo_spellings(p.row_repo) as spellings
			from ` + pulls + ` as p (repo, number, branch, row_repo)
		)
		select p.repo, p.number, f.head_sha, p.branch, p.row_repo
		from pulls p
		join pull_request_former_heads f on lower(f.repo) = any(p.spellings) and f.number = p.number
		cross join lateral (
			select max(greatest(h.closed_at, h.opened_at)) as cutoff
			from pull_request_heads h where lower(h.repo) = any(p.spellings) and h.number = p.number
		) lifetime
		where lifetime.cutoff is null or (f.event_at is not null and f.event_at > lifetime.cutoff)
		order by p.repo, p.number, f.head_sha`
}

func readFormerHeads(ctx context.Context, q Queryer, pulls []checkStateOpenPull) ([]checkStateFormer, error) {
	if len(pulls) == 0 {
		return nil, nil
	}
	repos, numbers := make([]string, len(pulls)), make([]int, len(pulls))
	branches, rowRepos := make([]string, len(pulls)), make([]string, len(pulls))
	for index, pull := range pulls {
		repos[index], numbers[index], branches[index], rowRepos[index] = pull.repo, pull.number, pull.branch, pull.rowRepo
	}
	rows, err := q.Query(ctx, formerHeadsSQL(`unnest($1::text[], $2::int[], $3::text[], $4::text[])`), repos, numbers, branches, rowRepos)
	if err != nil {
		return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
	}
	formers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (checkStateFormer, error) {
		var f checkStateFormer
		return f, row.Scan(&f.pull.repo, &f.pull.number, &f.head, &f.pull.branch, &f.pull.rowRepo)
	})
	if err != nil {
		return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
	}
	return formers, nil
}

func CheckStateSubjects(ctx context.Context, q Queryer, heads []delivery.AttributedHead) ([]CheckStateSubject, error) {
	formers, err := readFormerHeads(ctx, q, checkStateOpenPulls(heads))
	if err != nil {
		return nil, err
	}
	return checkStateSubjectsOf(heads, formers), nil
}

func checkStateSubjectsOf(heads []delivery.AttributedHead, formers []checkStateFormer) []CheckStateSubject {
	type subjectKey struct{ repo, head string }
	grouped := map[subjectKey]*CheckStateSubject{}
	var order []subjectKey
	add := func(repo, head string, pr checkStatePullRequest) {
		key := subjectKey{strings.ToLower(repo), head}
		subject, held := grouped[key]
		if !held {
			subject = &CheckStateSubject{Repo: key.repo, Head: key.head}
			grouped[key] = subject
			order = append(order, key)
		}
		if slices.ContainsFunc(subject.PullRequests, func(held checkStatePullRequest) bool {
			return held.Number == pr.Number && strings.EqualFold(held.RowRepo, pr.RowRepo)
		}) {
			return
		}
		subject.PullRequests = append(subject.PullRequests, pr)
		subject.Current = subject.Current || !pr.IsFormer
	}
	for _, head := range heads {
		if head.Open {
			add(head.Repo, head.HeadSHA, checkStatePullRequest{Number: head.Number, Branch: head.ApplicabilityBranch(), RowRepo: head.RowRepo(), WholeRead: head.CIReadWholeSHA, WholeAsks: head.CIReadWholeAsks, ListCut: head.ListCut})
		}
	}
	for _, f := range formers {
		listCut := slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool {
			return head.ListCut && head.Number == f.pull.number && strings.EqualFold(head.RowRepo(), f.pull.rowRepo)
		})
		add(f.pull.repo, f.head, checkStatePullRequest{Number: f.pull.number, Branch: f.pull.branch, RowRepo: f.pull.rowRepo, IsFormer: true, ListCut: listCut})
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
		slices.SortStableFunc(subject.PullRequests, func(a, b checkStatePullRequest) int {
			return a.Number - b.Number
		})
		subjects = append(subjects, *subject)
	}
	return subjects
}

func ReadReviewCIEvidence(ctx context.Context, q store.Queryer, repo, head string) (workflowstore.ReviewCIEvidence, error) {
	held, err := cievents.ReadEvidence(ctx, q, repo, head)
	return workflowstore.ReviewCIEvidence(held), err
}
