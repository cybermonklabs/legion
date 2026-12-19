package workflowcore_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
)

// TestRunnerStoresEachEventsSourceTime holds the production composed runner (workflowcore.Runner)
// to R8's accepted event (dispatch://INFRA-6532/spec, R8): "The runner stores each input event with
// its source time, and gives it its runner time." The event is the result of the owed task's start:
// the outbox's lane saw the task delivered at its source time, a turn n after the report's commit,
// and the daemon applies it r later. The event carries that source time as its own time
// (workflow.Event.At), the one field an event has for it. Once applied, the stored row of the
// event's key (core_events) holds the runner time and, beside it, the source time. The control
// reads the runner time from the same row, so a failure of the check is not a row the reader
// missed.
func TestRunnerStoresEachEventsSourceTime(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	id, at := opened(r, report)
	owed := core.EffectID(id.Episode)
	source := at + limits.Turn
	applied := source + limits.Runner
	r.clock.Set(wall(applied))
	key := workflowcore.DeliveredKey(owed)
	result, err := r.runner().Apply(t.Context(), issueKey, key, workflowcore.Event(issueKey, workflow.NewDelivered(source, owed)))
	if err != nil || result.Repeat || result.At != applied {
		t.Fatalf("the result applied %+v, %v; want a first apply at runner time %d", result, err, applied)
	}
	row := storedEventRow(r, key)
	t.Run("control: the runner time is stored", func(t *testing.T) {
		if got := row["at"]; got != json.Number(strconv.FormatInt(int64(applied), 10)) {
			t.Fatalf("the stored row of %s holds %v; want its runner time %d in at", key, row, applied)
		}
	})
	t.Run("the source time is stored", func(t *testing.T) {
		if !holdsTime(row, source) {
			columns := make([]string, 0, len(row))
			for column := range row {
				columns = append(columns, column)
			}
			slices.Sort(columns)
			t.Fatalf("the stored row of %s holds %v (columns %v) and no source time %d: the runner keeps only the runner time %d of the event",
				key, row, columns, source, applied)
		}
	})
}

// storedEventRow is the row the runner stores for the event of key, every column but the effects
// the apply emitted, which hold no time of the event.
func storedEventRow(r *rig, key string) map[string]any {
	r.t.Helper()
	var body []byte
	if err := r.pool.QueryRow(r.t.Context(), `select to_jsonb(e) - 'effects' from core_events e where core = $1 and subject = $2 and key = $3`,
		workflowcore.Name, issueKey, key).Scan(&body); err != nil {
		r.t.Fatalf("read the stored row of %s: %v", key, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var row map[string]any
	if err := decoder.Decode(&row); err != nil {
		r.t.Fatal(err)
	}
	return row
}

// holdsTime says whether v, a decoded JSON value, holds the time at anywhere within it.
func holdsTime(v any, at core.Time) bool {
	switch v := v.(type) {
	case json.Number:
		return v == json.Number(strconv.FormatInt(int64(at), 10))
	case map[string]any:
		for _, inner := range v {
			if holdsTime(inner, at) {
				return true
			}
		}
	case []any:
		for _, inner := range v {
			if holdsTime(inner, at) {
				return true
			}
		}
	}
	return false
}
