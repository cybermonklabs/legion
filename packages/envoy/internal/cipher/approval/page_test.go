package approval_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestTheApprovalPageKeepsItsExactUnshownCount(t *testing.T) {
	r := newRig(t)
	enrollment, key := r.benSession(t, "pending-page-box")
	first := r.request(t, enrollment, key, "read the deployment key", nil, "", "TEST_SECRET")
	// benSession also made a decided machine-login record. Expand only the
	// pending secret records; the fixture checks the complete SQL answer below.
	ids := storetest.ClonePendingRecords(t, r.st, first.recordID, 251)
	rows, err := r.machine.PendingForApprover(t.Context(), ada, requests.PendingStates{})
	if err != nil || len(rows) != 251 {
		t.Fatalf("complete list = %d, %v", len(rows), err)
	}
	b := r.browser(t)
	b.SignIn(t, first.recordID, person(ada))
	res := b.Page(t, first.recordID)
	if res.Status != 200 {
		t.Fatalf("approval page = %d %s", res.Status, res.Body)
	}
	form, label := approveAll(t, res.Body)
	if label != "Approve all 100 shown" || len(form["record"]) != 100 {
		t.Fatalf("approve all = %q, %v", label, form)
	}
	if strings.Count(res.Body, `name="decision" value="approve">Approve</button>`) != 100 {
		t.Fatal("page does not have exactly 100 individual approval buttons")
	}
	if !strings.Contains(pageText(t, res.Body), "151 more pending requests are not shown here") {
		t.Fatal("page lost the exact 151 unshown count")
	}
	individual := map[string]int{}
	for _, decision := range ciphertest.Forms(t, res.Body) {
		if decision.Action == "/approve" && len(decision.Fields["record"]) == 1 {
			individual[decision.Fields.Get("record")]++
		}
	}
	if len(individual) != 100 {
		t.Fatalf("individual decision forms = %d, want 100", len(individual))
	}
	seen := map[string]bool{}
	for _, id := range form["record"] {
		if seen[id] {
			t.Fatalf("duplicate record %s", id)
		}
		seen[id] = true
		if individual[id] != 1 {
			t.Errorf("record %s must have one individual decision form", id)
		}
	}
	if strings.Count(res.Body, `method="post" action="/approve"`) != 101 ||
		!strings.Contains(res.Body, `href="/approve/`+first.recordID+`?switch=1"`) {
		t.Fatal("the page lost its decision action or current-record switch URL")
	}
	if !seen[first.recordID] || len(ids) != 251 || strings.Count(res.Body, `id="record-`+first.recordID+`"`) != 1 {
		t.Fatal("current record is not present exactly once")
	}
}
