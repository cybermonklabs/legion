package reqctx

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var testOwner = event.Person("test-owner@example.com")

// driverLog writes a session's events to a real log as each writer would: inputs as the gateway,
// everything else as the driver under its lease.
type driverLog struct {
	t     *testing.T
	ctx   context.Context
	log   *sessionlog.PG
	sid   uuid.UUID
	epoch int64
}

func (d driverLog) input(text string) int64 {
	d.t.Helper()
	ev, err := event.New(event.KindInput, event.AuthorGateway, event.Input{DeliveryID: uuid.NewString(), Source: event.SourceACP, Wake: true,
		Items: []event.Item{event.Text(event.RoleUser, text)}})
	if err != nil {
		d.t.Fatal(err)
	}
	seq, _, err := d.log.AppendInput(d.ctx, d.sid, testOwner, ev, sessionlog.AppendOpts{})
	if err != nil {
		d.t.Fatal(err)
	}
	return seq
}

func (d driverLog) write(kind event.Kind, body any) int64 {
	d.t.Helper()
	ev, err := event.New(kind, event.AuthorDriver, body)
	if err != nil {
		d.t.Fatal(err)
	}
	seqs, err := d.log.Write(d.ctx, d.sid, d.epoch, ev)
	if err != nil {
		d.t.Fatalf("write %s: %v", kind, err)
	}
	return seqs[0]
}

func (d driverLog) reply(turn int, text string, calls ...event.Item) {
	items := append([]event.Item{{Type: event.ItemMessage, Role: event.RoleAssistant, Content: event.Parts{{Type: "output_text", Text: text}}}}, calls...)
	d.write(event.KindModelReply, event.ModelReply{Turn: turn, Provider: "anthropic", API: string(agentloop.AnthropicMessages), Model: model, Items: items})
}

// historyCall is a call the driver answers itself, with a large output.
func (d driverLog) historyCall(turn int, id string, output string) int64 {
	c := call(id, "history", map[string]int{"from_seq": 1, "to_seq": 2})
	d.reply(turn, "Reading the log.", c)
	d.write(event.KindToolPlanned, event.ToolPlanned{Turn: turn, CallID: id, Name: "history", Args: json.RawMessage(c.Arguments), Placement: event.PlacementDriver})
	return d.write(event.KindToolResult, event.ToolResult{CallID: id, Status: event.StatusOK, Result: event.TextResult(output, false)})
}

