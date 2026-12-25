import { test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";

/**
 * The guard of a row that starts the service, read workers or a writer process. Such a row's work
 * needs more than Bun's 5000 ms by design, so its waits and Bun's kill of the row share this one
 * guard (docs/testing/a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md). It is
 * at least twice the slowest such row read on a busy machine; the commit that sets it gives the
 * readings.
 */
export const processRowMs = 20_000;

/** A `test` row whose waits end at `processRowMs`, as Bun's kill of the row does. */
export function processRow(name: string, body: () => Promise<void>): void {
  test(
    name,
    async () => {
      useRowGuard(processRowMs);
      await body();
    },
    processRowMs
  );
}
