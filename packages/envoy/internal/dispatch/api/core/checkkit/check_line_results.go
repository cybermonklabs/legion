package checkkit

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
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

// resultGroup is the results of one check that one commit and one wording of the check place alike,
// as its newest result: by the time it was recorded, and in a second row with no count where
// another was created last. A result that replaces another, is replaced or stands in for an absent
// CI job is a group alone: its own fields decide whether it counts.
type resultGroup struct {
	issue, checkIssue, commit string
	commitRepo                *string
	version                   int
	sha256                    string
	passed, retracted         bool
	ciAbsent, linked          bool
	count                     int
	id                        string
	createdAt, orderedAt      time.Time
}

const resultGroupsSQL = `
	select check_block_id, issue_key, check_issue_key, commit_sha, commit_repo, check_version, check_sha256,
		passed, retracted, ci_absent, linked, case when recorded_last = 1 then held else 0 end, id::text, created_at, ordered_at
	from (
		select results.*, count(*) over alike as held,
			row_number() over (alike order by ordered_at desc, id desc) as recorded_last,
			row_number() over (alike order by created_at desc, ordered_at desc, id desc) as created_last
		from (
			select result.id, result.check_block_id, result.issue_key, result.check_issue_key, result.commit_sha, result.commit_repo,
				result.check_version, result.check_sha256, result.verdict = 'pass' as passed, result.ci_absent, result.created_at,
				coalesce(result.recorded_at, result.created_at) as ordered_at,
				exists (select 1 from check_result_retractions where result_id = result.id) as retracted,
				exists (select 1 from check_result_supersessions where later_result_id = result.id)
					or exists (select 1 from check_result_supersessions where earlier_result_id = result.id) as linked
			from check_results result
			where result.check_artifact_id = $1::uuid and result.check_block_id = any($2::text[])
		) results
		window alike as (partition by check_block_id, issue_key, check_issue_key, commit_sha, commit_repo, check_version, check_sha256,
			passed, retracted, ci_absent, linked, case when linked or ci_absent then id end)
	) ranked
	where recorded_last = 1 or created_last = 1
	order by check_block_id, ordered_at desc, id desc`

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
			&group.passed, &group.retracted, &group.ciAbsent, &group.linked, &group.count, &group.id, &group.createdAt, &group.orderedAt}, func() error {
			groups[block] = append(groups[block], group)
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("read how the results of document %s are placed: %w", artifactID, err)
	}
	return groups, nil
}

func (group resultGroup) result() displaymodel.CheckResult {
	result := displaymodel.CheckResult{
		ID: group.id, IssueKey: group.issue, CheckIssueKey: group.checkIssue, CommitSHA: group.commit, CommitRepo: group.commitRepo,
		CheckVersion: group.version, CheckSHA256: group.sha256, Verdict: "fail", CIAbsent: group.ciAbsent, CreatedAt: group.createdAt, RecordedAt: group.orderedAt,
	}
	if group.passed {
		result.Verdict = "pass"
	}
	if group.retracted {
		result.Retracted = &model.CheckResultRetracted{}
	}
	return result
}

// loadedWhole says whether what group gives of its one result is too little to judge it: whether a
// result for an absent CI job counts rests on who recorded it, and one that replaces another moves
// how a check compared with a branch stands.
func (group resultGroup) loadedWhole(check displaymodel.CheckBlock) bool {
	return group.ciAbsent || group.linked && check.When != docs.CheckWhenBeforeMerge
}

// wantedResults are the results to load: those of ids, those of blocks[i] at commits[i], and those
// of tiedBlocks[i] recorded at tiedAt[i].
type wantedResults struct {
	ids, blocks, commits, tiedBlocks []string
	tiedAt                           []time.Time
}

