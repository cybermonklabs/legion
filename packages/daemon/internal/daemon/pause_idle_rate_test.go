package daemon

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type idlePauseReadTrace struct {
	mu     sync.Mutex
	passes []map[string]int
}

func (p *idlePauseReadTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	if strings.Contains(q.SQL, "select distinct issue from claims") && strings.Contains(q.SQL, "state not in ('failed', 'suspended')") {
		p.passes = append(p.passes, make(map[string]int))
	} else if len(p.passes) > 0 && strings.Contains(q.SQL, "select 1 from project_pause_pod_holds where ") && strings.Contains(q.SQL, "select 1 from project_pauses where ") && len(q.Args) == 2 {
		if issue, ok := q.Args[1].(string); ok {
			p.passes[len(p.passes)-1][issue]++
		}
	}
	return ctx
}
func (*idlePauseReadTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTheIdlePassReadsThePauseOncePerIssue(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) { cfg.AdmissionCap = 8 })
	trace := &idlePauseReadTrace{}
	r.o.storeTracer = trace
	issues := []string{r.issue(1), r.issue(2), r.issue(3)}
	for _, issue := range issues {
		r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateWorking))
	}
	r.boot()
	testwait.Eventually(t, "two idle passes", func() bool {
		trace.mu.Lock()
		defer trace.mu.Unlock()
		return len(trace.passes) >= 3
	})
	trace.mu.Lock()
	passes := append([]map[string]int(nil), trace.passes[:len(trace.passes)-1]...)
	trace.mu.Unlock()
	for _, pass := range passes {
		if len(pass) != len(issues) {
			t.Fatalf("idle pass read pause for %v, want one read of each of %v", pass, issues)
		}
		for _, issue := range issues {
			if pass[issue] != 1 {
				t.Fatalf("idle pass read pause %d times for %s, want once: %v", pass[issue], issue, pass)
			}
		}
	}
	t.Logf("idle pause statement: %d calls per pass for %d live issues; production tick %s", len(issues), len(issues), idleTickInterval)
}
