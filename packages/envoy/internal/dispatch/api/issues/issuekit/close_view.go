package issuekit

import (
	"context"
	"encoding/json"

	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type closeStatement struct {
	snapshot delivery.CloseSnapshot
	inputs   checkkit.CloseInputsRow
}

func (s *Server) readCloseStatement(ctx context.Context, q core.Queryer, key string, queries delivery.CloseFactQueries, verified bool) (closeStatement, error) {
	facts, args := delivery.CloseFactsStatement(key, queries)
	args = append(args, verified)
	rows, err := q.Query(ctx, `select facts.*, inputs.* from (`+facts+`) facts cross join (`+
		checkkit.CloseInputsSQL("$"+strconv.Itoa(len(args)))+`) inputs`, args...)
	if err != nil {
		return closeStatement{}, fmt.Errorf("read the stored facts of %s's checks: %w", key, err)
	}
	defer rows.Close()
	var statement closeStatement
	var read []delivery.CloseFactsRow
	for rows.Next() {
		var row delivery.CloseFactsRow
		if err := rows.Scan(append(row.ScanTargets(), statement.inputs.Targets()...)...); err != nil {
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
	return st.inputs.Artifact != ""
}

func (st closeStatement) inputsOf(key string, verified bool) (core.CloseCheckInputs, error) {
	basis, err := closeCheckBasisOf(key, st.snapshot.Stored, verified)
	inputs := core.CloseCheckInputs{Basis: basis}
	if err != nil || (!verified && !basis.Merged) || st.inputs.Artifact == "" {
		return inputs, err
	}
	inputs.Artifact = st.inputs.Artifact
	inputs.ApprovedVersion, inputs.ApprovalRequired = st.inputs.ApprovedVersion, st.inputs.ApprovalRequired
	if verified && inputs.ApprovalRequired && inputs.ApprovedVersion == 0 {
		return inputs, nil
	}
	inputs.Version, inputs.Update = st.inputs.Version, st.inputs.Update
	inputs.Results = slices.Clone(st.inputs.Results)
	inputs.Attesters = st.inputs.Attesters
	inputs.Retractions = slices.Clone(st.inputs.Retractions)
	inputs.Supersessions = slices.Clone(st.inputs.Supersessions)
	return inputs, nil
}

type closeView struct {
	closeStatement
	asked           checkkit.CloseKeySet
	stored          *checkkit.CloseCI
	proposed        *checkkit.CloseCI
	requestedStored map[checkkit.CloseRequestedHead]bool
	containing      map[[2]string][]workflowstore.ContainingMerge
	deploys         map[string]checkkit.CurrentDeploysAnswer
}

func (v *closeView) decided() []bool {
	if v.snapshot.Proposed != nil && hasMergedCloseHead(v.snapshot.Proposed.Heads) {
		return []bool{false, true}
	}
	return []bool{false}
}

func (s *Server) captureCloseView(ctx context.Context, q core.Queryer, key string, read *checkkit.CloseCheckRead, queries delivery.CloseFactQueries) (*closeView, error) {
	if read.Run == nil {
		statement, err := s.readCloseStatement(ctx, q, key, queries, read.Verified)
		return &closeView{closeStatement: statement}, err
	}
	keys := read.Run.Keys
	asks := checkkit.CloseFallbackAsks(read.Run.Blocks, keys)
	var requestedRepos []string
	var requestedNumbers []int
	for _, heads := range read.Run.Requested.Heads {
		for _, head := range heads {
			requestedRepos = append(requestedRepos, strings.ToLower(head.RowRepo()))
			requestedNumbers = append(requestedNumbers, head.Number)
		}
	}
	var headRepos, headShas, mapRepos, pullRepos, pullBranches, pullRowRepos []string
	var pullNumbers []int
	for head := range keys.CiHeads {
		headRepos, headShas = append(headRepos, head.Repo), append(headShas, head.Commit)
	}
	for repo := range keys.CiRepos {
		mapRepos = append(mapRepos, repo)
	}
	for pull := range keys.CiPulls {
		pullRepos, pullNumbers = append(pullRepos, pull.Repo), append(pullNumbers, pull.Number)
		pullBranches, pullRowRepos = append(pullBranches, pull.Branch), append(pullRowRepos, pull.RowRepo)
	}
	artifacts, blocks, askRepos, askShas, askVersions := checkkit.FallbackAskArrays(asks)
	deployRepos := slices.Collect(maps.Keys(keys.Deploys))
	for repo := range read.Copies.Deploys {
		if !keys.Deploys[repo] {
			deployRepos = append(deployRepos, repo)
		}
	}
	facts, args := delivery.CloseFactsStatement(key, queries)
	param := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	verified := param(read.Verified)
	heads := [2]string{param(headRepos), param(headShas)}
	repos := param(mapRepos)
	pulls := [4]string{param(pullRepos), param(pullNumbers), param(pullBranches), param(pullRowRepos)}
	marks := checkkit.FallbackMarksJSON(param(artifacts), param(blocks), param(askRepos), param(askShas), param(askVersions))
	current := delivery.CurrentDeploysSQL(param(deployRepos))
	requested := `(select coalesce(jsonb_agg(jsonb_build_array(lower(stored.repo), stored.number, stored.head_sha, stored.state)), '[]'::jsonb)
		from unnest(` + param(requestedRepos) + `::text[], ` + param(requestedNumbers) + `::integer[]) wanted (repo, number)
		join public.pull_request_heads stored on lower(stored.repo) = wanted.repo and stored.number = wanted.number)`
	rows, err := q.Query(ctx, `select facts.*, inputs.*, lane.project_keys, lane.serving, ci.formers, ci.records, ci.maps, ci.map_repos, ci.marks,
			deployed.answers, `+requested+`
		from (`+facts+`) facts (proposed, repo, too_deep, heads, predicates, branches, merges, linked, landings, merged, holds, containment)
		cross join (select `+current+` as answers) deployed
		cross join (`+checkkit.CloseInputsSQL(verified)+`) inputs
		cross join (select array(select key from projects) as project_keys, (select serving from ci_lane_serving) as serving) lane
		cross join lateral (`+checkkit.CloseFormersSQL(pulls[0], pulls[1], pulls[2], pulls[3])+`) formers (value)
		cross join lateral (
			select coalesce(array_agg(pair.repo order by pair.repo, pair.sha), '{}') as repos,
				coalesce(array_agg(pair.sha order by pair.repo, pair.sha), '{}') as shas
			from (
				select lower(head->>'Repo') as repo, head->>'HeadSHA' as sha from jsonb_array_elements(facts.heads) head
				union
				select lower(former->>0), former->>2 from jsonb_array_elements(formers.value->'formers') former
				union
				select lower(extra.repo), extra.sha from unnest(`+heads[0]+`::text[], `+heads[1]+`::text[]) extra (repo, sha)
			) pair
		) ci_heads
		cross join lateral (
			select coalesce(array_agg(distinct mapped.repo), '{}') as repos
			from (select unnest(ci_heads.repos) union select lower(unnest(`+repos+`::text[]))) mapped (repo)
		) ci_repos
		cross join lateral (
			select formers.value, `+cievents.HeadRecordsSQL("ci_heads.repos", "ci_heads.shas")+`,
				`+cichecks.HeadsSQL("ci_repos.repos")+`, ci_repos.repos, `+marks+`
		) ci (formers, records, maps, map_repos, marks)`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the stored facts of %s's checks: %w", key, err)
	}
	defer rows.Close()
	view := &closeView{asked: keys.Clone()}
	var read2 []delivery.CloseFactsRow
	for rows.Next() {
		var row delivery.CloseFactsRow
		var projectKeys, mapped []string
		var serving *bool
		var formers, records, heads, marked, deployed, requestedRows []byte
		if err := rows.Scan(append(append(row.ScanTargets(), view.inputs.Targets()...),
			&projectKeys, &serving, &formers, &records, &heads, &mapped, &marked, &deployed, &requestedRows)...); err != nil {
			return nil, fmt.Errorf("read the stored facts of %s's checks: %w", key, err)
		}
		answers, err := delivery.DecodeCurrentDeploys(deployed)
		if err != nil {
			return nil, err
		}
		view.deploys = make(map[string]checkkit.CurrentDeploysAnswer, len(answers))
		for repo, deploys := range answers {
			view.deploys[repo] = checkkit.CurrentDeploysAnswer{Deploys: deploys}
		}
		ci := &checkkit.CloseCI{Bucket: s.Deps.CIRecords != nil, Dispatch: s.Deps.DispatchChecks, MapRepos: make(map[string]bool, len(mapped))}
		for _, repo := range mapped {
			ci.MapRepos[repo] = true
		}
		if ci.Words, ci.Event, err = checkkit.Of(s.Server).CloseCIWords(projectKeys, serving); err != nil {
			return nil, err
		}
		if ci.Records, err = cievents.DecodeHeadRecords(records); err != nil {
			return nil, err
		}
		ci.Maps = slices.Clone(heads)
		if ci.Formers, err = checkkit.CloseFormersOf(formers); err != nil {
			return nil, err
		}
		if ci.Marks, err = checkkit.FallbackMarksOfJSON(marked, asks); err != nil {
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
			view.requestedStored = make(map[checkkit.CloseRequestedHead]bool, len(stored))
			for _, raw := range stored {
				var row checkkit.CloseRequestedHead
				if err := checkkit.UnmarshalTuple(raw, &row.Row.Repo, &row.Row.Number, &row.Sha, &row.State); err != nil {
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

func (s *Server) readContainingMerges(ctx context.Context, q core.Queryer, read *checkkit.CloseCheckRead, keys checkkit.CloseKeySet, view *closeView) error {
	containing := maps.Clone(keys.Containing)
	for at := range read.Copies.Containing {
		checkkit.AddKey(&containing, at)
	}
	view.containing = make(map[[2]string][]workflowstore.ContainingMerge, len(containing))
	for at := range containing {
		merges, err := checkkit.ChildContainingMerges(ctx, q, at[0], at[1])
		if err != nil {
			return err
		}
		view.containing[at] = merges
	}
	return nil
}

func (v *closeView) factsOf(issue string, proposed, discovers bool, remote *checkkit.CloseRemote,
	requested *checkkit.CloseRequested, now time.Time) *checkkit.ViewFacts {
	facts, ci := v.snapshot.Stored, v.stored
	if proposed {
		facts, ci = *v.snapshot.Proposed, v.proposed
	}
	if ci == nil {
		ci = &checkkit.CloseCI{}
	}
	if remote == nil {
		remote = &checkkit.CloseRemote{}
	}
	f := &checkkit.ViewFacts{
		Issue: issue, Now: now, DiscoversForAPI: discovers, Proposed: proposed, Facts: facts, Asked: v.asked, Ci: ci,
		Containing: v.containing, DeploysForAPI: v.deploys, Remote: remote, Requested: requested,
		Predicates:     make(map[delivery.CloseHeadQuery]delivery.CloseHeadFact, len(facts.Predicates)),
		Branches:       make(map[delivery.CloseBranchQuery]delivery.CloseBranchFact, len(facts.Branches)),
		Linked:         make(map[string][]delivery.MergedPullRequest, len(facts.Linked)),
		LandingsForAPI: make(map[[2]string][]delivery.MergedPullRequest, len(facts.Landings)),
		Merged:         make(map[checkkit.MergeRow]delivery.MergedPullRequest, len(facts.Merged)),
		HoldsForAPI:    make(map[[3]string]delivery.CloseHoldFact, len(facts.Holds)),
		Contained:      make(map[string][]delivery.ContainmentIndex, len(facts.Containment)),
	}
	for _, fact := range facts.Predicates {
		f.Predicates[delivery.CloseHeadQuery{Repo: strings.ToLower(fact.Repo), Commit: fact.Commit}] = fact
	}
	for _, fact := range facts.Branches {
		f.Branches[delivery.CloseBranchQuery{Repo: strings.ToLower(fact.Repo), Branch: fact.Branch, Commit: fact.Commit}] = fact
	}
	for _, entry := range facts.Linked {
		f.Linked[strings.ToLower(entry.Repo)] = entry.Pulls
	}
	for _, entry := range facts.Landings {
		f.LandingsForAPI[[2]string{strings.ToLower(entry.Repo), entry.Branch}] = entry.Pulls
	}
	for _, pull := range facts.Merged {
		if _, held := f.Merged[checkkit.MergeRowOf(pull.Repo, pull.Number)]; !held {
			f.Merged[checkkit.MergeRowOf(pull.Repo, pull.Number)] = pull
		}
	}
	for _, fact := range facts.Holds {
		f.HoldsForAPI[[3]string{strings.ToLower(fact.Repo), fact.Commit, fact.Merge}] = fact
	}
	for _, fact := range facts.Containment {
		key := strings.ToLower(fact.Repo)
		f.Contained[key] = append(f.Contained[key], fact.Index())
	}
	if requested != nil {
		active := &checkkit.CloseRequested{Predicates: map[[2]string]checkkit.PredicateAnswer{}, Branches: requested.Branches}
		f.Facts.Heads = slices.Clone(f.Facts.Heads)
		pairs := slices.SortedFunc(maps.Keys(requested.Heads), func(a, b [2]string) int {
			if order := strings.Compare(a[0], b[0]); order != 0 {
				return order
			}
			return strings.Compare(a[1], b[1])
		})
		for _, pair := range pairs {
			for _, head := range requested.Heads[pair] {
				if v.requestedStored[checkkit.CloseRequestedHeadOf(head)] {
					continue
				}
				active.Predicates[pair] = requested.Predicates[pair]
				f.Facts.Heads = slices.DeleteFunc(f.Facts.Heads, func(stored delivery.AttributedHead) bool {
					return stored.Number == head.Number && strings.EqualFold(stored.RowRepo(), head.RowRepo())
				})
				f.Facts.Heads = append(f.Facts.Heads, head)
			}
		}
		for pair, answer := range requested.Predicates {
			if len(requested.Heads[pair]) == 0 {
				active.Predicates[pair] = answer
			}
		}
		f.Requested = active
	}
	return f
}
