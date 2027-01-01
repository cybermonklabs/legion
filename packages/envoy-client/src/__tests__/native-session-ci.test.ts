import { describe, expect, test } from "bun:test";
import {
  decodeSessionReadOneAnswer,
  decodeSessionReadOneRequest,
  decodeSessionReceiptRequest,
  decodeSessionRefuseRequest,
  encodeSessionReadOneRequest,
  type SessionReadOneRequest,
} from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import { SESSION as A, rightsTo } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { Program } from "../../test/native/session-mail/bench";
import type { Fault } from "../../test/native/session-mail/types";
import { sessionNo } from "../../test/native/session-mail/words";
import type { HostWord, SessionGiven, SessionMailOptions } from "../native/host";
import { openSessionMail } from "../native/mail-open";
import type { SessionMail } from "../native/mail-options";

const C = sessionNo(1);
const SUBJECT = "notifications.github.acme.widgets.ci.status.failure";
const COMMIT = "6113728f27ae82c7b1a177c8d03f9e96e0adf246";
const REFERENCE = {
  repository: { full_name: "acme/widgets" },
  head_sha: COMMIT,
  kind: "status",
  context: "unit",
};
const id = (n: number) => n.toString(16).padStart(64, "0");
const numberOf = (message_id: string) => Number(BigInt(`0x${message_id}`));
const upTo = (last: number) => Array.from({ length: last }, (_, n) => n + 1);

const envelope = (summary: string, source: string, more = {}) =>
  JSON.stringify({ ...JSON.parse(envelopeText(summary, source)), topic: SUBJECT, ...more });

interface CiEvent {
  readonly session?: string;
  /** What the reference says. */
  readonly payload?: object;
  /** The event itself, or that its store has it no more. */
  readonly event?: string | "ended";
}

/** The event `n` comes: its text goes into its store, and its reference into the mailbox. */
function storeCi(bench: Bench, n: number, of: CiEvent = {}): void {
  const { session = A, payload = REFERENCE, event = envelope(`ci${n}`, "github") } = of;
  bench.service.store(session, {
    id: id(n),
    project: "",
    publisher: "legion-daemon",
    origin_subject: SUBJECT,
    body: envelope("CI copy reference", "envoy", { payload: JSON.stringify(payload) }),
    ...(event === "ended" ? {} : { event }),
  });
}

/** An answer to a read of one message, as a later release or a service with a fault writes it. */
const says = (result: object): Fault => ({
  answer: { raw: JSON.stringify({ request_id: "$request_id", result }) },
});
const NOT_FOR_YOU = says({ status: "not_for_you" });

function shownAs(item: SessionGiven): string {
  if (item.kind === "message") {
    const { ciWithoutText, envelope: read, mail } = item;
    if (ciWithoutText === undefined) return read.payload_summary;
    return `ci${numberOf(mail.message_id)} ${ciWithoutText.reason}`;
  }
  return item.kind === "unreadable" ? `unreadable ${numberOf(item.messageId)}` : item.kind;
}

/** One program of a session, and what its host is given. */
class Reader {
  readonly given: { readonly at: number; readonly what: string; readonly item: SessionGiven }[] =
    [];
  readonly mail: SessionMail;
  /** What the host leaves open. */
  isHeld: (what: string) => boolean = () => false;
  readonly #open = new Map<string, (word: HostWord) => void>();

  constructor(
    readonly bench: Bench,
    { session = A, ...start }: Partial<SessionMailOptions> & { readonly session?: string } = {}
  ) {
    const opening = bench.opening(session);
    this.mail = openSessionMail({
      ...opening,
      start: { ...opening.start, ...start },
      host: {
        ...opening.host,
        give: (item) => {
          if ("role" in item) return;
          const what = shownAs(item);
          this.given.push({ at: bench.clock.now(), what, item });
          const answer = (word: HostWord) => item.answer(word as "handled");
          if (this.isHeld(what)) this.#open.set(what, answer);
          else answer("handled");
        },
      },
    });
  }

  get shown(): readonly string[] {
    return this.given.map(({ what }) => what);
  }

