import { afterEach, beforeEach, describe, test } from "bun:test";
import { markRow, restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
import { settled } from "@legion/test-fixtures/wait";

/**
 * The guard of a row that starts the service, read workers or a writer process. Such a row's work
 * can take longer than an ordinary row's guard (the `--timeout` of the package's `test` script), so
 * its waits and Bun's kill of the row share this one guard
 * (docs/testing/a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md). It is
 * at least twice the slowest such row read on a busy machine; the commit that sets it gives the
 * readings.
 */
export const processRowMs = 25_000;

export interface RowRunner {
  readonly test: (name: string, row: () => Promise<void>, timeout?: number) => void;
  readonly describe: (name: string, rows: () => void) => void;
  readonly beforeEach: (hook: () => Promise<void>, timeout?: number) => void;
  readonly afterEach: (hook: () => Promise<void>, timeout?: number) => void;
  readonly useRowGuard: (ms: number) => void;
  readonly restartRowGuard: (ms: number) => void;
  readonly markRow: () => void;
}

const bunRunner: RowRunner = {
  test: (name, row, timeout) =>
    timeout === undefined ? test(name, row) : test(name, row, timeout),
  describe: (name, rows) => describe(name, rows),
  beforeEach: (hook, timeout) =>
    timeout === undefined ? beforeEach(hook) : beforeEach(hook, timeout),
  afterEach: (hook, timeout) =>
    timeout === undefined ? afterEach(hook) : afterEach(hook, timeout),
  useRowGuard: (ms) => useRowGuard(ms),
  restartRowGuard: (ms) => restartRowGuard(ms),
  markRow: () => markRow(),
};

export interface ProcessRowOptions {
  readonly guardMs?: number;
  readonly runner?: RowRunner;
}

export interface FixtureRowOptions extends ProcessRowOptions {
  readonly hookMs?: number;
  readonly useDefaultTimeout?: boolean;
}

function guardedRow(
  name: string,
  body: () => Promise<void>,
  guardMs: number,
  register: RowRunner["test"],
  startGuard: (ms: number) => void
): void {
  register(
    name,
    async () => {
      startGuard(guardMs);
      await body();
    },
    guardMs
  );
}

/** A `test` row whose waits end at its guard, as Bun's kill of the row does. */
export function processRow(
  name: string,
  body: () => Promise<void>,
  { guardMs = processRowMs, runner = bunRunner }: ProcessRowOptions = {}
): void {
  guardedRow(name, body, guardMs, runner.test, runner.useRowGuard);
}

/**
 * The setup and disposal hooks give the fixture separate guards from the row's behavior. Each
 * hook's guard is `hookMs` when the caller gives it, and else the command's (`bun test --timeout`,
 * Bun's 5 s when the command sets none), so a loaded host that starts the fixture's service slowly
 * can widen it from the command line.
 */
export function processRowWithSetup<T>(
  name: string,
  setup: () => Promise<T>,
  body: (fixture: T) => Promise<void>,
  dispose: (fixture: T) => Promise<void>,
  {
    guardMs = processRowMs,
    hookMs,
    useDefaultTimeout = false,
    runner = bunRunner,
  }: FixtureRowOptions = {}
): void {
  const startHook =
    hookMs === undefined ? () => runner.markRow() : () => runner.restartRowGuard(hookMs);
  runner.describe("", () => {
    let fixture: T;
    let pending: Promise<T> | undefined;
    runner.beforeEach(async () => {
      startHook();
      pending = Promise.resolve().then(setup);
      fixture = await settled(`setup for ${name}`, pending);
    }, hookMs);
    runner.afterEach(async () => {
      if (!pending) return;
      startHook();
      await settled(
        `disposal of the fixture for ${name}`,
        pending.then(dispose, () => undefined)
      );
    }, hookMs);
    if (useDefaultTimeout) {
      runner.test(name, async () => {
        runner.markRow();
        await body(fixture);
      });
    } else {
      guardedRow(name, () => body(fixture), guardMs, runner.test, runner.restartRowGuard);
    }
  });
}
