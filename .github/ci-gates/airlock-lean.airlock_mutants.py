# The airlock-lean job's mutants step, gated on a filter of its own: the step applies each mutant
# patch to a copy of packages/envoy and requires that copy to fail, which can fail for a real
# reason only when the airlock's own files change, and it is the longest run of the job. The job's
# own filter takes this gate's reads too, as it takes every step gate's reads
# (ci_filter_coverage.gate_read_sets): a job's `if:` may test one changes output only, so without
# them a mutant-only change selected no job and this step - the one check that change is about -
# ran nowhere.
GATE = gate("airlock_mutants", AIRLOCK_JOB, step=AIRLOCK_MUTANTS_STEP,
            runs=airlock_mutants_runs(), reads=airlock_mutants_reads())