  answer(what: string, word: HostWord): void {
    const answer = this.#open.get(what);
    if (answer === undefined) throw new Error(`no open ${what}`);
    this.#open.delete(what);
    answer(word);
  }
}

/** The receipts that move the place of A. */
const receipts = (bench: Bench) =>
  bench.calls("receipt").flatMap(({ request }) => {
    const { handled, places } = decodeSessionReceiptRequest(request.body);
    const place = Number(places.get(A)?.seq ?? 0n);
    if (place === 0) return [];
    return [{ place, handled: handled === null ? null : numberOf(handled.message_id) }];
  });

/** How long the host waited for the first item since the first lookup. */
const firstWait = ({ bench, given }: Reader): number =>
  (given[0]?.at ?? Infinity) - (bench.calls("read")[0]?.at ?? 0);

const lastHandled = (bench: Bench) =>
  bench.notices.flatMap((notice) =>
    notice.kind === "last-handled" ? [numberOf(notice.messageId)] : []
  );

/** Breaks the connection, and brings it back after `ms`. */
async function breaks(bench: Bench, ms: number): Promise<void> {
  bench.break();
  await bench.run(ms);
  bench.comeBack();
}

test("CI1: a store that is silent for ten minutes holds up other mail for 30 seconds once, and then for five seconds a minute at most", async () => {
  const bench = new Bench();
  const reader = new Reader(bench);
  await bench.run(100);
  bench.service.settings.isCiStoreSilent = true;
  const storedAt: number[] = [];
  for (let n = 1; n <= 80; n += 2) {
    const at = bench.clock.now();
    storedAt.push(at, at);
    storeCi(bench, n);
    bench.store(n + 1);
    if (n === 1 || n === 41) {
      await bench.run(2_000);
      await breaks(bench, 1_000);
    }
    await bench.run(at + 15_000 - bench.clock.now());
  }
  await bench.run(1_000);

  expect(reader.shown).toEqual(upTo(80).map((n) => (n % 2 === 1 ? `ci${n} unavailable` : `m${n}`)));
  expect(reader.given[0]?.item).toMatchObject({
    ciWithoutText: {
      reason: "unavailable",
      kind: "status",
      action: "failure",
      repository: "acme/widgets",
      commit: COMMIT,
      check: "unit",
    },
    envelope: { source: "envoy" },
  });
  expect(firstWait(reader)).toBeWithin(29_900, 30_001);
  const held = reader.given.filter(
    ({ at }, n) => n >= 4 && n % 2 === 0 && at - (storedAt[n] ?? 0) > 1_000
  );
  expect(held).toHaveLength(9);
  const waits = reader.given.slice(4).map(({ at }, n) => at - (storedAt[n + 4] ?? 0));
  expect(Math.max(...waits)).toBeWithin(5_000, 5_101);
  const apart = held.slice(1).map(({ at }, n) => at - (held[n]?.at ?? 0));
  expect(Math.min(...apart)).toBeGreaterThan(59_900);

  bench.service.settings.isCiStoreSilent = false;
  storeCi(bench, 81);
  await bench.run(6_000);
  expect(reader.shown.at(-1)).toMatch(/^ci81/);
  await bench.run(60_000);
  for (const n of [82, 83]) storeCi(bench, n);
  await bench.run(100);
  expect(reader.shown.slice(-2)).toEqual(["ci82", "ci83"]);
  await reader.mail.close(0);
});

