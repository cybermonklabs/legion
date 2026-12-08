BASELINE_STEP = "Select the lock compatibility baseline"
BASELINE_SCRIPT = '''\
baseline=$(.github/scripts/edited-migrations-base.sh)
echo "$baseline" > "$RUNNER_TEMP/baseline-sha"
echo "lock/schema compatibility baseline: $baseline (not the pinned audit previous-serving image)"'''
# The broker_multiprocess filter's gate: what job broker-multiprocess reads.
GATE = gate("broker_multiprocess", "broker-multiprocess", runs=[
    script_run(f"{ENVOY}/scripts/audit-check.sh",
               'if ! (cd "$module" && go build -p=1 -trimpath -ldflags "-X main.buildCommit=$head" -o "$out/head/broker" ./cmd/cipherd &&',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./cmd/cipherd"], mode="build", env={"CGO_ENABLED": "0", "GOWORK": "off"}),
    script_run(f"{ENVOY}/scripts/audit-check.sh", 'go build -p=1 -trimpath -o "$out/head/agent-secrets" ./cmd/cipher); then return 1; fi',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./cmd/cipher"], mode="build", env={"CGO_ENABLED": "0", "GOWORK": "off"}),
    script_run(f"{ENVOY}/scripts/audit-check.sh",
               'if ! (cd "$module" && go build -p=1 -trimpath -ldflags "-X main.buildCommit=$head" -tags cipher_test_time_unit -o "$out/head/broker-capacity" ./cmd/cipherd); then return 1; fi',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./cmd/cipherd"], mode="build", tags="cipher_test_time_unit", env={"CGO_ENABLED": "0", "GOWORK": "off"}),
    script_run(f"{ENVOY}/scripts/audit-check.sh", 'if ! (cd "$module" && go test -p=1 -c -tags multiprocess -o "$driver" ./cmd/cipherd); then return 1; fi',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./cmd/cipherd"], tags="multiprocess", env={"CGO_ENABLED": "0", "GOWORK": "off"}),
    script_run(f"{ENVOY}/scripts/audit-check.sh", 'if ! (cd "$module" && go test -p=1 -c -o "$out/driver/audit-source.test" ./internal/cipher/store); then return 1; fi',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./internal/cipher/store"], env={"CGO_ENABLED": "0", "GOWORK": "off"}),
    script_run(f"{ENVOY}/scripts/audit-check.sh",
               'if ! (cd "$module" && go build -p=1 -trimpath -o "$out/head/architecture-check" ./cmd/architecture-check &&',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./cmd/architecture-check"], mode="build", env={"CGO_ENABLED": "0", "GOWORK": "off"}),
    script_run(f"{ENVOY}/scripts/audit-check.sh", 'go test -p=1 -c -trimpath -o "$out/head/architecture-check.test" ./cmd/architecture-check); then return 1; fi',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./cmd/architecture-check"], env={"CGO_ENABLED": "0", "GOWORK": "off"}),
    script_run(f"{ENVOY}/scripts/audit-check.sh",
               '! (cd "$tree/packages/envoy" && go build -p=1 -trimpath -ldflags "-X main.buildCommit=$head" -o "$out/controls/$label/broker" ./cmd/cipherd) >>"$out/controls/$label/build.log" 2>&1; then',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./cmd/cipherd"], mode="build", env={"CGO_ENABLED": "0", "GOWORK": "off"}),
    script_run(f"{ENVOY}/scripts/audit-check.sh",
               'if ! (cd "$tree/packages/envoy" && go build -p=1 -trimpath -ldflags "-X main.buildCommit=$head" -tags cipher_test_time_unit -o "$out/controls/$label/broker-capacity" ./cmd/cipherd) >>"$out/controls/$label/build.log" 2>&1; then',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./cmd/cipherd"], mode="build", tags="cipher_test_time_unit", env={"CGO_ENABLED": "0", "GOWORK": "off"}),
], exact=[
    pinned_step("broker-multiprocess", BASELINE_STEP, ".", BASELINE_SCRIPT, []),
    pinned_step("broker-multiprocess", BROKER_MP_STEP, ENVOY, BROKER_MP_SCRIPT, [
        (ENVOY, ["./cmd/cipherd"], "go test -tags multiprocess ./cmd/cipherd", {"tags": "multiprocess"}),
    ]),
], reads=reads(
    (EDITED_MIGRATIONS_BASE, f"{at('broker-multiprocess', BASELINE_STEP)} selects and fetches the lock/schema baseline"),
    (".github/scripts/fetch-depth-if-shallow.sh",
     f"{at('broker-multiprocess', BASELINE_STEP)}: edited-migrations-base.sh fetches the selected baseline through it"),
    (TAGGED_TESTS, f"{at('broker-multiprocess', BROKER_MP_STEP)} takes its -run from it"),
    (f"{ENVOY}/scripts/audit-check.sh", at("broker-multiprocess", "Build the audit runtime inputs")),
    (f"{ENVOY}/scripts/audit-check.test.sh", at("broker-multiprocess", "Test the audit harness parsers")),
    (f"{ENVOY}/scripts/lib/judged.sh", "judged runtime cases execute the existing SQL and jq readers"),
    (f"{ENVOY}/scripts/lib/pg-url.sh", "judged runtime readers connect with pg_url_run"),
    (f"{ENVOY}/internal/cipher/store/audit_writer_test.go", "all three writer builds use the head's independent producer catalog"),
    (f"{ENVOY}/scripts/testdata/audit-check/**", "the shared parser regression reads the real test2json captures"),
    (f"{ENVOY}/scripts/testdata/audit-mutants/**", "the shared core builds and judges each writer, judged, redaction, facts, backfill, generation-lock, partitions, maintenance, advisory-registry, export, export-large and reader-resources causal control, each leg those of its own checks"),
    (f"{ENVOY}/scripts/testdata/audit-seeds/**", "the shared manifest runs each declared seeded fault against the unchanged head binary"),
    (f"{ENVOY}/scripts/testdata/audit-previous-broker-image", "the shared build preserves this previous-image identity separately from BASELINE_SHA"),
) + service_settings_reads("broker-multiprocess") + setup_go("broker-multiprocess", f"{ENVOY}/go.mod")
  + install_gotestsum("broker-multiprocess") + go_test_events("broker-multiprocess"))
GATE = with_reads(GATE, [
    Read('packages/envoy/internal/cipher/policy/**', "filter broker_multiprocess held packages/envoy/internal/cipher/policy/** by hand before the filters were computed: it selected 2 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/cipherclient/**', "filter broker_multiprocess held packages/envoy/internal/cipherclient/** by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/contracts/**', "filter broker_multiprocess held packages/envoy/internal/contracts/** by hand before the filters were computed: it selected 3 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
# The tag step of this job that passes -run, paired with the job whose untagged run of the package
# that -run leans on (ci_job_reads.py's docstring says what TAG_RUNS holds).
TAG_RUNS = [
    TagRun("broker_multiprocess", "broker-multiprocess", BROKER_MP_STEP, "envoy_go", "envoy-go",
           f"envoy-go's \"{UNIT_TEST_STEP}\" runs ./cmd/cipherd's untagged tests",
           job_file("broker-multiprocess")),
]
