/**
 * The per-test guards of this package's two test commands: package.json's `test:main` passes
 * `--timeout 45000` and `test:long` passes `--timeout 120000`, and their `"//"` notes give the
 * readings each was measured from. test/command-guards.test.ts holds these values equal to the
 * scripts', since a row guard below its command's would cut that guard
 * (packages/test-fixtures/src/hang-guard.ts).
 *
 * A row that needs more than Bun's 5000 ms default passes its command's guard as `test`'s third
 * argument, and to `useRowGuard` (@legion/test-fixtures/deadline) where it waits through a shared
 * wait, so a bare `bun test <file>` in this package, which carries no `--timeout` (Bun reads none
 * from bunfig.toml), gives the row the same guard its command does.
 */
export const TEST_MAIN_GUARD_MS = 45_000;
export const TEST_LONG_GUARD_MS = 120_000;
