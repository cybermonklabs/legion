import { describe, expect, test } from "bun:test";
import {
  decodeSessionListRequest,
  decodeSessionReceiptRequest,
  decodeSessionRefuseRequest,
} from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import { SESSION as A, rightsTo } from "../../test/native/hub-bench";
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
const D = sessionNo(3);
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

/** C takes the place of these sessions. */
function inPlaceOf(bench: Bench, ...sessions: readonly string[]) {
  const opening = bench.opening(C);
  const replaced = sessions.map((session) => ({ session }));
  return openSessionMail({ ...opening, start: { ...opening.start, replaced } });
}

/** C takes the place of A, which has no program any more. */
const inPlaceOfA = (bench: Bench) => inPlaceOf(bench, A);

/** The host leaves these open, and handles all else. */
function leavesOpen(bench: Bench, ...open: readonly string[]): void {
  bench.onGive = () => {
    bench.hold = open.includes(bench.seen.at(-1) ?? "") ? "session" : undefined;
  };
}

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
  expect(lastPlaces(bench).get(A)?.seq).toBe(21n);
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
    [[{ session: E }], [late]],
    [[{ session: E }], [{ answer: { lateBy: 500 } }]],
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

test.each([
  ["the newest first", [A, E]],
  ["the oldest first", [E, A]],
] as const)(
  "SU20: a message in the mailboxes of two replaced sessions comes, whatever was handled behind one of its copies: %s",
  async (_, sessions) => {
    const bench = new Bench();
    for (const session of sessions) bench.service.predecessor(session, "ended", RIGHTS);
    for (let n = 1; n <= 17; n++) bench.store(n);
    bench.service.store(E, { id: id(1), body: envelopeText("m1"), project: "ACME" });
    const opening = bench.opening(C);
    const handledBefore = Array.from({ length: 16 }, (_, n) => id(n + 2));
    const replaced = sessions.map((session) => ({ session }));
    const start = { ...opening.start, replaced, handledBefore };
    const mail = openSessionMail({ ...opening, start });
    await bench.run(1_000);
    storeAtC(bench, 18);
    await bench.run(10_000);
    expect(bench.seen).toEqual(["m1", "m18"]);
    expect(lastPlaces(bench).get(A)?.seq).toBe(17n);
    await mail.close(0);
  }
);

