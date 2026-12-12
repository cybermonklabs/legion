package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchblocks"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// A Dispatch of a build before the body-check route answers that route 404, which the client
// reads as dispatch.ErrRouteMissing: a close, a defect report and a backward move's reason are
// then refused 502 DISPATCH_FAILED naming the missing route, and nothing is recorded, so the
// caller retries once the server answers. None proceeds as though the body were taken.
func TestAnOlderDispatchsMissingBodyCheckRecordsNothing(t *testing.T) {
	missing := fmt.Errorf("%w: POST /api/v2/body-checks answered NO_ROUTE: no route", dispatch.ErrRouteMissing)

	t.Run("close_root", func(t *testing.T) {
		h, facts, statuses := newArchitectHarness(t, nil, nil)
		seedTree(t, h, "LEGION-208", "LEGION-209")
		architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
		statuses.checkErr = missing
		refusal := refused(t, h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
			"grantId": architect.grant(t), "issue": "LEGION-208", "reason": "The work moved elsewhere.",
		}, nil), http.StatusBadGateway, "DISPATCH_FAILED")
		if !strings.Contains(refusal, "body-checks") || !strings.Contains(refusal, "retry close_root") {
			t.Fatalf("refusal = %q, want it naming the missing route and the retry", refusal)
		}
		if got := facts.recorded(); len(got) != 0 || len(statuses.acceptances) != 0 {
			t.Fatalf("the refused close applied %#v and wrote %q, want nothing", got, statuses.acceptances)
		}
		if rows := outboxRowsOf(t, h, "LEGION-208"); rows != 0 {
			t.Fatalf("outbox rows after the refused close = %d, want none", rows)
		}
	})

	t.Run("report_defect", func(t *testing.T) {
		h, _, statuses := statusHarness(t)
		acceptPhase(t, h, statusRoot, "retro")
		implementer := newLiveClaim(t, h, statusRoot, claim.RoleImplementer)
		statuses.checkErr = missing
		refused(t, reportDefectAs(h, implementer.grant(t), statusRoot, defectText, defectHead, ""), http.StatusBadGateway, "DISPATCH_FAILED")
		if rows := defectRows(t, h, statusRoot); len(rows) != 0 {
			t.Fatalf("defects = %+v, want none", rows)
		}
	})

	t.Run("request_backward_move", func(t *testing.T) {
		judge := &acceptanceJudge{backwardText: "The move back to implementing, for: the build is broken."}
		h, facts, statuses := newAcceptanceHarness(t, judge, nil)
		worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
		statuses.checkErr = missing
		refusal := refused(t, h.request(http.MethodPost, "/legion/v1/phase/backward", map[string]any{
			"grantId": worker.grant(t), "to": "implementing", "reason": "the build is broken",
		}, nil), http.StatusBadGateway, "DISPATCH_FAILED")
		if !strings.Contains(refusal, "body-checks") || !strings.Contains(refusal, "retry request_backward_move") {
			t.Fatalf("refusal = %q, want it naming the missing route and the retry", refusal)
		}
		if got := facts.recorded(); len(got) != 0 {
			t.Fatalf("the refused move applied %#v, want nothing", got)
		}
	})
}

// A Dispatch of a build before typed_blocks answers a version with no block facts, which the
// client reads as dispatchblocks.ErrNoBlockFacts: register_gate on a basis then refuses its read
// 502 DISPATCH_FAILED and records nothing, rather than read the ancestor's version as one that
// marks no requirement.
func TestAnOlderDispatchsVersionWithoutBlocksRecordsNoGate(t *testing.T) {
	h, facts, statuses, architect := basisHarness(t, nil)
	*statuses = basisWorld(7)
	statuses.blocksErr = fmt.Errorf("read Dispatch artifact %q version 3: %w", pSpec, dispatchblocks.ErrNoBlockFacts)
	before := gateEventsOf(t, h, basisR)
	refused(t, h.request(http.MethodPost, "/legion/v1/gates/register", basisBody(architect.grant(t)), nil), http.StatusBadGateway, "DISPATCH_FAILED")
	if after := gateEventsOf(t, h, basisR); after != before || len(facts.recorded()) != 0 {
		t.Fatalf("the refused registration recorded %d gate facts and %#v, want none", after-before, facts.recorded())
	}
}
