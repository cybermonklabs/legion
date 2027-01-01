import { expect, test } from "bun:test";
import {
  decodeSessionListRequest,
  decodeSessionReceiptRequest,
} from "@legion/contracts/envoy-native";
import { SESSION as A } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { clear, type NextStore } from "../../test/native/readme-clear";
import { sessionNo } from "../../test/native/session-mail/words";
import type { ReplacedSession, RoleGiven, SessionGiven, SessionNews } from "../native/host";
import { openSessionMail } from "../native/mail-open";

const C = sessionNo(1);
const none = new Uint8Array();
const id = (n: number) => n.toString(16).padStart(64, "0");

/** The record of a new session, which has read nothing and follows nothing. */
function storeOf(bench: Bench) {
  const handled: string[] = [];
  const news: SessionNews[] = [];
  let replaced: readonly ReplacedSession[] = [];
  const store: NextStore = {
    start: () => ({ changes: [], listConfirmedAt: bench.startedAt, isNew: true, replaced }),
    isHandled: (one) => handled.includes(one),
    handled: async (one) => void handled.push(one),
    save: async (one) => {
      news.push(one);
      if (one.replaced !== undefined) replaced = one.replaced;
    },
    topics: async () => [],
    replaces: async (session) => {
      replaced = [{ session }, ...replaced];
    },
  };
  return { store, news, handled };
}

test("SU7: at /clear the next session shows each unread message once and in order, and none that was handled", async () => {
  const bench = new Bench();
  const before = bench.session();
  await bench.run(100);
  bench.hold = "session";
  bench.service.plan("receipt", { answer: "lost" });
  for (let n = 1; n <= 21; n++) bench.store(n);
  await bench.run(100);
  bench.answer("m1", "handled");
  await bench.run(100);
  expect(bench.seen).toHaveLength(17);

  const shown: string[] = [];
  const { store, news } = storeOf(bench);
  const old = {
    session: A,
    mail: before,
    stop: async () => {
      for (const text of [...bench.open.keys()]) bench.answer(text, "not-now");
    },
  };
  const from = bench.clock.now();
  const after = clear(old, bench.opening(C), store, async (text) => void shown.push(text));
  await bench.run(10_000);
  expect(shown).toEqual(Array.from({ length: 20 }, (_, n) => `m${n + 2}`));
  const lists = bench.calls("list").filter(({ at }) => at >= from);
  const first = lists.find(({ request }) => request.subject.includes(C));
  expect(decodeSessionListRequest(first?.request.body ?? none)).toMatchObject({
    replaces: [A],
  });
  expect((first?.at ?? Infinity) - from).toBeLessThanOrEqual(5_000);
  expect(news.flatMap(({ replaced = [] }) => replaced)).toEqual([{ session: A, answer: "taken" }]);
  const receipt = decodeSessionReceiptRequest(bench.calls("receipt").at(-1)?.request.body ?? none);
  expect(receipt.places.get(A)?.seq).toBe(21n);
  await (await after).close(0);
});

test("SU17: after a crash at /clear the next session gets the mail once the old one counts as gone", async () => {
  const bench = new Bench();
  bench.start();
  await bench.run(100);
  bench.hold = "session";
  bench.service.plan("receipt", { request: "lost" });
  for (let n = 1; n <= 3; n++) bench.store(n);
  await bench.run(100);
  bench.answer("m1", "handled");
  await bench.run(10);
  bench.mail.crash();

  bench.seen.length = 0;
  bench.news.length = 0;
  const items: (RoleGiven | SessionGiven)[] = [];
  const opening = bench.opening(C);
  const { give } = opening.host;
  const after = openSessionMail({
    ...opening,
    start: { ...opening.start, replaced: [{ session: A }] },
    host: {
      ...opening.host,
      give: (item) => {
        items.push(item);
        return give(item);
      },
    },
  });
  await bench.run(8 * 60_000);
  expect(bench.news.flatMap(({ replaced = [] }) => replaced)).toEqual([
    { session: A, answer: "later" },
  ]);
  expect(bench.seen).toEqual(["m1", "m2", "m3"]);
  expect(items.map((item) => "from" in item && item.from)).toEqual([A, A, A]);
  await after.close(0);
});

test("rule 19: the end of a replaced session waits for no open call, and its ids reach the next one", async () => {
  const bench = new Bench();
  const before = bench.session();
  await bench.run(100);
  bench.hold = "session";
  for (let n = 1; n <= 3; n++) bench.store(n);
  await bench.run(100);
  bench.answer("m2", "handled");
  await bench.run(100);
  const from = bench.clock.now();
  const ended = before.end(5_000, "replaced").then((end) => ({ ...end, at: bench.clock.now() }));
  await bench.run(5_000);
  expect(await ended).toMatchObject({ handled: [id(2)] });
  expect((await ended).at - from).toBeLessThan(1_000);
});
