package actors

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func rolePIDLines(log string, token claim.Token) []string {
	var lines []string
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, `msg="`+RoleProcessLog+`"`) && strings.Contains(line, "claim="+string(token)+" ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// Each role start logs one line naming the claim, the actor's UID and activation, the role's
// generation and the PID its launcher reports; the same report again logs nothing, and a resume
// of the actor (a new activation in its record) logs the role's PID again, so that an operator can
// read whether the resume kept the process. The control is a launcher that reports no process:
// nothing is logged.
func TestEachActorRoleStartAndResumeLogsTheRolesPID(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	g := newRig(t, func(o *Options) { o.Log = slog.New(slog.NewTextHandler(logs, nil)) })
	spec := g.spec(testIssue, claim.RoleTester, 1)
	if _, err := g.r.Spawn(g.ctx, spec); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	if owner.Activation == "" {
		t.Fatal("the rig's actor has no activation in its record")
	}
	want := fmt.Sprintf("actor=%s activation=%s generation=1 pid=42", owner.UID, owner.Activation)
	if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool { return len(rolePIDLines(logs.String(), spec.Claim)) == 1 }) {
		t.Fatalf("the role start logged %q, want one line naming the role's process", rolePIDLines(logs.String(), spec.Claim))
	}
	if line := rolePIDLines(logs.String(), spec.Claim)[0]; !strings.Contains(line, want) {
		t.Fatalf("the role start logged %q, want it to name %s", line, want)
	}
	g.r.reported(spec.Claim)
	if lines := rolePIDLines(logs.String(), spec.Claim); len(lines) != 1 {
		t.Fatalf("the same report logged again: %q", lines)
	}
	resumed := owner
	resumed.Activation = "act-resumed"
	g.r.keep(resumed)
	g.r.reported(spec.Claim)
	lines := rolePIDLines(logs.String(), spec.Claim)
	if len(lines) != 2 || !strings.Contains(lines[1], fmt.Sprintf("actor=%s activation=act-resumed generation=1 pid=42", owner.UID)) {
		t.Fatalf("after a resume the role's process logged %q, want a second line naming the new activation and the same PID", lines)
	}
	other := g.spec(otherIssue, claim.RoleTester, 1)
	g.r.reported(other.Claim)
	if lines := rolePIDLines(logs.String(), other.Claim); len(lines) != 0 {
		t.Fatalf("control: a claim with no actor and no process logged %q", lines)
	}
}