describe("CI2: what became of a CI event", () => {
  test("each reason reaches the host, and an event that is not for this session reaches nobody", async () => {
    const bench = new Bench();
    bench.service.plan("read", {}, {}, says({ status: "moved" }), {}, NOT_FOR_YOU);
    const reader = new Reader(bench);
    reader.isHeld = () => true;
    await bench.run(100);
    storeCi(bench, 1, { event: envelope("x".repeat(1_000_000), "github") });
    storeCi(bench, 2, { event: "ended" });
    for (const n of [3, 4, 5]) storeCi(bench, n);
    await bench.run(1_000);
    const shown = ["ci1 too_large", "ci2 ended", "ci3 ended", "ci4"];
    expect(reader.shown).toEqual(shown);
    expect(bench.calls("read")).toHaveLength(5);
    expect(receipts(bench)).toEqual([]);
    const [whole] = reader.given.slice(-1);
    expect(whole?.item).toMatchObject({
      mail: { message_id: id(4), seq: 4n, publication_digest: id(4), origin_subject: SUBJECT },
      envelope: { source: "github", payload_summary: "ci4" },
    });
    expect(whole?.item).not.toHaveProperty("ciWithoutText");

    for (const what of shown) {
      reader.answer(what, "handled");
      await bench.run(100);
    }
    expect(receipts(bench)).toEqual([
      { place: 1, handled: 1 },
      { place: 2, handled: 2 },
      { place: 3, handled: 3 },
      { place: 5, handled: 4 },
    ]);
    await reader.mail.close(0);

    const next = new Reader(bench, { isNew: false });
    await bench.run(100);
    expect(lastHandled(bench)).toEqual([4]);
    expect(next.shown).toEqual([]);
    await next.mail.close(0);
  });

  test("where nothing else came, the receipt names nothing that the host has handled", async () => {
    const bench = new Bench();
    bench.service.plan("read", NOT_FOR_YOU);
    const reader = new Reader(bench);
    await bench.run(100);
    storeCi(bench, 1);
    await bench.run(100);
    expect(reader.shown).toEqual([]);
    expect(receipts(bench)).toEqual([{ place: 1, handled: null }]);
    await reader.mail.close(0);

    const next = new Reader(bench, { isNew: false });
    await bench.run(100);
    expect([next.shown, lastHandled(bench)]).toEqual([[], []]);
    await next.mail.close(0);
  });

  test("an event that is not for this session ends an outage", async () => {
    const bench = new Bench();
    bench.service.settings.isCiStoreSilent = true;
    const reader = new Reader(bench);
    await bench.run(100);
    storeCi(bench, 1);
    await bench.run(65_000);
    bench.service.settings.isCiStoreSilent = false;
    bench.service.plan("read", NOT_FOR_YOU);
    for (const n of [2, 3]) storeCi(bench, n);
    await bench.run(100);
    expect(reader.shown).toEqual(["ci1 unavailable", "ci3"]);
    await reader.mail.close(0);
  });
});

test("CI3: the end of a follow takes away no event whose reference waits", async () => {
  const bench = new Bench();
  const topic = "notifications.github.acme.widgets.ci.>";
  const reader = new Reader(bench, { changes: [{ id: "1", topic, kind: "follow" }] });
  await bench.run(100);
  const program = new Program(bench.service, bench.clock, "p2", rightsTo("ACME"), A);
  const byNumber = async (log_seq: bigint) => {
    const request: SessionReadOneRequest = { request_id: program.id(), log_id: "log-1", log_seq };
    const body = encodeSessionReadOneRequest(request);
    return decodeSessionReadOneAnswer(await program.ask("read", body));
  };
  bench.service.plan("read", { request: { lateBy: 5_000 } });
  for (const n of [1, 2]) storeCi(bench, n);
  await bench.run(100);
  const [first] = bench.service.entries(A);
  expect(await byNumber(first?.log_seq ?? 0n)).toMatchObject({ result: { status: "message" } });
  reader.mail.change([{ id: "2", topic, kind: "unfollow" }]);
  await bench.run(1_000);
  expect(bench.service.list(A)?.topics).toEqual([]);
  expect(reader.shown).toEqual([]);
  await bench.run(5_000);
  expect(reader.shown).toEqual(["ci1", "ci2"]);
  expect(await byNumber(first?.log_seq ?? 0n)).toMatchObject({ result: { status: "not_for_you" } });
  await reader.mail.close(0);
});

