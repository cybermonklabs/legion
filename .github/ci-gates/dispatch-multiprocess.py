DISPATCH_MP_STEP = "Two-process tests of the Dispatch server"
DISPATCH_MP_SCRIPT = f"""\
pattern=$(../../{TAGGED_TESTS} multiprocess ./cmd/dispatch)
{gotestsum_prefix('dispatch-multiprocess', verbose=True)} -tags multiprocess -count=1 -timeout 20m -v -run "$pattern" ./cmd/dispatch"""
# The dispatch_multiprocess filter's gate: what job dispatch-multiprocess reads.
GATE = gate("dispatch_multiprocess", "dispatch-multiprocess", runs=[ceiling_run("dispatch-multiprocess")], exact=[
    pinned_step("dispatch-multiprocess", DISPATCH_MP_STEP, ENVOY, DISPATCH_MP_SCRIPT, [
        (ENVOY, ["./cmd/dispatch"], "go test -tags multiprocess ./cmd/dispatch", {"tags": "multiprocess"}),
    ]),
], reads=reads(
    (TAGGED_TESTS, f"{at('dispatch-multiprocess', DISPATCH_MP_STEP)} takes its -run from it"),
) + ceiling_reads("dispatch-multiprocess") + service_settings_reads("dispatch-multiprocess") + setup_go("dispatch-multiprocess", f"{ENVOY}/go.mod")
  + install_gotestsum("dispatch-multiprocess") + go_test_events("dispatch-multiprocess"))
GATE = with_reads(GATE, [
    Read('packages/envoy/internal/dispatch/**', "filter dispatch_multiprocess held packages/envoy/internal/dispatch/** by hand before the filters were computed: it selected 893 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/contracts/**', "filter dispatch_multiprocess held packages/envoy/internal/contracts/** by hand before the filters were computed: it selected 3 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
# The tag step of this job that passes -run, paired with the job whose untagged run of the package
# that -run leans on (ci_job_reads.py's docstring says what TAG_RUNS holds).
TAG_RUNS = [
    TagRun("dispatch_multiprocess", "dispatch-multiprocess", DISPATCH_MP_STEP, "envoy_go", "envoy-go",
           f"envoy-go's \"{UNIT_TEST_STEP}\" runs ./cmd/dispatch's untagged tests",
           job_file("dispatch-multiprocess")),
]
