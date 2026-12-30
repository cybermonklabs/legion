import { afterEach, beforeEach } from "bun:test";
import { restartRowGuard } from "@legion/test-fixtures/deadline";
import { settled } from "@legion/test-fixtures/wait";

/** The guard for behavior that uses a service, read worker, or writer process. */
export const processRowMs = 20_000;

/**
 * Registers a case's setup and disposal hooks, which give the fixture separate guards from the
 * case's behavior, and returns the fixture that the setup made. Call it inside the case's own
 * `describe("", ...)`, before the case.
 */
export function processFixture<T>(
  name: string,
  setup: () => Promise<T>,
  dispose: (fixture: T) => Promise<void>
): () => T {
  const setupMs = 5_000;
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
  return () => fixture;
}
