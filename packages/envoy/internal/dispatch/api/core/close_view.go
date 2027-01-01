package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type closeInputsRow struct {
	artifact                            string
	attesters                           string
	approvedVersion                     int
	approvalRequired                    bool
	version, update                     string
	results, retractions, supersessions []string
}

func (r *closeInputsRow) targets() []any {
	return []any{&r.artifact, &r.approvedVersion, &r.approvalRequired, &r.version, &r.update, &r.results, &r.retractions, &r.supersessions, &r.attesters}
}

func closeInputsSQL(verified string) string {
	current := `(not ` + verified + `::boolean or coalesce(approval.version, 0) = 0)`
	return `select coalesce(document.id::text, ''), coalesce(approval.version, 0), coalesce(approval.required, false),
			coalesce(held.version, ''), coalesce(held.edit, ''),
			coalesce(held.results, '{}'), coalesce(held.retractions, '{}'), coalesce(held.supersessions, '{}'),
			` + closeAttesterInputsSQL("document.id") + `
		from (values (1)) seed (one)
		left join lateral (` + verificationDocumentSQL("artifacts.id", "$1", "''") + `) document (id) on true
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

type closeStatement struct {
	snapshot delivery.CloseSnapshot
	inputs   closeInputsRow
}

func (s *Server) readCloseStatement(ctx context.Context, q Queryer, key string, queries delivery.CloseFactQueries, verified bool) (closeStatement, error) {
	facts, args := delivery.CloseFactsStatement(key, queries)
	args = append(args, verified)
	rows, err := q.Query(ctx, `select facts.*, inputs.* from (`+facts+`) facts cross join (`+
		closeInputsSQL("$"+strconv.Itoa(len(args)))+`) inputs`, args...)
	if err != nil {
		return closeStatement{}, fmt.Errorf("read the stored facts of %s's checks: %w", key, err)
	}
	defer rows.Close()
	var statement closeStatement
	var read []delivery.CloseFactsRow
	for rows.Next() {
		var row delivery.CloseFactsRow
		if err := rows.Scan(append(row.ScanTargets(), statement.inputs.targets()...)...); err != nil {
			return closeStatement{}, fmt.Errorf("read the stored facts of %s's checks: %w", key, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		return closeStatement{}, fmt.Errorf("read the stored facts of %s's checks: %w", key, err)
	}
	statement.snapshot = delivery.CloseSnapshotOf(read)
	return statement, nil
}

func (st closeStatement) documented() bool {
	return st.inputs.artifact != ""
}

func (st closeStatement) inputsOf(key string, verified bool) (closeCheckInputs, error) {
	basis, err := closeCheckBasisOf(key, st.snapshot.Stored, verified)
	inputs := closeCheckInputs{basis: basis}
	if err != nil || (!verified && !basis.merged) || st.inputs.artifact == "" {
		return inputs, err
	}
	inputs.artifact = st.inputs.artifact
	inputs.approvedVersion, inputs.approvalRequired = st.inputs.approvedVersion, st.inputs.approvalRequired
	if verified && inputs.approvalRequired && inputs.approvedVersion == 0 {
		return inputs, nil
	}
	inputs.version, inputs.update = st.inputs.version, st.inputs.update
	inputs.results = slices.Clone(st.inputs.results)
	inputs.attesters = st.inputs.attesters
	inputs.retractions = slices.Clone(st.inputs.retractions)
	inputs.supersessions = slices.Clone(st.inputs.supersessions)
	return inputs, nil
}

type closeRemote struct {
	holds            map[[3]string]holdRead
	exact            map[[3]string]delivery.BranchAnswer
	unstoredBranches map[[3]string]delivery.BranchAnswer
	defaults         map[string]defaultBranchAnswer
	predicates       map[[2]string]predicateAnswer
	unstored         map[[2]string]bool
	refreshed        map[mergeRow]bool
	unstoredMerges   map[mergeRow]bool
	runs             map[ciHeadKey]ciListing
	records          map[ciRecordKey]ciRecordAnswer
	branchRows       map[delivery.CloseBranchQuery]bool
	observed         map[delivery.CloseBranchQuery]delivery.BranchAnswer
	holdRows         map[[3]string]delivery.HoldAnswer
	storageOnly      bool
}

func (read *CloseCheckRead) remote(ctx context.Context) *closeRemote {
	live := read.run.live
	request := live.requestOf(ctx)
	settled, unstored := request.mergeOutcomes()
	return &closeRemote{
		holds: maps.Clone(read.copies.holds), exact: maps.Clone(read.copies.exact), unstoredBranches: maps.Clone(read.copies.branches),
		defaults: maps.Clone(read.copies.defaults), predicates: maps.Clone(live.predicates), unstored: maps.Clone(live.unstored),
		refreshed: settled, unstoredMerges: unstored, runs: maps.Clone(request.runs), records: maps.Clone(request.records),
		branchRows: maps.Clone(live.branchRows), observed: maps.Clone(live.Observed), holdRows: maps.Clone(live.holdRows),
	}
}

type closeCI struct {
	words    LineWords
	event    bool
	bucket   bool
	dispatch cievents.DispatchChecks
	records  cievents.HeadRecords
	maps     []byte
	mapRepos map[string]bool
	formers  map[checkStateOpenPull][]checkStateFormer
	marks    map[ciFallbackAsk][]ciFallbackMark
}

type closeRequestedHead struct {
	row        mergeRow
	sha, state string
}

func closeRequestedHeadOf(head delivery.AttributedHead) closeRequestedHead {
	state := "merged"
	if head.Open {
		state = "open"
	}
	return closeRequestedHead{row: mergeRowOf(head.RowRepo(), head.Number), sha: head.HeadSHA, state: state}
}

type closeView struct {
	closeStatement
	asked           closeKeySet
	stored          *closeCI
	proposed        *closeCI
	requestedStored map[closeRequestedHead]bool
	containing      map[[2]string][]workflowstore.ContainingMerge
	deploys         map[string]currentDeploysAnswer
}

func (v *closeView) decided() []bool {
	if v.snapshot.Proposed != nil && hasMergedCloseHead(v.snapshot.Proposed.Heads) {
		return []bool{false, true}
	}
	return []bool{false}
}

func closeFallbackAsks(blocks []displaymodel.CheckBlock, keys closeKeySet) []ciFallbackAsk {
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

func closeFormersSQL(repos, numbers, branches, rowRepos string) string {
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

func unmarshalTuple(raw json.RawMessage, targets ...any) error {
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

func closeFormersOf(raw []byte) (map[checkStateOpenPull][]checkStateFormer, error) {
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
		if err := unmarshalTuple(tuple, &pull.repo, &pull.number, &pull.branch, &pull.rowRepo); err != nil {
			return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
		}
		if _, held := formers[pull]; !held {
			formers[pull] = nil
		}
	}
	for _, tuple := range value.Formers {
		var former checkStateFormer
		if err := unmarshalTuple(tuple, &former.pull.repo, &former.pull.number, &former.head, &former.pull.branch, &former.pull.rowRepo); err != nil {
			return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
		}
		formers[former.pull] = append(formers[former.pull], former)
	}
	return formers, nil
}

func (s *Server) closeCIWords(keys []string, serving *bool) (LineWords, bool, error) {
	if !s.Deps.StagedCI {
		return lineWordsFor(keys, s.Deps.Origins), true, nil
	}
	if serving == nil {
		return LineWords{}, false, errors.New("read the CI serving mode: no serving row")
	}
	return lineWordsFor(keys, s.Deps.Origins), *serving, nil
}

func (s *Server) captureCloseView(ctx context.Context, q Queryer, key string, read *CloseCheckRead, queries delivery.CloseFactQueries) (*closeView, error) {
	if read.run == nil {
		statement, err := s.readCloseStatement(ctx, q, key, queries, read.Verified)
		return &closeView{closeStatement: statement}, err
	}
	keys := read.run.keys
	asks := closeFallbackAsks(read.run.blocks, keys)
	var requestedRepos []string
	var requestedNumbers []int
	for _, heads := range read.run.requested.heads {
		for _, head := range heads {
			requestedRepos = append(requestedRepos, strings.ToLower(head.RowRepo()))
			requestedNumbers = append(requestedNumbers, head.Number)
		}
	}
	var headRepos, headShas, mapRepos, pullRepos, pullBranches, pullRowRepos []string
	var pullNumbers []int
	for head := range keys.ciHeads {
		headRepos, headShas = append(headRepos, head.repo), append(headShas, head.commit)
	}
	for repo := range keys.ciRepos {
		mapRepos = append(mapRepos, repo)
	}
	for pull := range keys.ciPulls {
		pullRepos, pullNumbers = append(pullRepos, pull.repo), append(pullNumbers, pull.number)
		pullBranches, pullRowRepos = append(pullBranches, pull.branch), append(pullRowRepos, pull.rowRepo)
	}
	artifacts, blocks, askRepos, askShas, askVersions := fallbackAskArrays(asks)
	deployRepos := slices.Collect(maps.Keys(keys.deploys))
	for repo := range read.copies.deploys {
		if !keys.deploys[repo] {
			deployRepos = append(deployRepos, repo)
		}
	}
	facts, args := delivery.CloseFactsStatement(key, queries)
	param := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	p := closeViewParams{verified: param(read.Verified)}
	p.heads = [2]string{param(headRepos), param(headShas)}
	p.repos = param(mapRepos)
	p.pulls = [4]string{param(pullRepos), param(pullNumbers), param(pullBranches), param(pullRowRepos)}
	p.marks = [5]string{param(artifacts), param(blocks), param(askRepos), param(askShas), param(askVersions)}
	p.deployRepos = param(deployRepos)
	p.requested = [2]string{param(requestedRepos), param(requestedNumbers)}
	rows, err := q.Query(ctx, closeViewStatement(facts, p), args...)
	if err != nil {
		return nil, fmt.Errorf("read the stored facts of %s's checks: %w", key, err)
	}
	defer rows.Close()
	view := &closeView{asked: keys.clone()}
	var read2 []delivery.CloseFactsRow
	for rows.Next() {
		var row delivery.CloseFactsRow
		var projectKeys, mapped []string
		var serving *bool
		var formers, records, heads, marked, deployed, requestedRows []byte
		if err := rows.Scan(append(append(row.ScanTargets(), view.inputs.targets()...),
			&projectKeys, &serving, &formers, &records, &heads, &mapped, &marked, &deployed, &requestedRows)...); err != nil {
			return nil, fmt.Errorf("read the stored facts of %s's checks: %w", key, err)
		}
		answers, err := delivery.DecodeCurrentDeploys(deployed)
		if err != nil {
			return nil, err
		}
		view.deploys = make(map[string]currentDeploysAnswer, len(answers))
		for repo, deploys := range answers {
			view.deploys[repo] = currentDeploysAnswer{deploys: deploys}
		}
		ci := &closeCI{bucket: s.Deps.CIRecords != nil, dispatch: s.Deps.DispatchChecks, mapRepos: make(map[string]bool, len(mapped))}
		for _, repo := range mapped {
			ci.mapRepos[repo] = true
		}
		if ci.words, ci.event, err = s.closeCIWords(projectKeys, serving); err != nil {
			return nil, err
		}
		if ci.records, err = cievents.DecodeHeadRecords(records); err != nil {
			return nil, err
		}
		ci.maps = slices.Clone(heads)
		if ci.formers, err = closeFormersOf(formers); err != nil {
			return nil, err
		}
		if ci.marks, err = fallbackMarksOfJSON(marked, asks); err != nil {
			return nil, err
		}
		if row.Proposed {
			view.proposed = ci
		} else {
			view.stored = ci
			var stored []json.RawMessage
			if err := json.Unmarshal(requestedRows, &stored); err != nil {
				return nil, fmt.Errorf("read the stored pull requests of %s's request-only refusal: %w", key, err)
			}
			view.requestedStored = make(map[closeRequestedHead]bool, len(stored))
			for _, raw := range stored {
				var row closeRequestedHead
				if err := unmarshalTuple(raw, &row.row.repo, &row.row.number, &row.sha, &row.state); err != nil {
					return nil, err
				}
				view.requestedStored[row] = true
			}
		}
		read2 = append(read2, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the stored facts of %s's checks: %w", key, err)
	}
	view.snapshot = delivery.CloseSnapshotOf(read2)
	if !view.snapshot.Found {
		return view, nil
	}
	if err := s.readContainingMerges(ctx, q, read, keys, view); err != nil {
		return nil, err
	}
	return view, nil
}

// closeViewParams names the parameter of each value that the statement of captureCloseView reads.
type closeViewParams struct {
	verified    string
	heads       [2]string
	repos       string
	pulls       [4]string
	marks       [5]string
	deployRepos string
	requested   [2]string
}

// closeViewStatement is the text of the one statement that captureCloseView runs: every stored fact
// a close decision reads. facts is a statement of delivery.CloseFactsStatement. The guard of the
// close check's inputs reads the tables it names (CloseViewStatementsForTest).
func closeViewStatement(facts string, p closeViewParams) string {
	marks := fallbackMarksJSON(p.marks[0], p.marks[1], p.marks[2], p.marks[3], p.marks[4])
	current := delivery.CurrentDeploysSQL(p.deployRepos)
	requested := `(select coalesce(jsonb_agg(jsonb_build_array(lower(stored.repo), stored.number, stored.head_sha, stored.state)), '[]'::jsonb)
		from unnest(` + p.requested[0] + `::text[], ` + p.requested[1] + `::integer[]) wanted (repo, number)
		join public.pull_request_heads stored on lower(stored.repo) = wanted.repo and stored.number = wanted.number)`
	return `select facts.*, inputs.*, lane.project_keys, lane.serving, ci.formers, ci.records, ci.maps, ci.map_repos, ci.marks,
			deployed.answers, ` + requested + `
		from (` + facts + `) facts (proposed, repo, too_deep, heads, predicates, branches, merges, linked, landings, merged, holds, containment)
		cross join (select ` + current + ` as answers) deployed
		cross join (` + closeInputsSQL(p.verified) + `) inputs
		cross join (select array(select key from projects) as project_keys, (select serving from ci_lane_serving) as serving) lane
		cross join lateral (` + closeFormersSQL(p.pulls[0], p.pulls[1], p.pulls[2], p.pulls[3]) + `) formers (value)
		cross join lateral (
			select coalesce(array_agg(pair.repo order by pair.repo, pair.sha), '{}') as repos,
				coalesce(array_agg(pair.sha order by pair.repo, pair.sha), '{}') as shas
			from (
				select lower(head->>'Repo') as repo, head->>'HeadSHA' as sha from jsonb_array_elements(facts.heads) head
				union
				select lower(former->>0), former->>2 from jsonb_array_elements(formers.value->'formers') former
				union
				select lower(extra.repo), extra.sha from unnest(` + p.heads[0] + `::text[], ` + p.heads[1] + `::text[]) extra (repo, sha)
			) pair
		) ci_heads
		cross join lateral (
			select coalesce(array_agg(distinct mapped.repo), '{}') as repos
			from (select unnest(ci_heads.repos) union select lower(unnest(` + p.repos + `::text[]))) mapped (repo)
		) ci_repos
		cross join lateral (
			select formers.value, ` + cievents.HeadRecordsSQL("ci_heads.repos", "ci_heads.shas") + `,
				` + cichecks.HeadsSQL("ci_repos.repos") + `, ci_repos.repos, ` + marks + `
		) ci (formers, records, maps, map_repos, marks)`
}

func (s *Server) readContainingMerges(ctx context.Context, q Queryer, read *CloseCheckRead, keys closeKeySet, view *closeView) error {
	containing := maps.Clone(keys.containing)
	for at := range read.copies.containing {
		addKey(&containing, at)
	}
	view.containing = make(map[[2]string][]workflowstore.ContainingMerge, len(containing))
	for at := range containing {
		merges, err := childContainingMerges(ctx, q, at[0], at[1])
		if err != nil {
			return err
		}
		view.containing[at] = merges
	}
	return nil
}

type viewFacts struct {
	issue      string
	now        time.Time
	discovers  bool
	proposed   bool
	facts      delivery.CloseFacts
	asked      closeKeySet
	ci         *closeCI
	words      CheckWordsMemo
	containing map[[2]string][]workflowstore.ContainingMerge
	deploys    map[string]currentDeploysAnswer
	remote     *closeRemote
	requested  *closeRequested
	predicates map[delivery.CloseHeadQuery]delivery.CloseHeadFact
	branches   map[delivery.CloseBranchQuery]delivery.CloseBranchFact
	linked     map[string][]delivery.MergedPullRequest
	landings   map[[2]string][]delivery.MergedPullRequest
	merged     map[mergeRow]delivery.MergedPullRequest
	holds      map[[3]string]delivery.CloseHoldFact
	contained  map[string][]delivery.ContainmentIndex
	misses     closeMisses
	unstored   closeMisses
}

func (v *closeView) factsOf(issue string, proposed, discovers bool, remote *closeRemote,
	requested *closeRequested, now time.Time) *viewFacts {
	facts, ci := v.snapshot.Stored, v.stored
	if proposed {
		facts, ci = *v.snapshot.Proposed, v.proposed
	}
	if ci == nil {
		ci = &closeCI{}
	}
	if remote == nil {
		remote = &closeRemote{}
	}
	f := &viewFacts{
		issue: issue, now: now, discovers: discovers, proposed: proposed, facts: facts, asked: v.asked, ci: ci,
		containing: v.containing, deploys: v.deploys, remote: remote, requested: requested,
		predicates: make(map[delivery.CloseHeadQuery]delivery.CloseHeadFact, len(facts.Predicates)),
		branches:   make(map[delivery.CloseBranchQuery]delivery.CloseBranchFact, len(facts.Branches)),
		linked:     make(map[string][]delivery.MergedPullRequest, len(facts.Linked)),
		landings:   make(map[[2]string][]delivery.MergedPullRequest, len(facts.Landings)),
		merged:     make(map[mergeRow]delivery.MergedPullRequest, len(facts.Merged)),
		holds:      make(map[[3]string]delivery.CloseHoldFact, len(facts.Holds)),
		contained:  make(map[string][]delivery.ContainmentIndex, len(facts.Containment)),
	}
	for _, fact := range facts.Predicates {
		f.predicates[delivery.CloseHeadQuery{Repo: strings.ToLower(fact.Repo), Commit: fact.Commit}] = fact
	}
	for _, fact := range facts.Branches {
		f.branches[delivery.CloseBranchQuery{Repo: strings.ToLower(fact.Repo), Branch: fact.Branch, Commit: fact.Commit}] = fact
	}
	for _, entry := range facts.Linked {
		f.linked[strings.ToLower(entry.Repo)] = entry.Pulls
	}
	for _, entry := range facts.Landings {
		f.landings[[2]string{strings.ToLower(entry.Repo), entry.Branch}] = entry.Pulls
	}
	for _, pull := range facts.Merged {
		if _, held := f.merged[mergeRowOf(pull.Repo, pull.Number)]; !held {
			f.merged[mergeRowOf(pull.Repo, pull.Number)] = pull
		}
	}
	for _, fact := range facts.Holds {
		f.holds[[3]string{strings.ToLower(fact.Repo), fact.Commit, fact.Merge}] = fact
	}
	for _, fact := range facts.Containment {
		key := strings.ToLower(fact.Repo)
		f.contained[key] = append(f.contained[key], fact.Index())
	}
	if requested != nil {
		active := &closeRequested{predicates: map[[2]string]predicateAnswer{}, branches: requested.branches}
		f.facts.Heads = slices.Clone(f.facts.Heads)
		pairs := slices.SortedFunc(maps.Keys(requested.heads), func(a, b [2]string) int {
			if order := strings.Compare(a[0], b[0]); order != 0 {
				return order
			}
			return strings.Compare(a[1], b[1])
		})
		for _, pair := range pairs {
			for _, head := range requested.heads[pair] {
				if v.requestedStored[closeRequestedHeadOf(head)] {
					continue
				}
				active.predicates[pair] = requested.predicates[pair]
				f.facts.Heads = slices.DeleteFunc(f.facts.Heads, func(stored delivery.AttributedHead) bool {
					return stored.Number == head.Number && strings.EqualFold(stored.RowRepo(), head.RowRepo())
				})
				f.facts.Heads = append(f.facts.Heads, head)
			}
		}
		for pair, answer := range requested.predicates {
			if len(requested.heads[pair]) == 0 {
				active.predicates[pair] = answer
			}
		}
		f.requested = active
	}
	return f
}

func (f *viewFacts) closingIssue(issue string) bool {
	if issue != f.issue {
		f.misses.other = true
		return false
	}
	return true
}

func (f *viewFacts) Discovers() bool {
	return f.discovers
}

func (f *viewFacts) Prepare(context.Context, []displaymodel.CheckBlock) bool {
	return false
}

func (f *viewFacts) KeepFetched(context.Context) {}

func (f *viewFacts) Heads(_ context.Context, issue string) ([]delivery.AttributedHead, error) {
	if !f.closingIssue(issue) {
		return nil, errCloseFactMissing
	}
	return slices.Clone(f.facts.Heads), nil
}

func (f *viewFacts) NewestHead(context.Context, string) (delivery.NewestHead, bool, error) {
	f.misses.other = true
	return delivery.NewestHead{}, false, errCloseFactMissing
}

func (f *viewFacts) Predicate(_ context.Context, repo, sha, issue string) predicateAnswer {
	if !f.closingIssue(issue) {
		return predicateAnswer{failed: true}
	}
	key := delivery.CloseHeadQuery{Repo: strings.ToLower(repo), Commit: sha}
	fact, held := f.predicates[key]
	switch {
	case !held:
		f.misses.keys.head(repo, sha)
		return predicateAnswer{failed: true}
	case fact.Stored && !fact.Unattributed:
		return predicateAnswer{learned: true}
	}
	pair := [2]string{key.Repo, sha}
	if fact.Unattributed {
		if f.remote.unstored[pair] {
			f.unstored.predicates = append(f.unstored.predicates, delivery.CloseHeadQuery{Repo: repo, Commit: sha})
		}
		return predicateAnswer{failed: true}
	}
	if f.requested != nil {
		if answer, held := f.requested.predicates[pair]; held {
			f.unstored.predicates = append(f.unstored.predicates, delivery.CloseHeadQuery{Repo: repo, Commit: sha})
			return answer
		}
	}
	live, read := f.remote.predicates[pair]
	switch {
	case read && live.failed:
		return predicateAnswer{failed: true}
	case f.remote.unstored[pair]:
		f.unstored.predicates = append(f.unstored.predicates, delivery.CloseHeadQuery{Repo: repo, Commit: sha})
		return predicateAnswer{failed: f.proposed && !f.remote.storageOnly}
	case read:
		return predicateAnswer{}
	}
	return predicateAnswer{failed: true}
}

func (f *viewFacts) IssueRepository(_ context.Context, issue string) RepositoryAnswer {
	if !f.closingIssue(issue) {
		return RepositoryAnswer{}
	}
	scan := repoScan{Resolved: f.facts.Repo, TooDeep: f.facts.RepoTooDeep}
	return scan.answer(issue)
}

func (f *viewFacts) OnBranch(_ context.Context, repo, branch, sha string) delivery.BranchAnswer {
	key := delivery.CloseBranchQuery{Repo: strings.ToLower(repo), Branch: branch, Commit: sha}
	fact, held := f.branches[key]
	if !held {
		f.misses.keys.branch(repo, branch, sha)
		return delivery.BranchUnknown
	}
	if before, observed := f.remote.observed[key]; observed && f.remote.branchRows[key] && fact.Answer(f.now) != before {
		f.misses.branches = append(f.misses.branches, key)
		return delivery.BranchUnknown
	}
	if answer := fact.Answer(f.now); answer != delivery.BranchUnknown {
		return answer
	}
	if f.requested != nil {
		if answer, held := f.requested.branches[key]; held {
			return answer
		}
	}
	if answer, held := f.remote.unstoredBranches[[3]string{key.Repo, branch, sha}]; held {
		return answer
	}
	if _, observed := f.remote.observed[key]; observed && (f.remote.branchRows[key] || fact.OnBranch == nil) {
		f.unstored.branches = append(f.unstored.branches, key)
	} else {
		f.misses.branches = append(f.misses.branches, key)
	}
	return delivery.BranchUnknown
}

func (f *viewFacts) ExactOnBranch(_ context.Context, repo, branch, sha string) delivery.BranchAnswer {
	key := [3]string{repo, branch, sha}
	if answer, held := f.remote.exact[key]; held {
		return answer
	}
	f.misses.exact = append(f.misses.exact, key)
	return delivery.BranchUnknown
}

func (f *viewFacts) PrefetchDefaultBranch(context.Context, displaymodel.CheckBlock, comparison) {}

func (f *viewFacts) Merges(_ context.Context, issue string) ([]delivery.MergedPullRequest, error) {
	if !f.closingIssue(issue) {
		return nil, errCloseFactMissing
	}
	return slices.Clone(f.facts.Merges), nil
}

func (f *viewFacts) MergesIn(_ context.Context, issue, repo string) ([]delivery.MergedPullRequest, error) {
	if !f.closingIssue(issue) {
		return nil, errCloseFactMissing
	}
	return slices.Clone(f.linked[strings.ToLower(repo)]), nil
}

func (f *viewFacts) LinkedRepositories(_ context.Context, issue string) ([]LinkedRepository, error) {
	if !f.closingIssue(issue) {
		return nil, errCloseFactMissing
	}
	links := make([]LinkedRepository, 0, len(f.facts.Linked))
	for _, entry := range f.facts.Linked {
		if len(entry.Pulls) > 0 {
			links = append(links, LinkedRepository{Repo: entry.Repo})
		}
	}
	return links, nil
}

func (f *viewFacts) Landings(_ context.Context, repo, branch string) ([]delivery.MergedPullRequest, error) {
	pulls, held := f.landings[[2]string{strings.ToLower(repo), branch}]
	if !held {
		f.misses.keys.landing(repo, branch, "")
		return nil, errCloseFactMissing
	}
	return slices.Clone(pulls), nil
}

func (f *viewFacts) MergedPull(_ context.Context, repo string, number int) (refreshedMerge, bool) {
	if !f.asked.merged[delivery.CloseMergedQuery{Repo: strings.ToLower(repo), Number: number}] {
		f.misses.keys.merge(repo, number)
		return refreshedMerge{}, false
	}
	row := mergeRowOf(repo, number)
	pull, found := f.merged[row]
	lacking := !found || pull.BaseRef == noMergedBranch || pull.MergeCommitSHA == "" || pull.MergedAt == nil
	if lacking && !f.remote.refreshed[row] {
		missing := delivery.CloseMergedQuery{Repo: repo, Number: number}
		if f.remote.unstoredMerges[row] {
			f.unstored.merged = append(f.unstored.merged, missing)
		} else {
			f.misses.merged = append(f.misses.merged, missing)
		}
	}
	return refreshedMerge{pull: pull, found: found}, false
}

func (f *viewFacts) MergedRow(_ context.Context, repo string, number int) (delivery.MergedPullRequest, bool, error) {
	if !f.asked.merged[delivery.CloseMergedQuery{Repo: strings.ToLower(repo), Number: number}] {
		f.misses.keys.merge(repo, number)
		return delivery.MergedPullRequest{}, false, errCloseFactMissing
	}
	pull, found := f.merged[mergeRowOf(repo, number)]
	return pull, found, nil
}

func (f *viewFacts) ContainingMerges(_ context.Context, issue, repo string) ([]workflowstore.ContainingMerge, error) {
	if !f.closingIssue(issue) {
		return nil, errCloseFactMissing
	}
	merges, held := f.containing[[2]string{issue, repo}]
	if !held {
		f.misses.keys.containingIn(issue, repo)
		return nil, errCloseFactMissing
	}
	return slices.Clone(merges), nil
}

func (f *viewFacts) Uncontained(_ context.Context, repo string, pulls []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, error) {
	key := strings.ToLower(repo)
	kept, unread := delivery.WithoutContainedMergesIn(pulls, f.contained[key], func(commit, merge string) (bool, bool) {
		fact, read := f.holds[[3]string{key, commit, merge}]
		if !read {
			return false, false
		}
		answer, known := fact.Answer()
		return known && answer == delivery.Holds, true
	})
	if len(unread) > 0 {
		for _, pair := range unread {
			f.misses.keys.hold(repo, pair[0], pair[1])
		}
		return nil, errCloseFactMissing
	}
	return kept, nil
}

func (f *viewFacts) Holds(_ context.Context, repo, commit, merge string) holdRead {
	key := [3]string{strings.ToLower(repo), commit, merge}
	fact, read := f.holds[key]
	if !read {
		f.misses.keys.hold(repo, commit, merge)
		return holdRead{answer: delivery.HoldUnknown}
	}
	stored, known := fact.Answer()
	if before, observed := f.remote.holdRows[key]; observed && before != delivery.HoldUnknown && (!known || stored != before) {
		f.misses.holds = append(f.misses.holds, delivery.CloseHoldQuery{Repo: key[0], Commit: commit, Merge: merge})
		return holdRead{answer: delivery.HoldUnknown}
	}
	if known {
		return holdRead{answer: stored}
	}
	if learned, asked := f.remote.holds[key]; asked {
		return learned
	}
	f.misses.holds = append(f.misses.holds, delivery.CloseHoldQuery{Repo: key[0], Commit: commit, Merge: merge})
	return holdRead{answer: delivery.HoldUnknown}
}

func (f *viewFacts) DefaultBranch(_ context.Context, repo string) (string, delivery.RepositoryRead) {
	if answer, held := f.remote.defaults[strings.ToLower(repo)]; held {
		return answer.branch, answer.read
	}
	f.misses.defaults = append(f.misses.defaults, repo)
	return noDefaultBranchNamed, delivery.RepositoryReadFailed
}

func (f *viewFacts) CISource(_ context.Context, proved []provedCI) ciSource {
	missed := missedCI{proved: slices.Clone(proved), attributed: f.facts.Heads}
	blocks := make([]displaymodel.CheckBlock, len(proved))
	for index, p := range proved {
		blocks[index] = *p.check
		blocks[index].Results = slices.Clone(p.check.Results)
		missed.proved[index].check = &blocks[index]
	}
	return &viewCISource{view: f.ci, remote: f.remote, misses: &f.misses, pending: missed}
}

func (f *viewFacts) AnnotateWords(_ context.Context, check *displaymodel.CheckBlock) error {
	for index := range check.Results {
		result := &check.Results[index]
		if result.CheckWordsMoved != nil {
			continue
		}
		moved := false
		if check.SHA256 != result.CheckSHA256 && check.Version != result.CheckVersion {
			history := f.words.checks[checkWordsKey{check.ArtifactID, check.BlockID, check.Version}]
			var held bool
			moved, held = history.moved[checkWordStamp{result.CheckVersion, result.CheckSHA256}]
			if history.stored && len(history.current) == 0 {
				moved, held = true, true
			}
			if !held {
				return errCloseFactMissing
			}
		}
		result.CheckWordsMoved = &moved
	}
	return nil
}

func (f *viewFacts) Deploys(_ context.Context, repo string) currentDeploysAnswer {
	answer, held := f.deploys[repo]
	if !held {
		f.misses.keys.deploy(repo)
		return currentDeploysAnswer{err: errCloseFactMissing}
	}
	answer.deploys = slices.Clone(answer.deploys)
	return answer
}
