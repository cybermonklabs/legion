package record

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A start's task may carry the plugin contract it needs (SuperviseRequest.MinPluginContract). Only
// a start with a task carries one, never a negative one, and a row that carries none writes no key,
// so a release before the field still decodes it.
func TestOnlyAStartWithATaskCarriesAPluginFloor(t *testing.T) {
	t.Parallel()
	start := SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, Task: "implement it"}
	for _, tc := range []struct {
		name string
		row  func(SuperviseRequest) SuperviseRequest
		ok   bool
	}{
		{name: "a start with a task and a floor", row: func(r SuperviseRequest) SuperviseRequest { r.MinPluginContract = 300; return r }, ok: true},
		{name: "a start with a task and no floor", row: func(r SuperviseRequest) SuperviseRequest { return r }, ok: true},
		{name: "a start with no task and a floor", row: func(r SuperviseRequest) SuperviseRequest { r.Task, r.MinPluginContract = "", 300; return r }},
		{name: "a suspend with a floor", row: func(r SuperviseRequest) SuperviseRequest { r.Op, r.MinPluginContract = "suspend", 300; return r }},
		{name: "a negative floor", row: func(r SuperviseRequest) SuperviseRequest { r.MinPluginContract = -1; return r }},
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
	if strings.Contains(string(plain), "minPluginContract") {
		t.Fatalf("a start with no floor encodes %s, want no minPluginContract key", plain)
	}
	marked := start
	marked.MinPluginContract = 300
	encoded, err := json.Marshal(marked)
	if err != nil {
		t.Fatal(err)
	}
	var back SuperviseRequest
	if err := json.Unmarshal(encoded, &back); err != nil || back.MinPluginContract != 300 {
		t.Fatalf("the marked start %s decodes as %+v, %v; want floor 300", encoded, back, err)
	}
}

// An architect's start with a task may name the run of the owner step it carries
// (SuperviseRequest.OwnerStep); no other row may, and a start that names none writes no key.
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
		{name: "a suspend", row: func(r SuperviseRequest) SuperviseRequest { r.Op, r.OwnerStep = "suspend", run; return r }},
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
