/** Job: `module-timing-observer.test.ts` needs a real IO failure of the observer, so the fixture
 *  config calls `faultObserver`, which under MODULE_TIMING_OBSERVER_FAULT breaks only the
 *  observer's own files, never a path the application reads or writes, while the rows, their
 *  reporter and TMPDIR stay intact. */
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";

export function faultObserver(): void {
  const fault = process.env.MODULE_TIMING_OBSERVER_FAULT;
  const handoff = process.env.DISPATCH_E2E_MODULE_TIMING_HANDOFF;
  if (!fault || !handoff) return;
  const { directory } = JSON.parse(handoff) as { directory: string };
  const worker = process.env.TEST_WORKER_INDEX !== undefined;
  if (fault === "directory" && !worker) {
    // Every later worker ledger open and the runner's ledger read fail with ENOTDIR.
    rmSync(directory, { recursive: true });
    writeFileSync(directory, "");
  } else if (fault === "ledger-entry" && !worker) {
    // The runner's exit-time read of this ledger name fails with EISDIR.
    mkdirSync(join(directory, "1.jsonl"));
  } else if (fault === "worker-completion" && worker) {
    // The open ledger keeps writing to its unlinked file; the final completion write fails.
    const ledger = join(directory, `${process.pid}.jsonl`);
    rmSync(ledger);
    mkdirSync(ledger);
  }
}
