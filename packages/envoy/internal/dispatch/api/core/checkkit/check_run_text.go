package checkkit

import (
	"context"
	"fmt"
	"html"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) withholdCheckRunTexts(ctx context.Context, checks []displaymodel.CheckBlock) error {
	var results []*displaymodel.CheckResult
	for i := range checks {
		for j := range checks[i].Results {
			if result := &checks[i].Results[j]; result.CheckRuns != nil && result.CheckRuns.Said != "" {
				results = append(results, result)
			}
		}
	}
	if len(results) == 0 {
		return nil
	}
	misses, err := core.CallerMissesProject(ctx, s.Deps.Store.Pool)
	if err != nil || !misses {
		return err
	}
	return store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerJudgesChecks, func(q store.Queryer) error {
		withheld, err := checkRunTextsWithheld(ctx, q, results)
		for i, result := range results {
			if err == nil && withheld[i] {
				result.Observed = result.CheckRuns.Bare
			}
		}
		return err
	})
}

func checkRunTextsWithheld(ctx context.Context, q store.Queryer, results []*displaymodel.CheckResult) ([]bool, error) {
	tested, landed, err := readCheckRunCommits(ctx, q, results)
	if err != nil {
		return nil, err
	}
	known, named, keys := make([][]delivery.PullRequestKey, len(results)), make([][]delivery.PullRequestKey, len(results)), make([][]string, len(results))
	var pulls []delivery.PullRequestKey
	var issues []string
	for i, result := range results {
		known[i] = []delivery.PullRequestKey{{Repo: *result.CommitRepo, Number: result.CheckRuns.PullRequest}}
		for _, number := range landed[i] {
			known[i] = append(known[i], delivery.PullRequestKey{Repo: *result.CommitRepo, Number: number})
		}
		named[i], keys[i] = itemsNamed(*result.CommitRepo, result.CheckRuns.Said)
		pulls, issues = append(append(pulls, known[i]...), named[i]...), append(issues, keys[i]...)
	}
	viewer, _ := core.ViewerFrom(ctx)
	sights, err := core.PullRequestSights(ctx, q, viewer, pulls)
	if err != nil {
		return nil, err
	}
	seen, err := core.SeenIssues(ctx, q, issues)
	if err != nil {
		return nil, err
	}
	withheld := make([]bool, len(results))
	for i := range results {
		withheld[i] = tested[i] ||
			slices.ContainsFunc(known[i], func(pull delivery.PullRequestKey) bool {
				sight, stored := sights[pull]
				return !stored || sight.Hidden
			}) ||
			slices.ContainsFunc(named[i], func(pull delivery.PullRequestKey) bool { return sights[pull].Hidden }) ||
			slices.ContainsFunc(keys[i], func(key string) bool { return !seen[key] })
	}
	return withheld, nil
}

func readCheckRunCommits(ctx context.Context, q store.Queryer, results []*displaymodel.CheckResult) (tested []bool, landed [][]int, err error) {
	defer core.AuthTimeOf(ctx).Span()()
	repos, commits := make([]string, len(results)), make([]string, len(results))
	for i, result := range results {
		repos[i], commits[i] = *result.CommitRepo, result.CommitSHA
	}
	rows, err := q.Query(ctx, `
		select exists (select 1 from merge_window_merge_groups held where held.repo in (asked.repo, lower(asked.repo)) and held.head_sha = asked.commit)
				or exists (select 1 from ci_workflow_runs run where lower(run.repo) = lower(asked.repo) and run.head_sha = asked.commit and run.event = 'merge_group'),
			array(select distinct run.head_branch from ci_workflow_runs run where lower(run.repo) = lower(asked.repo) and run.head_sha = asked.commit),
			array(select number from pull_request_heads where lower(repo) = lower(asked.repo) and merge_commit_sha = asked.commit
				union select number from delivery_pull_requests where lower(repo) = lower(asked.repo) and merge_commit_sha = asked.commit)
		from unnest($1::text[], $2::text[]) with ordinality asked(repo, commit, place) order by asked.place`, repos, commits)
	if err != nil {
		return nil, nil, fmt.Errorf("read what the commits of check runs are: %w", err)
	}
	var (
		group    bool
		branches []string
		numbers  []int
	)
	if _, err := pgx.ForEachRow(rows, []any{&group, &branches, &numbers}, func() error {
		tested, landed = append(tested, group || slices.ContainsFunc(branches, conflicts.IsStagingRef)), append(landed, slices.Clone(numbers))
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read what the commits of check runs are: %w", err)
	}
	return tested, landed, nil
}

var (
	percentEncoded = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	pullAddress    = regexp.MustCompile(`(?i)((?:github\.com\.?(?::[0-9]+)?|repos)/+)?(?:([a-z0-9_.-]+)/+([a-z0-9_.-]+)/+)?(?:pulls?|issues)/+([0-9]+)`)
	pullReference  = regexp.MustCompile(`(?i)(?:([a-z0-9_.-]+)/([a-z0-9_.-]+))?#([0-9]+)`)
	pullWord       = regexp.MustCompile("(?i)(?:^|[^a-z0-9])(?:prs?|gh|pull[ _-]?requests?)(?:\\s+(?:no\\.?|numbers?))?[\\s:#(\\[*_`\"'-]*" +
		`([0-9]+(?:\s*(?:,\s*and|,|;|&|\+|/|and|or)\s*#?[0-9]+)*)`)
	digits = regexp.MustCompile(`[0-9]+`)
)

func itemsNamed(repository, text string) (pulls []delivery.PullRequestKey, issues []string) {
	text = unescaped(text)
	return pullRequestsNamed(repository, text), attributiontext.Keys(strings.ToUpper(text))
}

func unescaped(text string) string {
	text = html.UnescapeString(text)
	for range 3 {
		decoded := percentEncoded.ReplaceAllStringFunc(text, func(escape string) string {
			value, _ := strconv.ParseUint(escape[1:], 16, 8)
			return string([]byte{byte(value)})
		})
		if decoded == text {
			break
		}
		text = decoded
	}
	return text
}

func pullRequestsNamed(repository, text string) []delivery.PullRequestKey {
	var named []delivery.PullRequestKey
	add := func(repo, digits string) {
		if number, err := strconv.ParseInt(digits, 10, 64); err == nil && number > 0 && number <= math.MaxInt32 {
			named = append(named, delivery.PullRequestKey{Repo: repo, Number: int(number)})
		}
	}
	for _, match := range pullAddress.FindAllStringSubmatch(text, -1) {
		if match[2] != "" {
			add(match[2]+"/"+strings.TrimSuffix(strings.ToLower(match[3]), ".git"), match[4])
		}
		if match[1] == "" || match[2] == "" {
			add(repository, match[4])
		}
	}
	for _, match := range pullReference.FindAllStringSubmatch(text, -1) {
		if match[1] != "" {
			add(match[1]+"/"+match[2], match[3])
		} else {
			add(repository, match[3])
		}
	}
	for _, match := range pullWord.FindAllStringSubmatch(text, -1) {
		for _, number := range digits.FindAllString(match[1], -1) {
			add(repository, number)
		}
	}
	return named
}
