import { describe, expect, test } from "bun:test";
import {
  answerTo,
  beat,
  copy,
  idle,
  known,
  list,
  messages,
  page,
  type Rig,
  reconnect,
  STORED,
  saveAll,
  session,
} from "../../test/native/session-bench";
import type { SessionAct } from "../native/session";

const MINUTE = 60_000;
const ANSWER_MS = 10;
const T = "notifications.dispatch.ACME-1.>";
const U = "notifications.dispatch.ACME-2.>";

type Call = Extract<SessionAct, { kind: "call" }>;
type Answer = Parameters<typeof answerTo>[2];
type Service = (call: Call) => Answer | undefined;

const off = (...topics: readonly string[]) => ({ taken_off: new Map([["not_allowed", topics]]) });

function right(mail: (call: Call) => Answer = () => ({ result: page() })): Service {
  let topics: readonly string[] = [];
  let list_seq = 1_000n;
  return (call) => {
    const { request } = call;
    if (request.verb === "mail") return mail(call);
    if (request.verb === "refuse") return { result: { status: "refused" } };
    if (request.verb === "receipt") {
      const { mailbox_id, log_id, places } = request.request;
      return { result: { mailbox_id, log_id, places } };
    }
    if (request.verb !== "list" || "end" in request.request)
      return { result: { status: "ended" } };
    const { add, remove } = request.request;
    topics = [...topics.filter((topic) => !remove.includes(topic)), ...add];
    list_seq += 1n;
    return { result: { ...STORED, added: add, list: { ...list, list_seq, topics } } };
  };
}

function play(
  rig: Rig,
  service: Service,
  until = Infinity,
  word: "handled" | "never" = "handled"
): { readonly calls: Call[]; readonly answered: number } {
  const open = new Set(rig.state.attempts.map(({ call }) => call));
  const calls = rig.acts.filter((act): act is Call => act.kind === "call" && open.has(act.call));
  const out = calls.map((call) => ({ at: rig.now + ANSWER_MS, call }));
  let read = rig.acts.length;
  let answered = 0;
  const look = () => {
    saveAll(rig);
    for (; read < rig.acts.length; read++) {
      const act = rig.acts[read];
      if (act?.kind === "call") {
        calls.push(act);
        out.push({ at: rig.now + ANSWER_MS, call: act });
      } else if (act?.kind === "give") rig.event({ kind: "word", call: act.call, word }).run();
      else if (act?.kind === "whole")
        rig.event({ kind: "whole", words: [{ id: "host", topic: T, kind: "follow" }] }).run();
      saveAll(rig);
    }
  };
  look();
  for (;;) {
    const next = out[0];
    if (next === undefined && until === Infinity) return { calls, answered };
    if (answered > 10_000) throw new Error("the calls go round");
    const at = Math.min(next?.at ?? Infinity, rig.at ?? Infinity, until);
    if (next !== undefined && next.at <= at) {
      out.shift();
      rig.advance(at);
      answered += 1;
      const answer = service(next.call);
      if (answer !== undefined) answerTo(rig, next.call, answer);
    } else rig.advance(at);
    look();
    if (at === until) return { calls, answered };
  }
}

const isHeld = (rig: Rig): boolean =>
  rig.acts.some((act) => act.kind === "line" && act.what.includes("calls go slower"));

const takenOff = (rig: Rig) => beat(rig, { ...known(), ...off(T) });

function twoAnswers(): Service {
  const other = right();
  let n = 0;
  return (call) => {
    if (call.request.verb !== "list") return other(call);
    const list_seq = BigInt(100 + n);
    return n++ % 2 === 0
      ? {
          result: { status: "changed", context_id: "c", list: { ...list, list_seq, ...off(T, U) } },
        }
      : { result: { ...STORED, list: { ...list, list_seq } } };
  };
}

function otherMailboxes(): Service {
  const other = right();
  let n = 0;
  return (call) => {
    const { verb } = call.request;
    if (verb === "mail")
      return { result: page([copy(1)], 1n, { mailbox_id: `m${++n}`, more: true }) };
    return verb === "receipt"
      ? { refusal: { code: "other_mailbox", mailbox_id: `m${++n}` } }
      : other(call);
  };
}

