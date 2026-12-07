/** What the tools of the upload line (INFRA-5478's `k-forced` and `k-e2e`) share.
 *
 *  The line's pace, which its two ends keep: the stand-in Dispatch (`stand-in.ts`) reads each
 *  keyed body at it, and the proxy (`proxy.ts`) forwards each connection's bytes at it. Neither
 *  moves a byte it has not been given time for, and neither reads ahead of what it has moved, so
 *  the bytes a client hands its connection wait in the connection's buffers, as they do ahead of
 *  a slow line. A line moves its bytes in steps of `stepBytes`, so what has arrived at its far
 *  end rises at least eight times a second at any rate: the count Dispatch reports moves well
 *  inside the quarter of a silence bound between two of a client's asks (3.75 s for the page).
 *
 *  What the two drivers (`drive-client.ts`, `drive-page.ts`) record of an upload, the name each
 *  uploads its file under, which the stand-in's answer names back, the route of the clients' ask
 *  of how much of a body Dispatch has read, how a command line of the kit gives a number, and what
 *  a result names of a tree: its commit and each client's silence bound. */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

/** The repository this kit is a file of: the head's, in a run of `k-forced` at either tree. */
export const KIT_TREE = fileURLToPath(new URL("../../../../../", import.meta.url));

/** The name a driver uploads its file under, which the stand-in's answer names back. */
export const UPLOAD_NAME = "upload-line.bin";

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

/** A client's asks of how much of the body Dispatch has read: how many went out, how many were
 *  answered with each status, and how many failed. */
export interface DriverAsks {
  sent: number;
  readonly answered: Record<string, number>;
  failed: number;
}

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

/**
 * How an attempt the client cut (ended `failed: ...`) stands to `lastAt`, the moment the line
 * carried the last byte of it: the stand-in's last read of its body, or the proxy's last forward
 * of its connection. `before` is how long after that byte the client cut it, where the line had
 * carried its last byte by the cut. `after` is how long the line went on carrying it past the cut
 * instead: a cut connection still delivers what its client had handed it ahead of the line, so
 * such an attempt was cut while its bytes were still arriving, and how long after its last byte it
 * was cut is no number (k-forced, Job kforced2: `main`'s page cut each attempt at 12 MiB and
 * 128 KiB/s about 15 s in, and the stand-in read on for 22 to 41 s after each cut). Both are null
 * for an attempt not cut, or with no byte carried.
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

/** Where each client of a tree holds its silence bound: the page's `KEYED_SEND_ATTEMPT_MS`, and
 *  `DispatchClient`'s `DISPATCH_WRITE_RETRY.silenceMs`, the `dispatch` command's. */
const BOUNDS = {
  page: {
    file: "packages/dispatch/web/src/features/writes/keyed-write.ts",
    pattern: /export const KEYED_SEND_ATTEMPT_MS = ([\d_]+);/,
  },
  client: {
    file: "packages/envoy-client/src/dispatch-http.ts",
    pattern: /export const DISPATCH_WRITE_RETRY: DispatchWriteRetry = \{[^}]*?silenceMs: ([\d_]+),/,
  },
} as const;

/** The silence bound `client` holds in `tree`, read from its source rather than loaded, since the
 *  module is the page's or the command's; null where the source says none. */
export function boundMs(tree: string, client: keyof typeof BOUNDS): number | null {
  const { file, pattern } = BOUNDS[client];
  try {
    const bound = pattern.exec(readFileSync(join(tree, file), "utf8"))?.[1];
    return bound === undefined ? null : Number(bound.replaceAll("_", ""));
  } catch {
    return null;
  }
}
