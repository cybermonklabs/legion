//go:build testhooks

package documents_test

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func awaitMarkProjection(t *testing.T, database *store.Store, artifactID, markID string) map[string]any {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("mark %q's durable record in document %s", markID, artifactID), func() (map[string]any, bool) {
		return apitest.FindMarkProjection(t, database, artifactID, markID)
	})
}
