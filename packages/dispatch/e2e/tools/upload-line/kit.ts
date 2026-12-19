/** What the tools of the upload line share: the stand-in Dispatch, the slow-line proxy, the two
 *  drivers, and the two runs, `run-matrix.ts` against the stand-in and `run-e2e.ts` through a real
 *  Dispatch.
 *
 *  The line's pace, which its two ends keep: the stand-in Dispatch (`stand-in.ts`) reads each
 *  keyed body at it, and the proxy (`proxy.ts`) forwards each connection's bytes at it. Neither
 *  moves a byte it has not been given time for, and neither reads ahead of what it has moved, so
 *  the bytes a client hands its connection wait in the connection's buffers, as they do ahead of
 *  a slow line. A line moves its bytes in steps of `stepBytes`, so what has arrived at its far
 *  end rises at least eight times a second at any rate: the count Dispatch reports moves well
 *  inside the quarter of a silence bound between two of a client's asks (3.75 s for the page).
 *
 *  What a client sends of an upload and how a driver's line records it, the name each driver
 *  uploads its file under, which the stand-in's answer names back, the routes of an upload and of
 *  the clients' ask of how much of a body Dispatch has read, how a command line of the kit gives a
 *  number, and what a result names of a tree: its commit and each client's silence bound. */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import type * as DispatchHttp from "@legion/envoy-client/dispatch-http";

/** The repository this kit is a file of, whichever tree's clients a run drives. */
export const KIT_TREE = fileURLToPath(new URL("../../../../../", import.meta.url));

/** The name a driver uploads its file under, which the stand-in's answer names back. */
export const UPLOAD_NAME = "upload-line.bin";

/** The route of an upload (`POST /api/v{1,2}/issues/{key}/artifacts`), the issue its first group. */
export const UPLOAD_PATH = /^\/api\/v[12]\/issues\/([^/]+)\/artifacts$/;

/** The route a client asks how much of the body under `{key}` Dispatch has read
 *  (`GET /api/v{1,2}/request-keys/{key}/received`), the key its first group. */
export const RECEIVED_PATH = /^\/api\/v[12]\/request-keys\/([^/]+)\/received$/;

/** One attempt a client sent of an upload, as its driver saw it: its number, its
 *  `Idempotency-Key`, when it began and ended (epoch milliseconds), and how it ended:
 *  `answered <status>`, or `failed: <the error>`. */
export interface DriverAttempt {
  readonly n: number;
  readonly key: string | null;
  readonly startedAt: number;
  readonly endedAt: number | null;
  readonly ended: string | null;
}

/** A client's asks of how much of the body Dispatch has read, counted as each settles: how many
 *  settled, how many were answered with each status, and how many failed. */
export interface DriverAsks {
  sent: number;
  readonly answered: Record<string, number>;
  failed: number;
}

/** What a driver's JSON line holds that every run reads: `drive-client.ts`'s `ClientUpload` and
 *  `drive-page.ts`'s `PageUpload` each add what is its own. */
export interface DriverLine {
  readonly client: "DispatchClient" | "Chromium";
  readonly ended: string;
  readonly ms: number;
  readonly error: string | null;
  readonly attempts: readonly DriverAttempt[];
  readonly asks: DriverAsks;
}

/** How each driver's upload can end. */
const DRIVER_ENDS = {
  DispatchClient: ["landed", "failed"],
  Chromium: ["landed", "unfinished", "driver failed"],
} as const satisfies Record<DriverLine["client"], readonly string[]>;

/** How the upload of `client`'s driver can end. */
export type DriverEnd<Client extends DriverLine["client"]> = (typeof DRIVER_ENDS)[Client][number];

/** A record of the kit's while it is being written. */
export type Mutable<T> = { -readonly [Field in keyof T]: T[Field] };

/** The error's name and message, as one line names it. */
export function errorText(error: unknown): string {
  return error instanceof Error ? `${error.name}: ${error.message}` : String(error);
}

/** The most bytes one step of a line moves: an eighth of a second of `rate`, at most 16 KiB. */
export function stepBytes(rate: number): number {
  return Math.max(1, Math.min(16 << 10, Math.floor(rate / 8)));
}

/** How long the page driver waits for an upload of `size` bytes on a line of `rate`: the time the
 *  line takes to carry it, and a minute more. The page retries a cut attempt for as long as it is
 *  let, so this ends its upload. */
export function patienceMs(size: number, rate: number): number {
  return Math.ceil((size * 1000) / rate) + 60_000;
}

