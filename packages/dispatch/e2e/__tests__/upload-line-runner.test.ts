import { expect, test } from "bun:test";

import type { DriverAttempt } from "../tools/upload-line/kit";
import {
  K_FORCED,
  type PairedAttempt,
  paired,
  patienceMs,
  type UploadCase,
} from "../tools/upload-line/run-matrix";
import type { BodyRecord } from "../tools/upload-line/stand-in";

// The runner of INFRA-5478's check `k-forced` (e2e/tools/upload-line/run-matrix.ts): its matrix is
// the check's, its page driver waits for the line to carry the upload, and it pairs each attempt a
// driver saw with the body the stand-in read for it, timing a cut attempt from that body's last
// byte, which is what R6 is read off.

const KiB = 1 << 10;
const MiB = 1 << 20;

/** A case as the check's sentence names it. */
function named(upload: UploadCase): string {
  return [
    `${upload.client} ${upload.size / MiB} MiB at ${upload.rate / KiB} KiB/s`,
    upload.deadlineMs === undefined ? "" : ` within ${upload.deadlineMs / 1000} s`,
    upload.stopAfter === undefined ? "" : `, the line stopping after ${upload.stopAfter / MiB} MiB`,
    upload.route === "404" ? ", the route answering 404" : "",
  ].join("");
}

test("the matrix is k-forced's: both clients at both rates, the command's deadline, a stopped line and the route answering 404", () => {
  expect(K_FORCED.map(named)).toEqual([
    "DispatchClient 12 MiB at 128 KiB/s within 300 s",
    "DispatchClient 12 MiB at 64 KiB/s within 300 s",
    "DispatchClient 5 MiB at 128 KiB/s within 60 s",
    "DispatchClient 2.5 MiB at 64 KiB/s within 60 s",
    "Chromium 12 MiB at 128 KiB/s",
    "Chromium 12 MiB at 64 KiB/s",
    "DispatchClient 12 MiB at 128 KiB/s within 300 s, the line stopping after 2 MiB",
    "Chromium 12 MiB at 128 KiB/s, the line stopping after 2 MiB",
    "DispatchClient 12 MiB at 128 KiB/s within 300 s, the route answering 404",
    "Chromium 12 MiB at 128 KiB/s, the route answering 404",
  ]);
  expect(new Set(K_FORCED.map((upload) => upload.id)).size).toBe(K_FORCED.length);
});

test("the page driver waits the time the line takes to carry the upload, and a minute more", () => {
  expect(
    patienceMs({ id: "c", client: "Chromium", size: 12 * MiB, rate: 64 * KiB, route: "count" })
  ).toBe(192_000 + 60_000);
});

test("each attempt pairs with the body the stand-in read for it under its key, and a cut one is timed from its last byte", () => {
  const body = (key: string, startedAt: number, read: number, lastReadAt: number): BodyRecord => ({
    key,
    path: "/api/v1/issues/CORE-1/artifacts",
    length: 10,
    startedAt,
    read,
    lastReadAt,
    endedAt: lastReadAt + 50,
    ended: read === 10 ? "answered" : "cut by the client",
  });
  const attempt = (
    n: number,
    key: string | null,
    endedAt: number,
    ended: string
  ): DriverAttempt => ({
    n,
    key,
    startedAt: endedAt - 1_000,
    endedAt,
    ended,
  });
  const bodies = [
    body("a", 1_000, 4, 1_400),
    body("b", 1_100, 10, 1_900),
    body("a", 3_000, 10, 3_900),
  ];
  const attempts = [
    attempt(1, "a", 1_995, "failed: AbortError: The operation was aborted."),
    attempt(2, "a", 3_960, "answered 201"),
    attempt(3, "c", 4_000, "failed: TypeError: fetch failed"),
  ];

  const expected: PairedAttempt[] = [
    {
      ...attempts[0],
      read: 4,
      length: 10,
      lastReadAt: 1_400,
      cutAfterLastReadMs: 595,
      readAfterCutMs: null,
    },
    {
      ...attempts[1],
      read: 10,
      length: 10,
      lastReadAt: 3_900,
      cutAfterLastReadMs: null,
      readAfterCutMs: null,
    },
    {
      ...attempts[2],
      read: null,
      length: null,
      lastReadAt: null,
      cutAfterLastReadMs: null,
      readAfterCutMs: null,
    },
  ];
  expect(paired(attempts, bodies)).toEqual(expected);
});

// `main`'s page on the line of 128 KiB/s in k-forced's run at the merge base (build Job kforced2,
// its 2/output.log line 230, kit 7afa68ec): six attempts under one key and the six bodies the
// stand-in took, each body begun as its attempt went out. The page cut each attempt about 15 s
// after its last progress event while megabytes of it still waited in the connection's buffers,
// and the stand-in read on for 22 to 41 s after each cut. That kit printed those as cuts -22 553 to
// -40 912 ms after the last read; they are the time the stand-in read on after the cut instead.
test("an attempt the page cut while the stand-in still read it pairs with its own body and says how long the reads went on after the cut (Job kforced2)", () => {
  const key = "01a250b2-4ce6-72b6-a2d3-3d82c8a19691";
  const ended = "failed: net::ERR_ABORTED";
  const attempts: DriverAttempt[] = [
    { n: 1, key, startedAt: 1796650192161, endedAt: 1796650216682, ended },
    { n: 2, key, startedAt: 1796650217682, endedAt: 1796650241904, ended },
    { n: 3, key, startedAt: 1796650243905, endedAt: 1796650269129, ended },
    { n: 4, key, startedAt: 1796650273129, endedAt: 1796650301357, ended },
    { n: 5, key, startedAt: 1796650309359, endedAt: 1796650325565, ended },
    { n: 6, key, startedAt: 1796650341567, endedAt: null, ended: null },
  ];
  const body = (
    startedAt: number,
    read: number,
    lastReadAt: number,
    endedAt: number,
    how: BodyRecord["ended"]
  ): BodyRecord => ({
    key,
    path: "/api/v1/issues/CORE-1/artifacts",
    length: 12583221,
    startedAt,
    read,
    lastReadAt,
    endedAt,
    ended: how,
  });
  const bodies = [
    body(1796650192161, 8568832, 1796650257543, 1796650257544, "cut by the client"),
    body(1796650217682, 8536576, 1796650282816, 1796650282817, "cut by the client"),
    body(1796650243905, 7618560, 1796650302036, 1796650302037, "cut by the client"),
    body(1796650273129, 9060352, 1796650342261, 1796650342261, "cut by the client"),
    body(1796650309358, 5079040, 1796650348118, 1796650348163, "the stand-in stopped"),
    body(1796650341566, 852480, 1796650348073, 1796650348163, "the stand-in stopped"),
  ];

  const read = paired(attempts, bodies);

  expect(read.map((each) => each.read)).toEqual(bodies.map((each) => each.read));
  expect(read.map((each) => each.cutAfterLastReadMs)).toEqual([null, null, null, null, null, null]);
  expect(read.map((each) => each.readAfterCutMs)).toEqual([
    40_861,
    40_912,
    32_907,
    40_904,
    22_553,
    null,
  ]);
});
