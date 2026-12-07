# Notes for the airlock-lean targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from airlock-lean.
A value's own arithmetic stays beside the value.

## The Lean model of the airlock, and why its fuzz run is two minutes

The Lean model of the airlock and the Go code it covers: the model is built, the axioms the
theorems Axioms.lean names rest on are printed and held to the three Lean's own kernel admits, and
FuzzAirlock drives Validate, Decide and Rewrite against the model's program, so a change made
on one side and not on the other fails here rather than in production.

## airlock-lean/airlock-lean

### The Lean model of the airlock, and why its fuzz run is two minutes

The fuzz run is two minutes, because this is a required check and a required check stays
short. The ten-minute run the issue's verification asks for is the implementer's recorded
result on the head that merges, not this target.
