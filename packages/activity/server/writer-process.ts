import { Database } from "bun:sqlite";
import { setTimeout as delay } from "node:timers/promises";
import { busyTimeoutMs } from "./model";

interface WriterProcess {
  exited: Promise<number>;
  kill(signal: "SIGTERM"): void;
}

const writerStopped = "The Activity writer stopped.";

export async function superviseWriter(
  {
    database,
    retryMs,
    spawn,
    onStop,
  }: {
    database: string;
    retryMs: number;
    spawn: () => WriterProcess;
    /** Called with the recorded reason and the time of the next start when a writer stops. */
    onStop?: (reason: string, nextAt: number) => void;
  },
  signal: AbortSignal
): Promise<void> {
  while (!signal.aborted) {
    // A writer exits 0 only after a stop request, such as the one a service restart sends it before
    // the service's own stop arrives here; any other end, a kill included, is a failure.
    let failed = true;
    try {
      const child = spawn();
      const terminate = () => child.kill("SIGTERM");
      signal.addEventListener("abort", terminate, { once: true });
      try {
        if (signal.aborted) terminate();
        const code = await child.exited;
        failed = code !== 0;
        if (!signal.aborted && failed) console.error("The Activity writer stopped.", code);
      } finally {
        signal.removeEventListener("abort", terminate);
      }
    } catch (cause) {
      if (!signal.aborted) console.error("The Activity writer could not start.", cause);
    }
    if (signal.aborted) break;

    if (failed) {
      // The child has exited, so no publisher can be writing through this process's database.
      try {
        using db = new Database(database, { strict: true });
        db.run(`PRAGMA busy_timeout = ${busyTimeoutMs}`);
        db.run("UPDATE generation SET refresh_error = ?", [writerStopped]);
      } catch (cause) {
        console.error("Activity could not record the writer failure.", cause);
      }
      onStop?.(writerStopped, Date.now() + retryMs);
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