func (want *wantedResults) addNewest(groups []resultGroup, of func(resultGroup) bool) {
	if index := slices.IndexFunc(groups, of); index >= 0 {
		want.ids = append(want.ids, groups[index].id)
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

// choose names the results that decide each line and those that it shows, and repeats where GitHub's
// answer to one check moved what an earlier one was compared with.
func (read lineRead) choose(ctx context.Context, reader *ComparisonReader) (wantedResults, error) {
	var whole wantedResults
	for _, check := range read.checks {
		for _, group := range read.groups[check.BlockID] {
			if group.loadedWhole(check) {
				whole.ids = append(whole.ids, group.id)
			}
		}
	}
	var loaded map[string][]displaymodel.CheckResult
	if len(whole.ids) != 0 {
		var err error
		if loaded, err = read.load(ctx, whole); err != nil {
			return wantedResults{}, err
		}
	}
	for {
		generation := reader.Fills.Generation
		want, err := read.chooseOnce(ctx, reader, loaded)
		if err != nil || generation == reader.Fills.Generation {
			want.ids = append(want.ids, whole.ids...)
			return want, err
		}
	}
}

// chooseOnce judges one result of each group, which stands for the others. It names no result for an
// absent CI job: the evidence of its commit, which the last read of the line has, decides whether it
// counts, so choose names each of them.
func (read lineRead) chooseOnce(ctx context.Context, reader *ComparisonReader, loaded map[string][]displaymodel.CheckResult) (wantedResults, error) {
	var want wantedResults
	judged, compared := slices.Clone(read.checks), make([]comparison, len(read.checks))
	for index, check := range judged {
		compared[index] = reader.comparedWith(ctx, check)
	}
	reader.branchesAhead(ctx, read, compared)
	for index := range judged {
		check, groups := &judged[index], read.groups[judged[index].BlockID]
		if len(groups) == 0 {
			continue
		}
		ordinary := func(group resultGroup) bool { return !group.ciAbsent }
		if docs.CarriesCICheck(docs.CheckAttributesOfBlock(*check)) {
			want.addNewest(groups, ordinary)
		}
		if check.When == docs.CheckWhenBeforeMerge {
			commits, err := reader.judgedCommits(ctx, *check, compared[index], ValidCICheck(*check, slices.ContainsFunc(groups, ordinary)))
			if err != nil {
				return wantedResults{}, err
			}
			want.addAt(check.BlockID, commits...)
		}
		check.Results = slices.Clone(loaded[check.BlockID])
		for _, group := range groups {
			if !group.loadedWhole(*check) {
				check.Results = append(check.Results, group.result())
			}
		}
		check.Results = newestResultsFirst(check.Results)
		var err error
		if compared[index], err = reader.Answer(ctx, check); err != nil {
			return wantedResults{}, err
		}
		want.addDeciding(*check, compared[index])
		check.Results, _ = shownResults(ctx, check.Results)
		want.addDeciding(*check, compared[index])
	}
	if reader.at == NoCommitNamed {
		reader.recordedBasesAhead(ctx, judged)
	}
	for index := range judged {
		check := &judged[index]
		if len(check.Results) == 0 {
			continue
		}
		if reader.at == NoCommitNamed && check.When == CheckWhenAfterMerge {
			reader.placeAfterMergeResults(ctx, check)
		}
		want.ids = append(want.ids, check.Results[0].ID)
		want.ids = append(want.ids, newestOfEachKind(slices.DeleteFunc(check.Results, func(result displaymodel.CheckResult) bool { return result.CIAbsent }))...)
	}
	return want, nil
}

// addDeciding adds the results that pass_stands of check rests on, of the results that check holds.
// Before a merge those are at the commits that the check is judged at, which the caller adds, and
// one pass whose commit nobody could place, which turns a no into unknown.
func (want *wantedResults) addDeciding(check displaymodel.CheckBlock, compared comparison) {
	if check.When == docs.CheckWhenBeforeMerge {
		if index := slices.IndexFunc(check.Results, func(result displaymodel.CheckResult) bool {
			return result.Verdict == "pass" && !result.CIAbsent && StandingCommit(result) == model.CommitUnknown
		}); index >= 0 {
			want.ids = append(want.ids, check.Results[index].ID)
		}
		return
	}
	if compared.live {
		if compared.deploy != nil {
			want.addAt(check.BlockID, compared.deploy.Commit)
		}
		return
	}
	if _, decided := standsWithoutResults(compared); decided {
		return
	}
	if standing := standingBranchResults(check.Results); len(standing) != 0 {
		want.addAt(check.BlockID, standing[0].CommitSHA)
		want.tiedBlocks, want.tiedAt = append(want.tiedBlocks, check.BlockID), append(want.tiedAt, standing[0].OrderTime())
	}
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

// branchesAhead reads in two statements what the store holds of each commit that a check compared
// with a branch has results at: whether the branch carries it, and whether it holds the merge.
func (c *ComparisonReader) branchesAhead(ctx context.Context, read lineRead, compared []comparison) {
	if c.at != NoCommitNamed {
		return
	}
	var ahead storedAhead
	for index, check := range read.checks {
		at := compared[index]
		if check.When == docs.CheckWhenBeforeMerge || at.reason != "" || at.mergeUnread != "" {
			continue
		}
		for _, group := range read.groups[check.BlockID] {
			repo, on := c.branchOfResult(ctx, check, at, group.commitRepo)
			if repo != "" && len(on.bases) != 0 {
				merge := ""
				if on.branchMerge.state == mergeHeld {
					merge = on.branchMerge.commit
				}
				ahead.add(repo, on.bases[0].Branch, group.commit, merge)
			}
		}
	}
	c.readStored(ctx, ahead)
}

// branchOfResult gives the repository and the comparison by which onNamedBranch places a result of
// check whose row names commitRepo.
func (c *ComparisonReader) branchOfResult(ctx context.Context, check displaymodel.CheckBlock, compared comparison, commitRepo *string) (string, comparison) {
	if owner := c.commitRepositoryOf(ctx, check.IssueKey, commitRepo); owner.linked != "" {
		return owner.linked, c.linkedBranchBases(ctx, check, owner.linked)
	}
	if own, answered := c.RepositoryOf(ctx, check.IssueKey); answered && own != nil {
		return *own, compared
	}
	return "", compared
}

// recordedBasesAhead reads in two statements what the store holds of each result after a merge that
// placeAfterMergeResults asks about, at the branches that the issue's pull requests merged into.
func (c *ComparisonReader) recordedBasesAhead(ctx context.Context, checks []displaymodel.CheckBlock) {
	var ahead storedAhead
	for _, check := range checks {
		if check.When != CheckWhenAfterMerge {
			continue
		}
		for _, result := range check.Results {
			if result.CommitStands.Answer == model.CommitAtBasis {
				continue
			}
			owner := c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo)
			repo := cmp.Or(owner.linked, check.Repo)
			selection := c.afterMerges[[2]string{check.IssueKey, mergeRepoKey(repo, owner.linked != "")}]
			for _, base := range selection.recorded {
				if base.ExactOnly {
					continue
				}
				ahead.add(repo, base.Branch, result.CommitSHA, base.Commit)
				if selection.merge.state == mergeAbsent {
					ahead.add(repo, selection.branch, result.CommitSHA, "")
				}
			}
		}
	}
	c.readStored(ctx, ahead)
}

// storedAhead is what to read of the store before the results are placed one by one: of each
// {repository, branch, commit} of places whether the branch carries the commit, and of each
// {repository, commit, merge} of pairs whether the commit holds the merge.
type storedAhead struct {
	places, pairs map[[3]string]struct{}
}

func (ahead *storedAhead) add(repo, branch, commit, merge string) {
	if ahead.places == nil {
		ahead.places, ahead.pairs = map[[3]string]struct{}{}, map[[3]string]struct{}{}
	}
	ahead.places[[3]string{repo, branch, commit}] = struct{}{}
	if merge != "" {
		ahead.pairs[[3]string{strings.ToLower(repo), commit, merge}] = struct{}{}
	}
}

func (c *ComparisonReader) readStored(ctx context.Context, ahead storedAhead) {
	maps.DeleteFunc(ahead.places, func(place [3]string, _ struct{}) bool { _, held := c.Commits[place]; return held })
	maps.DeleteFunc(ahead.pairs, func(pair [3]string, _ struct{}) bool { _, held := c.HoldAnswers[pair]; return held })
	pool := c.server.Deps.Store.Pool
	if len(ahead.places) != 0 {
		standing, err := delivery.StandingBranchCommits(ctx, pool, slices.Collect(maps.Keys(ahead.places)), c.Answers, Of(c.server).ResultsNow())
		if err != nil {
			slog.Warn("dispatch: read the stored branches of the results' commits", apirefusal.LogFields(err)...)
		}
		for place, commit := range standing {
			c.Commits[place] = core.ComparedBranchCommit{Answer: commit.Answer, Stored: commit.Stored}
		}
	}
	if len(ahead.pairs) != 0 {
		stored, err := delivery.StoredHolds(ctx, pool, slices.Collect(maps.Keys(ahead.pairs)))
		if err != nil {
			slog.Warn("dispatch: read which of the results' commits hold the merge", apirefusal.LogFields(err)...)
		}
		for pair, answer := range stored {
			c.HoldAnswers[pair] = core.HoldRead{Answer: answer}
		}
	}
}
