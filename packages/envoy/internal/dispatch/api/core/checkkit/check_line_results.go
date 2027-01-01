package checkkit

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// resultGroup is the results of one check that one commit and one wording of the check place alike.
// A result that replaces another, is replaced or stands in for an absent CI job is a group alone:
// its own fields decide whether it counts.
type resultGroup struct {
	issue, checkIssue, commit string
	commitRepo                *string
	version                   int
	sha256                    string
	passed, retracted         bool
	ciAbsent, linked          bool
	count                     int
	newestID                  string
	newestAt                  time.Time
}

const resultGroupsSQL = `
	select check_block_id, issue_key, check_issue_key, commit_sha, commit_repo, check_version, check_sha256,
		passed, retracted, ci_absent, linked, count(*), (array_agg(id::text order by ordered_at desc, id desc))[1], max(ordered_at)
	from (
		select result.id, result.check_block_id, result.issue_key, result.check_issue_key, result.commit_sha, result.commit_repo,
			result.check_version, result.check_sha256, result.verdict = 'pass' as passed, result.ci_absent,
			coalesce(result.recorded_at, result.created_at) as ordered_at,
			exists (select 1 from check_result_retractions where result_id = result.id) as retracted,
			exists (select 1 from check_result_supersessions where later_result_id = result.id)
				or exists (select 1 from check_result_supersessions where earlier_result_id = result.id) as linked
		from check_results result
		where result.check_artifact_id = $1::uuid and result.check_block_id = any($2::text[])
	) results
	group by check_block_id, issue_key, check_issue_key, commit_sha, commit_repo, check_version, check_sha256,
		passed, retracted, ci_absent, linked, case when linked or ci_absent then id end
	order by check_block_id, 14 desc, 13 desc`

// loadResultGroups gives each check's groups by its block, the group of the newest result first.
func loadResultGroups(ctx context.Context, q core.Queryer, artifactID string, checks []displaymodel.CheckBlock) (map[string][]resultGroup, error) {
	blocks := make([]string, len(checks))
	for index, check := range checks {
		blocks[index] = check.BlockID
	}
	rows, err := q.Query(ctx, resultGroupsSQL, artifactID, blocks)
	groups := make(map[string][]resultGroup, len(checks))
	var block string
	var group resultGroup
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&block, &group.issue, &group.checkIssue, &group.commit, &group.commitRepo, &group.version, &group.sha256,
			&group.passed, &group.retracted, &group.ciAbsent, &group.linked, &group.count, &group.newestID, &group.newestAt}, func() error {
			groups[block] = append(groups[block], group)
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("read how the results of document %s are placed: %w", artifactID, err)
	}
	return groups, nil
}

func (group resultGroup) newest() displaymodel.CheckResult {
	verdict := "fail"
	if group.passed {
		verdict = "pass"
	}
	return displaymodel.CheckResult{
		ID: group.newestID, IssueKey: group.issue, CheckIssueKey: group.checkIssue, CommitSHA: group.commit, CommitRepo: group.commitRepo,
		CheckVersion: group.version, CheckSHA256: group.sha256, Verdict: verdict, CIAbsent: group.ciAbsent, CreatedAt: group.newestAt, RecordedAt: group.newestAt,
	}
}

// wantedResults are the results to load: those of ids, those of blocks[i] at commits[i], and those
// of tiedBlocks[i] recorded at tiedAt[i].
type wantedResults struct {
	ids, blocks, commits, tiedBlocks []string
	tiedAt                           []time.Time
}

func (want *wantedResults) addNewest(groups []resultGroup, of func(resultGroup) bool) {
	if index := slices.IndexFunc(groups, of); index >= 0 {
		want.ids = append(want.ids, groups[index].newestID)
	}
}

func (want *wantedResults) addAt(block string, commits ...string) {
	for _, commit := range commits {
		want.blocks, want.commits = append(want.blocks, block), append(want.commits, commit)
	}
}

const wantedResultsSQL = `
	with recursive wanted (id) as (
		select id from (
			select result.id from check_results result
			where result.check_artifact_id = $1::uuid and result.id = any($2::uuid[])
			union all
			select result.id from unnest($3::text[], $4::text[]) as place (block, commit)
			join check_results result on result.check_artifact_id = $1::uuid and result.check_block_id = place.block and result.commit_sha = place.commit
			union all
			select result.id from unnest($5::text[], $6::timestamptz[]) as tie (block, at)
			join check_results result on result.check_artifact_id = $1::uuid and result.check_block_id = tie.block
				and coalesce(result.recorded_at, result.created_at) = tie.at
		) named
		union
		select replaced.earlier_result_id from wanted
		join check_result_supersessions replaced on replaced.later_result_id = wanted.id
	)
	` + core.CheckResultSelectWithoutObserved + `
	where check_results.id in (select wanted.id from wanted)
	order by check_block_id, coalesce(check_results.recorded_at, check_results.created_at) desc, check_results.id desc`

