package api

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type joinedVerificationBasis struct {
	Artifact string            `json:"artifact"`
	Branch   string            `json:"branch"`
	Checks   map[string]string `json:"checks"`
	Sequence int64             `json:"sequence"`
}

type joinedLiveVerification struct {
	artifact string
	checks   []displaymodel.CheckBlock
}

func (*joinedLiveVerification) Error() string {
	return "read live Verification before settling the joined delivery"
}

func requiredCheckWords(node *pmdoc.Node) string {
	check := *node
	check.Attrs.Block = maps.Clone(node.Attrs.Block)
	delete(check.Attrs.Block, "branches")
	text, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{&check}})
	if err != nil || text == "" {
		return ""
	}
	return refs.BlockTextSum(text)
}

func requiredCheckWordsFor(checks []displaymodel.CheckBlock, applicable []string) map[string]string {
	words := make(map[string]string, len(applicable))
	for _, check := range checks {
		if slices.Contains(applicable, check.BlockID) {
			words[check.BlockID] = check.RequiredWords
		}
	}
	return words
}

func (proof joinedVerificationBasis) checksFor(repo string, checks []displaymodel.CheckBlock) map[string]string {
	ids := checkapply.ChecksForPR(checkapply.DocOf(checkapplyChecks(checks)), repo, proof.Branch)
	return requiredCheckWordsFor(checks, ids)
}

func (proof joinedVerificationBasis) matches(repo string, checks []displaymodel.CheckBlock) bool {
	return maps.Equal(proof.Checks, proof.checksFor(repo, checks))
}

func (s *server) joinedVerificationHolds(ctx context.Context, tx pgx.Tx, issue, repo, branch string, proof *joinedVerificationBasis, results []string, legacySeq *int64, finalSeq int64, mergeUpper time.Time, live *joinedLiveVerification) (bool, error) {
	artifact, held, err := s.verificationDocument(ctx, tx, issue, "")
	if err != nil {
		return false, err
	}
	legacy := proof == nil
	if legacy {
		if !held {
			return len(results) == 0, nil
		}
		if legacySeq == nil {
			return false, nil
		}
		proof = &joinedVerificationBasis{Artifact: artifact.ID, Branch: branch, Sequence: *legacySeq}
	}
	if proof.Branch != branch || slices.Contains(slices.Collect(maps.Values(proof.Checks)), "") {
		return false, nil
	}
	if proof.Artifact != artifact.ID {
		return false, nil
	}
	if !held {
		return true, nil
	}
	version, required, err := readVerificationApproval(ctx, tx, artifact.ID)
	if err != nil {
		return false, err
	}
	if legacy && !required {
		return false, nil
	}
	versions := []int{version}
	if required {
		versions, err = joinedVerificationVersions(ctx, tx, issue, *proof, finalSeq, mergeUpper)
		if err != nil {
			return false, err
		}
	}
	if legacy {
		if len(versions) == 0 || versions[0] == 0 {
			return false, nil
		}
		checks, err := approvedCheckBlocks(ctx, tx, artifact.ID, versions[0], "", nil)
		if err != nil {
			return false, err
		}
		proof.Checks = proof.checksFor(repo, checks)
		holds, err := joinedVerificationResultsHold(ctx, tx, issue, *proof, results)
		if err != nil || !holds {
			return holds, err
		}
	}
	for _, version := range versions {
		if version == 0 {
			holds, err := joinedLiveVerificationHolds(ctx, tx, issue, repo, *proof, mergeUpper, live)
			if err != nil || !holds {
				return holds, err
			}
			continue
		}
		checks, err := approvedCheckBlocks(ctx, tx, artifact.ID, version, "", nil)
		if err != nil || !proof.matches(repo, checks) {
			return false, err
		}
	}
	return true, nil
}

