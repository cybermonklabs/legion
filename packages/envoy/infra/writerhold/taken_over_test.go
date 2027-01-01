package writerhold

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	rowPath     = "/v1/nats-hold"
	recordsPath = "/v1/nats-hold/records"
)

// afterTheNextRead has act run between the broker's reading for the next GET of path and its answer.
func (h *heldStack) afterTheNextRead(path string, act func()) {
	h.t.Helper()
	var fired atomic.Bool
	h.s.Broker.Intercept(func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodGet || req.URL.Path != path || !fired.CompareAndSwap(false, true) {
			return false
		}
		read := httptest.NewRecorder()
		h.s.Broker.Routes().ServeHTTP(read, req)
		act()
		maps.Copy(w.Header(), read.Header())
		w.WriteHeader(read.Code)
		_, _ = w.Write(read.Body.Bytes())
		return true
	})
	h.t.Cleanup(func() { h.s.Broker.Intercept(nil) })
}

// takenOverAfterTheNextRead has another run take hold id over after the next GET of path, and returns
// the client of that run.
func (h *heldStack) takenOverAfterTheNextRead(id, path string) *holdrecord.Client {
	h.t.Helper()
	ctx, replacement := h.t.Context(), h.s.Broker.Client(h.t)
	h.afterTheNextRead(path, func() {
		row, err := replacement.Row(ctx)
		if err == nil {
			_, err = replacement.MoveRow(ctx, row.Gen, natsgrant.OperatorPhaseHeld, id, "the run's pod is gone")
		}
		if err != nil {
			h.t.Errorf("take hold %s over: %v", id, err)
		}
	})
	return replacement
}

// A command that has read its hold's row, or the hold's journal after it, writes nothing in that hold
// once another run has taken the hold over, and the other run's own entries are still stored. In the
// first three cases an earlier run was killed after its intent, and the command stops before an
// admission of its own, so its stop is its first write. The last two are refused at their admission.
// It fails when a command reads the journal before the row, or reads the row without taking its gen
// for its own.
func TestHoldACommandThatBeganBeforeATakeoverWritesNothing(t *testing.T) {
	h := newHeldStack(t)
	ctx := context.Background()
	h.op.Connect = func(context.Context) (*nats.Conn, error) { return nil, errors.New("the hub is away") }
	held := func(t *testing.T, w holdrecord.Workflow, pending string) string {
		t.Helper()
		id := h.s.Prepare(t, w)
		h.heldWithoutTheSteps(id)
		if pending != "" {
			_, err := h.s.Records.Admit(ctx, id, holdrecord.Request{Command: pending}, nil)
			require.NoError(t, err)
		}
		return id
	}
	for _, row := range []struct {
		command string
		read    string
		begin   func(t *testing.T) string
		run     func(id string) (int, string, string)
	}{
		{holdrecord.CommandSet, recordsPath, func(t *testing.T) string {
			id := h.s.Prepare(t, holdrecord.WorkflowBucketsRestore)
			_, err := h.s.Records.Admit(ctx, id, holdrecord.Request{Command: holdrecord.CommandSet}, nil)
			require.NoError(t, err)
			_, err = h.s.Records.MoveRow(ctx, h.row().Gen, natsgrant.OperatorPhaseHeld, id, "hold set's move, then its crash")
			require.NoError(t, err)
			return id
		}, func(id string) (int, string, string) {
			return h.run(actionSet, "--hold", id, "--reason", "the crash rerun")
		}},
		{holdrecord.CommandProve, recordsPath, func(t *testing.T) string {
			return held(t, holdrecord.WorkflowHubRestore, holdrecord.CommandProve)
		}, func(id string) (int, string, string) {
			return h.run(actionProve, "--hold", id, "--restored", holdtest.Claim(0)+"="+holdtest.Name(0))
		}},
		{CommandStreamsUpdate, recordsPath, func(t *testing.T) string {
			return held(t, holdrecord.WorkflowStreamsUpdate, CommandStreamsUpdate)
		}, func(id string) (int, string, string) {
			return h.streamsRun(nil, "update", "--hold", id)
		}},
		{holdrecord.CommandRelease, rowPath, func(t *testing.T) string {
			return held(t, holdrecord.WorkflowBucketsRestore, "")
		}, func(id string) (int, string, string) {
			return h.run(actionRelease, "--hold", id, "--reason", "nothing changed")
		}},
		{holdrecord.CommandAbort, rowPath, func(t *testing.T) string {
			id := held(t, holdrecord.WorkflowStreamsUpdate, CommandStreamsUpdate)
			require.NoError(t, h.s.Records.AppendStop(ctx, id, CommandStreamsUpdate, "the row's stop"))
			return id
		}, func(id string) (int, string, string) {
			return h.run(actionAbort, "--hold", id, "--reason", "the update stopped")
		}},
	} {
		t.Run(row.command, func(t *testing.T) {
			id := row.begin(t)
			last := h.s.Broker.Client(t)
			t.Cleanup(func() {
				now, err := last.Row(ctx)
				require.NoError(t, err)
				_, err = last.MoveRow(ctx, now.Gen, natsgrant.OperatorPhaseReleased, id, "the row's cleanup")
				require.NoError(t, err)
			})
			before := h.journalCommands(id)
			replacement := h.takenOverAfterTheNextRead(id, row.read)
			code, _, stderr := row.run(id)
			h.s.Broker.Intercept(nil)
			require.Equal(t, before, h.journalCommands(id), "a run that began before the takeover wrote in the journal")
			require.NotZero(t, code)
			require.Contains(t, stderr, holdrecord.ErrTakenOver.Error())

			if latestState(h.journal(id), row.command) != holdrecord.StateIntent {
				_, err := replacement.Admit(ctx, id, holdrecord.Request{Command: row.command}, nil)
				require.NoError(t, err, "the other run's admission")
			}
			require.NoError(t, replacement.AppendStop(ctx, id, row.command, "the other run's stop"))
		})
	}
}
