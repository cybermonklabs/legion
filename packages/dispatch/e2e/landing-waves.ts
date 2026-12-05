/**
 * The reads a cold landing sends and the waves they fall in, for the landing rows that measure a
 * page while they hold its chunks (`e2e/landing-reads-held-margin.e2e.ts`,
 * `e2e/landing-reads-held-chunks.e2e.ts`). What a READ and a WAVE are is what
 * `e2e/landing-reads.e2e.ts` says they are: a GET whose path begins `/api/` or `/auth/`; a wave is
 * a group of reads none of which starts after the first response of that group arrives. `wavesOf`
 * below is that row's rule, written once here for the rows that read it.
 */
import type { Page, Request } from "@playwright/test";

/** One read of the page, timed in milliseconds from the moment its row's window opened. */
export interface Read {
  /** The read's path and query, as the waterfall prints it. */
  readonly path: string;
  /** The read's path alone, which a row names a read by. */
  readonly pathname: string;
  /** When its response arrived; infinite while none has. */
  respondedAt: number;
  readonly startedAt: number;
}

/** Every read `page` sends from now on, timed from `from` (a `performance.now()` reading taken
 *  just before the navigation), each answered once its response arrives. */
export function recordReads(page: Page, from: number): Read[] {
  const reads: Read[] = [];
  const pending = new Map<Request, Read>();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET") return;
    if (!url.pathname.startsWith("/api/") && !url.pathname.startsWith("/auth/")) return;
    const read = {
      path: url.pathname + url.search,
      pathname: url.pathname,
      respondedAt: Number.POSITIVE_INFINITY,
      startedAt: performance.now() - from,
    };
    reads.push(read);
    pending.set(request, read);
  });
  page.on("response", (response) => {
    const read = pending.get(response.request());
    if (read === undefined) return;
    read.respondedAt = performance.now() - from;
    pending.delete(response.request());
  });
  return reads;
}

/**
 * Groups `reads` into waves. Walking the reads in start order, a wave collects reads while each
 * of them started before the earliest response the wave has seen so far; the first read that
 * starts at or after that response opens the next wave, since it is the first one that could have
 * been sent because of an answer.
 */
export function wavesOf(reads: readonly Read[]): Read[][] {
  const ordered = [...reads].sort((left, right) => left.startedAt - right.startedAt);
  const waves: Read[][] = [];
  let wave: Read[] = [];
  let firstAnswer = Number.POSITIVE_INFINITY;
  for (const read of ordered) {
    if (wave.length > 0 && read.startedAt >= firstAnswer) {
      waves.push(wave);
      wave = [];
      firstAnswer = Number.POSITIVE_INFINITY;
    }
    wave.push(read);
    firstAnswer = Math.min(firstAnswer, read.respondedAt);
  }
  if (wave.length > 0) waves.push(wave);
  return waves;
}

/** A time as the waterfall prints it, in tenths of a millisecond. */
export function stamp(ms: number): string {
  return Number.isFinite(ms) ? `${ms.toFixed(1)} ms` : "no answer";
}

/** Every read of `waves` in start order, one line each, with its wave. */
export function waterfall(waves: readonly (readonly Read[])[]): string {
  return waves
    .flatMap((wave, index) =>
      wave.map(
        (read) =>
          `  wave ${index + 1}  started ${stamp(read.startedAt)}  answered ` +
          `${stamp(read.respondedAt)}  GET ${read.path}`
      )
    )
    .join("\n");
}
