import { Database } from "bun:sqlite";
import { setTimeout as delay } from "node:timers/promises";
import { busyTimeoutMs } from "./model";

interface WriterProcess {
  exited: Promise<number>;
  kill(signal: "SIGTERM"): void;
}

export async function superviseWriter(
  {
    database,
    retryMs,
    spawn,
  }: {
    database: string;
    retryMs: number;
    spawn: () => WriterProcess;
  },
  signal: AbortSignal
): Promise<void> {
  while (!signal.aborted) {
    try {
      const child = spawn();
      const terminate = () => child.kill("SIGTERM");
      signal.addEventListener("abort", terminate, { once: true });
      try {
        if (signal.aborted) terminate();
        const code = await child.exited;
        if (!signal.aborted) console.error("The Activity writer stopped.", code);
      } finally {
        signal.removeEventListener("abort", terminate);
      }
    } catch (cause) {
      if (!signal.aborted) console.error("The Activity writer could not start.", cause);
    }
    if (signal.aborted) break;

    // The child has exited, so no publisher can be writing through this process's database.
    try {
      using db = new Database(database, { strict: true });
      db.run(`PRAGMA busy_timeout = ${busyTimeoutMs}`);
      db.run("UPDATE generation SET refresh_error = ?", ["The Activity writer stopped."]);
    } catch (cause) {
      console.error("Activity could not record the writer failure.", cause);
    }
    if (retryMs > 0) {
      try {
        await delay(retryMs, undefined, { signal });
      } catch (cause) {
        if (!signal.aborted) throw cause;
      }
    }
  }
}
