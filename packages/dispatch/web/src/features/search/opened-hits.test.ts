import { afterEach, beforeEach, expect, jest, type Mock, test } from "bun:test";
import type { SearchOpenedHit, SearchOpenedHitInput } from "@legion/contracts";

import { realClock, settle } from "../../__tests__/fake-clock";
import { answerRoute } from "../../__tests__/send-answers";
import { ApiError, NetworkError, type WriteBounds } from "../../api/client";
import { setPeriodForTests } from "../../lib/periods";
import { keyMintedAt } from "../../lib/send-key";
import { OPENED_HIT_RETRY_MS, type OpenedHit, reportOpenedHit } from "./opened-hits";

// One row of the sender's state table a test: idle, the first request out, waiting out the retry's
// 1,000 ms, and the second request out.
// Every row holds the clock, so the retry's wait is the row's to move through and no load moves
// it; the preload forgets a retry a row leaves waiting (`resetOpenedHits`).
beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(realClock);

/** `POST /api/v1/search-records/{id}/opened-hits` as the client sends it: called with the search's
 *  record id, the body and the attempt's bounds, its key and login among them. */
type OpenedHitAnswer = (
  searchId: string,
  input: SearchOpenedHitInput,
  bounds: WriteBounds
) => Promise<SearchOpenedHit>;

function answerOpenedHits(): Mock<OpenedHitAnswer> {
  return answerRoute<OpenedHitAnswer>("POST", "/api/v1/search-records/*/opened-hits");
}

/** A comment a person opened from a search's answer, sixth in it counting the answer's offset. */
function openedHit(searchId = "search-1"): OpenedHit {
  return { id: "comment-2", kind: "comment", login: "alice", rank: 6, searchId };
}

/** Dispatch's answer to a hit it stored. */
function stored(searchId: string): SearchOpenedHit {
  return {
    id: "comment-2",
    kind: "comment",
    opened_at: "2026-11-30T12:00:00Z",
    rank: 6,
    search_id: searchId,
  };
}

/** Dispatch's refusal of a hit whose search it holds no record of: the search is unknown, or its
 *  record is not stored yet. */
function unknownSearch(): ApiError {
  return new ApiError(404, {
    code: "SEARCH_RECORD_NOT_FOUND",
    error: "no search record has this id",
  });
}

/** Every other way a sending ends unstored, each under the record id the row sends it for. */
const otherFailures: ReadonlyMap<string, Error> = new Map<string, Error>([
  [
    "not-yours",
    new ApiError(403, { code: "SEARCH_RECORD_NOT_YOURS", error: "another caller's search" }),
  ],
  [
    "not-at-rank",
    new ApiError(409, { code: "OPENED_HIT_NOT_AT_RANK", error: "no such hit at that rank" }),
  ],
  // A build before the record serves no such route: a 404 whose body names no code, or the
  // client's own word once a release's older build answered every attempt with no route.
  ["no-code", new ApiError(404, {})],
  ["no-route", new ApiError(404, { code: "NOT_FOUND", error: "no route for this request" })],
  ["unreachable", new NetworkError("/api/v1/search-records", new TypeError("Failed to fetch"))],
  ["internal", new ApiError(500, { code: "INTERNAL", error: "internal error" })],
  ["busy", new ApiError(503, { code: "DATABASE_BUSY", error: "database busy" })],
]);

/** The record id each sending named, in the order they went. */
function sentFor(opened: Mock<OpenedHitAnswer>): string[] {
  return opened.mock.calls.map(([searchId]) => searchId);
}

/** Lets the answer of every sending out reach the sender, and the clock move `ms` on. */
async function answerAndWait(ms: number): Promise<void> {
  await settle();
  jest.advanceTimersByTime(ms);
  await settle();
}

test("an opened hit is sent at once, under a key of its own, with the hit and its rank", () => {
  const opened = answerOpenedHits().mockImplementation((searchId) =>
    Promise.resolve(stored(searchId))
  );

  reportOpenedHit(openedHit());
  reportOpenedHit(openedHit());

  expect(opened.mock.calls).toEqual([
    [
      "search-1",
      { id: "comment-2", kind: "comment", rank: 6 },
      expect.objectContaining({ key: expect.any(String), login: "alice" }),
    ],
    [
      "search-1",
      { id: "comment-2", kind: "comment", rank: 6 },
      expect.objectContaining({ key: expect.any(String), login: "alice" }),
    ],
  ]);
  const [first, second] = opened.mock.calls.map(([, , bounds]) => bounds.key);
  expect(keyMintedAt(first ?? "")).toBeDefined();
  expect(keyMintedAt(second ?? "")).toBeDefined();
  expect(second).not.toBe(first);
});

