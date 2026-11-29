# The envoy-go-checks job's parity fuzz, gated on a filter of its own: the step reads the four
# patched markdown packages against the unpatched ones and the block-nesting bound against Go's
# refusals, which can differ for a real reason only when the script, the sources it loads, the
# patches, the pmdoc package it puts its readings to or the versions the install resolves change,
# and it is the longest harness of the job when it runs. The job's own filter takes this gate's
# reads too, as it takes every step gate's reads (ci_filter_coverage.gate_read_sets): a job's
# `if:` may test one changes output only, so without them a change to the patches alone selected
# no job and this step - the one check that change is about - ran nowhere.
GATE = gate("parity_fuzz", PARITY_FUZZ_JOB, step=PARITY_FUZZ_STEP, reads=parity_fuzz_reads())
