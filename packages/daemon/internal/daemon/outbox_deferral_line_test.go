package daemon

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// deferralLine is the INFO line the outbox writes each time it defers a claimed row behind a
// GitHub rate limit another row met, as its JSON log holds it.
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

// outboxDeferredMsg is the message of the line each deferral of an outbox row behind a GitHub rate
// limit writes.
const outboxDeferredMsg = "outbox row deferred behind a GitHub rate limit"

// Each claimed row the outbox defers behind a GitHub rate limit another row met writes one INFO
// line: the deferred row, its kind and issue, the budget the limit spent, when the limit ends, the
// row that met it, and the window of GitHub's primary limit the limit names (githubrest.WindowLimit),
// its X-RateLimit-Resource and its X-RateLimit-Reset, both "" for a limit that names no window, such
// as a secondary limit. A task branch row, 41, met the limit; the issue branch row of LEGION-208,
// which spends the same budgets, is claimed next and deferred, and GitHub gets no create. Each
// limit outlasts the minute the run moves the runner's clock on (branchAdmission.run).
func TestEachOutboxDeferralLogsTheLimitItWaitsBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// limit is the error row 41 met, the clock then at at.
		limit    func(at time.Time) error
		budget   string
		after    time.Duration
		resource string
		// reset is how long after at the line's window resets, 0 for a limit that names no window. A
		// window's reset other than the limit's wait shows the line names each from its own source.
		reset time.Duration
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
			admitted, github := newBranchAdmission(t, branchCreated)
			at := *admitted.clock
			admitted.runner.noteLimit(record.OutboxRow{ID: 41, Kind: record.OutboxKindTaskBranch}, tc.limit(at))

			admitted.run(t)

			if creates := github.created(); len(creates) != 0 {
				t.Fatalf("GitHub saw creates %+v while the limit stood, want none", creates)
			}
			var row int64
			if err := admitted.runner.pool.QueryRow(context.Background(), "select id from outbox where kind = 'issue_branch'").Scan(&row); err != nil {
				t.Fatalf("read the branch's row: %v", err)
			}
			var lines []deferralLine
			for text := range strings.Lines(admitted.logs.String()) {
				var line deferralLine
				if err := json.Unmarshal([]byte(text), &line); err != nil {
					t.Fatalf("decode log line %q: %v", text, err)
				}
				if line.Msg == outboxDeferredMsg {
					lines = append(lines, line)
				}
			}
			until := at.Add(tc.after).UTC().Format(time.RFC3339)
			want := deferralLine{Msg: outboxDeferredMsg, Level: "INFO", Row: row, Kind: string(record.OutboxKindIssueBranch), Issue: "LEGION-208",
				Budget: tc.budget, Until: until, Behind: 41, Resource: tc.resource}
			if tc.reset > 0 {
				want.Reset = at.Add(tc.reset).UTC().Format(time.RFC3339)
			}
			if len(lines) != 1 || lines[0] != want {
				t.Fatalf("the deferral lines = %+v, want one, %+v:\n%s", lines, want, admitted.logs)
			}
		})
	}
}
