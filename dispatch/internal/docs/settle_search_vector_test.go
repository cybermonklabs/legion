package docs

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/store/searchtest"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func TestSettlementVersionsADocumentPastTheSearchVectorLimit(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	before := latestVersionNumber(t, service, artifactID)

	editLiveTree(t, service, artifactID, appendBlocks(t, searchtest.DistinctWords(100_000, "\n\n")))
	settleCurrentGeneration(t, service, artifactID)
	waitForDocumentVersion(t, service.store, artifactID, before+1)
	storetest.MakeVersionWords(t, service.store)

	var opening bool
	if err := service.store.Pool.QueryRow(context.Background(), `
		select search @@ to_tsquery('english', 'w000001') from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, before+1).Scan(&opening); err != nil {
		t.Fatalf("read the settled version's search vector: %v", err)
	}
	if !opening {
		t.Error("the settled version's search vector does not hold w000001, the document's first word")
	}
}
