package delivery

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

type joinedLiveVerification struct {
	artifact string
	checks   []displaymodel.CheckBlock
}

func (*joinedLiveVerification) Error() string {
	return "read live Verification before settling the joined delivery"
}

func (s *Server) joinedVerificationHolds(ctx context.Context, tx pgx.Tx, issue, repo, branch string, proof *checkapply.VerificationBasis, results []string, legacySeq *int64, finalSeq int64, mergeUpper time.Time, live *joinedLiveVerification) (bool, error) {
	artifact, held, err := checkkit.Of(s.Server).VerificationDocument(ctx, tx, issue, "")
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
		proof = &checkapply.VerificationBasis{Artifact: artifact.ID, Branch: branch, Sequence: *legacySeq}
	}
	if !proof.On(branch) {
		return false, nil
	}
	if proof.Artifact != artifact.ID {
		return false, nil
	}
	if !held {
		return true, nil
	}
	version, required, err := checkkit.ReadVerificationApproval(ctx, tx, artifact.ID)
	if err != nil {
		return false, err
	}
	if legacy && !required {
		return false, nil
	}
	versions := []int{version}
	if required {
		versions, err = delivery.JoinedVerificationVersions(ctx, tx, issue, proof.Artifact, proof.Sequence, finalSeq, mergeUpper)
		if err != nil {
			return false, err
		}
	}
	if legacy {
		if len(versions) == 0 || versions[0] == 0 {
			return false, nil
		}
		checks, err := checkkit.ApprovedCheckBlocks(ctx, tx, s.Deps.Text, artifact.ID, versions[0], "", nil)
		if err != nil {
			return false, err
		}
		proof.Checks = proof.ChecksFor(repo, checkkit.CheckapplyChecks(checks))
		holds, err := joinedVerificationResultsHold(ctx, tx, s.Deps.Text, issue, *proof, results)
		if err != nil || !holds {
			return holds, err
		}
	}
	for _, version := range versions {
		if version == 0 {
			holds, err := joinedLiveVerificationHolds(ctx, tx, s.Deps.Text, issue, repo, *proof, mergeUpper, live)
			if err != nil || !holds {
				return holds, err
			}
			continue
		}
		checks, err := checkkit.ApprovedCheckBlocks(ctx, tx, s.Deps.Text, artifact.ID, version, "", nil)
		if err != nil || !proof.Matches(repo, checkkit.CheckapplyChecks(checks)) {
			return false, err
		}
	}
	return true, nil
}

func joinedVerificationResultsHold(ctx context.Context, tx pgx.Tx, codec doctext.Codec, issue string, proof checkapply.VerificationBasis, results []string) (bool, error) {
	if len(results) == 0 {
		return true, nil
	}
	prior, err := delivery.JoinedVerificationPasses(ctx, tx, issue, proof.Artifact, proof.Sequence, results)
	if err != nil || len(prior) != len(results) {
		return false, err
	}
	for _, result := range prior {
		checks, err := checkkit.ApprovedCheckBlocks(ctx, tx, codec, proof.Artifact, result.Version, result.Block, nil)
		if err != nil {
			return false, err
		}
		if len(checks) != 1 || checks[0].SHA256 != result.Digest || !proof.Proves(result.Block, checks[0].RequiredWords) {
			return false, nil
		}
	}
	return true, nil
}

func joinedLiveVerificationHolds(ctx context.Context, tx pgx.Tx, codec doctext.Codec, issue, repo string, proof checkapply.VerificationBasis, mergeUpper time.Time, live *joinedLiveVerification) (bool, error) {
	if live == nil {
		return false, &joinedLiveVerification{artifact: proof.Artifact}
	}
	if live.artifact != proof.Artifact {
		return false, nil
	}
	versions, err := delivery.JoinedVerificationVersionsAfter(ctx, tx, issue, proof.Artifact, proof.Sequence, mergeUpper)
	if err != nil {
		return false, err
	}
	// latest is the proof as the newest durable version reads it: its checks are the words that
	// version applies on the proof's branch.
	latest := proof
	for _, v := range versions {
		checks, err := checkkit.ApprovedCheckBlocks(ctx, tx, codec, proof.Artifact, v.Number, "", nil)
		if err != nil {
			return false, err
		}
		held := checkkit.CheckapplyChecks(checks)
		if !v.AfterWrite && !proof.Matches(repo, held) {
			return false, nil
		}
		latest.Checks = proof.ChecksFor(repo, held)
	}
	// Later versions explain the live read without changing the proof at the write.
	return latest.Matches(repo, checkkit.CheckapplyChecks(live.checks)), nil
}
