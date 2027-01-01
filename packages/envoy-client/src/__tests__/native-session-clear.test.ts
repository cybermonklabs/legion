import { expect, test } from "bun:test";
import {
  decodeSessionListRequest,
  decodeSessionReceiptRequest,
} from "@legion/contracts/envoy-native";
import { SESSION as A } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { clear, type NextStore } from "../../test/native/readme-clear";
import { sessionNo } from "../../test/native/session-mail/words";
import type {
  ReplacedSession,
  RoleGiven,
  SessionGiven,
  SessionMailOptions,
  SessionNews,
} from "../native/host";
import { openSessionMail } from "../native/mail-open";

const C = sessionNo(1);
const E = sessionNo(2);
const none = new Uint8Array();
const id = (n: number) => n.toString(16).padStart(64, "0");

/** The record of a new session, which has read nothing and follows nothing. */
class Disk implements NextStore {
  readonly news: SessionNews[] = [];
  readonly #handled = new Set<string>();
  #replaced: readonly ReplacedSession[] = [];

  constructor(readonly startedAt: number) {}

  start() {
    const replaced = this.#replaced;
    return { changes: [], listConfirmedAt: this.startedAt, isNew: true, replaced };
  }

  isHandled(one: string) {
    return this.#handled.has(one);
  }

  async handled(one: string) {
    this.#handled.add(one);
  }

  async save(news: SessionNews) {
    this.news.push(news);
    this.#replaced = news.replaced ?? this.#replaced;
  }

  async topics() {
    return [];
  }

  async replaces(session: string) {
    this.#replaced = [{ session }, ...this.#replaced];
  }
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
  const store = new Disk(bench.startedAt);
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
  expect(store.news.flatMap(({ replaced = [] }) => replaced)).toEqual([
    { session: A, answer: "taken" },
  ]);
  const receipt = decodeSessionReceiptRequest(bench.calls("receipt").at(-1)?.request.body ?? none);
  expect(receipt.places.get(A)?.seq).toBe(21n);
  await (await after).close(0);
});

test("SU7: an id that was handled goes through a session that is replaced before the old one has ended", async () => {
  const bench = new Bench();
  const before = bench.session();
  await bench.run(100);
  bench.hold = "session";
  for (const n of [1, 2]) bench.store(n);
  await bench.run(100);
  bench.answer("m2", "handled");
  await bench.run(100);

  const shown: string[] = [];
  const show = (by: string) => async (text: string) => void shown.push(`${by} ${text}`);
  bench.service.plan("list", ...Array(5).fill({ answer: "lost" }));
  const stop = () =>
    new Promise<void>((stopped) => {
      bench.clock.setTimer(4_000, () => {
        bench.answer("m1", "not-now");
        stopped();
      });
    });
  const old = { session: A, mail: before, stop };
  const second = await clear(old, bench.opening(C), new Disk(bench.startedAt), show("C"));
  await bench.run(100);
  const third = new Disk(bench.startedAt);
  await third.replaces(A);
  const next = { session: C, mail: second, stop: async () => {} };
  const last = await clear(next, bench.opening(E), third, show("E"));
  await bench.run(15_000);
  expect(shown).toEqual(["E m1"]);
  expect(bench.logs.filter((line) => line.includes("handledBefore"))).toEqual([]);
  await last.close(0);
});

test("SU6: a program that starts after a restore of the session records gets the mail of names with an answer, however its first calls cross", async () => {
  const late = { request: { lateBy: 500 } };
  for (const [others, heartbeats] of [
    [[], []],
    [[{ session: E }], []],
    [[], [late]],
  ] as const) {
    const bench = new Bench();
    bench.start();
    await bench.run(100);
    const { records } = bench.service.moment();
    bench.hold = "session";
    bench.store(1);
    await bench.run(100);
    bench.mail.crash();
    bench.hold = undefined;

    const opened = (start: Partial<SessionMailOptions>) => {
      const opening = bench.opening(C);
      return openSessionMail({ ...opening, start: { ...opening.start, ...start } });
    };
    const first = opened({ replaced: [{ session: A }] });
    await bench.run(100);
    const closed = first.close(1_000);
    await bench.run(1_000);
    await closed;
    const saved = bench.news.filter(({ replaced }) => replaced !== undefined).at(-1);
    expect(saved?.replaced).toEqual([{ session: A, answer: "later" }]);

    bench.service.restore({ records }, { records: "records-2" });
    bench.service.plan("heartbeat", ...heartbeats);
    const after = opened({
      isNew: false,
      replaced: [...others, ...(saved?.replaced ?? [])],
      ...(saved?.list === undefined ? {} : { savedList: saved.list }),
    });
    bench.seen.length = 0;
    await bench.run(8 * 60_000);
    expect(bench.seen.filter((text) => text !== "gap")).toEqual(["m1"]);
    await after.close(0);
  }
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