test("CI4: while the text of a live reference is on its way, no read goes and no later message passes it", async () => {
  const bench = new Bench();
  const reader = new Reader(bench);
  await bench.run(100);
  const reads = bench.calls("mail").length;
  bench.service.plan("read", { answer: { lateBy: 20_000 } });
  storeCi(bench, 1);
  for (const n of [2, 3]) {
    await bench.run(5_000);
    bench.store(n);
  }
  await bench.run(9_999);
  expect(reader.shown).toEqual([]);
  expect(bench.calls("mail")).toHaveLength(reads);
  await bench.run(1_000);
  expect(reader.shown).toEqual(["ci1", "m2", "m3"]);
  expect(firstWait(reader)).toBeWithin(20_000, 20_100);
  await reader.mail.close(0);
});

test("40 references with ordinary mail between them come in order, and one is looked up at a time", async () => {
  const bench = new Bench();
  const reader = new Reader(bench);
  await bench.run(100);
  for (let n = 1; n <= 80; n += 2) {
    storeCi(bench, n);
    bench.store(n + 1);
  }
  await bench.run(1_000);
  expect(reader.shown).toEqual(upTo(80).map((n) => (n % 2 === 1 ? `ci${n}` : `m${n}`)));
  expect(bench.calls("read")).toHaveLength(40);
  expect(receipts(bench).at(-1)).toEqual({ place: 80, handled: 80 });
  await reader.mail.close(0);
});

describe("while a lookup is out", () => {
  test("the connection drops: the reference comes again with a page, and is looked up again", async () => {
    const bench = new Bench();
    bench.service.plan("read", { answer: "lost" });
    const reader = new Reader(bench);
    await bench.run(100);
    storeCi(bench, 1);
    bench.store(2);
    await bench.run(1_000);
    await breaks(bench, 1_000);
    await bench.run(100);
    expect(reader.shown).toEqual(["ci1", "m2"]);
    await reader.mail.close(0);
  });

  test("the mailbox changes: nothing counts as handled, and the event comes from the new one", async () => {
    const bench = new Bench();
    bench.service.plan("read", { request: { lateBy: 1_000 } });
    const reader = new Reader(bench);
    await bench.run(100);
    storeCi(bench, 1);
    bench.store(2);
    await bench.run(500);
    const { mailboxes } = bench.service.moment();
    bench.service.restore({ mailboxes }, { mailboxes: "m-restored" });
    await bench.run(600);
    expect([reader.shown, receipts(bench)]).toEqual([["gap"], []]);
    await bench.run(5_000);
    expect(reader.shown).toEqual(["gap", "ci1", "m2"]);
    expect(receipts(bench).at(-1)).toEqual({ place: 2, handled: 2 });
    await reader.mail.close(0);
  });

  test("the session ends or its program stops: the next one gets the event, once", async () => {
    for (const how of ["end", "close"] as const) {
      const bench = new Bench();
      bench.service.plan("read", { answer: { lateBy: 500 } });
      const before = new Reader(bench);
      await bench.run(100);
      storeCi(bench, 1);
      bench.store(2);
      await bench.run(100);
      const ended = how === "end" ? before.mail.end(5_000, "replaced") : before.mail.close(5_000);
      await bench.run(5_000);
      expect(await ended).toEqual(how === "end" ? { handled: [] } : undefined);
      const next =
        how === "end"
          ? new Reader(bench, { session: C, replaced: [{ session: A }] })
          : new Reader(bench, { isNew: false });
      await bench.run(10_000);
      expect([before.shown, next.shown]).toEqual([[], ["ci1", "m2"]]);
      await next.mail.close(0);
    }
  });

  test("the replaced session in whose mailbox the reference lies runs again: the event is its own", async () => {
    const bench = new Bench();
    bench.service.predecessor(A, "ended", rightsTo("ACME"));
    for (let n = 1; n <= 16; n++) bench.store(n);
    storeCi(bench, 17);
    const reader = new Reader(bench, { session: C, replaced: [{ session: A }] });
    reader.isHeld = () => true;
    await bench.run(1_000);
    expect(bench.calls("read")).toEqual([]);
    bench.service.plan("read", { answer: { lateBy: 5_000 } });
    reader.answer("m1", "handled");
    await bench.run(1_000);
    expect(bench.calls("read")).toHaveLength(1);
    bench.service.predecessor(A, "live", rightsTo("ACME"));
    reader.answer("m2", "handled");
    await bench.run(1_000);
    storeCi(bench, 18, { session: C });
    await bench.run(10_000);
    expect(reader.shown).toEqual([...upTo(16).map((n) => `m${n}`), "ci18"]);
    await reader.mail.close(0);
  });
});