func joinedVerificationResultsHold(ctx context.Context, tx pgx.Tx, issue string, proof joinedVerificationBasis, results []string) (bool, error) {
	if len(results) == 0 {
		return true, nil
	}
	rows, err := tx.Query(ctx, `
		select check_block_id, check_version, check_sha256
		from check_results
		where id = any($1::text[]::uuid[]) and check_issue_key = $2 and check_artifact_id = $3
		  and verdict = 'pass' and event_seq <= $4`, results, issue, proof.Artifact, proof.Sequence)
	if err != nil {
		return false, err
	}
	type priorResult struct {
		Block   string
		Version int
		Digest  string
	}
	prior, err := pgx.CollectRows(rows, pgx.RowToStructByPos[priorResult])
	if err != nil || len(prior) != len(results) {
		return false, err
	}
	for _, result := range prior {
		checks, err := approvedCheckBlocks(ctx, tx, proof.Artifact, result.Version, result.Block, nil)
		if err != nil {
			return false, err
		}
		if len(checks) != 1 || checks[0].SHA256 != result.Digest || checks[0].RequiredWords == "" ||
			proof.Checks[result.Block] != checks[0].RequiredWords {
			return false, nil
		}
	}
	return true, nil
}

func joinedLiveVerificationHolds(ctx context.Context, tx pgx.Tx, issue, repo string, proof joinedVerificationBasis, mergeUpper time.Time, live *joinedLiveVerification) (bool, error) {
	if live == nil {
		return false, &joinedLiveVerification{artifact: proof.Artifact}
	}
	if live.artifact != proof.Artifact {
		return false, nil
	}
	rows, err := tx.Query(ctx, `
		select (payload->'version'->>'number')::int, created_at >= $4
		from events
		where issue_key = $1 and seq > $2 and type = 'artifact.version' and payload->>'artifact_id' = $3
		order by seq`, issue, proof.Sequence, proof.Artifact, mergeUpper)
	if err != nil {
		return false, err
	}
	type version struct {
		Number     int
		AfterWrite bool
	}
	versions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[version])
	if err != nil {
		return false, err
	}
	latest := proof.Checks
	for _, v := range versions {
		checks, err := approvedCheckBlocks(ctx, tx, proof.Artifact, v.Number, "", nil)
		if err != nil {
			return false, err
		}
		latest = proof.checksFor(repo, checks)
		if !v.AfterWrite && !maps.Equal(proof.Checks, latest) {
			return false, nil
		}
	}
	// Later versions explain the live read without changing the proof at the write.
	return maps.Equal(latest, proof.checksFor(repo, live.checks)), nil
}

func joinedVerificationVersions(ctx context.Context, tx pgx.Tx, issue string, proof joinedVerificationBasis, finalSeq int64, mergeUpper time.Time) ([]int, error) {
	rows, err := tx.Query(ctx, `
		with parents as materialized (
			select e.seq, e.created_at, e.payload->>'parent' as parent
			from events e
			where e.issue_key = $2 and (e.type = 'issue.created' or e.payload->'changed' ? 'parent')
		), changes as materialized (
			select r.event_seq as seq, coalesce(r.recorded_at, e.created_at) as created_at
			from artifact_reviews r
			join events e on e.issue_key = $2 and e.seq = r.event_seq
			where r.artifact_id = $1 and r.event_seq > $3
			union all
			select seq, created_at from parents where seq > $3
		), cuts as (
			select $3::bigint as seq
			union
			select seq from changes
			where seq < $4 and seq < coalesce((select min(seq) from changes where created_at >= $5), $4)
		)
		select coalesce(approved.version, 0) from cuts
		join issues i on i.key = $2
		left join lateral (
			select seq, parent from parents where seq <= cuts.seq order by seq desc limit 1
		) held on true
		left join lateral (`+docs.StandingDesignVersionAtSQL("$1", "cuts.seq", "(case when held.seq is null then i.parent_key else held.parent end)")+`) approved on true
		group by coalesce(approved.version, 0)
		order by min(cuts.seq)`,
		proof.Artifact, issue, proof.Sequence, finalSeq, mergeUpper)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}
