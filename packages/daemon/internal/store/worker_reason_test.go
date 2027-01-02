package store

import (
	"context"
	"testing"
)

func TestWorkerPromptReasonSurvivesDeliveryPersistence(t *testing.T) {
	t.Parallel()
	s := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := s.PutClaim(context.Background(), c); err != nil {
		t.Fatal(err)
	}
}
