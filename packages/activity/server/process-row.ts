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

/** A `test` row whose waits end at `processRowMs`, as Bun's kill of the row does. */
export function processRow(
  name: string,
  body: () => Promise<void>,
  startGuard = useRowGuard
): void {
  test(
    name,
    async () => {
      startGuard(processRowMs);
      await body();
    },
    processRowMs
  );
}

/** The setup and disposal hooks give the fixture separate guards from the row's behavior. */
export function processRowWithSetup<T>(
  name: string,
  setup: () => Promise<T>,
  body: (fixture: T) => Promise<void>,
  dispose: (fixture: T) => Promise<void>,
  { useDefaultTimeout = false }: { useDefaultTimeout?: boolean } = {}
): void {
  const setupMs = 5_000;
  describe("", () => {
    let fixture: T;
    let pending: Promise<T> | undefined;
    beforeEach(async () => {
      restartRowGuard(setupMs);
      pending = Promise.resolve().then(setup);
      fixture = await settled(`setup for ${name}`, pending);
    }, 5_000);
    afterEach(async () => {
      if (!pending) return;
      restartRowGuard(setupMs);
      await settled(
        `disposal of the fixture for ${name}`,
        pending.then(dispose, () => undefined)
      );
    }, 5_000);
    if (useDefaultTimeout) {
      test(name, async () => {
        markRow();
        await body(fixture);
      });
    } else {
      processRow(name, () => body(fixture), restartRowGuard);
    }
  });
}