function otherTopicsLater(): Service {
  const other = right();
  let n = 0;
  return (call) => {
    if (call.request.verb !== "list") return other(call);
    n += 1;
    const later = { topics: [`notifications.dispatch.ACME-${n + 10}.>`], retry_after_ms: 1_000 };
    return { result: { ...STORED, later, list: { ...list, list_seq: BigInt(n) } } };
  };
}

const ROUNDS: readonly (readonly [string, () => Service, (rig: Rig) => Rig])[] = [
  ["a list that takes two topics off and one that names neither", twoAnswers, takenOff],
  ["another topic put off with every stored list", otherTopicsLater, takenOff],
  ["another mailbox with every answer", otherMailboxes, reconnect],
];

describe("calls whose answers settle nothing", () => {
  test.each(ROUNDS)(
    "go at most 304 times in ten minutes, each kind: %s",
    (_name, service, begin) => {
      const rig = idle();
      saveAll(rig);
      begin(rig);
      const { calls } = play(rig, service(), 10 * MINUTE);
      for (const kind of ["list", "mail", "receipt", "refuse"])
        expect(
          calls.filter(({ request }) => request.verb === kind).length,
          kind
        ).toBeLessThanOrEqual(304);
      rig.event({ kind: "changes", changes: [{ id: "later", topic: U, kind: "follow" }] }).run();
      beat(rig, known(7n));
      play(
        rig,
        right(() => ({ result: page([copy(7)]) })),
        rig.now + 40_000
      );
      expect(rig.state.follows.changes.size).toBe(0);
      expect(messages(rig)).toContain("m7");
    }
  );

  test("the log says once for each connection that they go slower", () => {
    const rig = idle();
    saveAll(rig);
    takenOff(rig);
    play(rig, otherTopicsLater(), 10 * MINUTE);
    const lines = () =>
      rig.acts.filter((act) => act.kind === "line" && act.what.includes("calls go slower"));
    expect(lines()).toHaveLength(1);
    reconnect(rig);
    takenOff(rig);
    play(rig, otherTopicsLater(), rig.now + 10 * MINUTE);
    expect(lines()).toHaveLength(2);
  });
});

test("pages with a higher number each time that say no more are asked for at most 88 times in a minute", () => {
  let n = 5;
  const rig = idle();
  saveAll(rig);
  beat(rig, known(9_999n));
  const service = right(() => ({ result: page([], BigInt(++n)) }));
  const { calls } = play(rig, service, rig.now + MINUTE);
  const reads = calls.filter(({ request }) => request.verb === "mail");
  expect(reads.length).toBeLessThanOrEqual(88);
});

test("a page that says more settles something where its mailbox had a page before, with a lower number", () => {
  const rig = idle();
  saveAll(rig);
  const spent = () => rig.state.bound.spentTo.mail ?? 0;
  const bound = { ...rig.state.bound, spentTo: { mail: MINUTE } };
  rig.state = { ...rig.state, bound };
  beat(rig, known(9n));
  const isFree = (through: bigint, mailbox_id = "m1") => {
    while (!rig.state.attempts.some(({ kind }) => kind === "mail")) rig.advance(rig.at ?? 0);
    const [before, calls] = [spent(), rig.calls("mail").length];
    rig.answer("mail", page([], through, { mailbox_id, more: true })).run();
    const sent = rig.calls("mail").length - calls;
    return spent() - before < sent * (MINUTE / 24);
  };
  expect(isFree(3n)).toBe(true);
  expect(isFree(3n)).toBe(false);
  expect(isFree(5n, "m2")).toBe(false);
  expect(isFree(4n)).toBe(true);
});

