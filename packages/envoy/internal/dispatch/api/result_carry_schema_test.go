package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestACarriedResultCommitsNoCopiedEvidenceAfterTwoSchemaMoves(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newCarryRig(t, twoChecks)
	rig.carrySourceResult(t, formerA, "pass")
	rig.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerA, formerB, 10))
	before := lastEventID(t, rig.database)
	var rowsBefore int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from check_results where issue_key = $1`, carryIssue).Scan(&rowsBefore); err != nil {
		t.Fatal(err)
	}
	installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	response := bearerRequest(t, rig.handler, http.MethodPost, carryWritePath, carryBody(formerA, formerB))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("carry=%d %s, want 503", response.Code, response.Body.String())
	}
	var rowsAfter, carried int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*), count(*) filter (where carried_from is not null) from check_results where issue_key = $1`, carryIssue).Scan(&rowsAfter, &carried); err != nil {
		t.Fatal(err)
	}
	if rowsAfter != rowsBefore || carried != 0 || lastEventID(t, rig.database) != before {
		t.Fatalf("carry stored rows=%d before=%d carried=%d or an event", rowsAfter, rowsBefore, carried)
	}
}
