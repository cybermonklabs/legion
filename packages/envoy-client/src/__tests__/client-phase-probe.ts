import { writeSync } from "node:fs";

export function clientPhaseMark(phase: string, edge: "begin" | "end" | "received"): void {
  writeSync(
    2,
    `BUN_CLIENT_PHASE ${JSON.stringify({
      utc: new Date().toISOString(),
      clock: "process_hrtime",
      monotonic_ns: process.hrtime.bigint().toString(),
      pid: process.pid,
      target: process.env.TEST_TARGET,
      file: Bun.main,
      phase,
      edge,
    })}\n`
  );
}

export async function clientPhaseProbe<T>(phase: string, run: () => Promise<T>): Promise<T> {
  clientPhaseMark(phase, "begin");
  try {
    return await run();
  } finally {
    clientPhaseMark(phase, "end");
  }
}
