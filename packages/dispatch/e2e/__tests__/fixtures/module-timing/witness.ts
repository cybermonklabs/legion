/** Job: the module-timing tests need a measure of each piece of fixture work that shares nothing
 *  with the collector, so this module writes independent monotonic witnesses, a JSON line for each
 *  piece of work in a file of each process under MODULE_TIMING_WITNESSES, which the tests compare
 *  with the printed collector. */
import { appendFileSync } from "node:fs";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

export function heavySourceURL(): string {
  const file =
    process.env.TEST_WORKER_INDEX === undefined
      ? process.env.MODULE_TIMING_HEAVY
      : process.env.MODULE_TIMING_WORKER_HEAVY;
  if (!file) throw new Error("Module timing heavy source path is required");
  return pathToFileURL(file).href;
}

export async function witness<T>(name: string, work: () => T | Promise<T>): Promise<T> {
  const entryNs = process.hrtime.bigint().toString();
  try {
    return await work();
  } finally {
    event(name, entryNs);
  }
}

export function event(name: string, entryNs: string, details: Record<string, unknown> = {}): void {
  const directory = process.env.MODULE_TIMING_WITNESSES;
  if (!directory) throw new Error("MODULE_TIMING_WITNESSES is required");
  appendFileSync(
    join(directory, `${process.pid}.jsonl`),
    `${JSON.stringify({ name, pid: process.pid, entryNs, exitNs: process.hrtime.bigint().toString(), ...details })}\n`
  );
}