describe("calls that go slower hold back no other kind of call", () => {
  test("a topic that has to wait again and again: a message without a live copy is read at the next heartbeat", () => {
    const rig = idle();
    saveAll(rig);
    rig.event({ kind: "changes", changes: [{ id: "f", topic: T, kind: "follow" }] }).run();
    let stored: ReturnType<typeof copy>[] = [];
    const other = right(() => ({ result: page(stored) }));
    const later = { topics: [T], retry_after_ms: 1_000 };
    const service: Service = (call) =>
      call.request.verb === "list" ? { result: { ...STORED, later } } : other(call);
    play(rig, service, 5 * MINUTE);
    expect(isHeld(rig)).toBe(true);
    stored = [copy(1)];
    beat(rig, known(1n));
    play(rig, service, rig.now + 2 * ANSWER_MS);
    expect(messages(rig)).toEqual(["m1"]);
  });

  test("a page that names a wait again and again: a receipt without an answer goes again after its own pause", () => {
    const rig = idle();
    saveAll(rig);
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
    beat(rig, known(2n));
    const waits = right(() => ({ result: page([copy(1)], 1n, { retry_after_ms: 1_000 }) }));
    play(rig, waits, 5 * MINUTE);
    expect(isHeld(rig)).toBe(true);
    rig.word("m1", "handled");
    let receipts = 0;
    const loses: Service = (call) =>
      call.request.verb === "receipt" && ++receipts === 1 ? undefined : waits(call);
    play(rig, loses, rig.now + 6_250 + ANSWER_MS);
    expect(receipts).toBe(2);
    expect(rig.state.mailbox.answered?.seq).toBe(1n);
  });
});

const follows = (count: number) =>
  Array.from({ length: count }, (_, n) => ({
    id: `f${n}`,
    topic: `notifications.y.Y${n}`,
    kind: "follow" as const,
  }));

const onePerPage =
  (count: number, change: Parameters<typeof copy>[1] = {}) =>
  ({ request }: Call): Answer => {
    if (request.verb !== "mail") throw new Error("no read");
    const seq = Number(request.request.after.get(session) ?? 0n) + 1;
    return {
      result:
        seq > count
          ? page([], BigInt(count))
          : page([copy(seq, change)], BigInt(seq), { more: seq < count }),
    };
  };

const OTHER_MODE = {
  body: JSON.stringify({
    ...JSON.parse(copy(1).kind === "message" ? (copy(1) as { body: string }).body : "{}"),
    payload: JSON.stringify({ delivery: { mode: "aside" } }),
  }),
};