test("an event in the mailbox of a replaced session comes whole, with the name of that session", async () => {
  const bench = new Bench();
  bench.service.predecessor(A, "ended", rightsTo("ACME"));
  storeCi(bench, 1);
  storeCi(bench, 2, { event: "ended" });
  const reader = new Reader(bench, { session: C, replaced: [{ session: A }] });
  await bench.run(1_000);
  expect(reader.shown).toEqual(["ci1", "ci2 ended"]);
  for (const { item } of reader.given) expect(item).toMatchObject({ from: A });
  await reader.mail.close(0);
});

test("an event that the host puts off comes again without another lookup, unless only a page can bring it", async () => {
  const bench = new Bench();
  const reader = new Reader(bench);
  reader.isHeld = () => true;
  await bench.run(100);
  storeCi(bench, 1);
  await bench.run(100);
  reader.answer("ci1", "not-now");
  await bench.run(5_000);
  expect(reader.shown).toEqual(["ci1", "ci1"]);
  expect(bench.calls("read")).toHaveLength(1);
  await breaks(bench, 1_000);
  await bench.run(100);
  reader.answer("ci1", "not-now");
  await bench.run(5_100);
  expect(reader.shown).toEqual(["ci1", "ci1", "ci1"]);
  expect(bench.calls("read")).toHaveLength(2);
  await reader.mail.close(0);
});

test("an event that the host puts off keeps its text where the page of a new reading leaves it out", async () => {
  const bench = new Bench();
  const reader = new Reader(bench);
  reader.isHeld = () => true;
  await bench.run(100);
  bench.store(1);
  await bench.run(100);
  await breaks(bench, 500);
  await bench.run(3_000);
  storeCi(bench, 2);
  await bench.run(100);
  reader.answer("ci2", "not-now");
  reader.answer("m1", "not-now");
  bench.service.hide(A, 2n, true);
  await bench.run(6_000);
  expect(reader.shown).toEqual(["m1", "ci2", "m1", "ci2"]);
  expect(bench.calls("read")).toHaveLength(1);
  await reader.mail.close(0);
});

test("an event that comes twice is looked up and given once", async () => {
  const bench = new Bench();
  bench.service.predecessor(A, "ended", rightsTo("ACME"));
  storeCi(bench, 1);
  bench.service.plan("read", { answer: { lateBy: 2_000 } });
  bench.service.plan("mail", { answer: { lateBy: 1_000 } });
  const reader = new Reader(bench, { session: C, replaced: [{ session: A }] });
  await bench.run(500);
  for (const n of [1, 2]) storeCi(bench, n, { session: C });
  await bench.run(20_000);
  expect(reader.shown).toEqual(["ci1", "ci2"]);
  expect(bench.calls("read").length).toBeLessThanOrEqual(2);
  await reader.mail.close(0);
});

