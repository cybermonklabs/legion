SOAK_STEP = "Server-change soak of the listener"
SOAK_SCRIPT = f"""\
pattern=$(../../{TAGGED_TESTS} serverchange ./cmd/listener)
{gotestsum_prefix('listener-server-change', verbose=True)} -tags serverchange -count=1 -timeout 15m -v -run "$pattern" ./cmd/listener"""
# The listener_server_change filter's gate: what job listener-server-change reads.
GATE = gate("listener_server_change", "listener-server-change", exact=[
    pinned_step("listener-server-change", SOAK_STEP, ENVOY, SOAK_SCRIPT, [
        (ENVOY, ["./cmd/listener"], "go test -tags serverchange ./cmd/listener", {"tags": "serverchange"}),
    ]),
], reads=reads(
    (TAGGED_TESTS, f"{at('listener-server-change', SOAK_STEP)} takes its -run from it"),
) + setup_go("listener-server-change", f"{ENVOY}/go.mod")
  + install_gotestsum("listener-server-change") + go_test_events("listener-server-change"))
GATE = with_reads(GATE, [
    Read('packages/envoy/internal/cipherclient/**', "filter listener_server_change held packages/envoy/internal/cipherclient/** by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/delivery/**', "filter listener_server_change held packages/envoy/internal/dispatch/delivery/** by hand before the filters were computed: it selected 2 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/pmdoc/**', "filter listener_server_change held packages/envoy/internal/dispatch/pmdoc/** by hand before the filters were computed: it selected 278 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/text/**', "filter listener_server_change held packages/envoy/internal/dispatch/text/** by hand before the filters were computed: it selected 3 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
# The tag step of this job that passes -run, paired with the job whose untagged run of the package
# that -run leans on (ci_job_reads.py's docstring says what TAG_RUNS holds). envoy-go's unit legs
# leave cmd/listener out, since the lane runs it under the detector.
TAG_RUNS = [
    TagRun("listener_server_change", "listener-server-change", SOAK_STEP, "envoy_go_race", "envoy-go-race",
           f"envoy-go-race's \"{RACE_JOBS['envoy-go-race'].step}\" runs ./cmd/listener's untagged tests",
           job_file("listener-server-change")),
]