func (read lineRead) load(ctx context.Context, want wantedResults) (map[string][]displaymodel.CheckResult, error) {
	pool := read.server.Deps.Store.Pool
	results, err := queryCheckResults(ctx, pool, read.artifact, wantedResultsSQL, want.ids, want.blocks, want.commits, want.tiedBlocks, want.tiedAt)
	if err != nil {
		return nil, err
	}
	retracted, err := LoadCheckResultRetractions(ctx, pool, read.artifact)
	if err != nil {
		return nil, err
	}
	for _, loaded := range results {
		for index := range loaded {
			if retraction, held := retracted[loaded[index].ID]; held {
				loaded[index].Retracted = &retraction
			}
		}
	}
	return results, nil
}

func (read lineRead) fill(ctx context.Context, want wantedResults) error {
	results, err := read.load(ctx, want)
	if err != nil {
		return err
	}
	for index := range read.checks {
		read.checks[index].Results = results[read.checks[index].BlockID]
	}
	return nil
}

func (read lineRead) wordsAhead(ctx context.Context, reader *ComparisonReader) error {
	var blocks []string
	var versions []int32
	asked := map[checkWordsKey]bool{}
	add := func(block string, version int) {
		if key := (checkWordsKey{read.artifact, block, version}); version > 0 && !asked[key] {
			asked[key] = true
			blocks, versions = append(blocks, block), append(versions, int32(version))
		}
	}
	for _, check := range read.checks {
		for _, group := range read.groups[check.BlockID] {
			if group.version != check.Version && group.sha256 != check.SHA256 {
				add(check.BlockID, check.Version)
				add(check.BlockID, group.version)
			}
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	return reader.words.readAhead(ctx, read.server.Deps.Store.Pool, read.artifact, blocks, versions)
}

// choose names the results that decide each line, and repeats where GitHub's answer to one check
// moved what an earlier one was compared with.
func (read lineRead) choose(ctx context.Context, reader *ComparisonReader) (wantedResults, error) {
	linked, err := read.linkedOnBranches(ctx)
	if err != nil {
		return wantedResults{}, err
	}
	for {
		generation := reader.Fills.Generation
		want, err := read.chooseOnce(ctx, reader, linked)
		if err != nil || generation == reader.Fills.Generation {
			return want, err
		}
	}
}

func (read lineRead) chooseOnce(ctx context.Context, reader *ComparisonReader, linked map[string][]displaymodel.CheckResult) (wantedResults, error) {
	var want wantedResults
	compared := make([]comparison, len(read.checks))
	for index, check := range read.checks {
		compared[index] = reader.comparedWith(ctx, check)
	}
	reader.branchesAhead(ctx, read, compared)
	for index, check := range read.checks {
		groups := read.groups[check.BlockID]
		if len(groups) == 0 {
			continue
		}
		want.addNewest(groups, func(group resultGroup) bool { return read.seen(group.issue) })
		ordinary := func(group resultGroup) bool { return !group.ciAbsent }
		if docs.CarriesCICheck(docs.CheckAttributesOfBlock(check)) {
			want.addNewest(groups, ordinary)
		}
		if check.When == docs.CheckWhenBeforeMerge {
			commits, err := reader.judgedCommits(ctx, check, compared[index], ValidCICheck(check, slices.ContainsFunc(groups, ordinary)))
			if err != nil {
				return wantedResults{}, err
			}
			want.addAt(check.BlockID, commits...)
			if err := read.addUnplacedPass(ctx, reader, &want, check, compared[index]); err != nil {
				return wantedResults{}, err
			}
			continue
		}
		if compared[index].live {
			if compared[index].deploy != nil {
				want.addAt(check.BlockID, compared[index].deploy.Commit)
			}
			continue
		}
		if _, decided := standsWithoutResults(compared[index]); decided {
			continue
		}
		standing, err := read.newestStanding(ctx, reader, check, linked[check.BlockID])
		if err != nil {
			return wantedResults{}, err
		}
		for _, result := range standing {
			want.addAt(check.BlockID, result.CommitSHA)
			want.tiedBlocks, want.tiedAt = append(want.tiedBlocks, check.BlockID), append(want.tiedAt, result.OrderTime())
		}
	}
	return want, nil
}

func (read lineRead) linkedOnBranches(ctx context.Context) (map[string][]displaymodel.CheckResult, error) {
	var want wantedResults
	for _, check := range read.checks {
		if check.When == docs.CheckWhenBeforeMerge {
			continue
		}
		for _, group := range read.groups[check.BlockID] {
			if group.linked || group.ciAbsent {
				want.ids = append(want.ids, group.newestID)
			}
		}
	}
	if len(want.ids) == 0 {
		return nil, nil
	}
	return read.load(ctx, want)
}

func (c *ComparisonReader) judgedCommits(ctx context.Context, check displaymodel.CheckBlock, compared comparison, ofCI bool) ([]string, error) {
	var commits []string
	for _, subject := range compared.subjects {
		commits = append(commits, subject.basis.Commit)
	}
	if c.at != NoCommitNamed {
		commits = append(commits, c.at)
		if ofCI {
			heads, err := c.attributedHeads(ctx, check.IssueKey)
			if err != nil {
				return nil, err
			}
			for _, head := range heads {
				commits = append(commits, head.HeadSHA)
			}
		}
	}
	slices.Sort(commits)
	return slices.Compact(commits), nil
}

// addUnplacedPass adds one pass whose commit nobody could place: one turns a check's no into unknown.
func (read lineRead) addUnplacedPass(ctx context.Context, reader *ComparisonReader, want *wantedResults, check displaymodel.CheckBlock, compared comparison) error {
	for _, group := range read.groups[check.BlockID] {
		if !group.passed || group.ciAbsent || group.retracted {
			continue
		}
		result := group.newest()
		if reader.commitStands(ctx, check, compared, result).Answer != model.CommitUnknown {
			continue
		}
		moved, err := reader.words.checkWordsMoved(ctx, read.server.Deps.Store.Pool, &check, &result)
		if err != nil {
			return err
		}
		if !moved {
			want.ids = append(want.ids, group.newestID)
			return nil
		}
	}
	return nil
}

// newestStanding gives the newest result of a check compared with a branch that stands or that
// nobody could place: of every result, and of those that the reader sees. It judges the groups from
// the newest on, twice as many each time, and no group older than the one that decides.
func (read lineRead) newestStanding(ctx context.Context, reader *ComparisonReader, check displaymodel.CheckBlock, linked []displaymodel.CheckResult) ([]displaymodel.CheckResult, error) {
	var plain []displaymodel.CheckResult
	for _, group := range read.groups[check.BlockID] {
		if !group.retracted && !group.linked && !group.ciAbsent {
			plain = append(plain, group.newest())
		}
	}
	for span := 1; ; span *= 2 {
		judged := min(span, len(plain))
		check.Results = newestResultsFirst(slices.Concat(linked, plain[:judged]))
		if _, err := reader.Answer(ctx, &check); err != nil {
			return nil, err
		}
		shown, _ := shownResults(ctx, check.Results)
		var standing []displaymodel.CheckResult
		decided := true
		for _, results := range [][]displaymodel.CheckResult{check.Results, shown} {
			first := standingBranchResults(results)
			if len(first) != 0 {
				standing = append(standing, first[0])
			}
			if judged < len(plain) && (len(first) == 0 || newerResultFirst(first[0], plain[judged-1]) > 0) {
				decided = false
			}
		}
		if decided {
			return standing, nil
		}
	}
}

// branchesAhead reads in two statements what the store holds of each commit that a check compared
// with its repository's branch has results at: whether the branch carries it, and whether it holds
// the merge.
func (c *ComparisonReader) branchesAhead(ctx context.Context, read lineRead, compared []comparison) {
	var places, pairs [][3]string
	for index, check := range read.checks {
		own, at := c.repos[check.IssueKey], compared[index]
		if c.at != NoCommitNamed || check.When == docs.CheckWhenBeforeMerge || at.live || own.Repo == nil || len(at.bases) != 1 || at.bases[0].Repo != "" {
			continue
		}
		for _, group := range read.groups[check.BlockID] {
			if group.commitRepo != nil || group.retracted {
				continue
			}
			place := [3]string{*own.Repo, at.bases[0].Branch, group.commit}
			if _, held := c.Commits[place]; !held && !slices.Contains(places, place) {
				places = append(places, place)
			}
			pair := [3]string{strings.ToLower(*own.Repo), group.commit, at.branchMerge.commit}
			if _, held := c.HoldAnswers[pair]; !held && at.branchMerge.state == mergeHeld && !slices.Contains(pairs, pair) {
				pairs = append(pairs, pair)
			}
		}
	}
	pool := c.server.Deps.Store.Pool
	if len(places) != 0 {
		standing, err := delivery.StandingBranchCommits(ctx, pool, places, c.Answers, Of(c.server).ResultsNow())
		if err != nil {
			slog.Warn("dispatch: read the stored branches of the results' commits", apirefusal.LogFields(err)...)
		}
		for place, commit := range standing {
			c.Commits[place] = core.ComparedBranchCommit{Answer: commit.Answer, Stored: commit.Stored}
		}
	}
	if len(pairs) != 0 {
		stored, err := delivery.StoredHolds(ctx, pool, pairs)
		if err != nil {
			slog.Warn("dispatch: read which of the results' commits hold the merge", apirefusal.LogFields(err)...)
		}
		for pair, answer := range stored {
			c.HoldAnswers[pair] = core.HoldRead{Answer: answer}
		}
	}
}
