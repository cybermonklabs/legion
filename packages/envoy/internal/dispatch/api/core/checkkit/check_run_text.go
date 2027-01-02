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

type saidRun struct {
	result *displaymodel.CheckResult
	run    *displaymodel.CheckRunText
}

func (s *Server) withholdCheckRunTexts(ctx context.Context, checks []displaymodel.CheckBlock) error {
	var said []saidRun
	for i := range checks {
		for j := range checks[i].Results {
			result := &checks[i].Results[j]
			for k := range result.CheckRuns {
				if run := &result.CheckRuns[k]; run.Said != "" {
					said = append(said, saidRun{result, run})
				}
			}
		}
	}
	if len(said) == 0 {
		return nil
	}
	misses, err := core.CallerMissesProject(ctx, s.Deps.Store.Pool)
	if err != nil || !misses {
		return err
	}
	return store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerJudgesChecks, func(q store.Queryer) error {
		withheld, err := checkRunTextsWithheld(ctx, q, said)
		if err != nil {
			return err
		}
		for i, text := range said {
			if withheld[i] {
				text.run.Observed = text.run.Bare
				text.result.Observed = observedOf(text.result.CheckRuns)
			}
		}
		return nil
	})
}

func checkRunTextsWithheld(ctx context.Context, q store.Queryer, said []saidRun) ([]bool, error) {
	commits := make([]testedCommit, len(said))
	for i, text := range said {
		commits[i] = testedCommit{repo: *text.result.CommitRepo, sha: text.result.CommitSHA}
	}
	tested, err := readCheckRunCommits(ctx, q, commits)
	if err != nil {
		return nil, err
	}
	type names struct {
		own   delivery.PullRequestKey
		pulls []delivery.PullRequestKey
		keys  []string
	}
	named := make([]names, len(said))
	var pulls []delivery.PullRequestKey
	var issues []string
	for i, text := range said {
		repositories := []string{text.run.Repo}
		if ran := *text.result.CommitRepo; !strings.EqualFold(ran, text.run.Repo) {
			repositories = append(repositories, ran)
		}
		named[i].own = delivery.PullRequestKey{Repo: text.run.Repo, Number: text.run.PullRequest}
		named[i].pulls, named[i].keys = itemsNamed(text.run.Said, repositories...)
		pulls, issues = append(append(pulls, named[i].own), named[i].pulls...), append(issues, named[i].keys...)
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
	withheld := make([]bool, len(said))
	for i, name := range named {
		own, stored := sights[name.own]
		withheld[i] = tested[commits[i]] || !stored || own.Hidden ||
			slices.ContainsFunc(name.pulls, func(pull delivery.PullRequestKey) bool { return sights[pull].Hidden }) ||
			slices.ContainsFunc(name.keys, func(key string) bool { return !seen[key] })
	}
	return withheld, nil
}

type testedCommit struct{ repo, sha string }

func readCheckRunCommits(ctx context.Context, q store.Queryer, commits []testedCommit) (map[testedCommit]bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	repos, shas := make([]string, len(commits)), make([]string, len(commits))
	for i, commit := range commits {
		repos[i], shas[i] = commit.repo, commit.sha
	}
	rows, err := q.Query(ctx, `
		select asked.repo, asked.commit, coalesce(runs.grouped, false)
				or exists (select 1 from merge_window_merge_groups held where held.repo in (asked.repo, lower(asked.repo)) and held.head_sha = asked.commit),
			coalesce(runs.branches, '{}')
		from (select distinct * from unnest($1::text[], $2::text[]) named(repo, commit)) asked cross join lateral (
			select bool_or(run.event = 'merge_group') as grouped, array_agg(distinct run.head_branch) as branches
			from ci_workflow_runs run where lower(run.repo) = lower(asked.repo) and run.head_sha = asked.commit
		) runs`, repos, shas)
	if err != nil {
		return nil, fmt.Errorf("read what the commits of check runs are: %w", err)
	}
	var (
		tested   = map[testedCommit]bool{}
		commit   testedCommit
		group    bool
		branches []string
	)
	if _, err := pgx.ForEachRow(rows, []any{&commit.repo, &commit.sha, &group, &branches}, func() error {
		tested[commit] = group || slices.ContainsFunc(branches, conflicts.IsStagingRef)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read what the commits of check runs are: %w", err)
	}
	return tested, nil
}

const (
	repositoryNamed = `([a-z0-9][a-z0-9_.-]*)/+([a-z0-9_.-]+)`
	blank           = `[ \t\x{A0}]`
)

var (
	percentEncoded = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	pullAddress    = regexp.MustCompile(`(?i)((?:github\.com\.?(?::[0-9]+)?|repos)/+)?(?:` + repositoryNamed + `/+)?(?:pulls?|issues)/+([0-9]+)`)
	pullReference  = regexp.MustCompile(`(?i)(?:` + repositoryNamed + `)?#([0-9]+)`)
	pullWord       = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:gh` + blank + `+pr` + blank + `+[a-z]+(?:` + blank + `+-[a-z-]+)*|` +
		`(?:prs?|gh|pull[ _-]?requests?)(?:[_-]|` + blank + `)*(?:no\.?|num(?:ber)?s?)?)(?:` + blank + "|[:=/#(\\[*_`\"'-])*" +
		`([0-9]+(?:` + blank + `*(?:,` + blank + `*and|,|;|&|\+|/|and|or)` + blank + `*#?[0-9]+)*)`)
	digits = regexp.MustCompile(`[0-9]+`)
)

func itemsNamed(text string, repositories ...string) (pulls []delivery.PullRequestKey, issues []string) {
	text = unescaped(text)
	return pullRequestsNamed(text, repositories), attributiontext.Keys(strings.ToUpper(strings.ReplaceAll(text, "_", " ")))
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

func pullRequestsNamed(text string, repositories []string) []delivery.PullRequestKey {
	var named []delivery.PullRequestKey
	add := func(digits string, repos ...string) {
		if number, err := strconv.ParseInt(digits, 10, 64); err == nil && number > 0 && number <= math.MaxInt32 {
			for _, repo := range repos {
				named = append(named, delivery.PullRequestKey{Repo: repo, Number: int(number)})
			}
		}
	}
	for _, match := range pullAddress.FindAllStringSubmatch(text, -1) {
		if match[2] != "" {
			add(match[4], match[2]+"/"+strings.TrimSuffix(strings.ToLower(match[3]), ".git"))
		}
		if match[1] == "" || match[2] == "" {
			add(match[4], repositories...)
		}
	}
	for _, match := range pullReference.FindAllStringSubmatch(text, -1) {
		if match[1] != "" {
			add(match[3], match[1]+"/"+match[2])
		} else {
			add(match[3], repositories...)
		}
	}
	for _, match := range pullWord.FindAllStringSubmatch(text, -1) {
		for _, number := range digits.FindAllString(match[1], -1) {
			add(number, repositories...)
		}
	}
	return named
}
