CHECK_STEP = at("check", CONTRACTS_CHECK, CONTRACTS_FILE)
COMMAND_TESTS = "Test the contracts command"
BASE_STEP = at("check", "Point origin/main at the commit this run's tree lands onto", CONTRACTS_FILE)
SOURCE_STEP = at("check", "Fetch immutable comparison sources", CONTRACTS_FILE)
GOTYPES_MODULE = "packages/contracts/scripts/testdata/gotypes"
GOTYPES_TESTS = "Test the independent Go contract reader"

GATE = gate("contracts", "contracts", runs=contract_runs(CHECK_STEP) + [fixture_contract_run(
    f"scripts/contracts/fixture-register.test.ts in {at('check', COMMAND_TESTS, CONTRACTS_FILE)}")],
    exact=[
        # GOWORK changes the module context, so pin the whole command and give its Run the
        # same environment rather than widening an unreduced command to every Go input.
        pinned_step("check", GOTYPES_TESTS, GOTYPES_MODULE,
                    f"GOWORK=off {gotestsum_prefix('contracts-gotypes')} -count=1 ./...", [
            (GOTYPES_MODULE, ["./..."], "GOWORK=off go test -count=1 ./...", {"env": {"GOWORK": "off"}}),
        ], workflow=CONTRACTS_FILE),
    ], reads=contracts_package_reads() + reads(
    ("packages/contracts/**", f"{CHECK_STEP}: the generator scripts, the sources they import, the register reader and "
                              "stamp modules the command imports, and the committed documents and fixtures it compares"),
    (f"{CONTRACTS_REGISTER}/**", f"{CHECK_STEP}: `bun run contracts:check` reads every register file"),
    ("scripts/contracts.ts", f"{CHECK_STEP} runs it"),
    ("scripts/contracts/**", f"{CHECK_STEP} runs its modules, and {at('check', COMMAND_TESTS, CONTRACTS_FILE)} runs its tests"),
    ("scripts/contracts-replay.test.ts", f"{at('check', COMMAND_TESTS, CONTRACTS_FILE)} runs the replay rules through the fixture register in temporary Git checkouts"),
    ("contracts/replay/**", f"{CHECK_STEP}: scripts/contracts/replay.ts compares each replay entry's recordings with origin/main; scripts/contracts-replay.test.ts reads the fixture recordings"),
    ("packages/envoy/contracttest/testdata/register/**", f"{at('check', COMMAND_TESTS, CONTRACTS_FILE)}: the fixture register reads its replay entry and pin"),
    ("tools/contractscan/**", f"{CHECK_STEP}: the copy scan runs its Go half, `GOWORK=off go -C tools run ./contractscan`, from it (`scripts/contracts/declarations.ts#goScan`), and {at('check', COMMAND_TESTS, CONTRACTS_FILE)}'s scan rows run it"),
    ("**/*.go", f"{CHECK_STEP}: the copy scan parses every Go file `git ls-files -z -co --exclude-standard` lists (tools/contractscan)"),
    # The supported suffix glob includes .ts, .mts and .cts without a dead extension-only glob.
    ("**/*.*ts", f"{CHECK_STEP}: the copy scan parses .ts, .mts and .cts files git lists; other suffixes ending in ts conservatively select the check too"),
    ("**/*.tsx", f"{CHECK_STEP}: the copy scan parses every TypeScript file git lists (packages/contracts/scripts/contracts-scan.ts)"),
    ("**/.gitignore", f"{CHECK_STEP}: git ls-files applies repository ignore rules to untracked scanner candidates"),
    # The shared suffix covers both metadata basenames, including a new sibling metadata file.
    ("**/*rows.json", f"{CHECK_STEP}: scripts/contracts/sameoutput.ts reads rows.json under sameoutput and sameoutput_rows.json beside sameoutput_ Go files"),
    # The compiler follows inherited JSON configurations and JavaScript module inputs. This
    # deliberately includes other JSON records rather than miss a config under another basename.
    ("**/*.*js*", f"{CHECK_STEP}: the type checker reads JavaScript modules and JSON configuration, including inherited configs and package.json import maps"),
    ("**/go.mod", f"{CHECK_STEP}: the copy scan's `go list` reads the module of each Go file that embeds a type of another package"),
    ("**/go.sum", f"{CHECK_STEP}: the copy scan's `go list` checks the modules it lists against it"),
    ("**/go.work*", f"{CHECK_STEP}: foreign embedded types are resolved in the scanned file's workspace, including each go.work and go.work.sum"),
    (".github/workflows/*.yaml", f"{CHECK_STEP}: `scripts/contracts/register-check.ts#releasePrefixes` reads every workflow for the release-push.sh calls that tag a register entry's release prefix"),
    (f"{ENVOY}/internal/contracts/generated.go", f"{CHECK_STEP} compares it with what the register's envelope step writes"),
    (f"{ENVOY}/internal/contracts/dispatch_tools_generated.go", f"{CHECK_STEP} compares it with what the register's dispatch-tools step writes"),
    (f"{ENVOY}/listenerwire/envelope_generated.go", f"{CHECK_STEP} compares it with what the register's envelope step writes"),
    (f"{ENVOY}/internal/dispatch/pmdoc/schema_generated.go", f"{CHECK_STEP} compares it with what the register's block-schema step writes"),
    (f"{ENVOY}/internal/dispatch/text/dashboard-pages.json", f"{CHECK_STEP} compares it with what the register's dashboard-pages step writes (the Go copy of src/dashboard-pages.json, which the server's reader embeds)"),
    (f"{ENVOY}/internal/contracts/dispatch_frame_generated.go", f"{CHECK_STEP} compares it with what the register's dispatch-frame step writes"),
    (f"{DAEMON}/internal/dispatch/keyed_generated.go", f"{CHECK_STEP} compares it with what the register's envelope step writes into the daemon's own module"),
    (EDITED_MIGRATIONS_BASE, f"{BASE_STEP} runs it for the commit the case and copy history rules read as origin/main"),
    (".github/scripts/fetch-depth-if-shallow.sh", f"{BASE_STEP} fetches the landing commit through it; {SOURCE_STEP} fetches each exact comparison-source SHA through it without making a full clone shallow"),
    ("tools/go.mod", f"{at('check', COMMAND_TESTS, CONTRACTS_FILE)}: scripts/contracts/fixture-register.test.ts checks the fixture register, whose gotypes step runs `go tool oapi-codegen` in tools/ with GOWORK=off, the tool its tool directive and require pin; scripts/contracts/pins.test.ts reads that require's version"),
    ("tools/go.sum", f"{at('check', COMMAND_TESTS, CONTRACTS_FILE)}: the gotypes step's `go tool oapi-codegen` checks the tool's modules against it"),
    ("docs/contracts.md", f"{at('check', COMMAND_TESTS, CONTRACTS_FILE)}: scripts/contracts/pins.test.ts holds each generator's version to its row of the table of generators"),
) + contracts_register_reads() + bun_job("check", CONTRACTS_FILE) + setup_go("check", f"{ENVOY}/go.mod", CONTRACTS_FILE)
  + install_jj("check", CONTRACTS_FILE) + bun_test_run("check", COMMAND_TESTS, CONTRACTS_FILE)
  + install_gotestsum("check", CONTRACTS_FILE) + go_test_events("check", CONTRACTS_FILE))