describe("an event of which a replaced session has a copy too", () => {
  const asked = (bench: Bench) =>
    bench
      .calls("read")
      .map(({ request }) => decodeSessionReadOneRequest(request.body).copy?.session);

  /** The session looks the replaced one's copy up, and has its own copies of these events: from the start, or from the time when the
   * lookup is out. */
  async function bothHaveIt(first: Fault, own: readonly number[], isFromStart = false) {
    const bench = new Bench();
    bench.service.predecessor(A, "ended", rightsTo("ACME"));
    const storeOwn = () => {
      for (const n of own) storeCi(bench, n, { session: C });
    };
    storeCi(bench, 1);
    if (isFromStart) {
      bench.service.predecessor(C, "gone", rightsTo("ACME"));
      storeOwn();
    }
    bench.service.plan("read", { ...first, request: { lateBy: 2_000 } });
    const reader = new Reader(bench, { session: C, replaced: [{ session: A }] });
    await bench.run(1_000);
    expect(asked(bench)).toEqual([A]);
    if (!isFromStart) storeOwn();
    return { bench, reader };
  }

  test.each([
    ["not_for_you", true, "ci1", [A, C]],
    ["not_for_you", false, "ci1", [A, C]],
    ["ended", true, "ci1", [A, C]],
    ["ended", false, "ci1 ended", [A]],
  ] as const)(
    "after `%s` the host hears of the session's own copy, which was there before the lookup: %p",
    async (status, isFromStart, shown, lookups) => {
      const { bench, reader } = await bothHaveIt(says({ status }), [1], isFromStart);
      await bench.run(20_000);
      expect(reader.shown).toEqual([shown]);
      expect(asked(bench)).toEqual([...lookups]);
      await reader.mail.close(0);
    }
  );

  test("the session's own copy comes only after `not_for_you`, and is new", async () => {
    const { bench, reader } = await bothHaveIt(NOT_FOR_YOU, []);
    await bench.run(5_000);
    expect(reader.shown).toEqual([]);
    storeCi(bench, 1, { session: C });
    await bench.run(20_000);
    expect(reader.shown).toEqual(["ci1"]);
    expect(asked(bench)).toEqual([A, C]);
    await reader.mail.close(0);
  });

  test("after `ended` it comes also where the host has handled 16 messages behind the replaced session's copy", async () => {
    const bench = new Bench();
    for (const session of [A, C]) {
      bench.service.predecessor(session, "gone", rightsTo("ACME"));
      storeCi(bench, 1, { session, event: "ended" });
    }
    const behind = upTo(16).map((n) => n + 1);
    for (const n of behind) bench.store(n);
    const reader = new Reader(bench, {
      session: C,
      replaced: [{ session: A }],
      handledBefore: behind.map(id),
    });
    await bench.run(10_000);
    expect(reader.shown).toEqual(["ci1 ended"]);
    expect(asked(bench)).toEqual([A, C]);
    expect(receipts(bench).at(-1)?.place).toBe(18);
    await reader.mail.close(0);
  });

  test("where neither copy is for the session, the host hears nothing, and the mail behind them goes on", async () => {
    const { bench, reader } = await bothHaveIt(NOT_FOR_YOU, [1, 2]);
    bench.service.plan("read", NOT_FOR_YOU);
    await bench.run(20_000);
    expect(reader.shown).toEqual(["ci2"]);
    expect(asked(bench)).toEqual([A, C, C]);
    await reader.mail.close(0);
  });

  test.each([false, true])(
    "the text of one has ended and the other one is not for the session: it comes as `ended` (given again: %p)",
    async (isGivenAgain) => {
      const first = isGivenAgain ? {} : says({ status: "ended" });
      const { bench, reader } = await bothHaveIt(first, [1], true);
      if (isGivenAgain) {
        await bench.run(5_000);
        for (const session of [A, C]) bench.service.giveAgain(session);
        bench.service.plan("read", says({ status: "ended" }));
      }
      bench.service.plan("read", NOT_FOR_YOU);
      await bench.run(130_000);
      expect(reader.shown).toEqual(isGivenAgain ? ["ci1", "ci1 ended"] : ["ci1 ended"]);
      expect(asked(bench).slice(-2).sort()).toEqual([A, C].sort());
      const { sessions } = bench.service.snapshot().records;
      for (const session of [A, C]) expect(sessions.get(session)?.given_again).toBeUndefined();
      await reader.mail.close(0);
    }
  );

  test("both are given again at one time: the other one comes, and both are settled", async () => {
    const { bench, reader } = await bothHaveIt({}, [1]);
    await bench.run(5_000);
    expect(reader.shown).toEqual(["ci1"]);
    const before = asked(bench).length;
    const marked = [A, C].map((session) => bench.service.giveAgain(session));
    expect(new Set(marked.map((one) => one.status === "marked" && one.given_at)).size).toBe(1);
    bench.service.plan("read", NOT_FOR_YOU);
    await bench.run(130_000);
    expect(reader.shown).toEqual(["ci1", "ci1"]);
    expect(asked(bench).slice(before)).toHaveLength(2);
    const { sessions } = bench.service.snapshot().records;
    for (const session of [A, C]) expect(sessions.get(session)?.given_again).toBeUndefined();
    await reader.mail.close(0);
  });
});

