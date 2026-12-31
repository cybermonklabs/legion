package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

type reportCapableAuthority struct {
	*taskConfirmationTestClient
}

func (reportCapableAuthority) SubmitRunReportBody(context.Context, string, string, string, []byte) (dispatch.ReportAnswer, error) {
	return dispatch.ReportAnswer{}, nil
}

func TestTheAgentRunBootRequiresASavedReportSender(t *testing.T) {
	t.Parallel()
	if err := wireAgentReports(nil, plainDispatch{}, nil, quietLogger()); err != nil {
		t.Fatalf("a deployment without agent runs needs no report sender: %v", err)
	}
	for _, capable := range []bool{false, true} {
		t.Run(map[bool]string{false: "no report sender", true: "a report sender"}[capable], func(t *testing.T) {
			p, _, w, st, _ := decideRig(t)
			if capable {
				w.dispatch = reportCapableAuthority{&taskConfirmationTestClient{}}
			}
			err := wireAgentReports(p.agentRuns, w.dispatch, st, quietLogger())
			if !capable {
				if err == nil || !strings.Contains(err.Error(), "saved report") {
					t.Fatalf("boot decision=%v, want a refusal naming saved reports", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			p.agentRuns.mu.RLock()
			wired := p.agentRuns.reports != nil
			p.agentRuns.mu.RUnlock()
			if !wired {
				t.Fatal("the accepted boot has no saved report sender")
			}
		})
	}
}
