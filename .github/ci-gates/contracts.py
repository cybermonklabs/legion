# The contracts filter's gate: it starts ci-job-contracts.yaml on what either of its jobs reads.
# Job contracts runs behind a step gate of its own (contracts.contracts_package.py), whose reads
# are contracts_package_reads(); job check runs `bun run contracts:check` and the command's own
# tests, and reads the rest: the register and every path it names, the generator scripts and
# their sources, the committed outputs, the release workflows and the Go the documents are
# emitted from.
CHECK_STEP = at("check", CONTRACTS_CHECK, CONTRACTS_FILE)
COMMAND_TESTS = "Test the contracts command"

GATE = gate("contracts", "contracts", runs=[
    # Each OpenAPI emitter step of the register is a go command the command runs from the
    # register file's text, so the Run stands for what it compiles.
    script_run(f"{CONTRACTS_REGISTER}/dispatch-api-{version}.yaml",
               f"go run {{overlay}} ./cmd/dispatch openapi --version {number} --out {{out}}/packages/contracts/schemas/{document}",
               f"run by scripts/contracts.ts in {CHECK_STEP}", ENVOY, ["./cmd/dispatch"], mode="build")
    for version, number, document in (("v1", 1, "dispatch-openapi.json"), ("v2", 2, "dispatch-openapi-v2.json"))
], reads=contracts_package_reads() + reads(
    ("packages/contracts/**", f"{CHECK_STEP}: the generator scripts, the sources they import, the register reader and "
                              "stamp modules the command imports, and the committed documents and fixtures it compares"),
    (f"{CONTRACTS_REGISTER}/**", f"{CHECK_STEP}: scripts/contracts.ts reads every register file"),
    ("scripts/contracts.ts", f"{CHECK_STEP} runs it"),
    ("scripts/contracts.test.ts", at("check", COMMAND_TESTS, CONTRACTS_FILE)),
    ("scripts/contracts-step-problems.test.ts", at("check", COMMAND_TESTS, CONTRACTS_FILE)),
    (".github/workflows/*.yaml", f"{CHECK_STEP}: `scripts/contracts.ts#releasePrefixes` reads every workflow for the release-push.sh calls that tag a register entry's release prefix"),
    (f"{ENVOY}/internal/contracts/generated.go", f"{CHECK_STEP} compares it with what the register's envelope step writes"),
    (f"{ENVOY}/internal/contracts/dispatch_tools_generated.go", f"{CHECK_STEP} compares it with what the register's dispatch-tools step writes"),
    (f"{ENVOY}/listenerwire/envelope_generated.go", f"{CHECK_STEP} compares it with what the register's envelope step writes"),
    (f"{ENVOY}/internal/dispatch/pmdoc/schema_generated.go", f"{CHECK_STEP} compares it with what the register's block-schema step writes"),
    (f"{ENVOY}/internal/dispatch/text/dashboard-pages.json", f"{CHECK_STEP} compares it with what the register's dashboard-pages step writes (the Go copy of src/dashboard-pages.json, which the server's reader embeds)"),
    (f"{ENVOY}/internal/contracts/dispatch_frame_generated.go", f"{CHECK_STEP} compares it with what the register's dispatch-frame step writes"),
    (f"{DAEMON}/internal/dispatch/keyed_generated.go", f"{CHECK_STEP} compares it with what the register's envelope step writes into the daemon's own module"),
) + contracts_register_reads() + bun_job("check", CONTRACTS_FILE) + setup_go("check", f"{ENVOY}/go.mod", CONTRACTS_FILE)
  + bun_test_run("check", COMMAND_TESTS, CONTRACTS_FILE))
