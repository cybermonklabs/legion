package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type deferralLine struct {
	Msg      string `json:"msg"`
	Level    string `json:"level"`
	Row      int64  `json:"row"`
	Kind     string `json:"kind"`
	Issue    string `json:"issue"`
	Budget   string `json:"budget"`
	Until    string `json:"until"`
	Behind   int64  `json:"behind"`
	Resource string `json:"resource"`
	Reset    string `json:"reset"`
}

const outboxDeferredMsg = "outbox row deferred behind a GitHub rate limit"

// Each claimed row the outbox defers behind a GitHub rate limit another row met writes one INFO
// line: the deferred row, its kind and issue, the budget the limit spent, when the limit ends, the
// row that met it, and the window of GitHub's primary limit the limit names (githubrest.WindowLimit),
// its X-RateLimit-Resource and its X-RateLimit-Reset, both "" for a limit that names no window, such
// as a secondary limit. A task attestation read, row 41, met the limit; the merge read of
// LEGION-208, which spends the same budgets, is claimed next and deferred to the limit's end.
func TestEachOutboxDeferralLogsTheLimitItWaitsBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		limit    func(at time.Time) error
		budget   string
		after    time.Duration
		resource string
		reset    time.Duration
	}{
		{name: "a primary limit that names its window", limit: func(at time.Time) error {
			return &githubrest.Answer{Status: 403, RateLimited: true, Budget: "core", RetryAfter: 10 * time.Minute,
				Limit: githubrest.LimitHeaders{Remaining: "0", Resource: "core", Reset: strconv.FormatInt(at.Add(12*time.Minute).Unix(), 10)}}
		}, budget: "core", after: 10 * time.Minute, resource: "core", reset: 12 * time.Minute},
		{name: "a secondary limit", limit: func(time.Time) error {
			return &githubrest.Answer{Status: 403, RateLimited: true, Budget: "secondary", RetryAfter: 2 * time.Minute,
				Limit: githubrest.LimitHeaders{RetryAfter: "120"}}
		}, budget: "secondary", after: 2 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			at := time.Now().UTC().Truncate(time.Second)
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.MergeRead{Issue: "LEGION-208", Generation: 1,
				Requester: record.RequesterPerson, Request: "new work", Person: "person-1"}, at))
			ids := outboxIDs(t, pool)
			if len(ids) != 1 {
				t.Fatalf("outbox rows = %v, want the merge read alone", ids)
			}
			logs := &syncBuffer{}
			now := func() time.Time { return at }
			runner := &outbox{pool: pool, records: records, log: slog.New(slog.NewJSONHandler(logs, nil)),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now, now: now}
			runner.noteLimit(record.OutboxRow{ID: 41, Kind: record.OutboxKindTaskAttestationRead}, tc.limit(at))

			if err := runner.runRow(context.Background(), record.OutboxRow{ID: ids[0], Kind: record.OutboxKindMergeRead, Issue: "LEGION-208"}); err != nil {
				t.Fatalf("run the merge read: %v", err)
			}

			if state := rowStateOf(t, pool, ids[0]); !state.nextAt.Equal(at.Add(tc.after)) {
				t.Fatalf("the merge read is due at %v, want the limit's end %s", state.nextAt, at.Add(tc.after))
			}
			var lines []deferralLine
			for text := range strings.Lines(logs.String()) {
				var line deferralLine
				if err := json.Unmarshal([]byte(text), &line); err != nil {
					t.Fatalf("decode log line %q: %v", text, err)
				}
				if line.Msg == outboxDeferredMsg {
					lines = append(lines, line)
				}
			}
			want := deferralLine{Msg: outboxDeferredMsg, Level: "INFO", Row: ids[0], Kind: string(record.OutboxKindMergeRead), Issue: "LEGION-208",
				Budget: tc.budget, Until: at.Add(tc.after).Format(time.RFC3339), Behind: 41, Resource: tc.resource}
			if tc.reset > 0 {
				want.Reset = at.Add(tc.reset).Format(time.RFC3339)
			}
			if len(lines) != 1 || lines[0] != want {
				t.Fatalf("the deferral lines = %+v, want one, %+v:\n%s", lines, want, logs)
			}
		})
	}
}
