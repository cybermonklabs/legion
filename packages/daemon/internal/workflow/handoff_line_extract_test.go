package workflow

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// handoffLineExtract is the copy of the handoff fields of task that the skill-scenario rig writes
// its task lines from.
const handoffLineExtract = "handoff_line_extract.txt"

// The product half of the handoff fields' copy: handoff_line_extract.txt, with its two
// placeholders filled, is the two lines task writes for a predecessor's handoff record: the
// record's phase word (handoff_phase) and the version the daemon accepted (handoff_version), one
// line each, in a row. The rig that hands an agent a task line reads the copy itself, so this test
// alone keeps what it writes the daemon's.
func TestTheHandoffLineExtractIsTheFieldsTheTaskWrites(t *testing.T) {
	t.Parallel()
	fields := handoffFields(t)
	for _, placeholder := range []string{"{word}", "{version}"} {
		if !strings.Contains(fields, placeholder) {
			t.Errorf("%s names no %s, which the rig fills in", handoffLineExtract, placeholder)
		}
	}
	issue := record.Issue{Key: "LEGION-208", Title: "root", Phase: phase.Testing}
	handoff := record.PhaseRow{Role: claim.RoleImplementer, HandoffRecord: "implement-7", HandoffVersion: 7}
	filled := strings.NewReplacer("{word}", handoffWord(handoff.Role), "{version}", strconv.Itoa(handoff.HandoffVersion)).Replace(fields)
	written := readTaskOf(t, composedTask(t, issue, WorkingCopy(issue, nil), handoff, nil, PhaseMove{})).lines
	if !strings.Contains("\n"+strings.Join(written, "\n")+"\n", "\n"+filled+"\n") {
		t.Errorf("task writes the lines\n%q\nand %s, filled, is\n%q\nwhich the task does not hold as its lines in a row: change the two in one commit", written, handoffLineExtract, filled)
	}
}

// handoffFields is the lines handoff_line_extract.txt holds, its placeholders unfilled: the lines
// after the blank line that ends the copy's `#` header.
func handoffFields(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(handoffLineExtract)
	if err != nil {
		t.Fatalf("read %s: %v", handoffLineExtract, err)
	}
	_, fields, ok := strings.Cut(string(body), "\n\n")
	if !ok {
		t.Fatalf("%s has no blank line between its `#` header and the fields", handoffLineExtract)
	}
	return strings.TrimSuffix(fields, "\n")
}