test("a late `not_for_you` from before a restore settles nothing in the restored mailbox", async () => {
  const bench = new Bench();
  bench.service.predecessor(A, "ended", rightsTo("ACME"));
  storeCi(bench, 1);
  bench.service.plan("read", { ...NOT_FOR_YOU, request: { lateBy: 1_500 } });
  const reader = new Reader(bench, { session: C, replaced: [{ session: A }] });
  await bench.run(200);
  bench.service.restore(bench.service.moment(), { mailboxes: "m2" }, 1n);
  storeCi(bench, 2, { session: C });
  await bench.run(140_000);
  expect(reader.shown.filter((what) => what !== "gap").sort()).toEqual(["ci1", "ci2"]);
  await reader.mail.close(0);
});

test("an event that was dropped for want of room, and then ends in the restored mailbox, comes without its text", async () => {
  const bench = new Bench();
  const reader = new Reader(bench);
  await bench.run(100);
  for (const n of upTo(3)) bench.store(n);
  await bench.run(100);
  const { mailboxes } = bench.service.moment();
  reader.isHeld = () => true;
  const held = upTo(16).map((n) => n + 3);
  for (const n of held) bench.store(n);
  await bench.run(100);
  storeCi(bench, 50);
  await bench.run(100);
  bench.service.restore({ mailboxes }, { mailboxes: "m-restored" });
  for (const n of [...held.slice(1), 50]) bench.service.copyAgain(A, id(n));
  bench.service.plan("read", says({ status: "ended" }));
  await bench.run(30_000);
  reader.isHeld = () => false;
  for (const n of held) reader.answer(`m${n}`, "handled");
  await bench.run(100_000);
  expect(reader.shown.slice(-1)).toEqual(["ci50 ended"]);
  await reader.mail.close(0);
});

test("a reference and an event that cannot be read are told and refused", async () => {
  const bench = new Bench();
  const reader = new Reader(bench);
  await bench.run(100);
  storeCi(bench, 1, { payload: { kind: "status" } });
  storeCi(bench, 2, { event: envelope("ci2", "github", { format: 99 }) });
  bench.store(3);
  await bench.run(100);
  expect(reader.shown).toEqual(["unreadable 1", "unreadable 2", "m3"]);
  expect(reader.given.slice(0, 2).map(({ item }) => "reason" in item && item.reason)).toEqual([
    { kind: "unreadable" },
    { kind: "newer_format", format: 99 },
  ]);
  const refused = bench.calls("refuse").map(({ request }) => {
    const { seq, reason } = decodeSessionRefuseRequest(request.body);
    return { seq: Number(seq), reason };
  });
  expect(refused).toEqual([
    { seq: 1, reason: { kind: "unreadable" } },
    { seq: 2, reason: { kind: "newer_format", format: 99 } },
  ]);
  await reader.mail.close(0);
});

test("an answer that cannot be read counts as `ended`, and one without the number of a request as none", async () => {
  const bench = new Bench();
  const unknown = says({ status: "message", message: { kind: "a_later_kind" } });
  bench.service.plan("read", unknown, { answer: { raw: "{" } });
  const reader = new Reader(bench);
  await bench.run(100);
  for (const n of [1, 2]) storeCi(bench, n);
  await bench.run(100);
  expect(reader.shown).toEqual(["ci1 ended"]);
  await bench.run(5_000);
  expect(reader.shown).toEqual(["ci1 ended", "ci2"]);
  expect(bench.logs.filter((line) => line.includes("cannot be read"))).toHaveLength(2);
  await reader.mail.close(0);
});

