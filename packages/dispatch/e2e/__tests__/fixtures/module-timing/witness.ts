/** Independent monotonic witnesses: the proof compares these with the printed collector. */
import { appendFileSync } from "node:fs";
import { join } from "node:path";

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
