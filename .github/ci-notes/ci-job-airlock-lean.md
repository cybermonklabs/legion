# Notes for the airlock-lean job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `airlock-lean` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## The elan home

The elan home ci.yaml's airlock-lean job restores, the Lean toolchain that job's `lake build` needs.
The elan job runs no setup-go and fills no Go family: the key is the runner's architecture, since
elan and the toolchain are binaries of it, and the content of the lean-toolchain the model names,
since that file is what decides which toolchain elan installs, so the entry is refreshed when the
model moves to another Lean and at no other time. install-elan puts elan under $RUNNER_TEMP/elan and
`lake build` downloads the named toolchain into it on a miss, which is the whole of what is saved.
The elan job runs on ubuntu-24.04-arm, the runner airlock-lean runs on.

## airlock_lean: The Lean model of the airlock and the Go code it covers

The Lean model of the airlock and the Go code it covers (airlock-lean): `lake build`
and the axiom print read the model's own project, and the two fuzz runs compile the
proxyrules package and compare it against the model's program, so a change to either
side runs the job. Both sides live under internal/cipher/proxyrules, which one glob
names, and the Go side also compiles internal/fold, the case fold it compares names
in; the axiom check is a script of its own, which check k15 runs too; the Lean
toolchain comes from the elan the job's action installs, and that action reads the
`elan` row of the tool manifest through the fetch helper every install goes through.

## The Lean model of the airlock, and why its fuzz run is two minutes

The Lean model of the airlock and the Go code it covers: the model is built, the axioms the
theorems Axioms.lean names rest on are printed and held to the three Lean's own kernel admits, and
FuzzAirlock drives Validate, Decide and Rewrite against the model's program, so a change made
on one side and not on the other fails here rather than in production.

The fuzz run is two minutes, because this is a required check and a required check stays
short. The ten-minute run the issue's verification asks for is the implementer's recorded
result on the head that merges, not this job.

