/** One answer of the page's GET of its issue, as the page recorded it: when the request started
 *  and its answer ended, on the browser's clock, which is the clock the page's drawing is stamped
 *  on, and the referenced_by_count it answered. */
export interface PageIssueRead {
  readonly count: number | null;
  readonly endedAtMs: number;
  readonly startedAtMs: number;
}

const PAIRING_SLACK_MS = 100;

/** The value of `name` in one access-log line, quoted or bare, or "" where the line has none. */
export function logField(line: string, name: string): string {
  const m = new RegExp(`\\b${name}=(?:"([^"]+)"|([^\\s]+))`).exec(line);
  return m?.[1] ?? m?.[2] ?? "";
}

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
 *  started relative to B's notice of the count, negative for a read that started before it. Both are
 *  for diagnosis, and no limit rests on them: where two reads answered the number within
 *  `PAIRING_SLACK_MS` of the drawing, they can be the later read's, whose answer reached the page only
 *  after it had drawn. */
export interface DrawingRead {
  readonly elapsedMs: number;
  readonly startAfterNoticeMs: number;
}

/** The read that drew `drawnCount`: of B's access lines of a GET of `issue` itself (in `logSlice`)
 *  whose read ended by the page's drawing (`drawnAtMs`, with 1 ms for the end's rounding), whatever
 *  its start, and whose answer the page recorded as `drawnCount`, the one that ended last. No time
 *  bounds the end from below: no read answers the number before it is stored, while A stamps its
 *  `committed_at` and B its notice (`noticedAtMs`) after the act, so a page can have drawn the
 *  number before either stamp. A read's start is its line's time less its elapsed_ms. The access
 *  log writes the path without its query, so the read is told from the issue's other routes by its
 *  exact path. */
export function findDrawingRead(
  logSlice: string,
  issue: string,
  noticedAtMs: number,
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
    if (!Number.isFinite(elapsedMs) || endedAtMs > drawnAtMs + 1 || endedAtMs <= latestEndMs) {
      continue;
    }
    const startedAtMs = endedAtMs - elapsedMs;
    if (pagedRead(startedAtMs, endedAtMs, pageReads)?.count !== drawnCount) continue;
    latestEndMs = endedAtMs;
    drawing = { elapsedMs, startAfterNoticeMs: startedAtMs - noticedAtMs };
  }
  return drawing;
}
