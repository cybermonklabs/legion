package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const (
	scopedCloseSource = "acme/legion"
	scopedCloseCheck  = "c-source"
	scopedClosePull   = 9
)

func scopedReadState(id string, state record.CheckState, repo, head string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		check, held := read.check(id)
		if !held {
			return fmt.Errorf("the read holds no check %s", id)
		}
		if id == scopedCloseCheck && check.CIRepo != "Acme/Legion.git" {
			return fmt.Errorf("actual Dispatch response lost ci_repo: %+v", check)
		}
		if head != "" {
			if check.When != dispatch.CheckBeforeMerge {
				return fmt.Errorf("%s = %+v, want before_merge at %s/%s", id, check, repo, head)
			}
			subject, named := subjectAt(check.PassStands.Subjects, head)
			subjectRepo := subject.Basis.Repo
			if subjectRepo == "" {
				subjectRepo = liveRepo
			}
			if len(check.PassStands.Subjects) != 1 || !named || subjectRepo != repo {
				return fmt.Errorf("%s subjects = %+v, want only %s at %s", id, check.PassStands.Subjects, repo, head)
			}
			if check.PassStands.Answer != subject.Answer {
				return fmt.Errorf("%s aggregate answer = %q, want its sole subject's %q", id, check.PassStands.Answer, subject.Answer)
			}
			check.PassStands = dispatch.PassStands{
				Answer: subject.Answer, Reason: subject.Reason, Results: subject.Results, Commit: subject.Basis.Commit,
			}
		}
		if record.CloseCheckOf(check).State != state {
			return fmt.Errorf("%s = %+v, want %s", id, check, state)
		}
		return nil
	}
}

func retractScopedPrimaryPass(t *testing.T, r *doneByChecksRig, pass string) time.Time {
	t.Helper()
	r.person(http.MethodPost, "/api/v1/results/"+pass+"/retract",
		map[string]string{"reason": "The primary observation is withdrawn; a source pass cannot replace it."}, http.StatusCreated, nil)
	return r.awaitApplied("the withdrawn primary proof", r.key, func(event doneByChecksEvent) bool {
		return event.Type == "result.retracted" && strings.Contains(string(event.Payload), pass)
	})
}

func requireScopedCloseHeld(t *testing.T, r *doneByChecksRig, after string) {
	t.Helper()
	if row := r.issueRow(r.key); row.Phase != phase.Verifying || row.ClosedOnChecksAt != nil {
		t.Fatalf("%s closed prematurely: %+v", after, row)
	}
}
