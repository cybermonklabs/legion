package daemon

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// rankLogLines is each line of the daemon's JSON log whose message is msg, decoded.
func rankLogLines(t *testing.T, logs, msg string) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedLines(t, logs, msg), func(line map[string]any) bool { return line["msg"] != msg })
}

// loggedTime is the time line writes under key, failing the test where it writes none.
func loggedTime(t *testing.T, line map[string]any, key string) time.Time {
	t.Helper()
	text, ok := line[key].(string)
	if !ok {
		t.Fatalf("%s = %#v in %v, want a time", key, line[key], line)
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("%s = %q in %v: %v", key, text, line, err)
	}
	return at
}

// rankLineStrings is keys as the JSON of a list decodes: [] where keys is nil.
func rankLineStrings(keys []string) []any {
	list := make([]any, len(keys))
	for i, key := range keys {
		list[i] = key
	}
	return list
}

// The daemon's start logs the rank state the record held, none at a first boot, and then the
// boot's unread write, which concerns no ask and names the reason and the moment the wait began as
// the record holds them. The reader then takes the decision Dispatch serves, and its line names the
// ask it answered and the decision as served, with the issues that ask named waiting and returned:
// each nested value a JSON object, as the daemon's production logger writes it.
func TestTheRankReaderLogsTheStartTheBootAndTheDecisionItTakes(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	w := rankLineAtBoot(t, slog.New(slog.NewJSONHandler(logs, redact.HandlerOptions(nil))))
	boot, err := store.ReadOnly(t.Context(), w.pool, "read rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return record.NewStore().RankState(ctx, tx, rankLineProject)
	})
	if err != nil || boot.Unread == nil {
		t.Fatalf("the boot's rank state = %+v, %v, want its unread state", boot, err)
	}

	// served is one read the fixture answered: the ask's returned and waiting issues, the decision
	// served, and the moment the read reached the fixture, after the reader took its request time.
	type served struct {
		returned, waiting []string
		decision          dispatch.RankDecision
		at                time.Time
	}
	var (
		mu    sync.Mutex
		reads []served
	)
	readAt := time.Date(2026, 12, 11, 9, 30, 0, 123456789, time.UTC)
	w.dispatch = rankReaderDispatch{read: func(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
		ordered := slices.DeleteFunc(slices.Clone(rankLineDecision), func(key string) bool { return !slices.Contains(starting, key) })
		var first string
		for _, key := range ordered {
			if first == "" && slices.Contains(waiting, key) {
				first = key
			}
		}
		holders := make([]dispatch.RankHolder, 0, len(holding))
		for _, key := range holding {
			holders = append(holders, dispatch.RankHolder{Issue: key})
		}
		decision := dispatch.RankDecision{Project: project, Setting: string(record.BoardRankAlone),
			Bands: []dispatch.RankBand{{Band: record.BandAll, Returned: []string{}, Starting: ordered}},
			First: first, Holders: holders,
			ReadSet: dispatch.RankReadSet{Issues: map[string]int64{}, Projects: map[string]int64{project: 1}},
			ReadAt:  readAt,
		}
		mu.Lock()
		reads = append(reads, served{returned: slices.Clone(returned), waiting: slices.Clone(waiting), decision: decision, at: time.Now()})
		mu.Unlock()
		return dispatch.DeliveryRankAnswer{Decision: &decision}, nil
	}}
	before := time.Now()
	startFixtureRankReader(t, w)
	testwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, "the decision's first issue to take the slot and the take's line", func() bool {
		return slices.Equal(slotHolders(t, w.pool), []string{"RANK-2"}) && len(rankLogLines(t, logs.String(), admit.RankTakenLine)) != 0
	})
	logged := logs.String()

	starts := rankLogLines(t, logged, admit.RankStartLine)
	if len(starts) != 1 {
		t.Fatalf("%d start lines, want 1:\n%s", len(starts), logged)
	}
	start := starts[0]
	if start["project"] != rankLineProject || start["state"] != "none" {
		t.Errorf("start line %v, want project %s and state none", start, rankLineProject)
	}
	loggedTime(t, start, "at")
	for _, key := range []string{"decision", "deadline", "unread"} {
		if value, ok := start[key]; ok {
			t.Errorf("the start line names %s %v, want it left out at a first boot", key, value)
		}
	}

	unread := rankLogLines(t, logged, admit.RankUnreadLine)
	if len(unread) == 0 {
		t.Fatalf("no unread line:\n%s", logged)
	}
	bootLine := unread[0]
	if value, ok := bootLine["askId"]; ok {
		t.Errorf("the boot's unread line names askId %v, want it left out", value)
	}
	if bootLine["project"] != rankLineProject || bootLine["reason"] != boot.Unread.Reason || bootLine["setAside"] != false || bootLine["written"] != true {
		t.Errorf("the boot's unread line %v, want project %s, the stored reason %q, setAside false and written true",
			bootLine, rankLineProject, boot.Unread.Reason)
	}
	if since := loggedTime(t, bootLine, "since"); !since.Equal(boot.Unread.Since) {
		t.Errorf("the boot's unread line names since %s, want the stored %s", since, boot.Unread.Since)
	}
	loggedTime(t, bootLine, "at")

	taken := rankLogLines(t, logged, admit.RankTakenLine)[0]
	if id, ok := taken["askId"].(float64); !ok || id <= 0 || taken["project"] != rankLineProject {
		t.Errorf("taken line %v, want project %s and the ask it answered", taken, rankLineProject)
	}
	loggedTime(t, taken, "takenAt")
	if value, ok := taken["deadline"]; ok {
		t.Errorf("the taken line names deadline %v, want it left out for a decision with no hidden inputs", value)
	}
	decision, ok := taken["decision"].(map[string]any)
	if !ok {
		t.Fatalf("the taken line's decision = %#v, want a JSON object", taken["decision"])
	}
	requestedAt := loggedTime(t, decision, "requested_at")
	if at := loggedTime(t, decision, "read_at"); !at.Equal(readAt) {
		t.Errorf("the decision's read_at = %s, want the served %s", at, readAt)
	}
	mu.Lock()
	answered := slices.Clone(reads)
	mu.Unlock()
	// The decision taken answered the first read that reached the fixture after its request time.
	at := slices.IndexFunc(answered, func(read served) bool { return !read.at.Before(requestedAt) })
	if at < 0 || requestedAt.Before(before) {
		t.Fatalf("the decision's requested_at %s is no request time of a read the fixture answered after %s: %+v", requestedAt, before, answered)
	}
	read := answered[at]
	if read.decision.First == "" {
		t.Fatalf("the read %+v names no issue waiting for a slot alone: the case's premise", read)
	}
	holders := make([]any, len(read.decision.Holders))
	for i, holder := range read.decision.Holders {
		holders[i] = map[string]any{"issue": holder.Issue, "below_first": holder.BelowFirst}
	}
	want := map[string]any{"project": rankLineProject, "rank_order": string(record.BoardRankAlone),
		"bands":   []any{map[string]any{"band": record.BandAll, "returned": []any{}, "starting": rankLineStrings(read.decision.Bands[0].Starting)}},
		"first":   read.decision.First,
		"holders": holders, "read_set": map[string]any{"issues": map[string]any{}, "projects": map[string]any{rankLineProject: float64(1)}},
		"hidden_inputs": false, "waiting": rankLineStrings(read.waiting), "returned": rankLineStrings(read.returned)}
	got := map[string]any{}
	for key, value := range decision {
		if key != "read_at" && key != "requested_at" {
			got[key] = value
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the taken decision = %#v, want the served decision with the ask's waiting and returned issues %#v", got, want)
	}
}
