// Package sim holds the harness's simulation tests (TestSimulation, check c-simulation of the
// Verification document): the harness's real log on Postgres, gateway, executor with toolwrap and
// driver, with fake tools, a fake model and a fake clock, checked against the agent-session model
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
// the core's effects: the random and saved schedules of TestSimulation do, with the real driver,
// and so does the Lean comparison of the core (internal/core/agentsession/leancopy).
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
