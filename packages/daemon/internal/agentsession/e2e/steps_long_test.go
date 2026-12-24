package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The last response is text, so 1,000 requests give 999 tool-to-next-request
// intervals. A boundary request is observed by both parts: it closes one
// interval and opens the next, but no interval is measured twice.
func TestStepOverheadLongRun(t *testing.T)      { stepLongFirst(t, together) }
func TestStepOverheadLongSplit(t *testing.T)    { stepLongFirst(t, apart) }
func TestStepOverheadLong400Run(t *testing.T)   { stepLongWindow(t, together, 200, 400) }
func TestStepOverheadLong400Split(t *testing.T) { stepLongWindow(t, apart, 200, 400) }
func TestStepOverheadLong600Run(t *testing.T)   { stepLongWindow(t, together, 400, 600) }
func TestStepOverheadLong600Split(t *testing.T) { stepLongWindow(t, apart, 400, 600) }
func TestStepOverheadLong800Run(t *testing.T)   { stepLongWindow(t, together, 600, 800) }
func TestStepOverheadLong800Split(t *testing.T) { stepLongWindow(t, apart, 600, 800) }
func TestStepOverheadLong999Run(t *testing.T)   { stepLongWindow(t, together, 800, 999) }
func TestStepOverheadLong999Split(t *testing.T) { stepLongWindow(t, apart, 800, 999) }

func stepLongFirst(t *testing.T, m mode) {
	t.Helper()
	if os.Getenv("LEGION_HARNESS_E2E_UNINTERRUPTED") != "" {
		stepOverheadPaired(t, m)
		return
	}
	stepLongWindow(t, m, 0, 200)
}

func stepLongWindow(t *testing.T, m mode, start, stop int) {
	t.Helper()
	r := newConfiguredRig(t, m, rigOptions{stepTest: true})
	r.logStepDurability()
	rule := fmt.Sprintf("steps-%d", stop)
	prompt := "e2e-" + rule
	var stats stepStats
	if start == 0 {
		r.startAll()
		c := r.dial()
		s := r.measure(fmt.Sprintf("steps 1 through %d", stop), 0.9)
		stats = r.steps(c, r.session(c), prompt, rule, stop+1)
		s.end()
	} else {
		depth := start
		sid, last := seedStepPrefix(t, r, prompt+": step until the scenario ends.", depth, 0.1)
		r.startAll()
		s := r.measure(fmt.Sprintf("steps %d through %d", start+1, stop), 0.8)
		// Verify the model saw the preceding exchanges, not just a counter
		// restored in the driver. The mock chooses the command suffix from
		// the count of assistant messages in the actual request.
		var first event.ModelReply
		r.waitStepEvent(t, sid, last, event.KindModelReply, &first)
		read := r.dbRead.Load()
		wantArgs := fmt.Sprintf(`{"command":"echo step %d"}`, start)
		if first.Step != start+1 || len(first.Items) != 1 || first.Items[0].Arguments != wantArgs {
			t.Fatalf("step window resumed at the wrong depth: reply step %d items %+v, want step %d calling %s", first.Step, first.Items, start+1, wantArgs)
		}
		var end event.TurnEnded
		r.waitStepEvent(t, sid, last, event.KindTurnEnded, &end)
		if end.Code != event.CodeDone || end.Turn != 1 {
			t.Fatalf("the seeded turn ended %+v, want turn 1 done", end)
		}
		stats = r.measureSteps(sid, last+1, rule, start, stop-start+1, r.dbRead.Load()-read)
		s.end()
	}
	if stats.steps != stop-start {
		t.Fatalf("measured %d intervals, want %d", stats.steps, stop-start)
	}
	trace, err := json.Marshal(struct {
		Mode                       mode `json:"mode"`
		Start                      int  `json:"start"`
		Harness, Inclusive, Driver []time.Duration
	}{m, start, stats.harnessSamples, stats.totalSamples, stats.driverSamples})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: long-turn steps %d through %d: %s", m, start+1, stop, stats)
	t.Logf("STEP SAMPLES %s", trace)
}

