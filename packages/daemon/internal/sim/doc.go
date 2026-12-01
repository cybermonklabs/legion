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
// A caller picks each rule from Rules, the registry, by its kind and its name (Pick).
package sim