describe("a right service is never held back", () => {
  const expectFree = (rig: Rig, from: number, { answered }: { readonly answered: number }) => {
    expect(isHeld(rig)).toBe(false);
    expect(rig.now - from).toBeLessThanOrEqual(answered * ANSWER_MS);
  };

  test("a list that is too long goes in 150 single follows, one after the other", () => {
    const rig = idle();
    saveAll(rig);
    rig.event({ kind: "changes", changes: follows(150) }).run();
    const service = right();
    const played = play(rig, (call) =>
      call.request.verb === "list" &&
      "add" in call.request.request &&
      call.request.request.add.length > 1
        ? { refusal: { code: "list_too_large" } }
        : service(call)
    );
    expect(rig.state.follows.changes.size).toBe(0);
    expect(played.calls.length).toBeGreaterThan(150);
    expectFree(rig, 0, played);
  });

  test("a full mailbox is read page by page, a message to each, and every one has its receipt", () => {
    const rig = idle();
    saveAll(rig);
    beat(rig, known(256n));
    const played = play(rig, right(onePerPage(256)));
    expect(rig.state.mailbox.answered?.seq).toBe(256n);
    expect(
      played.calls.filter(({ request }) => request.verb === "mail").length
    ).toBeGreaterThanOrEqual(256);
    expectFree(rig, 0, played);
  });

  test.each([
    ["20,000 copies that the rights hide", 20_000, 100, () => []],
    ["500 copies that the rights hide, one to a page,", 500, 1, () => []],
    [
      "300 copies of one message, one to a page,",
      300,
      1,
      (n: number) => [copy(n, { message_id: "one" })],
    ],
  ])(
    "RD17: a message behind %s is read as fast as the pages come",
    (_name, before, step, copies) => {
      const rig = idle();
      saveAll(rig);
      beat(rig, known(BigInt(before + 1)));
      const played = play(
        rig,
        right(({ request }) => {
          if (request.verb !== "mail") throw new Error("no read");
          const next = Number(request.request.after.get(session) ?? 0n) + step;
          return {
            result:
              next <= before
                ? page(copies(next), BigInt(next), { more: true })
                : page([copy(before + 1)]),
          };
        })
      );
      expect(messages(rig).filter((id) => id !== "one")).toEqual([`m${before + 1}`]);
      expect(rig.state.mailbox.answered?.seq).toBe(BigInt(before + 1));
      const count = (verb: string) =>
        played.calls.filter(({ request }) => request.verb === verb).length;
      expect(count("mail")).toBe(before / step + 1);
      expect(count("receipt")).toBeGreaterThan(64);
      expect(rig.acts.filter(({ kind }) => kind === "tell" || kind === "line")).toEqual([]);
      expectFree(rig, 0, played);
    }
  );

  test("256 messages in a mode that the host does not take are refused at once", () => {
    const rig = idle();
    saveAll(rig);
    beat(rig, known(256n));
    const pages = right(({ request }) => {
      if (request.verb !== "mail") throw new Error("no read");
      const from = Number(request.request.after.get(session) ?? 0n);
      const copies = Array.from({ length: Math.min(100, 256 - from) }, (_, n) =>
        copy(from + n + 1, OTHER_MODE)
      );
      return {
        result: page(copies, BigInt(from + copies.length), { more: from + copies.length < 256 }),
      };
    });
    const played = play(rig, pages, Infinity, "never");
    expect(played.calls.filter(({ request }) => request.verb === "refuse")).toHaveLength(256);
    expectFree(rig, 0, played);
  });

  test("256 messages that the host turns away beside lists that go round are refused at once, and the lists stay slow", () => {
    const rig = idle();
    saveAll(rig);
    takenOff(rig);
    play(rig, otherTopicsLater(), 2 * MINUTE);
    expect(isHeld(rig)).toBe(true);
    const from = rig.now;
    beat(rig, known(256n));
    const lists = otherTopicsLater();
    const other = right(onePerPage(256));
    const { calls } = play(
      rig,
      (call) => (call.request.verb === "list" ? lists(call) : other(call)),
      from + MINUTE,
      "never"
    );
    const count = (verb: string) => calls.filter(({ request }) => request.verb === verb).length;
    expect(count("refuse")).toBe(256);
    expect(count("list")).toBeLessThanOrEqual(25);
  });

  test("a new connection has the whole row again, for all that is owed after a round without an end", () => {
    const rig = idle();
    saveAll(rig);
    takenOff(rig);
    play(rig, otherTopicsLater(), 2 * MINUTE);
    expect(isHeld(rig)).toBe(true);
    const held = rig.acts.filter(({ kind }) => kind === "line").length;
    rig.event({ kind: "changes", changes: follows(100) });
    reconnect(rig);
    beat(rig, { ...known(256n), gaps: true });
    const from = rig.now;
    const service = right(onePerPage(256));
    const { answered } = play(rig, (call) =>
      call.request.verb === "list" &&
      "add" in call.request.request &&
      call.request.request.add.length > 1
        ? { refusal: { code: "list_too_large" } }
        : service(call)
    );
    expect(rig.acts.filter(({ kind }) => kind === "line")).toHaveLength(held);
    expect(rig.state.follows.changes.size).toBe(0);
    expect(rig.state.mailbox.answered?.seq).toBe(256n);
    expect(rig.now - from).toBeLessThanOrEqual(answered * ANSWER_MS);
  });

  test("the end of the program waits for none of it, also where the refusals go slower", () => {
    const rig = idle();
    saveAll(rig);
    const bound = { ...rig.state.bound, spentTo: { refuse: 10 * MINUTE } };
    rig.state = { ...rig.state, bound };
    const from = rig.now;
    const live = { mailbox_id: "m1", copy: copy(1, OTHER_MODE) };
    rig.event({ kind: "live", own: true, live }).run();
    expect(isHeld(rig)).toBe(true);
    expect(rig.calls("refuse")).toHaveLength(0);
    rig.event({ kind: "end", withinMs: 5_000 }).run();
    play(rig, right(), from + 1_000);
    expect(rig.calls("refuse")).toHaveLength(1);
    const ends = rig.calls("list").filter(({ request }) => "end" in request.request);
    expect(ends).toHaveLength(1);
    expect(rig.state.end?.answered).toBe(true);
  });
});