test("a lookup that the service does not take is told once, and the reference goes on in 30 seconds", async () => {
  const bench = new Bench();
  bench.service.plan("read", ...Array<Fault>(9).fill({ answer: "bad_request" }));
  const reader = new Reader(bench);
  await bench.run(100);
  storeCi(bench, 1);
  bench.store(2);
  await bench.run(30_100);
  expect(reader.shown).toEqual(["ci1 unavailable", "m2"]);
  await bench.run(300_000);
  storeCi(bench, 3);
  await bench.run(5_100);
  expect(reader.shown.at(-1)).toBe("ci3 unavailable");
  expect(bench.notices.filter(({ kind }) => kind === "call-unfit")).toEqual([
    { kind: "call-unfit", call: "read" },
  ]);
  await reader.mail.close(0);
});

test("a text that comes too late changes nothing of what the host has, and ends the outage", async () => {
  const bench = new Bench();
  bench.service.plan("read", { answer: { lateBy: 40_000 } });
  const reader = new Reader(bench);
  reader.isHeld = (what) => what === "ci1 unavailable";
  await bench.run(100);
  storeCi(bench, 1);
  await bench.run(35_000);
  expect(reader.shown).toEqual(["ci1 unavailable"]);
  await bench.run(10_000);
  storeCi(bench, 2);
  await bench.run(1_100);
  reader.answer("ci1 unavailable", "not-now");
  await bench.run(5_100);
  expect(reader.shown).toEqual(["ci1 unavailable", "ci2", "ci1 unavailable"]);
  await reader.mail.close(0);
});

describe("a CI event that is given again", () => {
  const givenAgain = (bench: Bench) =>
    bench
      .calls("receipt")
      .flatMap(({ request }) => decodeSessionReceiptRequest(request.body).given_again);
  const isLeft = ({ service }: Bench): boolean =>
    service.snapshot().records.sessions.get(A)?.given_again !== undefined;

  test("comes with its text, and one that is not for this session is settled with the others", async () => {
    const bench = new Bench();
    const reader = new Reader(bench);
    await bench.run(100);
    for (const n of [1, 3, 4]) {
      storeCi(bench, n);
      bench.store(n + 10);
    }
    await bench.run(1_000);
    const first = ["ci1", "m11", "ci3", "m13", "ci4", "m14"];
    expect(reader.shown).toEqual(first);
    bench.service.plan("read", {}, NOT_FOR_YOU, says({ status: "ended" }));
    const marked = bench.service.giveAgain(A);
    const given_at = marked.status === "marked" ? marked.given_at : 0;
    reader.isHeld = (what) => what === "ci1";
    await bench.run(130_000);
    reader.answer("ci1", "not-now");
    reader.isHeld = () => false;
    await bench.run(10_000);
    expect(reader.shown.slice(6)).toEqual(["ci1", "m11", "m13", "ci4 ended", "m14", "ci1"]);
    for (const { item } of reader.given.slice(6))
      expect(item).toMatchObject({ givenAgain: true, givenAt: given_at });
    expect(bench.calls("read")).toHaveLength(6);
    expect(givenAgain(bench).at(-1)).toEqual({ given_at, session: A, seq: 6n });
    expect(isLeft(bench)).toBe(false);
    expect(
      receipts(bench)
        .flatMap(({ handled }) => handled ?? [])
        .at(-1)
    ).toBe(14);
    await reader.mail.close(0);
  });

  test("waits no longer for a silent store than an ordinary one", async () => {
    const bench = new Bench();
    const reader = new Reader(bench);
    await bench.run(100);
    for (const n of [1, 2]) storeCi(bench, n);
    await bench.run(1_000);
    bench.service.settings.isCiStoreSilent = true;
    storeCi(bench, 3);
    bench.service.giveAgain(A);
    await bench.run(30_100);
    expect(reader.shown).toEqual(["ci1", "ci2", "ci3 unavailable"]);
    await bench.run(100_000);
    expect(reader.shown.slice(3)).toEqual(["ci1 unavailable", "ci2 unavailable"]);
    expect(isLeft(bench)).toBe(false);
    await reader.mail.close(0);
  });
});
