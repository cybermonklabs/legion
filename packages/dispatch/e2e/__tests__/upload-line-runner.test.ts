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
    { ...attempts[0], read: 4, length: 10, lastReadAt: 1_400, cutAfterLastReadMs: 595 },
    { ...attempts[1], read: 10, length: 10, lastReadAt: 3_900, cutAfterLastReadMs: null },
    { ...attempts[2], read: null, length: null, lastReadAt: null, cutAfterLastReadMs: null },
  ];
  expect(paired(attempts, bodies)).toEqual(expected);
});
