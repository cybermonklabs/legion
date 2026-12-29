package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnOutageGeneratedCommentRollsBackWithItsEffectAcrossTwoInstalls(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newOutageRig(t)
	first := rig.send(t, uuid.NewString(), outageJoin(1, 1, "first obligation", "first failure"))
	if first.Code != http.StatusOK {
		t.Fatalf("first outage=%d %s", first.Code, first.Body.String())
	}
	created := decodeBody[legionOutageRecord](t, first)
	var before int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from events where issue_key = $1`, created.Issue).Scan(&before); err != nil {
		t.Fatal(err)
	}
	installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	response := rig.send(t, uuid.NewString(), outageJoin(1, 2, "second obligation", "second failure"))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("overtaken outage=%d %s, want 503", response.Code, response.Body.String())
	}
	var comments, effects, after int
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comments where issue_key = $1),
		       (select count(*) from core_outage_effects where item = 1),
		       (select count(*) from events where issue_key = $1)`, created.Issue).Scan(&comments, &effects, &after); err != nil {
		t.Fatal(err)
	}
	if comments != 1 || effects != 1 || after != before {
		t.Fatalf("comments=%d effects=%d events=%d, want 1, 1, %d", comments, effects, after, before)
	}
}
