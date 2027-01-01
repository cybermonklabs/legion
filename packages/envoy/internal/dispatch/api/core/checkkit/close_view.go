package checkkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type CloseInputsRow struct {
	Artifact                            string   `json:"-" dispatch:"private"`
	Attesters                           string   `json:"-" dispatch:"private"`
	ApprovedVersion                     int      `json:"-" dispatch:"private"`
	ApprovalRequired                    bool     `json:"-" dispatch:"private"`
	Version, Update                     string   `json:"-" dispatch:"private"`
	Results, Retractions, Supersessions []string `json:"-" dispatch:"private"`
}

func (r *CloseInputsRow) Targets() []any {
	return []any{&r.Artifact, &r.ApprovedVersion, &r.ApprovalRequired, &r.Version, &r.Update, &r.Results, &r.Retractions, &r.Supersessions, &r.Attesters}
}

func CloseInputsSQL(verified string) string {
	current := `(not ` + verified + `::boolean or coalesce(approval.version, 0) = 0)`
	return `select coalesce(document.id::text, ''), coalesce(approval.version, 0), coalesce(approval.required, false),
			coalesce(held.version, ''), coalesce(held.edit, ''),
			coalesce(held.results, '{}'), coalesce(held.retractions, '{}'), coalesce(held.supersessions, '{}'),
			` + closeAttesterInputsSQL("document.id") + `
		from (values (1)) seed (one)
		left join lateral (` + documentkit.VerificationDocumentSQL("artifacts.id", "$1", "''") + `) document (id) on true
		left join lateral (` + verificationApprovalSQL("document.id") + `) approval (version, required) on document.id is not null
		left join lateral (
			select case when ` + current + ` then coalesce(
			         (select id::text from artifact_versions where artifact_id = document.id order by number desc limit 1), '') else '' end,
			       case when ` + current + ` then coalesce((select version::text || ':' || xmin::text from doc_updates
			                 where artifact_id = document.id order by version desc limit 1), '') else '' end,
			       coalesce(array_agg(result.id::text order by result.id), '{}'),
			       coalesce(array_agg(retraction.result_id::text order by result.id)
			         filter (where retraction.result_id is not null), '{}'),
			       coalesce(array_agg(supersession.later_result_id::text order by result.id)
			         filter (where supersession.later_result_id is not null), '{}')
			  from check_results result
			  left join check_result_retractions retraction on retraction.result_id = result.id
			  left join check_result_supersessions supersession on supersession.later_result_id = result.id
			 where result.check_artifact_id = document.id
		) held (version, edit, results, retractions, supersessions) on document.id is not null`
}

func closeAttesterInputsSQL(artifact string) string {
	return `coalesce((select jsonb_agg(jsonb_build_array(subject.issue,
			` + workflowstore.PlanTuplesOf("subject.issue") + `,
			` + workflowstore.RunTuplesOf("subject.issue") + `,
			(select coalesce(jsonb_agg(jsonb_build_array(holder.role, holder.session, holder.claim, holder.works_step,
				holder.recorded_at, holder.daemon_proven) order by holder.role, holder.session), '[]'::jsonb)
				from issue_role_session_holders holder where holder.issue_key = subject.issue)
		) order by subject.issue)::text
		from (select distinct result.issue_key as issue from check_results result
			where result.check_artifact_id = ` + artifact + ` and result.ci_absent) subject), '[]')`
}

type CloseRemote struct {
	holds            map[[3]string]core.HoldRead
	exact            map[[3]string]delivery.BranchAnswer
	unstoredBranches map[[3]string]delivery.BranchAnswer
	defaults         map[string]core.DefaultBranchAnswer
	predicates       map[[2]string]PredicateAnswer
	unstored         map[[2]string]bool
	refreshed        map[MergeRow]bool
	unstoredMerges   map[MergeRow]bool
	runs             map[ciHeadKey]CiListing
	records          map[ciRecordKey]ciRecordAnswer
	branchRows       map[delivery.CloseBranchQuery]bool
	observed         map[delivery.CloseBranchQuery]delivery.BranchAnswer
	holdRows         map[[3]string]delivery.HoldAnswer
	StorageOnly      bool `json:"-" dispatch:"private"`
}

