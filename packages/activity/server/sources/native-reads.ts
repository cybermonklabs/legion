import assert from "node:assert/strict";

export const nativeReadTimeoutMs = 25_000;

/**
 * The command that runs one synthetic read and prints its rows as JSONEachRow, with the SQL as its
 * last argument: `clickhouse local` when `ACTIVITY_CLICKHOUSE_LOCAL` names its binary, which runs
 * the inline rows on this machine, or else `tq sql`, which sends them to the store.
 */
export function clickHouseCommand(): string[] {
  const local = process.env.ACTIVITY_CLICKHOUSE_LOCAL;
  if (local) return [local, "local", "--format", "JSONEachRow", "--query"];
  const tq = Bun.which("tq");
  assert(tq, "Install tq, or set ACTIVITY_CLICKHOUSE_LOCAL, to run the synthetic SQL controls");
  return [tq, "sql", "--format", "JSONEachRow"];
}

async function readClickHouseAttempt(command: readonly string[], sql: string, signal: AbortSignal) {
  signal.throwIfAborted();
  const child = Bun.spawn(
    [...command, `${sql} SETTINGS max_execution_time=10,max_memory_usage=1500000000`],
    { stdout: "pipe", stderr: "pipe" }
  );
  let escalation: NodeJS.Timeout | undefined;
  const terminate = () => {
    if (escalation !== undefined || child.exitCode !== null || child.signalCode !== null) return;
    child.kill("SIGTERM");
    escalation = setTimeout(() => {
      if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
    }, 250);
  };
  let timedOut = false;
  const timeout = setTimeout(() => {
    timedOut = true;
    terminate();
  }, nativeReadTimeoutMs);
  signal.addEventListener("abort", terminate, { once: true });
  try {
    const [stdout, stderr, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    assert(
      !timedOut,
      `Synthetic ClickHouse read timed out after ${nativeReadTimeoutMs} ms (${code}): ${stderr}`
    );
    return { stdout, stderr, code, signalCode: child.signalCode };
  } finally {
    clearTimeout(timeout);
    signal.removeEventListener("abort", terminate);
    terminate();
    await Promise.allSettled([child.exited]);
    clearTimeout(escalation);
  }
}

async function readClickHouse(command: readonly string[], sql: string, signal: AbortSignal) {
  for (let attempt = 1; ; attempt++) {
    const { stdout, stderr, code, signalCode } = await readClickHouseAttempt(command, sql, signal);
    signal.throwIfAborted();
    if (code === 0) return stdout;
    const transient = signalCode === "SIGTERM" || /ClickHouse 50[234]\b/.test(stderr);
    assert(
      transient && attempt < 3,
      `Synthetic ClickHouse read failed (${code ?? signalCode}): ${stderr}\n${sql.slice(0, 300)}`
    );
  }
}

/**
 * The reads of the synthetic SQL controls, each a child of `command` (`clickHouseCommand`). Closing it (or an error that ends
 * its `await using` scope) stops every child still running: SIGTERM, then SIGKILL after 250 ms.
 */
export class NativeReads {
  private readonly controller = new AbortController();
  private readonly pending = new Set<Promise<string>>();

  constructor(private readonly command: readonly string[]) {}

  read(sql: string, signal?: AbortSignal) {
    const read = readClickHouse(
      this.command,
      sql,
      signal ? AbortSignal.any([this.controller.signal, signal]) : this.controller.signal
    );
    this.pending.add(read);
    return read.finally(() => this.pending.delete(read));
  }

  async close() {
    this.controller.abort();
    await Promise.allSettled(this.pending);
  }

  async [Symbol.asyncDispose]() {
    await this.close();
  }
}
