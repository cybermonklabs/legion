package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// g2ProbeTracer records the statements of one request. Once, when the review's transaction
// reaches the nth statement that holds trigger after it updated the plan's state, it ends the
// person's sign-in through the product's own sign-out, before that statement runs.
type g2ProbeTracer struct {
	mu                sync.Mutex
	recording, marked bool
	pid               uint32
	raw, shown        []string
	trigger           string
	nth, count        int
	fired             bool
	firedAt           int
	end               func() error
	endErr            error
}

func (g *g2ProbeTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.recording {
		return ctx
	}
	pid := conn.PgConn().PID()
	if !g.marked && strings.Contains(data.SQL, "update going_plans set state") {
		g.marked, g.pid = true, pid
	}
	ours := g.marked && pid == g.pid
	g.raw = append(g.raw, data.SQL)
	shown := strings.Join(strings.Fields(data.SQL), " ")
	if len(shown) > 220 {
		shown = shown[:220] + "..."
	}
	g.shown = append(g.shown, fmt.Sprintf("pid=%d tx=%t %s", pid, ours, shown))
	if ours && g.trigger != "" && !g.fired && strings.Contains(data.SQL, g.trigger) {
		g.count++
		if g.count == g.nth {
			g.fired, g.firedAt = true, len(g.raw)
			g.endErr = g.end()
		}
	}
	return ctx
}

func (g *g2ProbeTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// g2ChainReached counts the steps of chain that the statements reach in order, as endingStore's
// gate matches them: each step is the next statement that holds its text.
func g2ChainReached(statements, chain []string) int {
	step := 0
	for _, statement := range statements {
		if step < len(chain) && strings.Contains(statement, chain[step]) {
			step++
		}
	}
	return step
}

func TestG2ProbeAKeyedReviewWhoseReviewerSignedOut(t *testing.T) {
	t.Parallel()
	const original, revised, key = "Original ferry timetable", "Approved ferry timetable", "probe-signed-out"
	chains := []struct {
		name  string
		steps []string
	}{
		{"main's reviewer row", []string{"update going_plans set state", "from going_run_grants", "from people where email", "from user_sessions", "from user_sessions"}},
		{"re-expressed reviewer row", []string{"update going_plans set state", "from going_run_grants", "from user_sessions", "from user_sessions", "from user_sessions"}},
	}
	for _, row := range []struct {
		name, trigger   string
		nth             int
		before, refused bool
	}{
		{name: "live"},
		{name: "signed out before the request", before: true, refused: true},
		{name: "signed out at the run's grant read", trigger: "from going_run_grants", nth: 1, refused: true},
		{name: "signed out at the reviewer's sign-in read", trigger: "from user_sessions", nth: 3, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			plain := storetest.Open(t)
			sessions := peoplestore.NewPgSessionStore(plain.Pool)
			tracer := &g2ProbeTracer{trigger: row.trigger, nth: row.nth, end: func() error {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				return sessions.RevokeSessions(ctx, commandWitnessAlice)
			}}
			database := storetest.Reopened(t, plain, func(config *pgxpool.Config) { config.ConnConfig.Tracer = tracer })
			w := newCookieCommandWitness(t, database, false)
			issue := createTestIssue(t, w.alice, commandWitnessProject, original)
			path, _ := w.propose(t, "Rename the ferry timetable", e4Rename(t, issue, revised))
			plan := w.readPlan(t, path)
			state := func() string {
				return storedText(t, plain, "the plan's state",
					`select state::text from going_plans where run_id = $1::uuid and plan = $2`, plan.Run, plan.Number)
			}
			before := state()
			if row.before {
				if err := tracer.end(); err != nil {
					t.Fatalf("G2PROBE %s: sign out before the request: %v", row.name, err)
				}
			}
			tracer.mu.Lock()
			tracer.recording = true
			tracer.mu.Unlock()
			answer := keyedRequest(t, w.alice, http.MethodPut, path+"/plan-review",
				map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []commandTick{{Row: 0, Tick: true}}}, "", key)
			tracer.mu.Lock()
			tracer.recording = false
			raw, shown := append([]string(nil), tracer.raw...), append([]string(nil), tracer.shown...)
			fired, firedAt, endErr := tracer.fired, tracer.firedAt, tracer.endErr
			tracer.mu.Unlock()
			after := state()
			for i, line := range shown {
				t.Logf("G2PROBE %s: statement %02d %s", row.name, i+1, line)
			}
			for _, chain := range chains {
				t.Logf("G2PROBE %s: %s reaches step %d of %d", row.name, chain.name, g2ChainReached(raw, chain.steps), len(chain.steps))
			}
			body := answer.Body.String()
			if len(body) > 300 {
				body = body[:300]
			}
			accepted := answer.Code < 300 || after != before
			t.Logf("G2PROBE %s: status=%d state %q -> %q fired=%t at=%d end_err=%v accepted=%t body=%s",
				row.name, answer.Code, before, after, fired, firedAt, endErr, accepted, body)
			switch {
			case endErr != nil:
				t.Fatalf("G2PROBE %s: the sign-out failed: %v", row.name, endErr)
			case row.trigger != "" && !fired:
				t.Fatalf("G2PROBE %s: OPEN: the sign-out never fired", row.name)
			case row.refused && accepted:
				t.Fatalf("G2PROBE %s: ACCEPTED a write whose reviewer signed out: status=%d state %q -> %q", row.name, answer.Code, before, after)
			case row.refused && answer.Code < 400:
				t.Fatalf("G2PROBE %s: status=%d, want a refusal", row.name, answer.Code)
			case !row.refused && (answer.Code != http.StatusOK || after == before):
				t.Fatalf("G2PROBE live: status=%d state %q -> %q, want 200 and a changed plan", answer.Code, before, after)
			}
		})
	}
}
