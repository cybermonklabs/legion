CHECK_STEP = at("check", CONTRACTS_CHECK, CONTRACTS_FILE)
COMMAND_TESTS = "Test the contracts command"
BASE_STEP = at("check", "Point origin/main at the commit this run's tree lands onto", CONTRACTS_FILE)

GATE = gate("contracts", "contracts", runs=contract_runs(CHECK_STEP) + [fixture_contract_run(
    f"scripts/contracts/fixture-register.test.ts in {at('check', COMMAND_TESTS, CONTRACTS_FILE)}")],
    reads=contracts_package_reads() + reads(
    ("packages/contracts/**", f"{CHECK_STEP}: the generator scripts, the sources they import, the register reader and "
                              "stamp modules the command imports, and the committed documents and fixtures it compares"),
    (f"{CONTRACTS_REGISTER}/**", f"{CHECK_STEP}: `bun run contracts:check` reads every register file"),
    ("scripts/contracts.ts", f"{CHECK_STEP} runs it"),
    ("scripts/contracts/**", f"{CHECK_STEP} runs its modules, and {at('check', COMMAND_TESTS, CONTRACTS_FILE)} runs its tests"),
    ("tools/contractscan/**", f"{CHECK_STEP}: the copy scan runs its Go half, `GOWORK=off go -C tools run ./contractscan`, from it (`scripts/contracts/scan.ts#goScan`), and {at('check', COMMAND_TESTS, CONTRACTS_FILE)}'s scan rows run it"),
    ("**/*.go", f"{CHECK_STEP}: the copy scan parses every Go file `git ls-files -z -co --exclude-standard` lists (tools/contractscan)"),
    ("**/*.ts", f"{CHECK_STEP}: the copy scan parses every TypeScript file git lists (packages/contracts/scripts/contracts-scan.ts)"),
    ("**/*.tsx", f"{CHECK_STEP}: the copy scan parses every TypeScript file git lists (packages/contracts/scripts/contracts-scan.ts)"),
    ("**/sameoutput/rows.json", f"{CHECK_STEP}: scripts/contracts/sameoutput.ts reads the old-copy locators before exempting a declaration"),
    ("**/sameoutput_rows.json", f"{CHECK_STEP}: scripts/contracts/sameoutput.ts reads these locators beside sameoutput_ Go files"),
    ("**/package.json", f"{CHECK_STEP}: the copy scan reads each package.json for the workspace packages an import names"),
    ("**/tsconfig.json", f"{CHECK_STEP}: the copy scan's type checker builds each program with the tsconfig.json nearest its file"),
    ("**/go.mod", f"{CHECK_STEP}: the copy scan's `go list` reads the module of each Go file that embeds a type of another package"),
    ("**/go.sum", f"{CHECK_STEP}: the copy scan's `go list` checks the modules it lists against it"),
    (".github/workflows/*.yaml", f"{CHECK_STEP}: `scripts/contracts/register-check.ts#releasePrefixes` reads every workflow for the release-push.sh calls that tag a register entry's release prefix"),
    (f"{ENVOY}/internal/contracts/generated.go", f"{CHECK_STEP} compares it with what the register's envelope step writes"),
    (f"{ENVOY}/internal/contracts/dispatch_tools_generated.go", f"{CHECK_STEP} compares it with what the register's dispatch-tools step writes"),
    (f"{ENVOY}/listenerwire/envelope_generated.go", f"{CHECK_STEP} compares it with what the register's envelope step writes"),
    (f"{ENVOY}/internal/dispatch/pmdoc/schema_generated.go", f"{CHECK_STEP} compares it with what the register's block-schema step writes"),
    (f"{ENVOY}/internal/dispatch/text/dashboard-pages.json", f"{CHECK_STEP} compares it with what the register's dashboard-pages step writes (the Go copy of src/dashboard-pages.json, which the server's reader embeds)"),
    (f"{ENVOY}/internal/contracts/dispatch_frame_generated.go", f"{CHECK_STEP} compares it with what the register's dispatch-frame step writes"),
    (f"{DAEMON}/internal/dispatch/keyed_generated.go", f"{CHECK_STEP} compares it with what the register's envelope step writes into the daemon's own module"),
    (EDITED_MIGRATIONS_BASE, f"{BASE_STEP} runs it for the commit the case and copy history rules read as origin/main"),
    (".github/scripts/fetch-depth-if-shallow.sh", f"{BASE_STEP}: edited-migrations-base.sh fetches that commit through it"),
    ("tools/go.mod", f"{at('check', COMMAND_TESTS, CONTRACTS_FILE)}: scripts/contracts/fixture-register.test.ts checks the fixture register, whose gotypes step runs `go tool oapi-codegen` in tools/ with GOWORK=off, the tool its tool directive and require pin; scripts/contracts/pins.test.ts reads that require's version"),
    ("tools/go.sum", f"{at('check', COMMAND_TESTS, CONTRACTS_FILE)}: the gotypes step's `go tool oapi-codegen` checks the tool's modules against it"),
    ("docs/contracts.md", f"{at('check', COMMAND_TESTS, CONTRACTS_FILE)}: scripts/contracts/pins.test.ts holds each generator's version to its row of the table of generators"),
) + contracts_register_reads() + bun_job("check", CONTRACTS_FILE) + setup_go("check", f"{ENVOY}/go.mod", CONTRACTS_FILE)
  + install_jj("check", CONTRACTS_FILE) + bun_test_run("check", COMMAND_TESTS, CONTRACTS_FILE))
