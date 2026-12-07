import { afterEach, expect, test } from "bun:test";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { settled, until } from "@legion/test-fixtures/wait";

import { stepBytes, UPLOAD_NAME } from "../tools/upload-line/kit";
import { type StandIn, type StandInOptions, startStandIn } from "../tools/upload-line/stand-in";

// The stand-in Dispatch of the upload line (e2e/tools/upload-line/stand-in.ts), which INFRA-5478's
// check `k-forced` runs both clients against. What the check reads off it is its count: it reads a
// keyed upload's body at its rate and no faster, says how much of the newest body under a key it
// has read while it reads that body, as Dispatch's route does, and answers 404 KEY_NOT_RECEIVING
// otherwise; a stand-in that stops reads no more than its stop; and one whose route answers 404
// answers as a Dispatch without the route. Each row starts a stand-in of its own, on a loopback
// address of its own, and stops it after.

const KiB = 1 << 10;
const MiB = 1 << 20;

const started: StandIn[] = [];

afterEach(async () => {
  for (const standIn of started.splice(0)) await standIn.stop();
});

function standIn(options: Omit<StandInOptions, "host">): StandIn {
  const made = startStandIn({ ...options, host: loopbackHost() });
  started.push(made);
  return made;
}

/** One attempt of an upload of `size` bytes under `key`, as a client sends a keyed write's. */
function upload(at: StandIn, key: string, size: number, signal?: AbortSignal): Promise<Response> {
  return fetch(new URL("/api/v1/issues/CORE-1/artifacts", at.url), {
    body: new Blob([new Uint8Array(size).fill(97)]),
    headers: {
      "Content-Length": String(size),
      "Content-Type": "application/octet-stream",
      "Idempotency-Key": key,
    },
    method: "POST",
    signal,
  });
}

/** The route's answer for `key`, on `version`'s path: its status and its JSON. */
async function asked(
  at: StandIn,
  key: string,
  version: "v1" | "v2" = "v1"
): Promise<{ status: number; body: unknown }> {
  const response = await fetch(new URL(`/api/${version}/request-keys/${key}/received`, at.url));
  return { status: response.status, body: await response.json() };
}

/** A count the route answered: `{received, length}`. */
function isCount(body: unknown): body is { received: number; length: number } {
  return (
    typeof body === "object" &&
    body !== null &&
    "received" in body &&
    typeof body.received === "number" &&
    "length" in body &&
    typeof body.length === "number"
  );
}

/** The count the route answers for `key` once `holds` holds of it. */
function countWhen(
  at: StandIn,
  key: string,
  what: string,
  holds: (count: { received: number; length: number }) => boolean,
  version: "v1" | "v2" = "v1"
): Promise<{ received: number; length: number }> {
  return until(what, async () => {
    const { status, body } = await asked(at, key, version);
    return status === 200 && isCount(body) && holds(body) ? body : undefined;
  });
}

const notReceiving = { status: 404, body: expect.objectContaining({ code: "KEY_NOT_RECEIVING" }) };

test("the stand-in reads a keyed upload at its rate and says how much of it it has read while it reads it, and nothing before or after", async () => {
  const rate = 2 * MiB;
  const size = MiB;
  const at = standIn({ rate });
  expect(await asked(at, "k-1")).toEqual(notReceiving);

  const answered = upload(at, "k-1", size);
  const first = await countWhen(at, "k-1", "a count above none", (count) => count.received > 0);
  expect(first.length).toBe(size);
  const later = await countWhen(
    at,
    "k-1",
    "a larger count on the v2 path",
    (count) => count.received > first.received,
    "v2"
  );
  expect(later.received).toBeLessThanOrEqual(size);

  const response = await settled("the upload's answer", answered);
  expect(response.status).toBe(201);
  expect(response.headers.get("Idempotency-Key")).toBe("k-1");
  expect(await response.json()).toMatchObject({
    artifact: { issue_key: "CORE-1", name: UPLOAD_NAME },
    version: { number: 1 },
  });
  const [body] = at.bodies;
  expect(body).toMatchObject({ key: "k-1", length: size, read: size, ended: "answered" });
  // No faster than its rate: the body's last byte came no sooner than the line takes to carry
  // all of it but the one step it carries at a time.
  expect((body.lastReadAt ?? Number.NaN) - body.startedAt).toBeGreaterThanOrEqual(
    ((size - stepBytes(rate)) * 1000) / rate
  );
  expect(await asked(at, "k-1")).toEqual(notReceiving);
  expect(await asked(at, "k-other")).toEqual(notReceiving);
});

test("the route answers the newest body under a key, since each attempt of a write sends its body again under it", async () => {
  const at = standIn({ rate: 4 * MiB, stopAfter: 64 * KiB });
  const cut = new AbortController();
  const attempts = [upload(at, "k-2", MiB, cut.signal).catch(() => "cut")];
  await until("the first attempt's body", () => at.bodies.length === 1);
  attempts.push(upload(at, "k-2", 2 * MiB, cut.signal).catch(() => "cut"));
  await until("the second attempt's body", () => at.bodies.length === 2);

  expect(await countWhen(at, "k-2", "the newest body's count", () => true)).toMatchObject({
    length: 2 * MiB,
  });

  cut.abort();
  expect(await settled("both attempts cut", Promise.all(attempts))).toEqual(["cut", "cut"]);
});

test("a stand-in that stops reads no more of a body than its stop, holds it unanswered, and records the client's cut", async () => {
  const stopAfter = 256 * KiB;
  const at = standIn({ rate: 4 * MiB, stopAfter });
  const cut = new AbortController();
  const ended = upload(at, "k-3", 2 * MiB, cut.signal).then(
    () => "answered",
    () => "cut"
  );

  const count = await countWhen(at, "k-3", "the count at the stop", (held) => {
    return held.received === stopAfter;
  });
  expect(count.length).toBe(2 * MiB);

  cut.abort();
  expect(await settled("the cut attempt", ended)).toBe("cut");
  await until(
    "the stand-in's record of the cut",
    () => at.bodies[0]?.ended === "cut by the client"
  );
  expect(at.bodies[0]).toMatchObject({ read: stopAfter, length: 2 * MiB });
  expect(await asked(at, "k-3")).toEqual(notReceiving);
});

test("a stand-in whose route answers 404 answers it as a Dispatch without the route while it reads a body", async () => {
  const stopAfter = 64 * KiB;
  const at = standIn({ rate: 4 * MiB, stopAfter, route: "404" });
  const cut = new AbortController();
  const ended = upload(at, "k-4", MiB, cut.signal).catch(() => "cut");
  await until("the body read to its stop", () => at.bodies[0]?.read === stopAfter);

  expect(at.bodies[0]?.ended).toBeNull();
  expect(await asked(at, "k-4")).toEqual({
    status: 404,
    body: expect.objectContaining({ code: "NOT_FOUND" }),
  });
  expect(at.asks).toEqual([expect.objectContaining({ key: "k-4", status: 404, received: null })]);

  cut.abort();
  expect(await settled("the cut attempt", ended)).toBe("cut");
});
