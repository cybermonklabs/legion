package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const taskPullRequestPageMode = `<meta name="dispatch-create-task-pull-request" content="%s">`

func schemaAdmissionPageDist(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><html><head></head><body></body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func taskPullRequestPageOff(t *testing.T, process *dispatchProcess) bool {
	t.Helper()
	page := process.call(t, http.MethodGet, "/", "", http.StatusOK)
	return strings.Contains(string(page), fmt.Sprintf(taskPullRequestPageMode, "off"))
}

// taskPullRequestPageNumbers models the build-owned client manifest with the mode the actual page
// receives. Without a mode marker an older page uses its compiled numbers, as it did before the
// deployment setting. For this manifest, withholding pull_request drops creation from 20 to 18.
func taskPullRequestPageNumbers(t *testing.T, process *dispatchProcess) schemaNumbers {
	t.Helper()
	off := taskPullRequestPageOff(t, process)
	numbers := schemaNumbers{pmdoc.BuiltSchemaVersion(), pmdoc.SchemaCreatable()}
	if off {
		numbers.creatable = 18
	}
	return numbers
}

func TestDefaultDeploymentAdmitsItsDocumentPage(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		WebDist: schemaAdmissionPageDist(t),
	})
	process.waitHealthy(t)
	process.createProject(t, "ACME", "Acme")
	_, id := process.createIssueIn(t, "ACME", "Open a plan", ":::plan_task{#task}\nReview it.\n:::\n")
	page := taskPullRequestPageNumbers(t, process)
	url := fmt.Sprintf("ws://127.0.0.1:%d/ws/doc/%s?schema_version=%d&schema_creatable=%d", process.port, id, page.version, page.creatable)
	peer := docstest.Dial(t, url, asUser(dispatchTestLogin), id, crdt.New())
	if scope, err := peer.AwaitAuthentication(t, strconv.Itoa(page.version)); err != nil || scope != "read-write" {
		t.Fatalf("default deployment admitted its own page (%d/%d) as %q (%v), want read-write", page.version, page.creatable, scope, err)
	}
}
