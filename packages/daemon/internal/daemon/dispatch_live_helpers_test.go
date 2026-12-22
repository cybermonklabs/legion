//go:build e2e

package daemon

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// liveDispatchAttribute is one attribute as the running Dispatch declares it.
type liveDispatchAttribute struct {
	Kind           string `json:"kind"`
	Since          int    `json:"since"`
	CreatableSince int    `json:"creatable_since"`
	Default        any    `json:"default"`
}

// liveDispatchSchema is the version and typed block attributes served by GET /api/v1/schema/blocks.
type liveDispatchSchema struct {
	Version int `json:"version"`
	Types   []struct {
		Name       string                           `json:"name"`
		Attributes map[string]liveDispatchAttribute `json:"attributes"`
	} `json:"types"`
}

func (s liveDispatchSchema) attribute(t *testing.T, block, name string) liveDispatchAttribute {
	t.Helper()
	for _, typ := range s.Types {
		if typ.Name == block {
			if attr, ok := typ.Attributes[name]; ok {
				return attr
			}
		}
	}
	t.Fatalf("schema %d declares no %s.%s", s.Version, block, name)
	return liveDispatchAttribute{}
}

func readLiveDispatchSchema(r *ownerStepsRig) liveDispatchSchema {
	r.t.Helper()
	var schema liveDispatchSchema
	if err := r.personRead("/api/v1/schema/blocks", &schema); err != nil {
		r.t.Fatal(err)
	}
	return schema
}

// countIssueArtifacts reads all artifact rows for an issue in the scratch Dispatch database.
func countIssueArtifacts(t *testing.T, conn *pgx.Conn, issue string) int {
	t.Helper()
	var count int
	if err := conn.QueryRow(t.Context(), `select count(*) from artifacts where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
