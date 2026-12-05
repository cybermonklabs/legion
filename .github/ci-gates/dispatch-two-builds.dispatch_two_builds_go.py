# The two-build job's Go step alone, behind a gate of its own, so the TAG_RUNS pairing below
# holds envoy_go to what this step reads - cmd/dispatch's twobuild closure, the CLI
# twobuild_cli_test.go runs and the scripts the step leans on - and not to the browser half's
# reads, which a change to cmd/dispatch's untagged tests never needs. The dispatch-two-builds-same
# job runs under this filter too (its if: reads the input dispatch_two_builds_go), so its ceiling
# step's go run is this gate's as well as dispatch_two_builds'.
GATE = gate("dispatch_two_builds_go", TWO_BUILDS_JOB, step=TWO_BUILDS_STEP,
     runs=[ceiling_run(TWO_BUILDS_JOB), ceiling_run(TWO_BUILDS_SAME_JOB, job_file(TWO_BUILDS_JOB))],
     exact=[two_builds_go_step(), two_builds_same_step()], reads=two_builds_go_reads())
GATE = with_reads(GATE, [
    Read('packages/envoy/internal/dispatch/**', "filter dispatch_two_builds_go held packages/envoy/internal/dispatch/** by hand before the filters were computed: it selected 687 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/contracts/**', "filter dispatch_two_builds_go held packages/envoy/internal/contracts/** by hand before the filters were computed: it selected 3 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
# The two-build job's Go step has this gate of its own (dispatch_two_builds_go), so envoy_go is held
# to that step's reads and not to the browser half's; the same suite against this tree's own build,
# which a merge-group run alone runs, is paired the same way (ci_job_reads.py's docstring says what
# TAG_RUNS holds).
TAG_RUNS = [
    TagRun("dispatch_two_builds_go", TWO_BUILDS_JOB, TWO_BUILDS_STEP, "envoy_go", "envoy-go",
           f"envoy-go's \"{UNIT_TEST_STEP}\" runs ./cmd/dispatch's untagged tests",
           job_file(TWO_BUILDS_JOB)),
    TagRun("dispatch_two_builds_go", TWO_BUILDS_SAME_JOB, TWO_BUILDS_SAME_STEP, "envoy_go", "envoy-go",
           f"envoy-go's \"{UNIT_TEST_STEP}\" runs ./cmd/dispatch's untagged tests",
           job_file(TWO_BUILDS_JOB)),
    TagRun("dispatch_two_builds_go", TWO_BUILDS_JOB, "Two-build tests against each migration contract release",
           "envoy_go", "envoy-go", f"envoy-go's \"{UNIT_TEST_STEP}\" runs ./cmd/dispatch's untagged tests; "
           "each contract leg runs the same tagged suite against a different previous build",
           job_file(TWO_BUILDS_JOB)),
]
