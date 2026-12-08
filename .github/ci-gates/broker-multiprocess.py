BASELINE_STEP = "Select the lock compatibility baseline"
BASELINE_SCRIPT = '''\
baseline=$(.github/scripts/edited-migrations-base.sh)
echo "$baseline" > "$RUNNER_TEMP/baseline-sha"
echo "lock/schema compatibility baseline: $baseline (not the pinned audit previous-serving image)"'''
# The broker_multiprocess filter's gate: what job broker-multiprocess reads.
GATE = gate("broker_multiprocess", "broker-multiprocess", runs=[
    script_run(f"{ENVOY}/scripts/audit-check.sh",
               'if ! (cd "$module" && go build -trimpath -ldflags "-X main.buildCommit=$head" -o "$out/head/broker" ./cmd/cipherd &&',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./cmd/cipherd"], mode="build", env={"CGO_ENABLED": "0", "GOWORK": "off"}),
    script_run(f"{ENVOY}/scripts/audit-check.sh", 'go build -trimpath -o "$out/head/agent-secrets" ./cmd/cipher); then return 1; fi',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./cmd/cipher"], mode="build", env={"CGO_ENABLED": "0", "GOWORK": "off"}),
    script_run(f"{ENVOY}/scripts/audit-check.sh", 'if ! (cd "$module" && go test -c -tags multiprocess -o "$driver" ./cmd/cipherd); then return 1; fi',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./cmd/cipherd"], tags="multiprocess", env={"CGO_ENABLED": "0", "GOWORK": "off"}),
    script_run(f"{ENVOY}/scripts/audit-check.sh",
               '! (cd "$tree/packages/envoy" && go build -trimpath -ldflags "-X main.buildCommit=$head" -o "$out/controls/$label/broker" ./cmd/cipherd) >>"$out/controls/$label/build.log" 2>&1; then',
               f"run by {at('broker-multiprocess', 'Build the audit runtime inputs')}",
               ENVOY, ["./cmd/cipherd"], mode="build", env={"CGO_ENABLED": "0", "GOWORK": "off"}),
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
    (f"{ENVOY}/scripts/pending-cap-check.sh", "the pending cap parser test sources its shared verdict functions and invokes its captured-document modes"),
    (f"{ENVOY}/scripts/pending-cap-check.test.sh", at("broker-multiprocess", "Test the pending cap harness parsers")),
    (f"{ENVOY}/internal/cipher/store/storetest/bulk_history.sql", "the cap harness regression verifies and hashes the shared history fixture passed to psql without loading its million rows"),
    (f"{ENVOY}/scripts/testdata/pending-cap-check/**", "the cap parser test reads captured health and synthetic rollout documents"),
    (f"{ENVOY}/scripts/testdata/pending-cap-mutants/**", "the cap parser test validates every mutant declaration and patch"),
    (f"{ENVOY}/internal/dispatch/cipher/client.go", "pending-cap-check.test.sh applies traversal mutants to this exact Dispatch client source"),
    (f"{ENVOY}/internal/dispatch/api/credential_requests.go", "pending-cap-check.test.sh applies the no-fields mutant to the v1 relay source"),
    (f"{ENVOY}/internal/dispatch/api/v2_credentials.go", "pending-cap-check.test.sh applies the no-fields mutant, including its import removal, to the v2 relay source"),
    ("scripts/e2e/lib/pending-cap-evidence.ts", "the cap parser test invokes its inventory, plan, approval and image document readers"),
    ("scripts/e2e/pending-relay-predicate.sh", "the cap parser test runs the shared predicate through captured production mode"),
    ("scripts/e2e/lib/pending-relay-predicate.ts", "the shared predicate entry point executes it with Bun"),
    ("scripts/e2e/lib/testdata/pending-relay-predicate/**", "captured production cases use the predicate's own committed request-line fixtures"),
    (f"{ENVOY}/internal/textcheck/pending_readers_test.go", "readers mode expands the single inventory rather than maintaining a second registry"),
    (f"{ENVOY}/scripts/lib/pg-url.sh", "the cap harness sources the existing password-safe psql URL helper"),
    (f"{ENVOY}/scripts/lib/stack-entries.sh", "the cap harness sources the same executable/package list as dev-stack.sh"),
    (f"{ENVOY}/scripts/testdata/audit-check/**", "the shared parser regression reads the real test2json captures"),
    (f"{ENVOY}/scripts/testdata/audit-mutants/**", "the shared core builds and judges each maintenance and advisory-registry causal control"),
    (f"{ENVOY}/scripts/testdata/audit-previous-broker-image", "the shared build preserves this previous-image identity separately from BASELINE_SHA"),
) + service_settings_reads("broker-multiprocess") + setup_go("broker-multiprocess", f"{ENVOY}/go.mod")
  + install_gotestsum("broker-multiprocess") + go_test_events("broker-multiprocess") + setup_bun("broker-multiprocess"))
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
