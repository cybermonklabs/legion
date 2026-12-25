package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareSettingGroup(settingGroup{
	Order: 116,
	Settings: []setting{
		{Name: "DISPATCH_WEB_DIST", Default: "the `packages/dispatch/web/dist` directory found from the binary's location", Required: "no",
			Description: "Directory of the built dashboard the server serves."},
		{Name: "DISPATCH_RUM_APPLICATION_ID", Required: "when enabling browser RUM",
			Description: "Application ID for Datadog Browser RUM. Set all four `DISPATCH_RUM_*` settings to enable RUM. Dispatch warns at startup and disables RUM if the set is incomplete or the site is unsupported. Leave all four settings and the test override empty to disable RUM without a warning."},
		{Name: "DISPATCH_RUM_CLIENT_TOKEN", Required: "when enabling browser RUM",
			Description: "Browser client token for the RUM application, served only in the dashboard shell. Do not use a Datadog API or application key here."},
		{Name: "DISPATCH_RUM_SITE", Required: "when enabling browser RUM",
			Description: "Supported Datadog site that hosts the RUM application. Dispatch uses this site to choose the fixed intake origin."},
		{Name: "DISPATCH_RUM_ENV", Required: "when enabling browser RUM",
			Description: "Datadog environment name the dashboard reports."},
		{Name: "DISPATCH_API_V1_END", Default: "`/api/v1` has no end", Required: "no",
			Description: "The instant `/api/v1` ends, an RFC 3339 time with its offset such as `2027-01-01T00:00:00Z`, which the `gcp:Dispatch` component's `apiV1End` input sets: while it is ahead an `/api/v1` answer carries a `Sunset` header naming it, and once it has passed a path under `/api/v1` answers `410 API_V1_ENDED`, pointing to `GET /api/v2`. The clock is read on each request, so the end needs no restart. A value that is not an RFC 3339 time refuses startup; empty is unset." +
				" Before the cutoff, v1 responses send `Sunset` with `Deprecation` and `Link`. After the cutoff, the " +
				"router refuses every v1 path, including unknown paths and test hooks. It returns `410 API_V1_ENDED`, " +
				"gives the cutoff in `error`, and points to `GET /api/v2` in `hint` and the successor `Link`. Set the " +
				"cutoff only after all deployment clients stop calling v1."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 119,
	Settings: []setting{
		{Name: "DISPATCH_TEST_HOOKS", Required: "no",
			Description: "Set to `1` to mount the end-to-end tests' hook routes; never in a real deployment." +
				" Each process with test hooks uses a separate PostgreSQL connection to receive test requests from " +
				"its peers. A hook has a v1 path and a v2 path. For v2, remove `/api/v1` and `/_test` from its v1 " +
				"path, then prefix `/api/v2/_test`. The v1 path stops serving when v1 ends."},
		{Name: "DISPATCH_TEST_CUTOVER_HOLD_DIR", Required: "no",
			Description: "Absolute directory for the delivery-rank proof's pre-commit hold. The announcer writes `arrived` after making the cutover and waits for `release` before commit. Requires a testhooks build and `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_RUM_INTAKE_ORIGIN", Required: "no",
			Description: "Loopback HTTP origin of a local test's RUM capture. Do not include credentials, a path other than `/`, a query or a fragment. Dispatch accepts this setting only with a loopback listener and either trusted-header identity or fenced dev sign-in. A valid override applies only when all four RUM settings are present and the site is supported: Dispatch then sends the batches to this origin instead of Datadog, and the browser still posts them to Dispatch's `/api/v2/rum/forward` and never receives the override. Ordinary cookie mode, OIDC included, refuses the setting at boot."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 121,
	Settings: []setting{
		{Name: "DISPATCH_TEST_STREAM_KEEP_PERIOD", Default: "`30s`", Required: "no",
			Description: "Time between stream keeper passes if the connection has a keeper. It does not give the Dispatch publisher stream ownership. Accepts a positive Go duration; requires `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 123,
	Settings: []setting{
		{Name: "DISPATCH_TEST_ROUTE_ROSTER_TTL", Default: "`5s`", Required: "no",
			Description: "How long a test process's stored listener answer serves issue reads' `route_status` and `GET /api/v1/agents`; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CREDENTIAL_CHECK", Default: "`1s`", Required: "no",
			Description: "How often a test process's document sockets and live sockets resolve their caller again, each closing at the first check that refuses it, in place of the one second a deployment checks at; a positive Go duration, for a test that shows what a longer check leaves open. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW", Default: "`12s`", Required: "no",
			Description: "How long a test process's sender keeps trying a listener that is being replaced before a send to a session that is gone settles failed; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 125,
	Settings: []setting{
		{Name: "DISPATCH_TEST_GOING_FROZEN_SEARCH", Required: "no",
			Description: "Path of a file of frozen answers of production's search, one JSON line a question (`project`, `words` and `reads`, each read's `answer` the whole JSON `GET /api/v1/search/results` answered), for the card harness (`packages/envoy/scripts/card-questions.sh`) alone and never a real deployment. A card's seeding search, its first search with the question's own words, of a question the file holds takes the question's next read in turn, the n-th such search taking read ((n - 1) mod the question's reads) + 1, answers only after that read's `took_ms`, and logs which read it served the run; a seeding search of a question it does not hold fails the run, and every other search, a later one with the same words included, is the local one. A line with no words or no read, a degraded read, a read whose `took_ms` is below zero and a question named twice are refused at boot. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 126,
	Settings: []setting{
		{Name: "DISPATCH_TEST_HORIZON_STALL_AFTER", Default: "`5s`", Required: "no",
			Description: "How long a test process's pending event-horizon observation waits before the process logs its stall warning, in place of the five seconds a deployment waits; a positive Go duration, for an end-to-end test whose own wait keys on that warning. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_HORIZON_WARN_EVERY", Default: "`30s`", Required: "no",
			Description: "How often a test process repeats each of its three event-horizon warnings (the stall warning while the stall stands, the failed-observation warning and the failed-persist warning), in place of the thirty seconds a deployment repeats them at; a positive Go duration, for an end-to-end test whose own wait keys on the stall warning. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 128,
	Settings: []setting{
		{Name: blockIndexWakeSetting, Required: "no",
			Description: "Set to `1` to let a test wake the real block-index pass when it releases a held worker lease. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: migrateTestRetryBudgetSetting, Required: "no",
			Description: "Set the retry budget for a test of `envoy-dispatch migrate` giving up on a held lock. The production lock timeout is unchanged. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: cursorFillBatchSetting, Required: "no",
			Description: "Set the cursor-fill batch size for a fixture that must span several batches. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_ROSTER_UNCACHED", Required: "no",
			Description: "Set to `1` so every read of the listener's session list (an issue's `route_status`, `GET /api/v1/agents`) asks the listener rather than Dispatch's five-second copy, for an end-to-end test process whose fake listener changes between reads. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 132,
	Settings: []setting{
		{Name: "DISPATCH_TEST_MIGRATE_WAIT_ONCE", Required: "no",
			Description: "Set to `1` to make `migrate wait` report the result of its first database check without applying `--timeout`. The test that starts the command must bound the process. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 139,
	Settings: []setting{
		{Name: "DISPATCH_TEST_INTAKE_TAKE_DEADLINE", Default: "5 seconds after each try's start for the hold, 3 seconds for the step before a take-over", Required: "no",
			Description: "When each try of a test process's delivery and Legion state intakes to take their durables ends: the read and take of the durable's hold, instead of 5 seconds after the try's start, and the step a take-over runs before it changes the durable, instead of 3 seconds after its start. Accepts an RFC 3339 moment or `none` for no end. A test whose processes must log no failed try sets its own give-up moment, so a try a loaded machine makes slow is answered rather than logged as failed. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
		{Name: "DISPATCH_TEST_ENVOY_CALL_DEADLINE", Default: "each call's window: `5s` after the call starts", Required: "no",
			Description: "When each call a test process makes to the Envoy listener ends, instead of 5 seconds after it starts. Accepts an RFC 3339 moment or `none` for no end. A test that holds a call at its stand-in listener until a fact it waits on sets its own give-up moment, so a slow machine does not end the call first. A call whose own context ends sooner still ends then. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 142,
	Settings: []setting{
		{Name: "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL", Default: "`1m`", Required: "no",
			Description: "How often a test process's maintenance sweep runs - the Idempotency-Keys and spent DPoP proofs past their windows, and the deliveries a process that died left owed - in place of the minute a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 144,
	Settings: []setting{
		{Name: "DISPATCH_TEST_PROCESS_HEARTBEAT", Default: "`" + processes.HeartbeatInterval.String() + "`", Required: "no",
			Description: "How often a test process stamps its row in the registry of live server processes, in place of the heartbeat a deployment runs it at. The live window stays three heartbeat intervals long. A process refused at boot waits that window and one heartbeat for the process that refused it to stop counting as live. A positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 147,
	Settings: []setting{
		{Name: "DISPATCH_TEST_BOOT_REPAIR_RETRY", Default: "`1m`", Required: "no",
			Description: "How long a test process waits between attempts at unfinished leased boot repairs, in place of one minute; a positive Go duration. Between rounds of the one-shot repairs this is the first wait, and the wait doubles after each round up to 64 times it. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 150,
	Settings: []setting{
		{Name: "DISPATCH_TEST_HTTP_DRAIN", Default: "`11s`", Required: "no",
			Description: "How long a test process's shutdown waits for the requests in flight before its document service settles the documents owed with requests still running, in place of the eleven seconds a deployment waits; a positive Go duration of at most `11s`, so the document service's budget after it still ends at least five seconds inside the thirty-second stop grace, for an end-to-end test whose request holds the drain. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DELIVERY_COMMIT", Default: "every delivery write commits", Required: "no",
			Description: "What a test process does inside the transaction of every write that makes a delivery - a comment with a mention, the edit that adds one, a message to a target, a broadcast, either Retry - after its write batch and before its commit: `hold` logs one line `test hold: delivery write held before commit` naming the post and blocks until the request ends, so an end-to-end run can kill the process between its delivery intents and its commit; `rollback` fails there, so the write rolls back. Unset, every such write commits. For an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_POOL_BUDGET", Required: "no",
			Description: fmt.Sprintf("How many connections a test process may open to Postgres in all, the test hooks' own listener among them: its pools are scaled to fit, each scaled down toward, never below, the smallest size that still serves its callers, so the processes a test suite starts fit a test server too small for production's pool sizes. A whole number, at least %d, the budget with every pool at its smallest; unset keeps production's sizes, which a deployment never changes. Set only with `DISPATCH_TEST_HOOKS=1`.", store.MinBudget())},
		{Name: "DISPATCH_TEST_POOL_IDLE", Default: "`DATABASE_URL`'s, else pgxpool's `30m` idle and `1m` health check", Required: "no",
			Description: "How long a test process keeps an idle Postgres connection open before its pool closes it, applied to the shared pool and every separate pool copied from its configuration (`MaxConnIdleTime`), with `HealthCheckPeriod` set to the larger of a fifth of it and `1s`. A positive Go duration, for an end-to-end test process only and never a real deployment; unset keeps `DATABASE_URL`'s idle time and health-check period, else pgxpool's `30m` and `1m`. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT", Default: "`2s`", Required: "no",
			Description: "How long each health probe a test process's shutdown runs to learn whether its database has stopped answering may take, in place of the two seconds a deployment's probe takes at most, with an eighth of it between two probes (a deployment's 250 ms at `2s`); a positive Go duration of at most `2s`, the store's own bound on a health probe, which bounds every probe whatever the value, so a longer one is refused at boot; for an end-to-end test whose database stops answering at shutdown, which waits three failed probes out before the process exits. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
