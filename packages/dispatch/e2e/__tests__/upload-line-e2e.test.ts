import { expect, test } from "bun:test";

import type { DriverAttempt } from "../tools/upload-line/kit";
import type { ConnectionRecord } from "../tools/upload-line/proxy";
import {
  type CarriedAttempt,
  carried,
  LINE_RATE,
  type PlannedUpload,
  UPLOADS,
} from "../tools/upload-line/run-e2e";

// The runner of INFRA-5478's check `k-e2e` (e2e/tools/upload-line/run-e2e.ts): its uploads are
// the check's, and it pairs each attempt a client sent with the proxy's connection that carried
// it, timing a cut attempt from that connection's last forwarded byte, which is what the check's
// stopped line is read off.

const KiB = 1 << 10;
const MiB = 1 << 20;

/** An upload as the check's sentence names it. */
function named(upload: PlannedUpload): string {
  const stop =
    upload.stopAfter === null ? "" : `, the line stopping after ${upload.stopAfter / MiB} MiB`;
  return `${upload.round}: ${upload.client} ${upload.size / MiB} MiB${stop}`;
}

test("the uploads are k-e2e's: the command's 5 MiB and the page's 12 MiB, then both again on a line that stops after 2 MiB, each under its own name", () => {
  expect(LINE_RATE).toBe(128 * KiB);
  expect(UPLOADS.map(named)).toEqual([
    "line: dispatch command 5 MiB",
    "line: Chromium 12 MiB",
    "stopped: dispatch command 5 MiB, the line stopping after 2 MiB",
    "stopped: Chromium 12 MiB, the line stopping after 2 MiB",
  ]);
  expect(new Set(UPLOADS.map((upload) => upload.name)).size).toBe(UPLOADS.length);
});

test("each attempt pairs with the connection that carried a megabyte or more, and a cut one is timed from that connection's last forwarded byte", () => {
  const connection = (
    n: number,
    forwarded: number,
    lastForwardAt: number,
    stoppedAt: number | null
  ): ConnectionRecord => ({
    connection: n,
    openedAt: lastForwardAt - 20_000,
    forwarded,
    lastForwardAt,
    stoppedAt,
    returned: 0,
    closedAt: null,
  });
  const attempt = (n: number, endedAt: number, ended: string): DriverAttempt => ({
    n,
    key: "k",
    startedAt: endedAt - 30_000,
    endedAt,
    ended,
  });
  // A page's read, an upload's attempt the line stopped, an ask, and the attempt after it.
  const connections = [
    connection(1, 2 * KiB, 1_000, null),
    connection(2, 2 * MiB, 20_000, 20_000),
    connection(3, 4 * KiB, 30_000, null),
    connection(4, 2 * MiB, 60_000, 60_000),
  ];
  const attempts = [
    attempt(1, 34_000, "failed: AbortError: The operation was aborted."),
    attempt(2, 74_500, "failed: net::ERR_ABORTED"),
    attempt(3, 90_000, "answered 201"),
  ];

  const expected: CarriedAttempt[] = [
    {
      ...attempts[0],
      forwarded: 2 * MiB,
      lastForwardAt: 20_000,
      stoppedAt: 20_000,
      cutAfterLastForwardMs: 14_000,
    },
    {
      ...attempts[1],
      forwarded: 2 * MiB,
      lastForwardAt: 60_000,
      stoppedAt: 60_000,
      cutAfterLastForwardMs: 14_500,
    },
    {
      ...attempts[2],
      forwarded: null,
      lastForwardAt: null,
      stoppedAt: null,
      cutAfterLastForwardMs: null,
    },
  ];
  expect(carried(attempts, connections)).toEqual(expected);
});
