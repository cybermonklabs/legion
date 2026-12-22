package main

import (
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestDefaultDeploymentAdmitsItsDocumentPage(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		WebDist: schemaAdmissionPageDist(t),
	})
	process.waitHealthy(t)
	mode := readTaskPullRequestPageMode(t, process)
	if mode != "off" {
		t.Fatalf("default deployment's page must declare pull-request creation off, got %q", mode)
	}
	process.createProject(t, "ACME", "Acme")
	_, id := process.createIssueIn(t, "ACME", "Open a plan", ":::plan_task{#task}\nReview it.\n:::\n")
	page := currentBlockManifest(t).deploymentPage(mode, true)
	address := fmt.Sprintf("ws://127.0.0.1:%d/ws/doc/%s?%s", process.port, id, page.query.Encode())
	peer := docstest.Dial(t, address, asUser(dispatchTestLogin), id, crdt.New())
	if scope, err := peer.AwaitAuthentication(t, page.token); err != nil || scope != "read-write" {
		t.Fatalf("default deployment admitted its own page (%d/%d) as %q (%v), want read-write", page.version, page.creatable, scope, err)
	}
}
