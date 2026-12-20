// Package sim holds the harness's simulation tests (TestSimulation, check c-simulation of the
// Verification document): the harness's real log on Postgres, gateway, executor with toolwrap and
// driver, with fake tools, a fake model and fake clocks, checked against the agent-session model
// of tests/models/agentsession.
//
// TestSimulation/quint replays runs Quint generates from the model. The model's choices are played
// as they come: its clients' sends through the real gateway over ACP, its drivers' decisions through
// the drivers' own interfaces (the log's Acquire, Load, Write and Renew; the executor's Run, Kill and
// Reconcile), its executor's steps by the real executor, and its crashes and lease losses on those
// parts. After every step the log, the lease row, the executor's records, the clients'
// acknowledgements and the fake tools' starts must be the model's, and each write the model refuses
// must be refused. So every rule the model needs of the log, the gateway and the executor holds for
// every driver choice the model allows. The model's drivers choose freely where the harness's
// driver is deterministic, so this replay does not check the order in which the driver carries out
// the core's effects: the saved and random schedules do, and so does the Lean comparison of the
// core (internal/core/agentsession/leancopy).
//
// TestSimulation/saved and TestSimulation/random run two real drivers on one session, each with a
// fake clock the schedule moves at the pace of real time and a lease Postgres judges by its own
// clock, under faults: a driver killed before or after a commit or while a tool runs, a driver
// paused past its lease, an answer lost after its commit, inputs repeated and in any order, an
// executor restarted, a machine lost with its records, a cancel, a failed model call. Each trace is
// held to the model's properties and to the rules each model step keeps (checkTrace). The saved
// schedules each name the situation they must reach. With -update they write what the drivers fed
// the core to internal/core/agentsession/leancopy/testdata/schedules, which the Lean comparison runs.
//
// Each fake tool appends its token to a journal outside the harness, so a test counts real runs.
//
// # Controls
//
// Each patch in controls/ breaks one rule in the harness's own code, and TestSimulation must fail
// with it applied (from the repository root):
//
//	git apply packages/daemon/internal/agentsession/sim/controls/<name>.patch
//	(cd packages/daemon && go test -run TestSimulation ./internal/agentsession/sim/)
//	git apply -R packages/daemon/internal/agentsession/sim/controls/<name>.patch
package sim
