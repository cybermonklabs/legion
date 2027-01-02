package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The command-line and stock-client entry points must share the same durable admission.
// No driver runs in this rig, so the first committed request cannot complete before the second.
func TestSlashAndCLIShareManualCompactionAdmission(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"slash", "cli"} {
		t.Run(first+"_wins", func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			slash := r.dialStdio()
			slash.initializePlain()
			sid := slash.newSession()
			cli := r.dialStdio()
			cli.initialize()
			ctx, cancel := context.WithTimeout(r.ctx, 12*time.Second)
			defer cancel()
			type receipt struct {
				wire json.RawMessage
				err  error
			}
			invoke := func(path string, method event.Method) receipt {
				if path == "slash" {
					req := acp.PromptRequest{SessionId: acp.SessionId(sid.String()), Prompt: []acp.ContentBlock{acp.TextBlock("/compact " + string(method))}}
					if err := req.Meta.Set(legionacp.KeyDeliveryID, "manual-"+path); err != nil {
						return receipt{err: err}
					}
					resp, err := slash.conn.Prompt(ctx, req)
					if err != nil {
						return receipt{err: err}
					}
					var replies [][]byte
					for _, text := range slash.texts(sid, "agent") {
						if b := []byte(text); json.Valid(b) {
							replies = append(replies, b)
						}
					}
					if len(replies) != 1 || resp.StopReason != acp.StopReasonEndTurn {
						return receipt{err: fmt.Errorf("slash completion = %v, JSON replies %q", resp.StopReason, replies)}
					}
					return receipt{wire: replies[0]}
				}
				wire, err := cli.conn.CallExtension(ctx, legionacp.MethodCompact, legionacp.CompactParams{
					SessionID: sid.String(), Method: string(method), DeliveryID: "manual-" + path,
				})
				return receipt{wire: wire, err: err}
			}
			pending := make(chan receipt, 1)
			go func() { pending <- invoke(first, event.MethodSoft) }()
			requested := r.waitEvent(sid, event.KindCompactRequested, nil)
			automatic := r.write(sid, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
				Method: event.MethodSoft, WindowItems: []event.Item{},
			}))[0]
			second := "slash"
			if first == "slash" {
				second = "cli"
			}
			err := invoke(second, event.MethodShake).err
			if err == nil {
				t.Fatal("a different overlapping manual compaction reported success without its own outcome")
			}
			_, data := errorData(t, err)
			if data.Code != "compaction_busy" {
				t.Fatalf("overlapping %s compaction did not report compaction_busy: %+v", second, data)
			}
			select {
			case got := <-pending:
				t.Fatalf("accepted %s compaction answered before its outcome: %+v", first, got)
			default:
			}
			evs, err := r.log.Range(r.ctx, sid, 1, requested.Seq+10)
			if err != nil {
				t.Fatal(err)
			}
			if len(evs) != 2 || evs[0].Kind != event.KindCompactRequested || evs[1].Kind != event.KindCheckpoint || evs[1].Seq != automatic {
				t.Fatalf("overlap committed a second request or an ordinary input: %+v", evs)
			}
			var body event.CompactRequested
			if err := json.Unmarshal(evs[0].Body, &body); err != nil || body.Method != event.MethodSoft || body.DeliveryID != "manual-"+first {
				t.Fatalf("expected only the first method and delivery, got %+v (%v)", body, err)
			}
			failed := r.write(sid, mustEvent(t, event.KindCompactionFailed, event.AuthorDriver, event.CompactionFailed{
				RequestSeq: requested.Seq, Order: []event.Method{event.MethodSoft},
				Attempts: []event.Attempt{}, Reason: "fixture outcome",
			}))[0]
			got := testwait.Receive(t, "the first request's correlated result", pending)
			if got.err != nil {
				t.Fatal(got.err)
			}
			var outcome struct {
				Seq  int64      `json:"seq"`
				Kind event.Kind `json:"kind"`
			}
			if err := json.Unmarshal(got.wire, &outcome); err != nil || outcome.Seq != failed || outcome.Kind != event.KindCompactionFailed {
				t.Fatalf("%s completion = %s (%v), want its failure at seq %d", first, got.wire, err, failed)
			}
		})
	}
}