func (read *CloseCheckRead) Remote(ctx context.Context) *CloseRemote {
	live := read.Run.Live
	request := live.RequestOf(ctx)
	settled, unstored := request.mergeOutcomes()
	return &CloseRemote{
		holds: maps.Clone(read.Copies.Holds), exact: maps.Clone(read.Copies.Exact), unstoredBranches: maps.Clone(read.Copies.Branches),
		defaults: maps.Clone(read.Copies.Defaults), predicates: maps.Clone(live.Predicates), unstored: maps.Clone(live.Unstored),
		refreshed: settled, unstoredMerges: unstored, runs: maps.Clone(request.runs), records: maps.Clone(request.records),
		branchRows: maps.Clone(live.branchRows), observed: maps.Clone(live.Observed), holdRows: maps.Clone(live.holdRows),
	}
}

type CloseCI struct {
	Words    LineWords                                 `json:"-" dispatch:"private"`
	Event    bool                                      `json:"-" dispatch:"private"`
	Bucket   bool                                      `json:"-" dispatch:"private"`
	Dispatch cievents.DispatchChecks                   `json:"-" dispatch:"private"`
	Records  cievents.HeadRecords                      `json:"-" dispatch:"private"`
	Maps     []byte                                    `json:"-" dispatch:"private"`
	MapRepos map[string]bool                           `json:"-" dispatch:"private"`
	Formers  map[checkStateOpenPull][]checkStateFormer `json:"-" dispatch:"private"`
	Marks    map[ciFallbackAsk][]ciFallbackMark        `json:"-" dispatch:"private"`
}

type CloseRequestedHead struct {
	Row        MergeRow `json:"-" dispatch:"private"`
	Sha, State string   `json:"-" dispatch:"private"`
}

func CloseRequestedHeadOf(head delivery.AttributedHead) CloseRequestedHead {
	state := "merged"
	if head.Open {
		state = "open"
	}
	return CloseRequestedHead{Row: MergeRowOf(head.RowRepo(), head.Number), Sha: head.HeadSHA, State: state}
}

func CloseFallbackAsks(blocks []displaymodel.CheckBlock, keys CloseKeySet) []ciFallbackAsk {
	seen := make(map[ciFallbackAsk]bool)
	var asks []ciFallbackAsk
	add := func(ask ciFallbackAsk) {
		if !seen[ask] {
			seen[ask] = true
			asks = append(asks, ask)
		}
	}
	for _, block := range blocks {
		for _, result := range block.Results {
			if result.CIAbsent && result.CommitRepo != nil {
				add(ciFallbackAsk{key: ciSupersessionKey{block.ArtifactID, block.BlockID, strings.ToLower(*result.CommitRepo), result.CommitSHA}, version: block.Version})
			}
		}
	}
	for ask := range keys.ciAsks {
		add(ask)
	}
	return asks
}

func CloseFormersSQL(repos, numbers, branches, rowRepos string) string {
	pulls := `(select head->>'Repo', (head->>'Number')::int,
				case when coalesce((head->>'InRepo')::boolean, false) then coalesce(head->>'HeadRef', '') else '' end,
				coalesce(nullif(head->>'PullRepo', ''), head->>'Repo')
			from jsonb_array_elements(facts.heads) head
			where coalesce((head->>'Open')::boolean, false)
			union
			select * from unnest(` + repos + `::text[], ` + numbers + `::int[], ` + branches + `::text[], ` + rowRepos + `::text[]))`
	return `select jsonb_build_object(
			'pulls', coalesce((select jsonb_agg(jsonb_build_array(pull.repo, pull.number, pull.branch, pull.row_repo))
				from ` + pulls + ` as pull (repo, number, branch, row_repo)), '[]'::jsonb),
			'formers', coalesce((select jsonb_agg(jsonb_build_array(former.repo, former.number, former.head_sha, former.branch, former.row_repo))
				from (` + formerHeadsSQL(pulls) + `) former (repo, number, head_sha, branch, row_repo)), '[]'::jsonb))`
}

