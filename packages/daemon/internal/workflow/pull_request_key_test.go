package workflow

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const (
	sharedBranch = "legion/LEGION-208"
	secondBase   = "legion/LEGION-208-ci-base"
)

type rowStands struct {
	state             record.PullRequestState
	base, head, merge string
}

func (s rowStands) String() string {
	if s.merge != "" {
		return fmt.Sprintf("%s onto %s at %s, merged as %s", s.state, s.base, s.head, s.merge)
	}
	return fmt.Sprintf("%s onto %s at %s", s.state, s.base, s.head)
}

func mustSpend(t *testing.T, what string, result intake.Result) {
	t.Helper()
	if result.Refusal != nil {
		t.Fatalf("%s was refused: %+v", what, result.Refusal)
	}
}
