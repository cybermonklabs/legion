import { afterEach, beforeEach } from "bun:test";
import { markRow } from "@legion/test-fixtures/deadline";
import { settled } from "@legion/test-fixtures/wait";

/** The guard for behavior that uses a service, read worker, or writer process. */
export const processRowMs = 20_000;

/**
 * Registers a case's setup and disposal hooks, which give the fixture separate guards from the
 * case's behavior, and returns the fixture that the setup made. Call it inside the case's own
 * `describe("", ...)`, before the case. Each hook's guard is the command's (`bun test --timeout`,
 * Bun's 5 s when the command sets none), so a loaded host that starts the fixture's service slowly
 * can widen it from the command line.
 */
export function processFixture<T>(
  name: string,
  setup: () => Promise<T>,
  dispose: (fixture: T) => Promise<void>
): () => T {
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
  return () => fixture;
}