// TestACompactionKeepsEveryEventItCovers runs two turns of a session on a real log, compacts the
// first with a shake and then both with a soft compaction, each written as one checkpoint. A
// resume reads the newest checkpoint and what follows it, the request names the event behind each
// cleared output, and a range read finds every covered event as it was written.
func TestACompactionKeepsEveryEventItCovers(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l, err := sessionlog.Open(ctx, testdb.Database(t, "legion_reqctx"), sessionlog.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	sid, err := l.Create(ctx, testOwner, sessionlog.SessionSpec{Agent: "worker", AgentDigest: "sha256:test", Tools: []string{"history"}})
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := l.Acquire(ctx, sid, "driver-test")
	if err != nil {
		t.Fatal(err)
	}
	d := driverLog{t: t, ctx: ctx, log: l, sid: sid, epoch: epoch}
	windowHead := WindowHead(head(), tools)
	open, err := Open(windowHead, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write(ctx, sid, epoch, open); err != nil {
		t.Fatal(err)
	}

	big := strings.Repeat("a line of the old output\n", 2000)
	in := d.input("Read the log.")
	d.write(event.KindTurnStarted, event.TurnStarted{Turn: 1, InputSeqs: []int64{in}})
	bigSeq := d.historyCall(1, "h1", big)
	d.reply(1, "Read.")
	firstEnd := d.write(event.KindTurnEnded, event.TurnEnded{Turn: 1, Code: event.CodeDone, Model: model, InputSeqs: []int64{in}})
	in2 := d.input("Read it again.")
	d.write(event.KindTurnStarted, event.TurnStarted{Turn: 2, InputSeqs: []int64{in2}})
	d.historyCall(2, "h2", "short")
	written, err := l.Range(ctx, sid, 1, firstEnd)
	if err != nil {
		t.Fatal(err)
	}

	snap, err := l.Load(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	w, err := Resume(snap.Checkpoint, snap.Tail)
	if err != nil {
		t.Fatal(err)
	}
	items, err := Shake(w, firstEnd, ShakeOptions{MinBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := Checkpoint(event.MethodShake, firstEnd, items, []byte("core state"), windowHead)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write(ctx, sid, epoch, cp); err != nil {
		t.Fatal(err)
	}

	snap, err = l.Load(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Checkpoint == nil {
		t.Fatal("a resume after the shake reads no checkpoint")
	}
	for _, ev := range snap.Tail {
		if ev.Seq <= firstEnd {
			t.Errorf("the resume read seq %d, which the checkpoint covers", ev.Seq)
		}
	}
	w, err = Resume(snap.Checkpoint, snap.Tail)
	if err != nil {
		t.Fatal(err)
	}
	req, err := Build(windowHead, w, target)
	if err != nil {
		t.Fatal(err)
	}
	text := render(append(req.History, req.Input...))
	if strings.Contains(text, big) {
		t.Error("the request after the shake still holds the cleared output")
	}
	m := regexp.MustCompile(`history tool reads it: seq (\d+)`).FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("no placeholder names the cleared output's event:\n%s", text)
	}
	named, _ := strconv.ParseInt(m[1], 10, 64)
	if named != bigSeq {
		t.Errorf("the placeholder names seq %d; want %d, the output's result", named, bigSeq)
	}

	// A soft compaction of both turns, from the shaken window, is the second checkpoint.
	secondEnd := d.write(event.KindTurnEnded, event.TurnEnded{Turn: 2, Code: event.CodeDone, Model: model, InputSeqs: []int64{in2}})
	snap, err = l.Load(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if w, err = Resume(snap.Checkpoint, snap.Tail); err != nil {
		t.Fatal(err)
	}
	soft, err := Soft(ctx, w, secondEnd, SoftOptions{}, func(context.Context, modelcall.Request) (string, error) { return "Two reads of the log.", nil })
	if err != nil {
		t.Fatal(err)
	}
	cp, err = Checkpoint(event.MethodSoft, secondEnd, soft, []byte("core state 2"), windowHead)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write(ctx, sid, epoch, cp); err != nil {
		t.Fatal(err)
	}
	snap, err = l.Load(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if body, err := event.Decode[event.Checkpoint](snap.Checkpoint.Body); err != nil || body.Method != event.MethodSoft || body.CoversToSeq != secondEnd {
		t.Errorf("the newest checkpoint %+v, %v; want the soft one at seq %d", body, err, secondEnd)
	}

	got, err := l.Range(ctx, sid, 1, firstEnd)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(written) {
		t.Fatalf("a range read after both compactions finds %d of the %d events the first covers", len(got), len(written))
	}
	for i := range got {
		if got[i].Seq != written[i].Seq || got[i].Kind != written[i].Kind || string(got[i].Body) != string(written[i].Body) {
			t.Errorf("seq %d reads back as %s %s; want %s %s", written[i].Seq, got[i].Kind, got[i].Body, written[i].Kind, written[i].Body)
		}
	}
	behind, err := l.Range(ctx, sid, named, named)
	if err != nil || len(behind) != 1 {
		t.Fatalf("the placeholder's event: %v, %v", behind, err)
	}
	result, err := event.Decode[event.ToolResult](behind[0].Body)
	if err != nil || result.Result.Content[0].Text != big {
		t.Errorf("the placeholder's event holds %+v, %v; want the whole output", result, err)
	}
}
