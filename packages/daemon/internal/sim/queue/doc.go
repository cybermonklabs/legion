// Package queue models a repository's merge queue as a merge rule of the simulator: the rule
// `github-queue`, GitHub's own queue with its order, its groups, its build limit and its merge
// limits, and the rule `merge-window`, the merge window's order of entry in front of it.
//
// A rule of this package keeps the state of each repository's queue itself — the entries in
// their order, the group built for each and what its run is to do — and the simulator's run
// reads it at each change of a queue and at each moment a step of it named. Nothing here reads
// the wall clock: a queue's whole course comes from the moments the run gives it and from the
// window's own record of its group runs. Under capacity mode (sim.QueueCapacity) `github-queue`
// asks no run of a group: a group ends when the run brings it the job model's resolution, and the
// rule asks the run's conflict questions of each copy as its group is built and as the run's own
// merge moves the base under it.
//
// Registering the rules in sim.Rules is this package's own work, so a program that lists or
// picks them imports it (cmd/legion-sim does).
package queue
