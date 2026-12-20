/** Which of process B's issue reads a c-lag run's record takes as the read that drew the count
 *  (`findDrawingRead`, e2e/backlink-count-read-time.ts): a read is told by the count the page saw
 *  it answer, never by its start alone, since the page reads its issue on the comment's own event,
 *  often before A commits the count, and such a read can answer the old count or the new one. The
 *  third row's times are those of a cold run of SHAPEB-1 on today's page in which the read on the
 *  event ended after the commit with the old count and the notice's read drew the new one. */

import { expect, test } from "bun:test";

import { findDrawingRead, type PageIssueRead } from "../backlink-count-read-time";

const commit = Date.parse("2026-12-20T10:18:26.431Z");

/** B's access line of a GET of `path` that ended `endedAfterCommitMs` after the commit and took
 *  `elapsedMs`. */
function accessLine(path: string, endedAfterCommitMs: number, elapsedMs: number): string {
  const time = new Date(commit + endedAfterCommitMs).toISOString();
  return `time=${time} level=INFO msg="dispatch: request" method=GET route=/api/v1/issues/{key} path=${path} caller_kind=user caller=alice status=200 elapsed_ms=${elapsedMs} count_source=stored`;
}

/** The page's record of a read that started and ended at those times after the commit. */
function pageRead(
  startedAfterCommitMs: number,
  endedAfterCommitMs: number,
  count: number
): PageIssueRead {
  return {
    count,
    endedAtMs: commit + endedAfterCommitMs,
    startedAtMs: commit + startedAfterCommitMs,
  };
}

test("a read that started 80 ms before the commit and answered the drawn count after it drew the count", () => {
  const log = accessLine("/api/v1/issues/SHAPEB-1", 60, 140);
  expect(
    findDrawingRead(log, "SHAPEB-1", commit, commit + 100, 5087, [pageRead(-81, 61, 5087)])
  ).toEqual({
    elapsedMs: 140,
    startAfterCommitMs: -80,
  });
});

test("a read that ended before the commit drew no count, whatever it answered", () => {
  const log = accessLine("/api/v1/issues/SHAPEB-1", -10, 100);
  expect(
    findDrawingRead(log, "SHAPEB-1", commit, commit + 100, 5087, [pageRead(-111, -9, 5087)])
  ).toBeUndefined();
});

test("a read that ended after the commit with the old count drew nothing; the notice's later read drew it", () => {
  const eventRead = accessLine("/api/v1/issues/SHAPEB-1", 93, 152);
  const noticeRead = accessLine("/api/v1/issues/SHAPEB-1", 130, 30);
  const pageReads = [pageRead(-60, 95, 5086), pageRead(100, 132, 5087)];
  expect(
    findDrawingRead(eventRead, "SHAPEB-1", commit, commit + 144, 5087, pageReads)
  ).toBeUndefined();
  expect(
    findDrawingRead(
      `${eventRead}\n${noticeRead}\n`,
      "SHAPEB-1",
      commit,
      commit + 144,
      5087,
      pageReads
    )
  ).toEqual({ elapsedMs: 30, startAfterCommitMs: 100 });
});
