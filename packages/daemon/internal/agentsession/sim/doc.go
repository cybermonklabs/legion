// Package sim holds the harness's simulation tests (TestSimulation, check c-simulation of the
// Verification document): the harness's real log on Postgres, gateway, executor with toolwrap and
// driver, with fake tools, a fake model and fake clocks, checked against the agent-session model
// of tests/models/agentsession.
//
// TestSimulation/quint replays the core process schedules Quint generates. The choices are
// played as they come: clients' sends through the real gateway over ACP, drivers' decisions through
// the drivers' own interfaces (the log's Acquire, Load, Write and Renew; the executor's Run, Kill and
// Reconcile), its executor's steps by the real executor, and its crashes and lease losses on those
// parts. After every step the log, the lease row, the executor's records, the clients'
// acknowledgements and the fake tools' starts must be the model's, and each write the model refuses
// must be refused. So every rule the model needs of the log, the gateway and the executor holds for
// every driver choice the model allows. The model's drivers choose freely where the harness's
// driver is deterministic, so this replay does not check the order in which the driver carries out
// the core's effects: the saved, sweep and random schedules do, and so does the Lean comparison of
// the core (internal/core/agentsession/leancopy).
//
// TestSimulation/extensions replays scripted extension traces through the real driver. The Go
// hook, fenced starts, and local MCP server let the replay compare the ordered tool decisions
// with the model before and after execution, cancellation, response loss and lease takeover.
// Driver and executor starts also have separate recovery checks: only an unfinished executor
// start is sent to Reconcile. The driver-side resend control observes requests at the server.
//
// TestSimulation/saved, /sweep and /random run two real drivers on one session, each with a fake
// clock the schedule moves at the pace of real time and a lease Postgres judges by its own clock,
// under faults: a driver killed before or after a commit or while a tool runs, a driver paused past
// its lease, an answer lost after its commit, inputs repeated and in any order, an executor
// restarted, a machine lost with its records, a cancel, a failed model call. The sweep kills the
// fault holder before and after each of its fenced writes in turn, the recovering holder's too.
// Each fault a schedule sets must fire, and each trace is held to the model's properties, to the
// rules the driver must keep, and to the rules each model step keeps (checkTrace). The saved
// schedules each name the situation they must reach. With -update they write what the drivers fed
// the core to internal/core/agentsession/leancopy/testdata/schedules, which the Lean comparison runs.
// Bazel runs core traces, saved schedules, the sweep, and random schedules in disjoint
// sim_quint_*, sim_saved_*, sim_sweep_* and sim_random_* targets. The Quint targets share
// one generated archive; every sampled trace is replayed once. Each sim_extension_* target
// runs one scripted witness. Native Go's TestSimulation runs all five groups unless filtered.
//
// Each fake tool appends its token to a journal outside the harness, so a test counts real runs.
//
// TestForkSimulation uses a source, an explore fork and a task child. Seeded
// schedules stop the driver before and after each selected write by role, or
// pause it past its lease. They check the fixed fork prefix, the line against
// the history tree, refused tool starts, stopped turns, child closure, input
// survival, and one checkpoint per rewind request. TestForkReplay maps the P,
// F and K roles in tests/models/agentsession-fork traces to real sessions,
// including targeted child-close, child-end-copy and refused-start traces.
// The physical line comparison includes every record on the line. The model
// comparison leaves out administrative workspace requests; a control checks
// that dropping an input fails that comparison.
//
// # Controls
//
// Each patch in controls/ breaks one rule in the harness's own code, and the subtest that must
// catch it fails with it applied. controls/run.sh <name> applies the patch to private copies with
// go test -overlay, runs that subtest, and passes only when it fails naming the rule, with nothing
// skipped. It needs LEGION_TEST_PG_DSN. The core replay controls also need the pinned Quint
// on PATH or the Bazel trace archive at LEGION_TEST_SIM_TRACES. The extension controls need
// the pinned Quint on PATH to replay their scripted witnesses. The control's Bazel compile
// target applies the patch and compiles each mutated package.
package sim
