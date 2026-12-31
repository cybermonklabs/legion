import { afterEach, beforeEach, describe, test } from "bun:test";
import { markRow, restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
import { settled } from "@legion/test-fixtures/wait";

/** The guard for behavior that uses a service, read worker, or writer process. */
export const processRowMs = 20_000;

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

/**
 * The setup and disposal hooks give the fixture separate guards from the row's behavior. Each
 * hook's guard is the command's (`bun test --timeout`, Bun's 5 s when the command sets none), so
 * a loaded host that starts the fixture's service slowly can widen it from the command line.
 */
export function processRowWithSetup<T>(
  name: string,
  setup: () => Promise<T>,
  body: (fixture: T) => Promise<void>,
  dispose: (fixture: T) => Promise<void>,
  { useDefaultTimeout = false }: { useDefaultTimeout?: boolean } = {}
): void {
  describe("", () => {
    let fixture: T;
    let pending: Promise<T> | undefined;
    beforeEach(async () => {
      markRow();
      pending = Promise.resolve().then(setup);
      fixture = await settled(`setup for ${name}`, pending);
    });
    afterEach(async () => {
      if (!pending) return;
      markRow();
      await settled(
        `disposal of the fixture for ${name}`,
        pending.then(dispose, () => undefined)
      );
    });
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