test("a hit Dispatch stored is sent no more", async () => {
  const opened = answerOpenedHits().mockImplementation((searchId) =>
    Promise.resolve(stored(searchId))
  );

  reportOpenedHit(openedHit());
  await answerAndWait(10 * OPENED_HIT_RETRY_MS);

  expect(sentFor(opened)).toEqual(["search-1"]);
  expect(jest.getTimerCount()).toBe(0);
});

test("a hit refused as an unknown search is not sent again at once, but waits on a timer", async () => {
  const opened = answerOpenedHits().mockImplementation(() => Promise.reject(unknownSearch()));

  reportOpenedHit(openedHit());
  await answerAndWait(0);

  expect(sentFor(opened)).toEqual(["search-1"]);
  expect(jest.getTimerCount()).toBe(1);
});

test("a hit refused any other way, or never answered, is sent no more", async () => {
  const opened = answerOpenedHits().mockImplementation((searchId) =>
    Promise.reject(otherFailures.get(searchId))
  );

  for (const searchId of otherFailures.keys()) reportOpenedHit(openedHit(searchId));
  await answerAndWait(10 * OPENED_HIT_RETRY_MS);

  expect(sentFor(opened)).toEqual([...otherFailures.keys()]);
  expect(jest.getTimerCount()).toBe(0);
});

test("a hit waiting to be sent again is not sent before 1,000 ms have passed", async () => {
  const opened = answerOpenedHits().mockImplementation(() => Promise.reject(unknownSearch()));

  reportOpenedHit(openedHit());
  await answerAndWait(OPENED_HIT_RETRY_MS - 1);

  expect(sentFor(opened)).toEqual(["search-1"]);
});

test("a hit is sent again at the injected retry delay, under another new key", async () => {
  const retryMs = 237;
  setPeriodForTests("openedHitRetry", retryMs);
  const opened = answerOpenedHits().mockImplementation(() => Promise.reject(unknownSearch()));

  reportOpenedHit(openedHit());
  await answerAndWait(retryMs - 1);
  expect(sentFor(opened)).toEqual(["search-1"]);
  jest.advanceTimersByTime(1);

  expect(opened.mock.calls).toEqual([
    [
      "search-1",
      { id: "comment-2", kind: "comment", rank: 6 },
      expect.objectContaining({ key: expect.any(String), login: "alice" }),
    ],
    [
      "search-1",
      { id: "comment-2", kind: "comment", rank: 6 },
      expect.objectContaining({ key: expect.any(String), login: "alice" }),
    ],
  ]);
  const [first, second] = opened.mock.calls.map(([, , bounds]) => bounds.key);
  expect(keyMintedAt(second ?? "")).toBeDefined();
  expect(second).not.toBe(first);
});

test("a hit Dispatch stored on its second sending is sent no more", async () => {
  const opened = answerOpenedHits()
    .mockImplementationOnce(() => Promise.reject(unknownSearch()))
    .mockImplementation((searchId) => Promise.resolve(stored(searchId)));

  reportOpenedHit(openedHit());
  await answerAndWait(OPENED_HIT_RETRY_MS);
  await answerAndWait(10 * OPENED_HIT_RETRY_MS);

  expect(sentFor(opened)).toEqual(["search-1", "search-1"]);
  expect(jest.getTimerCount()).toBe(0);
});

test("a hit refused as an unknown search a second time is dropped, with no third sending", async () => {
  const opened = answerOpenedHits().mockImplementation(() => Promise.reject(unknownSearch()));

  reportOpenedHit(openedHit());
  await answerAndWait(OPENED_HIT_RETRY_MS);
  await answerAndWait(10 * OPENED_HIT_RETRY_MS);

  expect(sentFor(opened)).toEqual(["search-1", "search-1"]);
  expect(jest.getTimerCount()).toBe(0);
});

test("a hit whose second sending fails any other way is dropped", async () => {
  const sendings = new Map<string, number>();
  const opened = answerOpenedHits().mockImplementation((searchId) => {
    const sent = (sendings.get(searchId) ?? 0) + 1;
    sendings.set(searchId, sent);
    return Promise.reject(sent === 1 ? unknownSearch() : otherFailures.get(searchId));
  });

  for (const searchId of otherFailures.keys()) reportOpenedHit(openedHit(searchId));
  await answerAndWait(OPENED_HIT_RETRY_MS);
  await answerAndWait(10 * OPENED_HIT_RETRY_MS);

  expect(sentFor(opened)).toEqual([...otherFailures.keys(), ...otherFailures.keys()]);
  expect(jest.getTimerCount()).toBe(0);
});
