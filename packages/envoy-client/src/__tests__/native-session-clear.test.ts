import { describe, expect, test } from "bun:test";
import {
  decodeSessionListRequest,
  decodeSessionReceiptRequest,
} from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import { SESSION as A, rightsTo } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { clear, type NextStore } from "../../test/native/readme-clear";
import { sessionNo } from "../../test/native/session-mail/words";
import type { ReplacedSession, RoleGiven, SessionGiven, SessionNews } from "../native/host";
import { openSessionMail } from "../native/mail-open";

const C = sessionNo(1);
const none = new Uint8Array();
const RIGHTS = rightsTo("ACME");
const id = (n: number) => n.toString(16).padStart(64, "0");
const texts = (from: number, to: number) =>
  Array.from({ length: to - from + 1 }, (_, n) => `m${from + n}`);

/** The same message as `bench.store(n)`, in the mailbox of C. */
const storeAtC = (bench: Bench, n: number) =>
  bench.service.store(C, { id: id(n), body: envelopeText(`m${n}`), project: "ACME" });

const lastPlaces = (bench: Bench) =>
  decodeSessionReceiptRequest(bench.calls("receipt").at(-1)?.request.body ?? none).places;

/** C takes the place of A, which has no program any more. */
function inPlaceOfA(bench: Bench) {
  const opening = bench.opening(C);
  return openSessionMail({
    ...opening,
    start: { ...opening.start, replaced: [{ session: A }] },
  });
}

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
  expect(lastPlaces(bench).get(A)?.seq).toBe(21n);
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

test("SU28: after a reconnect all mail comes, where that of the replaced session fills the first page", async () => {
  const bench = new Bench();
  bench.service.predecessor(A, "suspended", RIGHTS);
  for (let n = 1; n <= 150; n++) bench.store(n);
  const mail = inPlaceOfA(bench);
  await bench.run(1_000);
  expect(bench.calls("receipt")).toHaveLength(1);
  bench.break();
  bench.service.predecessor(A, "gone", RIGHTS);
  bench.comeBack(C);
  await bench.run(5 * 60_000);
  expect(lastPlaces(bench).get(A)?.seq).toBe(150n);
  storeAtC(bench, 151);
  await bench.run(1_000);
  expect(bench.seen).toEqual(texts(1, 151));
  expect(bench.service.left(C)).toEqual([]);
  await mail.close(0);
});

test("SU20: finished messages that no receipt covers hold up no read after a reconnect", async () => {
  const bench = new Bench();
  bench.service.predecessor(A, "ended", RIGHTS);
  for (let n = 1; n <= 20; n++) bench.store(n);
  bench.hold = "session";
  const mail = inPlaceOfA(bench);
  await bench.run(1_000);
  bench.break();
  bench.hold = undefined;
  for (const text of texts(1, 16)) bench.answer(text, "handled");
  await bench.run(10);
  bench.service.hold(1n, 1_000);
  bench.comeBack(C);
  await bench.run(5_000);
  bench.service.hold(1n);
  await bench.run(5 * 60_000);
  expect(bench.seen).toEqual(texts(1, 20));
  expect(lastPlaces(bench).get(A)?.seq).toBe(20n);
  await mail.close(0);
});

describe("a message that nobody holds any more is read again", () => {
  test("SU3: where it waited in the mailbox of a session that runs again, and lies in the own one too", async () => {
    const bench = new Bench();
    bench.service.predecessor(A, "ended", RIGHTS);
    for (let n = 1; n <= 17; n++) bench.store(n);
    bench.hold = "session";
    const mail = inPlaceOfA(bench);
    await bench.run(1_000);
    bench.break();
    storeAtC(bench, 17);
    storeAtC(bench, 18);
    bench.comeBack(C);
    await bench.run(10_000);
    const reads = bench.calls("mail").length;
    bench.service.predecessor(A, "live", RIGHTS);
    await bench.run(130_000);
    expect(bench.calls("mail")).toHaveLength(reads + 1);
    expect(bench.seen).toEqual(texts(1, 16));
    for (const text of texts(1, 16)) bench.answer(text, "handled");
    await bench.run(1_000);
    expect(bench.seen).toEqual(texts(1, 18));
    for (const text of texts(17, 18)) bench.answer(text, "handled");
    await bench.run(1_000);
    expect(bench.service.left(C)).toEqual([]);
    await mail.close(0);
  });

  test.each([
    { word: "not-now", shown: ["m1", "m1"], refusals: 0 },
    { word: "never", shown: ["m1"], refusals: 1 },
  ] as const)("LV12: where the host says $word to it after a restore of the mailboxes", async ({
    word,
    shown,
    refusals,
  }) => {
    const bench = new Bench();
    bench.service.predecessor(A, "ended", RIGHTS);
    bench.store(1);
    bench.hold = "session";
    const mail = inPlaceOfA(bench);
    await bench.run(1_000);
    bench.hold = undefined;
    const { mailboxes } = bench.service.moment();
    bench.service.restore({ mailboxes }, { mailboxes: "m-restored" });
    await bench.run(130_000);
    bench.answer("m1", word);
    await bench.run(60_000);
    expect(bench.seen.filter((text) => text !== "gap")).toEqual([...shown]);
    expect(bench.calls("refuse")).toHaveLength(refusals);
    expect(lastPlaces(bench).get(A)?.seq).toBe(1n);
    await mail.close(0);
  });
});