test("a replaced session that runs again hears maybe of each event up to the last that its reader has finished in another mailbox", async () => {
  const bench = new Bench();
  for (const session of [E, A]) bench.service.predecessor(session, "ended", RIGHTS);
  bench.store(1);
  for (let n = 2; n <= 24; n++)
    bench.service.storeForAll([E, A], { id: id(n), body: envelopeText(`m${n}`), project: "ACME" });
  bench.hold = "session";
  const reader = bench.opening(C);
  const replaced = [{ session: E }, { session: A }];
  const mail = openSessionMail({ ...reader, start: { ...reader.start, replaced } });
  await bench.run(1_000);
  for (const text of texts(2, 9)) bench.answer(text, "handled");
  await bench.run(1_000);
  expect(new Set(bench.seen)).toEqual(new Set(texts(1, 24)));

  const words: (readonly [string, string | undefined])[] = [];
  const back = bench.opening(A);
  const again = openSessionMail({
    ...back,
    start: { ...back.start, isNew: false },
    host: {
      ...back.host,
      give: (item) => {
        if (item.kind === "message" && !("role" in item))
          words.push([item.envelope.payload_summary, item.handledElsewhere]);
        item.answer("handled");
      },
    },
  });
  await bench.run(10 * 60_000);
  expect(words).toEqual([
    ...texts(1, 9).map((text) => [text, "maybe"] as const),
    ...texts(10, 24).map((text) => [text, undefined] as const),
  ]);
  await again.close(0);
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

  test("RD7: and one that the host has put off comes from memory where that page hides it", async () => {
    const bench = new Bench();
    bench.service.predecessor(A, "ended", RIGHTS);
    bench.store(2);
    bench.hold = "session";
    const mail = inPlaceOfA(bench);
    await bench.run(250);
    for (const n of [2, 3, 4]) storeAtC(bench, n);
    await bench.run(87_500);
    expect(bench.seen).toEqual(["m2", "m3", "m4"]);
    bench.answer("m2", "not-now");
    bench.answer("m3", "not-now");
    bench.answer("m4", "handled");
    await bench.run(100);
    bench.service.hide(C, 3n, true);
    bench.service.predecessor(A, "live", RIGHTS);
    await bench.run(12_000);
    expect(bench.seen).toEqual(["m2", "m3", "m4", "m2", "m3"]);
    bench.answer("m2", "handled");
    await bench.run(60_000);
    expect(bench.service.place(C).seq).toBe(2n);
    bench.answer("m3", "handled");
    await bench.run(1_000);
    expect(bench.service.place(C).seq).toBe(4n);
    await mail.close(0);
  });

  const endings: Readonly<Record<string, (bench: Bench) => Promise<void> | void>> = {
    "handles it": (bench) => bench.answer("m1", "handled"),
    "refuses it": (bench) => bench.answer("m1", "never"),
    "cannot read it": (bench) => bench.answer("unreadable", "handled"),
    "puts it off, and handles it later": async (bench) => {
      bench.answer("m1", "not-now");
      await bench.run(130_000);
      bench.answer("m1", "handled");
    },
    "refuses it after the loss of its project": async (bench) => {
      bench.rights(["ACME"]);
      await bench.run(60_000);
      bench.answer("m1", "never");
    },
    "refuses it after that session has gone again": async (bench) => {
      bench.service.predecessor(A, "ended", rightsTo("ACME", "SIDE"));
      await bench.run(15 * 60_000);
      bench.answer("m1", "never");
    },
  };
  const places = [
    { where: "another replaced session's mailbox", session: E },
    { where: "the own mailbox", session: C },
  ];
  const ends = Object.keys(endings).flatMap((how) => places.map((place) => ({ how, ...place })));

  test.each(ends)(
    "SU3: where its session runs again, the host $how, and it lies in $where too",
    async ({ how, session }) => {
      const rights = rightsTo("ACME", "SIDE");
      const bench = new Bench();
      bench.rights(["ACME", "SIDE"]);
      leavesOpen(bench, "m1", "unreadable");
      const store = (at: string, n: number) =>
        bench.service.store(at, {
          id: id(n),
          body: envelopeText(`m${n}`),
          project: n === 1 ? "SIDE" : "ACME",
          ...(n === 1 && how === "cannot read it" ? { kind: "unreadable" } : {}),
        });
      const storeAll = () => {
        for (let n = 1; n <= 41; n++) store(session, n);
      };
      for (const one of [A, E]) bench.service.predecessor(one, "ended", rights);
      store(A, 1);
      if (session === E) storeAll();
      const mail = inPlaceOf(bench, A, E);
      await bench.run(1_000);
      if (session === C) storeAll();
      await bench.run(1_000);
      bench.service.predecessor(A, "live", rights);
      await bench.run(130_000);
      await endings[how]?.(bench);
      await bench.run(130_000);
      expect(bench.seen.filter((text) => text !== "m1" && text !== "unreadable")).toEqual(
        texts(2, 41)
      );
      expect(lastPlaces(bench).get(session)?.seq).toBe(42n);
      await mail.close(0);
    }
  );

  test("SU3: where its session is named again between two refusals, both go for the other copies", async () => {
    const bench = new Bench();
    for (const session of [A, E]) bench.service.predecessor(session, "ended", RIGHTS);
    for (const n of [1, 2]) {
      bench.store(n);
      bench.service.copyAgain(E, id(n));
    }
    for (let n = 3; n <= 24; n++)
      bench.service.store(E, { id: id(n), body: envelopeText(`m${n}`), project: "ACME" });
    leavesOpen(bench, "m1", "m2");
    const mail = inPlaceOf(bench, A, E);
    await bench.run(2_000);
    bench.service.predecessor(A, "live", RIGHTS);
    await bench.run(130_000);
    bench.service.predecessor(A, "ended", RIGHTS);
    await bench.run(300_000);
    bench.answer("m1", "never");
    await bench.run(200);
    bench.answer("m2", "never");
    await bench.run(600_000);
    expect(bench.seen).toEqual(texts(1, 24));
    await mail.close(0);
  });

  test("SU3: a refusal goes under no number that only a page before the connection has shown", async () => {
    const bench = new Bench();
    for (const session of [A, E, C]) bench.service.predecessor(session, "ended", RIGHTS);
    bench.store(1);
    for (const session of [E, C]) bench.service.copyAgain(session, id(1));
    for (const n of [2, 3])
      bench.service.store(E, { id: id(n), body: envelopeText(`m${n}`), project: "ACME" });
    leavesOpen(bench, "m1");
    const mail = inPlaceOf(bench, A, E);
    await bench.run(2_000);
    bench.service.predecessor(A, "live", RIGHTS);
    await bench.run(110_000);
    bench.break();
    await bench.run(1_000);
    bench.service.hold(4n, 30_000);
    bench.comeBack(C);
    await bench.run(1_200);
    bench.answer("m1", "never");
    await bench.run(1_200);
    const refused = bench
      .calls("refuse")
      .map(({ request }) => decodeSessionRefuseRequest(request.body).session);
    expect(refused).toEqual([E]);
    await mail.close(0);
  });

  test("SU3: a refusal keeps the wait that the service named, also for a copy in another mailbox", async () => {
    const bench = new Bench();
    for (const session of [A, E, D]) bench.service.predecessor(session, "ended", RIGHTS);
    bench.store(1);
    for (const session of [E, D]) bench.service.copyAgain(session, id(1));
    bench.hold = "session";
    const mail = inPlaceOf(bench, A, E, D);
    await bench.run(3_000);
    bench.service.predecessor(A, "live", RIGHTS);
    await bench.run(175_000);
    bench.service.settings.unavailable = 5_000;
    bench.answer("m1", "never");
    await bench.run(500);
    delete bench.service.settings.unavailable;
    bench.service.predecessor(E, "live", RIGHTS);
    await bench.run(10_000);
    const [first = 0, second = 0, ...more] = bench.calls("refuse").map(({ at }) => at);
    expect(second - first).toBeGreaterThanOrEqual(5_000);
    expect(more).toEqual([]);
    await mail.close(0);
  });

  test("a refusal from a break of the connection still goes where the session ends then", async () => {
    const bench = new Bench();
    bench.service.predecessor(A, "ended", RIGHTS);
    bench.store(1);
    bench.hold = "session";
    const mail = inPlaceOfA(bench);
    await bench.run(2_000);
    bench.break();
    await bench.run(500);
    bench.answer("m1", "never");
    const end = mail.close(20_000);
    bench.comeBack();
    await bench.run(20_000);
    await end;
    expect(bench.calls("refuse")).toHaveLength(1);
  });

  test("SU3: where the host refuses it once its session runs again, and it lies nowhere else, it comes no more", async () => {
    const bench = new Bench();
    bench.service.predecessor(A, "ended", RIGHTS);
    bench.store(1);
    bench.hold = "session";
    const mail = inPlaceOfA(bench);
    await bench.run(1_000);
    bench.service.predecessor(A, "live", RIGHTS);
    await bench.run(130_000);
    bench.answer("m1", "never");
    await bench.run(60_000);
    expect(bench.calls("refuse")).toEqual([]);
    bench.service.predecessor(A, "ended", RIGHTS);
    await bench.run(10 * 60_000);
    expect(bench.seen).toEqual(["m1"]);
    expect(bench.calls("refuse")).toHaveLength(1);
    expect(lastPlaces(bench).get(A)?.seq).toBe(1n);
    await mail.close(0);
  });

  test.each([
    { word: "not-now", shown: ["m1", "m1"], refusals: 0 },
    { word: "never", shown: ["m1"], refusals: 1 },
  ] as const)(
    "LV12: where the host says $word to it after a restore of the mailboxes",
    async ({ word, shown, refusals }) => {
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
    }
  );
});