// Check the actual model request, not the input fixture or the driver's
// step counter. Each earlier command and its own result must survive replay.
func checkStepPrefix(t *testing.T, request json.RawMessage, count int) {
	t.Helper()
	var body struct {
		Messages []struct {
			Content []struct {
				Type      string `json:"type"`
				ID        string `json:"id"`
				Name      string `json:"name"`
				ToolUseID string `json:"tool_use_id"`
				Input     struct {
					Command string `json:"command"`
				} `json:"input"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(request, &body); err != nil {
		t.Fatalf("decode the first model request of the window: %v", err)
	}
	var pending string
	seen := 0
	for _, message := range body.Messages {
		for _, block := range message.Content {
			switch block.Type {
			case "tool_use":
				want := fmt.Sprintf("echo step %d", seen)
				if pending != "" || block.ID == "" || block.Name != "bash" || block.Input.Command != want {
					t.Fatalf("prefix exchange %d used %+v with %q pending, want bash %q", seen, block, pending, want)
				}
				pending = block.ID
			case "tool_result":
				if pending == "" || block.ToolUseID != pending {
					t.Fatalf("prefix exchange %d returned %q, want result for %q", seen, block.ToolUseID, pending)
				}
				pending = ""
				seen++
			}
		}
	}
	if seen != count || pending != "" {
		t.Fatalf("model request replayed %d complete exchanges with %q pending, want %d", seen, pending, count)
	}
}

// seedStepPrefix installs the input, open turn and already completed exchanges
// in one transaction, under a setup span of share of the rig's time. Use the
// live schemas and event codec: the real driver must replay these rows before it
// asks the mock model for the next step. Each call's result and output chunk are
// those the printing command leaves.
func seedStepPrefix(t *testing.T, r *rig, prompt string, count int, share float64) (uuid.UUID, int64) {
	t.Helper()
	s := r.setup(fmt.Sprintf("seed %d completed exchanges", count), share)
	owner := event.Person("e2e-owner@example.com")
	sid, err := r.log.Create(s.ctx, owner, sessionlog.SessionSpec{
		Agent: "worker", Workspace: &event.WorkspaceRef{ExecutorID: executorID, Dir: r.workDir},
	})
	if err != nil {
		s.fatalf("create the session: %v", err)
	}
	snapshot, err := r.log.Load(s.ctx, sid)
	if err != nil {
		s.fatalf("load the session: %v", err)
	}
	ws := snapshot.Head.Spec.Workspace
	conn, err := pgxConnect(s.ctx, r.dsn)
	if err != nil {
		s.fatalf("connect: %v", err)
	}
	defer conn.Close(r.ctx)
	tx, err := conn.Begin(s.ctx)
	if err != nil {
		s.fatalf("begin: %v", err)
	}
	defer tx.Rollback(r.ctx)
	incarnation := uuid.NewString()
	removeSeed := seedHistoricalExecutor(t, r, tx, ws.ExecutorID, incarnation)
	rows := make([][]any, 0, 2+4*count)
	chunks := make([][]any, 0, count)
	add := func(kind event.Kind, author event.Author, epoch int, actor any, body any) {
		ev, err := event.New(kind, author, body)
		if err != nil {
			t.Fatalf("build %s fixture event: %v", kind, err)
		}
		rows = append(rows, []any{sid, int64(len(rows) + 1), string(kind), string(author), epoch, ev.Body, actor})
	}
	add(event.KindInput, event.AuthorGateway, 0, owner.String(), event.Input{
		DeliveryID: "steps-prefix", Source: event.SourceACP, Wake: true,
		Items: []event.Item{event.Text(event.RoleUser, prompt)},
	})
	add(event.KindTurnStarted, event.AuthorDriver, 1, nil, event.TurnStarted{Turn: 1, InputSeqs: []int64{1}})
	for i := range count {
		call := fmt.Sprintf("t1s%d_toolu_s%d_c0", i+1, i)
		args := fmt.Sprintf(`{"command":"echo step %d"}`, i)
		output := fmt.Sprintf("step %d\n", i)
		add(event.KindModelReply, event.AuthorDriver, 1, nil, event.ModelReply{
			Turn: 1, Step: i + 1, Provider: "mock", API: "anthropic-messages", Model: "mock-model", APIVersion: "2023-06-01",
			Items:  []event.Item{{Type: event.ItemFunctionCall, CallID: call, Name: "bash", Arguments: args}},
			Finish: "tool-calls", RequestSeq: int64(len(rows)),
		})
		add(event.KindToolPlanned, event.AuthorDriver, 1, nil, event.ToolPlanned{
			Turn: 1, CallID: call, Name: "bash", Args: json.RawMessage(args), Placement: event.PlacementExecutor, DeadlineMS: 300_000,
		})
		add(event.KindToolStarted, event.AuthorExecutor, 1, nil, event.ToolStarted{
			CallID: call, ExecutorID: ws.ExecutorID, WorkspaceDir: ws.Dir, ExecutorIncarnation: incarnation, PID: 1, PGID: 1,
		})
		add(event.KindToolResult, event.AuthorExecutor, 1, nil, event.ToolResult{
			CallID: call, Status: event.StatusOK, Result: event.TextResult(output, false), OutputRef: &event.OutputRef{From: 0, To: 1}, ExitCode: new(int),
		})
		chunks = append(chunks, []any{sid, call, 0, []byte(output)})
	}
	const table = "events"
	n, err := tx.CopyFrom(s.ctx, pgx.Identifier{table}, []string{"session_id", "seq", "kind", "author", "epoch", "body", "actor"}, pgx.CopyFromRows(rows))
	if err != nil || n != int64(len(rows)) {
		s.fatalf("copied %d of %d fixture events: %v", n, len(rows), err)
	}
	if copied, err := tx.CopyFrom(s.ctx, pgx.Identifier{"output_chunks"}, []string{"session_id", "call_id", "n", "bytes"}, pgx.CopyFromRows(chunks)); err != nil || copied != int64(len(chunks)) {
		s.fatalf("copied %d of %d fixture output chunks: %v", copied, len(chunks), err)
	}
	res, err := tx.Exec(s.ctx, `update sessions set head_seq=$2, lease_epoch=1, open_turn=1 where id=$1`, sid, n)
	if err != nil || res.RowsAffected() != 1 {
		s.fatalf("set the fixture's open turn: %v (%v)", res, err)
	}
	removeSeed()
	if err := tx.Commit(s.ctx); err != nil {
		s.fatalf("commit the seed: %v", err)
	}
	s.end()
	return sid, n
}

// seedHistoricalExecutor lets the normal trigger check fixture starts in this transaction.
// The row is never published: the caller deletes it before commit, or rolls back the import.
func seedHistoricalExecutor(t *testing.T, r *rig, tx pgx.Tx, id, incarnation string) func() {
	t.Helper()
	if _, err := tx.Exec(r.ctx, `insert into executors (id, url, token, incarnation, expires_at)
		values ($1, 'http://127.0.0.1:1', 'history-fixture', $2::text::uuid, clock_timestamp() + interval '1 hour')`,
		id, incarnation); err != nil {
		t.Fatalf("seed historical executor %s: %v", id, err)
	}
	return func() {
		result, err := tx.Exec(r.ctx, `delete from executors where id = $1 and incarnation = $2::text::uuid`, id, incarnation)
		if err != nil || result.RowsAffected() != 1 {
			t.Fatalf("remove historical executor %s: %v (%v)", id, result, err)
		}
	}
}

// Read only the selected event: polling the entire open turn would compete
// with the driver whose latency is being measured.
func (r *rig) waitStepEvent(t *testing.T, sid uuid.UUID, after int64, kind event.Kind, dst any) {
	t.Helper()
	conn, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(r.ctx)
	// The rig's own bound (stepTest), not testwait's 30 s margin before the binary's deadline.
	testwait.WithinPolling(t, testwait.Bounded(t, 5*time.Minute, memoryTeardown), testwait.Poll, "the long turn to commit "+string(kind), func() bool {
		var body []byte
		err := conn.QueryRow(r.ctx, `select body from events where session_id=$1 and seq>$2 and kind=$3 order by seq limit 1`, sid, after, string(kind)).Scan(&body)
		if err == pgx.ErrNoRows {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, dst); err != nil {
			t.Fatal(err)
		}
		return true
	})
}
