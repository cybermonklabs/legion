package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// cacheDocument writes the cache row of key's document of step, artifact, that no person has
// approved: the record knows artifact as one of the root's design documents, and nothing more.
func cacheDocument(t *testing.T, pool *pgxpool.Pool, key string, step record.DesignStep, artifact string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutApproval(t.Context(), tx, record.DesignApproval{Issue: key, Step: step, ArtifactID: artifact})
	})
}

// specApprovalRead is the approval seed's read of Dispatch for root at generation: its primary
// document, artifact, which a person approved at approved.
func specApprovalRead(root string, generation uint64, artifact string, approved int) intake.ApprovalRead {
	return intake.ApprovalRead{Root: root, Generation: generation, Documents: []intake.ApprovalDocument{{Step: record.DesignStepSpec,
		ArtifactID: artifact, ApprovedVersion: approved, Mark: record.EventMark{Seq: int64(10 + approved)}, Actor: approvalReviewer}}}
}

// specApprovals is approval as the one record an issue holds, the record of its spec step.
func specApprovals(approval record.DesignApproval) map[record.DesignStep]record.DesignApproval {
	approval.Step = record.DesignStepSpec
	return map[record.DesignStep]record.DesignApproval{record.DesignStepSpec: approval}
}
