// Package sim is legion-sim's simulator of a Legion project's admission, merge and priority
// rules: a dev tool of its own, which the legion CLI neither holds nor imports. It runs a
// recorded window of a project's work again on a simulated clock, under one rule of each kind
// that the caller picks by name, so a rule can be measured on the record before it runs live.
//
// All of its state is in memory: it runs no daemon, opens no database and reaches no network. No
// package of the simulator imports a network package, a database driver or a daemon package that
// runs over the store, but internal/sim/collect, the one that may read a recorded window over
// HTTP (TestTheSimulatorsPackagesImportNoNetworkAndNoStore).
//
// A caller picks each rule from Rules, the registry, by its kind and its name (Pick), and Run
// runs a window under one rule of each kind and one seed. The run's clock moves from one fact
// of the window to the next, and at each fact that can change what admission decides it runs a
// pass, in the same instant: the admission rule says which slots come back and which issues of
// the line start, the priority rule orders that line, and the merge rule says what each
// repository's merge queue does next.
//
// Under capacity mode (Options.Capacity) a run also plays arrival copies of a recorded cohort's
// ready pull requests through GitHub's merge queue: each copy is an entry of its own that touches
// no issue, each group of a simulated mode ends when the job model resolves it on the run's own
// clock, and each transition is kept, in order, as a record of the run (CapacityReport).
package sim
