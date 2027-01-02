package record

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestOnlyAnArchitectsStartWithATaskNamesAnOwnerStep(t *testing.T) {
	t.Parallel()
	run := &NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}
	start := SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 1, Task: "Accept LEGION-208."}
	for _, tc := range []struct {
		name string
		row  func(SuperviseRequest) SuperviseRequest
		ok   bool
	}{
		{name: "an architect's start with a task", row: func(r SuperviseRequest) SuperviseRequest { r.OwnerStep = run; return r }, ok: true},
		{name: "an architect's start with no task", row: func(r SuperviseRequest) SuperviseRequest { r.Task, r.OwnerStep = "", run; return r }},
		{name: "another role's start", row: func(r SuperviseRequest) SuperviseRequest { r.Role, r.OwnerStep = claim.RoleTester, run; return r }},
		{name: "a step stop", row: func(r SuperviseRequest) SuperviseRequest { r.Op, r.OwnerStep = "step_stop", run; return r }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateOutboxPayload("LEGION-208", tc.row(start))
			if tc.ok != (err == nil) {
				t.Fatalf("validateOutboxPayload = %v, want taken %t", err, tc.ok)
			}
		})
	}
	plain, err := json.Marshal(start)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "ownerStep") {
		t.Fatalf("a start naming no owner step encodes %s, want no ownerStep key", plain)
	}
}
