package api

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

type acceptanceRoute struct {
	act, path string
	body      map[string]any
}

var acceptanceRoutes = []acceptanceRoute{
	{act: "sign_off", path: "/legion/v1/signoff"},
	{act: "close request", path: "/legion/v1/roots/close", body: map[string]any{"reason": "The human decided no change is needed."}},
}

func TestEachAcceptanceRefusalNamesItsCauseAndItsNextStep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		judgeErr, applyErr error
		status             int
		code               string
		cause, step        string
	}{
		{name: "the judgement's read of the record fails", judgeErr: errors.New("the read of the record failed"),
			status: http.StatusInternalServerError, code: "RECORD_UNAVAILABLE",
			cause: "the daemon could not read its record of LEGION-208 to judge this {act}, so nothing was recorded. The daemon's log names the cause",
			step:  "retry {act}"},
		{name: "the fact's apply fails", applyErr: errors.New("the apply of the fact failed"),
			status: http.StatusInternalServerError, code: "FACT_APPLY_FAILED",
			cause: "the daemon could not record the {act} of LEGION-208, and the daemon's log names the cause; the retry is safe",
			step:  "retry {act}"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, route := range acceptanceRoutes {
				t.Run(route.act, func(t *testing.T) {
					judge := &acceptanceJudge{err: row.judgeErr}
					h, facts, _ := newAcceptanceHarness(t, judge)
					facts.err = row.applyErr
					architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
					body := map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}
					for key, value := range route.body {
						body[key] = value
					}
					message := refused(t, h.request(http.MethodPost, route.path, body, nil), row.status, row.code)
					say := strings.NewReplacer("{act}", route.act).Replace
					if cause := say(row.cause); !strings.Contains(message, cause) {
						t.Errorf("the %s refusal says %q, want it naming its cause, %q", row.code, message, cause)
					}
					if step := say(row.step); !strings.Contains(message, step) {
						t.Errorf("the %s refusal says %q, want it naming the next step, %q", row.code, message, step)
					}
					if got := facts.recorded(); len(got) != 0 {
						t.Fatalf("facts = %#v, want none applied", got)
					}
				})
			}
		})
	}
}
