package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareSettingGroup(settingGroup{
	Order: 310,
	Settings: []setting{
		{Name: "DISPATCH_MAX_LIVE_ROOMS", Default: "`1000`", Required: "no", Integer: positiveInteger,
			Description: "Most document rooms the server holds in memory at once; a document socket that would open one more is refused (503) until a room goes. A positive integer." +
				" The limit is per process. Admission reserves a room before loading it. It counts loaded rooms and " +
				"rooms reserved by pending sockets, each room once. Admission uses counters rather than scanning " +
				"rooms. At startup, `dispatch: document rooms' limits` logs `max_live_rooms`, `max_doc_connections` " +
				"and `read_budget_bytes`. No Dispatch setting sets the cold-read cache budget directly. " +
				fmt.Sprintf("The budget is 1/%d of the Go memory limit, with a minimum of %g MiB and a maximum of %g GiB. Without a Go memory limit, the budget is %g MiB.",
					docs.ColdReadBudgetDivisor, docs.ColdReadBudgetMin/float64(1<<20), docs.ColdReadBudgetMax/float64(1<<30), docs.ColdReadBudgetDefault/float64(1<<20))},
		{Name: "DISPATCH_MAX_DOC_CONNECTIONS", Default: "`1000`", Required: "no", Integer: positiveInteger,
			Description: "Most socket connections to document rooms the server holds at once; one more document socket is refused (503) until one leaves. A positive integer." +
				" The limit is per process. Admission reserves a connection before loading the room. It counts open " +
				"connections and connections reserved by pending sockets. A connection or room limit returns 503 " +
				"before the WebSocket upgrade."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1200,
	Settings: []setting{
		{Name: "DISPATCH_TEST_SETTLE_DELAY", Default: "`2s`", Required: "no",
			Description: "Document settlement delay for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD", Default: "`1m`", Required: "no",
			Description: "Time between passes to resume owed document settlements. It does not change the minimum age of an owed settlement or its deadline. Accepts a positive Go duration; requires `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1220,
	Settings: []setting{
		{Name: "DISPATCH_TEST_MARK_WAIT", Default: "`1s`", Required: "no",
			Description: "How long a mark a browser says it wrote is waited for before the server answers that the document does not hold it, for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_UNRECORDED_MARK_TTL", Default: "`1m0s`", Required: "no",
			Description: "How long a mark no comment, ask or suggestion records is kept before the settlement sweep expires it, for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_ROOM_QUERY_DEADLINE", Default: "the room queries' `500ms` budget from each query's start", Required: "no",
			Description: "When each document room query a test process asks ends, and each flush of another process's it answers, instead of 500 ms after its start. The send of an answer and the check of a published write for a lost edit also run until then, where that is later than their own 2 s and 10 s. Accepts an RFC 3339 moment or `none` for no end. A test that checks what an answer holds sets its own give-up moment, so a loaded machine does not run out the latency budget a deployment keeps. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
		{Name: "DISPATCH_TEST_STORE_DELIVERY_LIMIT", Default: "`10s`", Required: "no",
			Description: "How long a test process's document room waits for the store to hold an edit before the room fails and closes its connections; a positive Go duration. A test that checks something else sets the time it has left, so a slow save does not close its connections. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1270,
	Settings: []setting{
		{Name: "DISPATCH_TEST_EDIT_NOTICE_QUIET", Default: "`30s`", Required: "no",
			Description: "How long a document stays quiet after a person's last settled version before its `artifact.human_edited` notice goes, for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: blockIndexWakeSetting, Required: "no",
			Description: "Set to `1` to let a test wake the real block-index pass when it releases a held worker lease. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1340,
	Settings: []setting{
		// kept for one release: decisions-step
		{Name: "DISPATCH_TEST_HOLD_DECISIONS_STEP", Required: "no",
			Description: "Set to `1` to skip both phases of the decisions step in a test: the backfill in `migrate` or step-off boot and the serving process's catch-up tick. This lets the test driver use `envoy-dispatch backfill-graph-store` to make the first change. Set only with `DISPATCH_TEST_HOOKS=1`."},
		// kept for one release: decisions-step
		{Name: "DISPATCH_TEST_DECISIONS_STEP_INTERVAL", Default: "`30s`", Required: "no",
			Description: "Pause between decisions step ticks in a test process, instead of the 30 seconds a deployment waits; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
