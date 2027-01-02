package daemon

import (
	"bytes"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
)

func TestAStepsCoveringModelReadIsKeptUnderItsIssuesTreeWithNoReadAcrossTheProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	trace := &sqlcheck.Tracer{}
	st, err := store.OpenGated(ctx, testpg.Clone(t, "legion_daemon_test"), pg.Gate{}, trace)
	if err != nil {
		t.Fatalf("open the traced store: %v", err)
	}
	t.Cleanup(st.Close)
	testpg.ForProject(st.Pool())
	const issue = "TEST-41"
	putIssueRow(t, st.Pool(), testpg.Project, issue, issue, "in_progress")
	token, err := claim.NewToken(testpg.Project, issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	w := &workflowRuntime{pool: st.Pool(), log: slog.New(slog.NewTextHandler(&logs, nil))}
	w.keepObservedTotals(ctx, record.LaunchKey{Claim: token, Generation: 2}, record.LaunchRead{Totals: shimwire.Totals{Read: 5}, At: time.Now()},
		testpg.Project, &factTotalsObserver{issue: issue, boundary: time.Now()}, false)
	if logs.Len() != 0 {
		t.Fatalf("the step's covering read was not kept: %s", logs.String())
	}
	if trace.Scoped() == 0 {
		t.Fatalf("premise: the keep of %s's covering read sent no statement under its issue's tree scope", issue)
	}
	if refused := trace.Refused(); len(refused) != 0 {
		t.Fatalf("the keep of a step's covering read under %s's tree scope sent %d statements that read tree state across the project, or that sqlcheck cannot class: %v",
			issue, len(refused), refused)
	}
}
