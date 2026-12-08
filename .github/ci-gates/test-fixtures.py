# The test_fixtures filter's gate: what job test-fixtures reads.
TEST_STEP = "Test the shared test fixtures"
TYPECHECK_STEP = "Typecheck the shared test fixtures"

GATE = gate("test_fixtures", "test-fixtures",
            runs=[fixture_contract_run(f"packages/test-fixtures/src/contracts.test.ts in {at('test-fixtures', TEST_STEP)}")],
            reads=reads(
    ("packages/test-fixtures/**", f"{at('test-fixtures', TYPECHECK_STEP)} and test in "
                                  "packages/test-fixtures (its own biome.json among them); its modules import one "
                                  "another, node:, bun:, ajv and ajv-formats, and src/contracts.test.ts the modules "
                                  "below"),
    ("scripts/contracts/**", f"{at('test-fixtures', TYPECHECK_STEP)} and {at('test-fixtures', TEST_STEP)}: "
                             "src/contracts.test.ts imports scripts/contracts/steps.ts, the code of `bun run contracts` "
                             "that runs the fixture contract's emitter step, which imports its sibling modules"),
    ("packages/contracts/scripts/**", f"{at('test-fixtures', TYPECHECK_STEP)} and {at('test-fixtures', TEST_STEP)}: "
                                      "src/contracts.test.ts imports contracts-register.ts, whose loadRegister reads the "
                                      "fixture register's root packages/contracts/scripts/testdata/register, and "
                                      "steps.ts's inputs.ts imports the types of contracts-stamp.ts"),
    (f"{CONTRACTS_REGISTER}/**", f"{at('test-fixtures', TEST_STEP)}: src/contracts.test.ts's loadRegister reads the "
                                 "fixture register, every production register file first"),
    ("contracts/replay/**", f"{at('test-fixtures', TEST_STEP)}: src/contracts.test.ts replays every recording of the replay fixture entry through its TypeScript reader"),
    ("packages/envoy/contracttest/testdata/register/**", f"{at('test-fixtures', TEST_STEP)}: src/contracts.test.ts loads the fixture register's replay entry and pin"),
) + bun_job("test-fixtures") + bun_test_run("test-fixtures", TEST_STEP)
  + setup_go("test-fixtures", f"{ENVOY}/go.mod"))