func UnmarshalTuple(raw json.RawMessage, targets ...any) error {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	if len(items) != len(targets) {
		return fmt.Errorf("a tuple of %d values, want %d", len(items), len(targets))
	}
	for index, item := range items {
		if err := json.Unmarshal(item, targets[index]); err != nil {
			return err
		}
	}
	return nil
}

func CloseFormersOf(raw []byte) (map[checkStateOpenPull][]checkStateFormer, error) {
	var value struct {
		Pulls   []json.RawMessage `json:"pulls"`
		Formers []json.RawMessage `json:"formers"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
	}
	formers := make(map[checkStateOpenPull][]checkStateFormer, len(value.Pulls))
	for _, tuple := range value.Pulls {
		var pull checkStateOpenPull
		if err := UnmarshalTuple(tuple, &pull.Repo, &pull.Number, &pull.Branch, &pull.RowRepo); err != nil {
			return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
		}
		if _, held := formers[pull]; !held {
			formers[pull] = nil
		}
	}
	for _, tuple := range value.Formers {
		var former checkStateFormer
		if err := UnmarshalTuple(tuple, &former.pull.Repo, &former.pull.Number, &former.head, &former.pull.Branch, &former.pull.RowRepo); err != nil {
			return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
		}
		formers[former.pull] = append(formers[former.pull], former)
	}
	return formers, nil
}

func (s *Server) CloseCIWords(keys []string, serving *bool) (LineWords, bool, error) {
	if !s.Deps.StagedCI {
		return lineWordsFor(keys, s.Deps.Origins), true, nil
	}
	if serving == nil {
		return LineWords{}, false, errors.New("read the CI serving mode: no serving row")
	}
	return lineWordsFor(keys, s.Deps.Origins), *serving, nil
}

type ViewFacts struct {
	Issue           string                                                 `json:"-" dispatch:"private"`
	Now             time.Time                                              `json:"-" dispatch:"private"`
	DiscoversForAPI bool                                                   `json:"-" dispatch:"private"`
	Proposed        bool                                                   `json:"-" dispatch:"private"`
	Facts           delivery.CloseFacts                                    `json:"-" dispatch:"private"`
	Asked           CloseKeySet                                            `json:"-" dispatch:"private"`
	Ci              *CloseCI                                               `json:"-" dispatch:"private"`
	Words           CheckWordsMemo                                         `json:"-" dispatch:"private"`
	Containing      map[[2]string][]workflowstore.ContainingMerge          `json:"-" dispatch:"private"`
	DeploysForAPI   map[string]CurrentDeploysAnswer                        `json:"-" dispatch:"private"`
	Remote          *CloseRemote                                           `json:"-" dispatch:"private"`
	Requested       *CloseRequested                                        `json:"-" dispatch:"private"`
	Predicates      map[delivery.CloseHeadQuery]delivery.CloseHeadFact     `json:"-" dispatch:"private"`
	Branches        map[delivery.CloseBranchQuery]delivery.CloseBranchFact `json:"-" dispatch:"private"`
	Linked          map[string][]delivery.MergedPullRequest                `json:"-" dispatch:"private"`
	LandingsForAPI  map[[2]string][]delivery.MergedPullRequest             `json:"-" dispatch:"private"`
	Merged          map[MergeRow]delivery.MergedPullRequest                `json:"-" dispatch:"private"`
	HoldsForAPI     map[[3]string]delivery.CloseHoldFact                   `json:"-" dispatch:"private"`
	Contained       map[string][]delivery.ContainmentIndex                 `json:"-" dispatch:"private"`
	Misses          CloseMisses                                            `json:"-" dispatch:"private"`
	Unstored        CloseMisses                                            `json:"-" dispatch:"private"`
}

func (f *ViewFacts) closingIssue(issue string) bool {
	if issue != f.Issue {
		f.Misses.Other = true
		return false
	}
	return true
}

func (f *ViewFacts) Discovers() bool {
	return f.DiscoversForAPI
}

func (f *ViewFacts) Prepare(context.Context, []displaymodel.CheckBlock) bool {
	return false
}

func (f *ViewFacts) KeepFetched(context.Context) {}

func (f *ViewFacts) Heads(_ context.Context, issue string) ([]delivery.AttributedHead, error) {
	if !f.closingIssue(issue) {
		return nil, ErrCloseFactMissing
	}
	return slices.Clone(f.Facts.Heads), nil
}

func (f *ViewFacts) NewestHead(context.Context, string) (delivery.NewestHead, bool, error) {
	f.Misses.Other = true
	return delivery.NewestHead{}, false, ErrCloseFactMissing
}

func (f *ViewFacts) Predicate(_ context.Context, repo, sha, issue string) PredicateAnswer {
	if !f.closingIssue(issue) {
		return PredicateAnswer{failed: true}
	}
	key := delivery.CloseHeadQuery{Repo: strings.ToLower(repo), Commit: sha}
	fact, held := f.Predicates[key]
	switch {
	case !held:
		f.Misses.Keys.head(repo, sha)
		return PredicateAnswer{failed: true}
	case fact.Stored && !fact.Unattributed:
		return PredicateAnswer{learned: true}
	}
	pair := [2]string{key.Repo, sha}
	if fact.Unattributed {
		if f.Remote.unstored[pair] {
			f.Unstored.Predicates = append(f.Unstored.Predicates, delivery.CloseHeadQuery{Repo: repo, Commit: sha})
		}
		return PredicateAnswer{failed: true}
	}
	if f.Requested != nil {
		if answer, held := f.Requested.Predicates[pair]; held {
			f.Unstored.Predicates = append(f.Unstored.Predicates, delivery.CloseHeadQuery{Repo: repo, Commit: sha})
			return answer
		}
	}
	live, read := f.Remote.predicates[pair]
	switch {
	case read && live.failed:
		return PredicateAnswer{failed: true}
	case f.Remote.unstored[pair]:
		f.Unstored.Predicates = append(f.Unstored.Predicates, delivery.CloseHeadQuery{Repo: repo, Commit: sha})
		return PredicateAnswer{failed: f.Proposed && !f.Remote.StorageOnly}
	case read:
		return PredicateAnswer{}
	}
	return PredicateAnswer{failed: true}
}

func (f *ViewFacts) IssueRepository(ctx context.Context, issue string) core.RepositoryAnswer {
	if !f.closingIssue(issue) {
		return core.RepositoryAnswer{}
	}
	scan := core.RepoScan{Resolved: f.Facts.Repo, TooDeep: f.Facts.RepoTooDeep}
	return scan.Answer(ctx, issue)
}

func (f *ViewFacts) OnBranch(_ context.Context, repo, branch, sha string) delivery.BranchAnswer {
	key := delivery.CloseBranchQuery{Repo: strings.ToLower(repo), Branch: branch, Commit: sha}
	fact, held := f.Branches[key]
	if !held {
		f.Misses.Keys.branch(repo, branch, sha)
		return delivery.BranchUnknown
	}
	if before, observed := f.Remote.observed[key]; observed && f.Remote.branchRows[key] && fact.Answer(f.Now) != before {
		f.Misses.Branches = append(f.Misses.Branches, key)
		return delivery.BranchUnknown
	}
	if answer := fact.Answer(f.Now); answer != delivery.BranchUnknown {
		return answer
	}
	if f.Requested != nil {
		if answer, held := f.Requested.Branches[key]; held {
			return answer
		}
	}
	if answer, held := f.Remote.unstoredBranches[[3]string{key.Repo, branch, sha}]; held {
		return answer
	}
	if _, observed := f.Remote.observed[key]; observed && (f.Remote.branchRows[key] || fact.OnBranch == nil) {
		f.Unstored.Branches = append(f.Unstored.Branches, key)
	} else {
		f.Misses.Branches = append(f.Misses.Branches, key)
	}
	return delivery.BranchUnknown
}

func (f *ViewFacts) ExactOnBranch(_ context.Context, repo, branch, sha string) delivery.BranchAnswer {
	key := [3]string{repo, branch, sha}
	if answer, held := f.Remote.exact[key]; held {
		return answer
	}
	f.Misses.Exact = append(f.Misses.Exact, key)
	return delivery.BranchUnknown
}

func (f *ViewFacts) PrefetchDefaultBranch(context.Context, displaymodel.CheckBlock, comparison) {}

func (f *ViewFacts) Merges(_ context.Context, issue string) ([]delivery.MergedPullRequest, error) {
	if !f.closingIssue(issue) {
		return nil, ErrCloseFactMissing
	}
	return slices.Clone(f.Facts.Merges), nil
}

func (f *ViewFacts) MergesIn(_ context.Context, issue, repo string) ([]delivery.MergedPullRequest, error) {
	if !f.closingIssue(issue) {
		return nil, ErrCloseFactMissing
	}
	return slices.Clone(f.Linked[strings.ToLower(repo)]), nil
}

func (f *ViewFacts) LinkedRepositories(_ context.Context, issue string) ([]LinkedRepository, error) {
	if !f.closingIssue(issue) {
		return nil, ErrCloseFactMissing
	}
	links := make([]LinkedRepository, 0, len(f.Facts.Linked))
	for _, entry := range f.Facts.Linked {
		if len(entry.Pulls) > 0 {
			links = append(links, LinkedRepository{Repo: entry.Repo})
		}
	}
	return links, nil
}

func (f *ViewFacts) Landings(_ context.Context, repo, branch string) ([]delivery.MergedPullRequest, error) {
	pulls, held := f.LandingsForAPI[[2]string{strings.ToLower(repo), branch}]
	if !held {
		f.Misses.Keys.landing(repo, branch, "")
		return nil, ErrCloseFactMissing
	}
	return slices.Clone(pulls), nil
}

func (f *ViewFacts) MergedPull(_ context.Context, repo string, number int) (refreshedMerge, bool) {
	if !f.Asked.merged[delivery.CloseMergedQuery{Repo: strings.ToLower(repo), Number: number}] {
		f.Misses.Keys.merge(repo, number)
		return refreshedMerge{}, false
	}
	row := MergeRowOf(repo, number)
	pull, found := f.Merged[row]
	lacking := !found || pull.BaseRef == noMergedBranch || pull.MergeCommitSHA == "" || pull.MergedAt == nil
	if lacking && !f.Remote.refreshed[row] {
		missing := delivery.CloseMergedQuery{Repo: repo, Number: number}
		if f.Remote.unstoredMerges[row] {
			f.Unstored.Merged = append(f.Unstored.Merged, missing)
		} else {
			f.Misses.Merged = append(f.Misses.Merged, missing)
		}
	}
	return refreshedMerge{pull: pull, found: found}, false
}

func (f *ViewFacts) MergedRow(_ context.Context, repo string, number int) (delivery.MergedPullRequest, bool, error) {
	if !f.Asked.merged[delivery.CloseMergedQuery{Repo: strings.ToLower(repo), Number: number}] {
		f.Misses.Keys.merge(repo, number)
		return delivery.MergedPullRequest{}, false, ErrCloseFactMissing
	}
	pull, found := f.Merged[MergeRowOf(repo, number)]
	return pull, found, nil
}

func (f *ViewFacts) ContainingMerges(_ context.Context, issue, repo string) ([]workflowstore.ContainingMerge, error) {
	if !f.closingIssue(issue) {
		return nil, ErrCloseFactMissing
	}
	merges, held := f.Containing[[2]string{issue, repo}]
	if !held {
		f.Misses.Keys.containingIn(issue, repo)
		return nil, ErrCloseFactMissing
	}
	return slices.Clone(merges), nil
}

func (f *ViewFacts) Uncontained(_ context.Context, repo string, pulls []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, error) {
	key := strings.ToLower(repo)
	kept, unread := delivery.WithoutContainedMergesIn(pulls, f.Contained[key], func(commit, merge string) (bool, bool) {
		fact, read := f.HoldsForAPI[[3]string{key, commit, merge}]
		if !read {
			return false, false
		}
		answer, known := fact.Answer()
		return known && answer == delivery.Holds, true
	})
	if len(unread) > 0 {
		for _, pair := range unread {
			f.Misses.Keys.hold(repo, pair[0], pair[1])
		}
		return nil, ErrCloseFactMissing
	}
	return kept, nil
}

func (f *ViewFacts) Holds(_ context.Context, repo, commit, merge string) core.HoldRead {
	key := [3]string{strings.ToLower(repo), commit, merge}
	fact, read := f.HoldsForAPI[key]
	if !read {
		f.Misses.Keys.hold(repo, commit, merge)
		return core.HoldRead{Answer: delivery.HoldUnknown}
	}
	stored, known := fact.Answer()
	if before, observed := f.Remote.holdRows[key]; observed && before != delivery.HoldUnknown && (!known || stored != before) {
		f.Misses.Holds = append(f.Misses.Holds, delivery.CloseHoldQuery{Repo: key[0], Commit: commit, Merge: merge})
		return core.HoldRead{Answer: delivery.HoldUnknown}
	}
	if known {
		return core.HoldRead{Answer: stored}
	}
	if learned, asked := f.Remote.holds[key]; asked {
		return learned
	}
	f.Misses.Holds = append(f.Misses.Holds, delivery.CloseHoldQuery{Repo: key[0], Commit: commit, Merge: merge})
	return core.HoldRead{Answer: delivery.HoldUnknown}
}

func (f *ViewFacts) DefaultBranch(_ context.Context, repo string) (string, delivery.RepositoryRead) {
	if answer, held := f.Remote.defaults[strings.ToLower(repo)]; held {
		return answer.Branch, answer.Read
	}
	f.Misses.Defaults = append(f.Misses.Defaults, repo)
	return noDefaultBranchNamed, delivery.RepositoryReadFailed
}

func (f *ViewFacts) CISource(_ context.Context, proved []provedCI) ciSource {
	missed := missedCI{proved: slices.Clone(proved), attributed: f.Facts.Heads}
	blocks := make([]displaymodel.CheckBlock, len(proved))
	for index, p := range proved {
		blocks[index] = *p.check
		blocks[index].Results = slices.Clone(p.check.Results)
		missed.proved[index].check = &blocks[index]
	}
	return &viewCISource{view: f.Ci, remote: f.Remote, misses: &f.Misses, pending: missed}
}

func (f *ViewFacts) AnnotateWords(_ context.Context, check *displaymodel.CheckBlock) error {
	for index := range check.Results {
		result := &check.Results[index]
		if result.CheckWordsMoved != nil {
			continue
		}
		moved := false
		if check.SHA256 != result.CheckSHA256 && check.Version != result.CheckVersion {
			history := f.Words.checks[checkWordsKey{check.ArtifactID, check.BlockID, check.Version}]
			var held bool
			moved, held = history.moved[checkWordStamp{result.CheckVersion, result.CheckSHA256}]
			if history.stored && len(history.current) == 0 {
				moved, held = true, true
			}
			if !held {
				return ErrCloseFactMissing
			}
		}
		result.CheckWordsMoved = &moved
	}
	return nil
}

func (f *ViewFacts) Deploys(_ context.Context, repo string) CurrentDeploysAnswer {
	answer, held := f.DeploysForAPI[repo]
	if !held {
		f.Misses.Keys.deploy(repo)
		return CurrentDeploysAnswer{Err: ErrCloseFactMissing}
	}
	answer.Deploys = slices.Clone(answer.Deploys)
	return answer
}
