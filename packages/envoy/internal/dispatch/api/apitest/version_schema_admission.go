//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const DeclaredNewerElement = "\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"

type DeclaredVariant struct {
	Name     string
	Unknown  bool
	Declares int
	Newer    bool
}

func StoreDeclaredVersion(t *testing.T, database *store.Store, artifactID string, number int, v DeclaredVariant) string {
	t.Helper()
	AddVersionFormTable(t, database)
	stored := VersionText(t, database, artifactID, number)
	if v.Unknown {
		stored += DeclaredNewerElement
	}
	var declared *int
	if v.Declares > 0 {
		declared = &v.Declares
	}
	var written int64
	if err := database.Pool.QueryRow(context.Background(), `
		with version as (
			update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2
			returning id
		), form as (
			insert into artifact_version_forms (version_id, schema_version)
			select id, $4::integer from version
			on conflict (version_id) do update set schema_version = excluded.schema_version
		)
		select count(*) from version`,
		artifactID, number, stored, declared).Scan(&written); err != nil || written != 1 {
		t.Fatalf("store version %d of %s as %s: %v (%d rows)", number, artifactID, v.Name, err, written)
	}
	return stored
}

type newerElementWriter interface {
	InjectUnknownElementForTest(ctx context.Context, artifactID string) error
}

// StoreNewerElement gives the open document of a declared version the element that its text names,
// as an edit whose version is stored.
func StoreNewerElement(t *testing.T, documents newerElementWriter, database *store.Store, artifactID string, number int, v DeclaredVariant) {
	t.Helper()
	if !v.Unknown {
		return
	}
	before := StoredUpdateCount(t, database, artifactID)
	if err := documents.InjectUnknownElementForTest(t.Context(), artifactID); err != nil {
		t.Fatalf("write %s into %s: %v", v.Name, artifactID, err)
	}
	AwaitStoredUpdates(t, database, artifactID, before+1)
	SeedExec(t, database, "store the newer element's version", `
		update artifact_versions stored
		set head_version = head.version, doc_update_version = head.version, doc_update_row = head.xmin::text
		from (select version, xmin from doc_updates where artifact_id = $1::uuid order by version desc limit 1) head
		where stored.artifact_id = $1::uuid and stored.number = $2`, artifactID, number)
}

func InsertDeclaredVersion(t *testing.T, database *store.Store, artifactID string, number int, markdown string, v DeclaredVariant) {
	t.Helper()
	AddVersionFormTable(t, database)
	if v.Unknown {
		markdown += DeclaredNewerElement
	}
	var declared *int
	if v.Declares > 0 {
		declared = &v.Declares
	}
	var written int64
	if err := database.Pool.QueryRow(context.Background(), `
		with version as (
			insert into artifact_versions (artifact_id, number, markdown, authors, renderer_version, doc_update_version)
			select artifact_id, $2, $3, authors, renderer_version, doc_update_version
			from artifact_versions where artifact_id = $1::uuid and number = $2 - 1
			returning id
		), form as (
			insert into artifact_version_forms (version_id, schema_version)
			select id, $4::integer from version
		)
		select count(*) from version
	`, artifactID, number, markdown, declared).Scan(&written); err != nil || written != 1 {
		t.Fatalf("insert version %d of %s as %s: %v (%d rows)", number, artifactID, v.Name, err, written)
	}
}

func DeclaredIssue(t *testing.T, handler http.Handler, project, spec string) model.Issue {
	t.Helper()
	response := CreateIssueRequest(t, handler, map[string]any{"project": project, "title": "A declared version", "spec": spec, "force": true})
	if response.Code != http.StatusCreated {
		t.Fatalf("create an issue of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response)
}
