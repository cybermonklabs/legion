//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

// DefinitionRow is a definition on a person's list, and the document whose word it defines.
type DefinitionRow struct{ ID, Document string }

// DefinedAt gives login a definition made at the time at. Two of one time are two of equal
// created_at, and one of another login between them stands on its own person's list alone.
func (rig *RewriteRig) DefinedAt(login string, at time.Time) DefinitionRow {
	rig.T.Helper()
	document := apitest.UploadDocument(rig.T, rig.Handler, "/api/v1/projects/RWD", fmt.Sprintf("defined-%s.md", uuid.NewString()),
		"# Brief\n\nThe store holds the held texts.\n").Artifact.ID
	row := DefinitionRow{ID: rig.Define(login, map[string]any{"document": document, "words": []string{"store"}}).ID, Document: document}
	if _, err := rig.Database.Pool.Exec(context.Background(), `update definitions set created_at = $2 where id = $1::uuid`, row.ID, at); err != nil {
		rig.T.Fatalf("date definition %s: %v", row.ID, err)
	}
	return row
}

// TakeOffTheList deletes the document of row. Nothing deletes a definition itself.
func (rig *RewriteRig) TakeOffTheList(row DefinitionRow) {
	rig.T.Helper()
	apitest.MarkDeleted(rig.T, rig.Database, row.Document, 1)
}