/** One line `recordingFetch` records: an attempt of an upload once it has ended, or an ask of how
 *  much of its body Dispatch has read, by the status it was answered or `failed`. */
export type RecordedLine = DriverAttempt | { readonly ask: number | "failed" };

/**
 * A fetch that sends through `sent` and changes nothing a request sends or receives, and hands
 * `record` what an upload's client sends of it: each attempt of an upload (`UPLOAD_PATH`), as it
 * ends, and each ask of how much of its body Dispatch has read (`RECEIVED_PATH`), as it is
 * answered or fails. `drive-client.ts` gives it to the `DispatchClient` it makes, and
 * `record-attempts.ts` puts it in place of the `dispatch` command's global `fetch`.
 */
export function recordingFetch(sent: typeof fetch, record: (line: RecordedLine) => void) {
  let attempts = 0;
  const recorded = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const { pathname } = new URL(input instanceof Request ? input.url : input);
    const method = init?.method ?? (input instanceof Request ? input.method : "GET");
    if (method === "GET" && RECEIVED_PATH.test(pathname)) {
      try {
        const response = await sent(input, init);
        record({ ask: response.status });
        return response;
      } catch (error) {
        record({ ask: "failed" });
        throw error;
      }
    }
    if (method !== "POST" || !UPLOAD_PATH.test(pathname)) return sent(input, init);
    attempts += 1;
    const attempt: Mutable<DriverAttempt> = {
      n: attempts,
      key: new Headers(init?.headers).get("Idempotency-Key"),
      startedAt: Date.now(),
      endedAt: null,
      ended: null,
    };
    try {
      const response = await sent(input, init);
      attempt.ended = `answered ${response.status}`;
      return response;
    } catch (error) {
      attempt.ended = `failed: ${errorText(error)}`;
      throw error;
    } finally {
      attempt.endedAt = Date.now();
      record(attempt);
    }
  };
  return Object.assign(recorded, { preconnect: sent.preconnect });
}

/** The attempts `lines` recorded, in the order they began, and the asks they count. */
export function tally(lines: readonly RecordedLine[]) {
  const attempts: DriverAttempt[] = [];
  const asks: DriverAsks = { sent: 0, answered: {}, failed: 0 };
  for (const line of lines) {
    if (!("ask" in line)) {
      attempts.push(line);
      continue;
    }
    asks.sent += 1;
    if (line.ask === "failed") asks.failed += 1;
    else asks.answered[line.ask] = (asks.answered[line.ask] ?? 0) + 1;
  }
  return { attempts: attempts.sort((one, other) => one.n - other.n), asks };
}

/** Whether `value` is an attempt as a driver's line records it. */
function isDriverAttempt(value: unknown): value is DriverAttempt {
  if (typeof value !== "object" || value === null) return false;
  const attempt = value as Record<string, unknown>;
  return (
    Number.isSafeInteger(attempt.n) &&
    typeof attempt.startedAt === "number" &&
    (attempt.key === null || typeof attempt.key === "string") &&
    (attempt.endedAt === null || typeof attempt.endedAt === "number") &&
    (attempt.ended === null || typeof attempt.ended === "string")
  );
}

/** Whether `value` holds a driver's asks as its line records them. */
function isDriverAsks(value: unknown): value is DriverAsks {
  if (typeof value !== "object" || value === null) return false;
  const asks = value as Record<string, unknown>;
  const { answered } = asks;
  return (
    Number.isSafeInteger(asks.sent) &&
    Number.isSafeInteger(asks.failed) &&
    typeof answered === "object" &&
    answered !== null &&
    !Array.isArray(answered) &&
    Object.values(answered).every((count) => Number.isSafeInteger(count))
  );
}

/** The last line of a driver's `output` that is its JSON line, every field a run reads checked, or
 *  undefined: a runtime can print beside the driver, and a line that only looks like the driver's
 *  must not stand for an upload that ran. */
export function driverLine(output: string): DriverLine | undefined {
  for (const text of output.trim().split("\n").reverse()) {
    let candidate: unknown;
    try {
      candidate = JSON.parse(text);
    } catch {
      continue;
    }
    if (typeof candidate !== "object" || candidate === null) continue;
    const line = candidate as Record<string, unknown>;
    const { client, ended } = line;
    if (
      (client === "DispatchClient" || client === "Chromium") &&
      typeof ended === "string" &&
      (DRIVER_ENDS[client] as readonly string[]).includes(ended) &&
      typeof line.ms === "number" &&
      Number.isFinite(line.ms) &&
      (line.error === null || typeof line.error === "string") &&
      Array.isArray(line.attempts) &&
      line.attempts.every(isDriverAttempt) &&
      isDriverAsks(line.asks)
    ) {
      return candidate as DriverLine;
    }
  }
  return undefined;
}

