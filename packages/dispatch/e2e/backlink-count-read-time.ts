/** The read part of a c-lag run's time (e2e/backlink-count.multiprocess.e2e.ts): which of process
 *  B's issue reads drew a new count on the page, and how long it took at the server.
 *
 *  The read that draws a count is not always the one the count's notice starts. The comment that
 *  moves the count is an event of its host issue, and the page reads its issue again on that event,
 *  often before A commits the count. Such a read can start before the commit and still answer the
 *  new count, where its statement of the count runs after the commit; and it can as well answer the
 *  old one, where that statement runs before. So the read is told by what it answered, which only
 *  the page's own record of its reads holds (B's access line carries no count), and not by when it
 *  started. */

/** One answer of the page's GET of its issue, as the page recorded it: when the request started
 *  and its answer ended, on the browser's clock, which is the clock the page's drawing is stamped
 *  on, and the referenced_by_count it answered. */
export interface PageIssueRead {
  readonly count: number | null;
  readonly endedAtMs: number;
  readonly startedAtMs: number;
}

/** The farthest apart, at either end, that B's access line of a read and the page's record of the
 *  same read may be: the page sends the request before B starts it and receives the answer after B
 *  ends it, each within a few milliseconds on one machine. */
const PAIRING_SLACK_MS = 100;

/** The value of `name` in one access-log line, quoted or bare, or "" where the line has none. */
export function logField(line: string, name: string): string {
  const m = new RegExp(`\\b${name}=(?:"([^"]+)"|([^\\s]+))`).exec(line);
  return m?.[1] ?? m?.[2] ?? "";
}

/** The page's record of the read B logged as starting at `startedAtMs` and ending at `endedAtMs`:
 *  the record nearest it at both ends, within the slack at each. */
function pagedRead(
  startedAtMs: number,
  endedAtMs: number,
  pageReads: readonly PageIssueRead[]
): PageIssueRead | undefined {
  let nearest: PageIssueRead | undefined;
  let nearestApart = Number.POSITIVE_INFINITY;
  for (const read of pageReads) {
    const atStart = Math.abs(read.startedAtMs - startedAtMs);
    const atEnd = Math.abs(read.endedAtMs - endedAtMs);
    if (atStart > PAIRING_SLACK_MS || atEnd > PAIRING_SLACK_MS) continue;
    if (atStart + atEnd < nearestApart) {
      nearest = read;
      nearestApart = atStart + atEnd;
    }
  }
  return nearest;
}

/** The read that drew a count, as the run's record names it: its elapsed_ms at B, and when it
 *  started relative to A's commit of the count, negative for a read that started before it. */
export interface DrawingRead {
  readonly elapsedMs: number;
  readonly startAfterCommitMs: number;
}

/** The read that drew `drawnCount`: of B's access lines of a GET of `issue` itself (in `logSlice`)
 *  whose read ended at or after A's commit of the count (`committedAtMs`) and by the page's drawing
 *  (`drawnAtMs`, with 1 ms for the end's rounding), whatever its start, and whose answer the page
 *  recorded as `drawnCount`, the one that ended last. A read's start is its line's time less its
 *  elapsed_ms. The access log writes the path without its query, so the read is told from the
 *  issue's other routes by its exact path. */
export function findDrawingRead(
  logSlice: string,
  issue: string,
  committedAtMs: number,
  drawnAtMs: number,
  drawnCount: number,
  pageReads: readonly PageIssueRead[]
): DrawingRead | undefined {
  const path = new RegExp(`\\bpath=/api/v1/issues/${issue}(?:\\s|$)`);
  let latestEndMs = Number.NEGATIVE_INFINITY;
  let drawing: DrawingRead | undefined;
  for (const line of logSlice.split("\n")) {
    if (!line.includes("method=GET") || !path.test(line)) continue;
    const elapsedMs = Number.parseInt(logField(line, "elapsed_ms"), 10);
    const endedAtMs = Date.parse(logField(line, "time"));
    if (
      !Number.isFinite(elapsedMs) ||
      endedAtMs < committedAtMs ||
      endedAtMs > drawnAtMs + 1 ||
      endedAtMs <= latestEndMs
    ) {
      continue;
    }
    const startedAtMs = endedAtMs - elapsedMs;
    if (pagedRead(startedAtMs, endedAtMs, pageReads)?.count !== drawnCount) continue;
    latestEndMs = endedAtMs;
    drawing = { elapsedMs, startAfterCommitMs: startedAtMs - committedAtMs };
  }
  return drawing;
}
