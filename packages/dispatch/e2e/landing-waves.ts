/**
 * The reads a cold landing sends and the waves they fall in, for every landing row: the landing
 * row (`e2e/landing-reads.e2e.ts`) and the rows that measure a page while they hold its chunks
 * (`e2e/landing-reads-arrived-chunks.e2e.ts`, `e2e/landing-reads-held-engine.e2e.ts`,
 * `e2e/landing-reads-held-margin.e2e.ts`, `e2e/landing-reads-held-chunks.e2e.ts`). What a READ and
 * a WAVE are is what `e2e/landing-reads.e2e.ts` says they are: a GET whose path begins `/api/` or
 * `/auth/`; a wave is a group of reads none of which starts after the first response of that
 * group arrives. `wavesOf` below is that rule, written once here for the rows that read it.
 */
import type { Locator, Page, Request } from "@playwright/test";

import { documentEditor } from "./editor";
import { LANDING_PATH } from "./landing";

/** The bound R9 of dispatch://INFRA-6276 sets on every landing: at most this many waves. */
export const WAVE_BOUND = 2;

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

/** Whether `pathname` is the server's: under `/api/` or `/auth/`, the prefixes a read is a GET
 *  of. `recordReads` reads it, and so does the route that holds a load's writes
 *  (`e2e/landing-reads-held-chunks.e2e.ts`), so the route sees every write. */
export function isServerPath(pathname: string): boolean {
  return pathname.startsWith("/api/") || pathname.startsWith("/auth/");
}

/** Every read `page` sends from now on, timed from `from` (a `performance.now()` reading taken
 *  just before the navigation), each answered once its response arrives. */
export function recordReads(page: Page, from: number): Read[] {
  const reads: Read[] = [];
  const pending = new Map<Request, Read>();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET") return;
    if (!isServerPath(url.pathname)) return;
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

/** When the landing's answer arrived, on `page`'s own clock: the `responseEnd` of the landing
 *  read's resource timing, or undefined where the page read no landing. */
export function landingAnsweredAt(page: Page): Promise<number | undefined> {
  return page.evaluate((landingPath) => {
    const entry = performance
      .getEntriesByType("resource")
      .find((resource) => new URL(resource.name).pathname === landingPath);
    return entry instanceof PerformanceResourceTiming ? entry.responseEnd : undefined;
  }, LANDING_PATH);
}

/**
 * Groups `reads` into waves, and nothing more.
 *
 * Walking the reads in start order, a wave collects reads while each of them started before the
 * earliest response the wave has seen so far; the first read that starts at or after that
 * response opens the next wave, since it is the first one that could have been sent because of an
 * answer. The earliest response of a wave only ever falls as the wave grows, and a read is only
 * ever added while it starts before the earliest response so far, so every read of a wave did
 * start before the wave's own first response - which is the property a wave is defined by.
 *
 * It is pure, and it is the only place the definition lives, so a reader can take the waterfall a
 * row prints and redo the grouping with a pencil. It reads each read's two times alone, so each
 * row hands it the reads as it records them.
 */
export function wavesOf<R extends Pick<Read, "respondedAt" | "startedAt">>(
  reads: readonly R[]
): R[][] {
  const ordered = [...reads].sort((left, right) => left.startedAt - right.startedAt);
  const waves: R[][] = [];
  let wave: R[] = [];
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

/** A margin item of a document page, beside the document's first block, with `name` - the name
 *  of the issue it cites - drawn as a link in it (the landing row's `documentWith` and
 *  `namedIssue`). */
export function namedInMargin(page: Page, item: string, name: string): Locator {
  return page
    .locator("body")
    .filter({ has: documentEditor(page).locator("[data-block-id]") })
    .getByTestId("margin-sheet")
    .locator(`[data-margin-item="${item}"]`)
    .getByRole("link", { exact: true, name });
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
