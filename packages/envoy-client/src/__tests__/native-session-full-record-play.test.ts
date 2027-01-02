import { expect, test } from "bun:test";
import { decodeSessionReceiptRequest } from "@legion/contracts/envoy-native";
import { SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { sessionNo } from "../../test/native/session-mail/words";
import type { RoleGiven, SessionGiven } from "../native/host";
import { openSessionMail } from "../native/mail-open";

const AWAY_MS = 6 * 60_000;
const id = (n: number) => n.toString(16).padStart(64, "0");

/** @internal The session has handled two messages, and its receipt for the second was lost. The one that took its mail over has left
 * without handling the third, and the session's record has no room for the gap of that move. */
async function handedOnAndFull(): Promise<Bench> {
  const bench = new Bench();
  const before = bench.session();
  await bench.run(100);
  bench.store(1);
  await bench.run(1_000);
  bench.service.plan("receipt", { request: "lost" });
  bench.store(2);
  await bench.run(1_000);
  await before.close(0);
  bench.store(3);
  await bench.run(AWAY_MS);

  bench.hold = "session";
  const opening = bench.opening(sessionNo(1));
  const start = { ...opening.start, replaced: [{ session: SESSION }] };
  const next = openSessionMail({ ...opening, start });
  await bench.run(5_000);
  await next.close(0);
  await bench.run(AWAY_MS);
  bench.hold = undefined;
  for (let n = 0; n < 32; n++) bench.service.noteGap(SESSION, { kind: "went_back" });
  bench.seen.length = 0;
  return bench;
}

test("GP2: a start whose gap finds no room makes room first, also where the host puts one off, and the mail comes then", async () => {
  const bench = await handedOnAndFull();
  const from = bench.clock.now();
  const opening = bench.opening();
  const { give } = opening.host;
  const gaps: string[] = [];
  const placesThen: bigint[] = [];
  const host = {
    ...opening.host,
    give: (item: RoleGiven | SessionGiven) => {
      if (item.kind !== "gap" || "role" in item) return give(item);
      gaps.push(item.gap.gap_id);
      placesThen.push(bench.service.place(SESSION).seq);
      item.answer(gaps.length === 1 ? "not-now" : "handled");
    },
  };
  const start = { ...opening.start, isNew: false, handledBefore: [id(2)] };
  const mail = openSessionMail({ ...opening, host, start });
  const calls = (verb: "list" | "mail" | "receipt") =>
    bench.calls(verb).filter(({ at }) => at >= from);
  await bench.run(60_000);

  const receipts = calls("receipt").map(({ at, request }) => ({
    at,
    ...decodeSessionReceiptRequest(request.body),
  }));
  const firstPageAt = calls("mail").at(-1)?.at ?? 0;
  const forRoom = receipts.filter(({ at }) => at < firstPageAt);
  expect(forRoom.map(({ places, handled }) => [places.size, handled])).toEqual([
    [0, null],
    [0, null],
  ]);
  expect(new Set(forRoom.flatMap((one) => one.gaps.map(({ gap_id }) => gap_id))).size).toBe(32);
  expect(new Set(gaps).size).toBe(33);
  expect(gaps.filter((gap) => gap === gaps[0])).toHaveLength(2);
  expect(new Set(placesThen)).toEqual(new Set([1n]));

  expect(bench.seen).toEqual(["m3"]);
  expect(bench.service.place(SESSION).seq).toBe(3n);
  expect(bench.service.gaps(SESSION)).toEqual([]);
  expect(calls("list").length).toBeLessThanOrEqual(8);
  expect(calls("mail").length).toBeLessThanOrEqual(3);
  await mail.close(0);
});
