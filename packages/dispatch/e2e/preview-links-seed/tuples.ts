import { compareTimestamps, isTimestamp } from "../../web/src/lib/timestamps";
import { PRIVATE_STAND_IN } from "./plan";
import { UsageError } from "./usage-error";

const TUPLES_LINE = /^PREVIEW-TUPLES ([A-Z][A-Z0-9]*-[1-9][0-9]*) ([0-9]+)$/;

export function parseTuplesLine(line: string): { key: string; tuples: number } | undefined {
  const read = TUPLES_LINE.exec(line.trim());
  return read === null ? undefined : { key: read[1] as string, tuples: Number(read[2]) };
}

export interface RoundWrites {
  readonly written: number;
  readonly removed: number;
  readonly retargeted: number;
}

export interface TuplesRound extends RoundWrites {
  readonly tuples: number;
}

export interface TuplesReport {
  readonly target: number;
  readonly before: number | null;
  readonly last: number | null;
  readonly rounds: readonly TuplesRound[];
}

export async function churnUntil(options: {
  readonly target: number;
  readonly rounds: number;
  readonly changeOnce: boolean;
  readonly nextTuples: () => Promise<number>;
  readonly write: (round: number) => Promise<RoundWrites>;
}): Promise<{ before: number; last: number; rounds: TuplesRound[] }> {
  const before = await options.nextTuples();
  let last = before;
  const rounds: TuplesRound[] = [];
  let changed = !options.changeOnce;
  while ((last < options.target || !changed) && rounds.length < options.rounds) {
    const wrote = await options.write(rounds.length);
    last = await options.nextTuples();
    rounds.push({ ...wrote, tuples: last });
    changed ||= wrote.removed > 0 && wrote.retargeted > 0;
  }
  return { before, last, rounds };
}

export async function waitUntilPrivate(options: {
  readonly status: () => Promise<number>;
  readonly intervalMs: number;
  readonly timeoutMs: number;
  readonly what: string;
  readonly sleep?: (ms: number) => Promise<void>;
  readonly now?: () => number;
}): Promise<void> {
  const sleep = options.sleep ?? Bun.sleep;
  const now = options.now ?? Date.now;
  const until = now() + options.timeoutMs;
  for (;;) {
    const status = await options.status();
    if (status === 404) return;
    if (now() >= until) {
      throw new Error(
        `${options.what} answered ${status}, not 404, for ${options.timeoutMs / 1000} s: the preview Job makes ${PRIVATE_STAND_IN} private`
      );
    }
    await sleep(options.intervalMs);
  }
}

const LOG_AGAIN_MS = 1000;

export function parseTimedTuplesLine(
  line: string
): { at: string; key: string; tuples: number } | undefined {
  const space = line.indexOf(" ");
  const at = line.slice(0, Math.max(0, space));
  if (isTimestamp(at)) {
    const read = parseTuplesLine(line.slice(space + 1));
    return read === undefined ? undefined : { at, ...read };
  }
  if (parseTuplesLine(line) !== undefined) {
    throw new UsageError(
      "the log command printed a PREVIEW-TUPLES line with no time: run it with --timestamps (kubectl logs --timestamps ...)"
    );
  }
  return undefined;
}

export class TuplesLog {
  private readonly newest = new Map<string, { at: string; tuples: number; lines: number }>();
  private failure: Error | undefined;
  private process: Bun.Subprocess<"ignore", "pipe", "inherit"> | undefined;
  private stopped = false;
  private wake: (() => void) | undefined;

  constructor(private readonly command: readonly string[]) {
    void this.follow();
  }

  private async follow(): Promise<void> {
    try {
      while (!this.stopped) {
        const process = Bun.spawn([...this.command], {
          stderr: "inherit",
          stdin: "ignore",
          stdout: "pipe",
        });
        this.process = process;
        const decoder = new TextDecoder();
        const reader = process.stdout.getReader();
        let partial = "";
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          const lines = (partial + decoder.decode(value, { stream: true })).split("\n");
          partial = lines.pop() ?? "";
          for (const line of lines) this.see(line);
        }
        this.see(partial + decoder.decode());
        await process.exited;
        if (!this.stopped) await Bun.sleep(LOG_AGAIN_MS);
      }
    } catch (error) {
      this.failure = error instanceof Error ? error : new Error(String(error));
      this.stop();
      this.wake?.();
    }
  }

  private see(line: string): void {
    const read = parseTimedTuplesLine(line);
    if (read === undefined) return;
    const held = this.newest.get(read.key);
    if (held !== undefined && compareTimestamps(read.at, held.at) <= 0) return;
    this.newest.set(read.key, { at: read.at, lines: (held?.lines ?? 0) + 1, tuples: read.tuples });
    this.wake?.();
  }

  async next(key: string, timeoutMs: number): Promise<number> {
    const before = this.newest.get(key)?.lines ?? 0;
    const until = Date.now() + timeoutMs;
    for (;;) {
      const held = this.newest.get(key);
      if (held !== undefined && held.lines > before) return held.tuples;
      if (this.failure !== undefined) throw this.failure;
      if (Date.now() >= until) {
        throw new Error(
          `the preview's log printed no PREVIEW-TUPLES line of ${key} in ${timeoutMs / 1000} s`
        );
      }
      const { promise, resolve } = Promise.withResolvers<void>();
      const timer = setTimeout(resolve, Math.max(0, until - Date.now()));
      this.wake = resolve;
      await promise;
      clearTimeout(timer);
      this.wake = undefined;
    }
  }

  stop(): void {
    this.stopped = true;
    this.process?.kill();
  }
}
