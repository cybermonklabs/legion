package apitest

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// SeedRoleDocumentAsFile does the same database work with the recorder set and unset: the same
// values and errors, and the same statements in the same order. Each copy migrates its own
// database and seeds an issue before the target helper runs. The target span is required even
// though the prerequisite seeds also record spans. Readback uses the returned id for both the
// artifact and its version, printing their persisted values rather than the random id.
//
// Both copies set the pool's acquire-ping policy before construction and leave the migration lock
// watch on the same unmoving clock, as deliverytest and textversionstest do, so timing decides no
// ping or watch connection. Every statement, ping and connection is still compared.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"DISPATCH_TEST_DATABASE_URL"},
		Spans:     []string{"seed apitest.SeedRoleDocumentAsFile"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			database, err := store.OpenConfiguredForTest(ctx, testdb.DatabaseOn(t, os.Getenv("DISPATCH_TEST_DATABASE_URL"), "", "apitest_setunset"), store.PingEveryAcquireForTest)
			if err != nil {
				t.Fatal(err)
			}
			defer database.Pool.Close()
			store.SetLockingClockForTest(database, clocktest.New(time.Unix(0, 0).UTC()))
			if err := database.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			textversionstest.SeedIssue(t, database)

			const name, kind, contentType = "plan.md", "file", "text/plain; charset=utf-8"
			content := []byte("The plan, typed in an editor and saved as a file.\n")
			id := SeedRoleDocumentAsFile(t, database.Pool, textversionstest.Issue, name, kind, contentType, content)

			var artifactID, issue, project, slug, storedName, storedKind, creator string
			var noRole, primary bool
			err = database.Pool.QueryRow(ctx, `
				select id::text, issue_key, project_key, slug, name, kind, role is null, is_primary, created_by::text
				  from artifacts where id = $1::uuid`, id).
				Scan(&artifactID, &issue, &project, &slug, &storedName, &storedKind, &noRole, &primary, &creator)
			setunset.Value(t, "artifact: returned id matches %t, issue %s, project %s, slug %s, name %s, kind %s, no role %t, primary %t, creator %s, %v",
				artifactID == id, issue, project, slug, storedName, storedKind, noRole, primary, creator, err)
			if err != nil {
				t.Fatal(err)
			}
			if artifactID != id || issue != textversionstest.Issue || project != textversionstest.Project ||
				slug != "plan-md" || storedName != name || storedKind != kind || !noRole || primary ||
				creator != `{"id": "alice", "kind": "user"}` {
				t.Fatal("SeedRoleDocumentAsFile's returned id does not name the expected artifact")
			}

			var versionArtifact, mime, hash, authors string
			var number, size int
			var storedContent []byte
			var noMarkdown bool
			err = database.Pool.QueryRow(ctx, `
				select artifact_id::text, number, content, mime, size, sha256, authors::text, markdown is null
				  from artifact_versions where artifact_id = $1::uuid and number = 1`, id).
				Scan(&versionArtifact, &number, &storedContent, &mime, &size, &hash, &authors, &noMarkdown)
			setunset.Value(t, "version: returned id matches %t, number %d, content %q, mime %s, size %d, sha256 %s, authors %s, no markdown %t, %v",
				versionArtifact == id, number, storedContent, mime, size, hash, authors, noMarkdown, err)
			if err != nil {
				t.Fatal(err)
			}
			if versionArtifact != id || number != 1 || !bytes.Equal(storedContent, content) || mime != contentType ||
				size != len(content) || hash != files.SHA256(content) || authors != `[{"id": "alice", "kind": "user"}]` || !noMarkdown {
				t.Fatal("SeedRoleDocumentAsFile's returned id does not name the expected file version")
			}
		},
	})
}
