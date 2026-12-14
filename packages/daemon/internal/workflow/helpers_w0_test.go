package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