/**
 * How an attempt the client cut (ended `failed: ...`) stands to `lastAt`, the moment the line
 * carried the last byte of it: the stand-in's last read of its body, or the proxy's last forward
 * of its connection. `before` is how long after that byte the client cut it, where the line had
 * carried its last byte by the cut. `after` is how long the line went on carrying it past the cut
 * instead: a cut connection still delivers what its client had handed it ahead of the line, so
 * such an attempt was cut while its bytes were still arriving, and how long after its last byte it
 * was cut is no number. Both are null for an attempt not cut, or with no byte carried.
 */
export function cutAgainst(
  attempt: DriverAttempt,
  lastAt: number | null
): { readonly before: number | null; readonly after: number | null } {
  const { endedAt } = attempt;
  if (attempt.ended?.startsWith("failed") !== true || endedAt === null || lastAt === null) {
    return { before: null, after: null };
  }
  return lastAt <= endedAt
    ? { before: endedAt - lastAt, after: null }
    : { before: null, after: lastAt - endedAt };
}

/** A whole number above 0 that a command line of the kit gives as `--<name>=<value>`: a rate, a
 *  count of bytes or of milliseconds. Throws, naming the flag, for any other value. */
export function wholeArgument(name: string, value: string | undefined): number {
  const whole = Number(value);
  if (value === undefined || !Number.isSafeInteger(whole) || whole <= 0) {
    throw new Error(`--${name} takes a whole number above 0, not ${value ?? "nothing"}`);
  }
  return whole;
}

/** One line's clock: `take` waits until the line has had the time to move `bytes` more after
 *  every byte it moved before. A line that stood idle earns no credit for it, so a body that
 *  reaches the line late still moves at `rate` and never in a burst. */
export class Line {
  /** When the line is free again, on `performance.now()`. */
  #free = 0;

  constructor(readonly rate: number) {
    if (!Number.isFinite(rate) || rate <= 0) {
      throw new Error(`a line moves a positive number of bytes a second, not ${rate}`);
    }
  }

  async take(bytes: number): Promise<void> {
    this.#free = Math.max(this.#free, performance.now()) + (bytes * 1000) / this.rate;
    const wait = this.#free - performance.now();
    if (wait > 0) await Bun.sleep(wait);
  }
}

/** The commit `root` is checked out at, or null where git cannot say. */
export function commitOf(root: string): string | null {
  const read = Bun.spawnSync(["git", "-C", root, "rev-parse", "HEAD"], { stderr: "ignore" });
  return read.exitCode === 0 ? read.stdout.toString().trim() : null;
}

/** Where the page's silence bound is, `KEYED_SEND_ATTEMPT_MS`, and the line that sets it. */
const PAGE_BOUND = {
  file: "packages/dispatch/web/src/features/writes/keyed-write.ts",
  pattern: /^export const KEYED_SEND_ATTEMPT_MS = ([\d_]+);$/m,
} as const;

/** Each client's silence bound in a tree whose clients a run drives. */
export interface Bounds {
  readonly page: number;
  readonly command: number;
}

/** Each client's silence bound in `tree`. The page's is read from its source, since the module is
 *  the page's and loads only in a browser, and throws where the source no longer sets it as
 *  `PAGE_BOUND` reads it. The `dispatch` command's is `DISPATCH_WRITE_RETRY.silenceMs` of the
 *  tree's own `DispatchClient`, loaded by path, since the tree is the run's to choose. */
export async function boundsOf(tree: string): Promise<Bounds> {
  const file = join(tree, PAGE_BOUND.file);
  const page = PAGE_BOUND.pattern.exec(readFileSync(file, "utf8"))?.[1];
  if (page === undefined) {
    throw new Error(`${file} sets no KEYED_SEND_ATTEMPT_MS that ${PAGE_BOUND.pattern} reads`);
  }
  const http: typeof DispatchHttp = await import(
    join(tree, "packages/envoy-client/src/dispatch-http.ts")
  );
  return { page: Number(page.replaceAll("_", "")), command: http.DISPATCH_WRITE_RETRY.silenceMs };
}
