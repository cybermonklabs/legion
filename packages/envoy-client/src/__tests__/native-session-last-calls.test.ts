import { expect, test } from "bun:test";
import type { SessionCallRefusal } from "@legion/contracts/envoy-native";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  currentReceipt,
  gap,
  giveGap,
  idle,
  known,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  session,
  under,
} from "../../test/native/session-bench";
import { Actor, type TimeEvent } from "../native/actor";
import { hasEnded, heartbeatFence, newSession, openCalls, step } from "../native/session";
import type { Session, SessionAct, SessionEvent } from "../native/session-state";

const ENDS = ["close", "end"] as const;
const WORDS = [
  ["handled", "receipt"],
  ["never", "refuse"],
] as const;

/** The step in the actor that carries out its acts, with a connection that notes what goes out. */
class Program extends Actor<Session, SessionEvent, SessionAct> {
  readonly sent: string[] = [];
  readonly dropped: string[] = [];
  now = 0;
  #call = 0;
  #given = 0;

  constructor() {
    const first = newSession({
      session,
      options: { changes: [], isNew: false, listConfirmedAt: 0 },
    });
    super({ now: () => this.now, setTimer: () => () => {} }, first);
  }

  protected step(state: Session, event: SessionEvent | TimeEvent, now: number) {
    return step(state, event, now, () => 0);
  }

  protected openCalls(state: Session) {
    return openCalls(state);
  }

  protected moved(): void {}

  protected carryOut(act: SessionAct): void {
    if (act.kind === "give") this.#given = act.call;
    if (act.kind === "save") this.on({ kind: "saved", id: act.id });
    if (act.kind !== "call") return;
    const { verb } = act.request;
    this.request(act.call, () => {
      this.sent.push(verb);
      this.#call = act.call;
      return () => this.dropped.push(verb);
    });
  }

  answers(result: unknown): this {
    const answer = { request_id: "r", result };
    this.on({ kind: "answer", call: this.#call, answer } as SessionEvent);
    return this;
  }

  says(word: "handled" | "never"): void {
    this.hear({ kind: "word", call: this.#given, word });
  }
}

function program(): Program {
  const one = new Program();
  one.on({ kind: "capabilities", capabilities: ["steer"] });
  one.on({ kind: "up", under });
  return one.answers(STORED).answers(page([copy(1)]));
}

test.each(ENDS.flatMap((kind) => WORDS.map(([word, verb]) => ({ kind, word, verb }))))(
  "EN2: the last $verb goes out before a $kind that leaves one second",
  ({ kind, word, verb }) => {
    const one = program();
    const before = one.sent.length;
    one.says(word);
    one.on({ kind, withinMs: 1_000 });
    expect(one.sent.slice(before)).toContain(verb);
    expect(one.dropped).not.toContain(verb);
  }
);

test.each(ENDS)("EN2: a receipt of the last two seconds of a longer %s goes out", (kind) => {
  const one = program();
  const before = one.sent.length;
  one.on({ kind, withinMs: 10_000 });
  expect(one.sent.slice(before)).not.toContain("receipt");
  one.now = 8_000;
  one.says("handled");
  one.act();
  expect(one.sent.slice(before)).toContain("receipt");
  expect(one.dropped).not.toContain("receipt");
});

test("EN2: what answers the last receipt changes nothing that the host hears", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.event({ kind: "word", call: 1, word: "handled" });
  rig.event({ kind: "close", withinMs: 1_000 }).run();
  const before = rig.acts.length;
  answerTo(rig, rig.last("receipt"), { refusal: { code: "bad_request" } });
  expect(rig.acts.slice(before)).toEqual([]);
  expect(openCalls(rig.state).size).toBe(0);
});

test.each(WORDS)(
  "rule 14: an end after %s waits for no %s whose first read can go only after the bound",
  (word) => {
    const rig = new Rig().start().answer("mail", page([copy(1)]));
    saveAll(rig);
    rig.word("m1", word);
    reconnect(rig);
    answerTo(rig, rig.last("mail"), {
      refusal: { code: "unavailable", retry_after_ms: 60_000 },
    });
    rig.event({ kind: "end", withinMs: 20_000 }).run();
    expect(rig.acts.filter(({ kind }) => kind === "end-presence")).toHaveLength(1);
  }
);

test("rule 14: an end waits for a receipt whose first read goes again before the bound", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  saveAll(rig);
  rig.word("m1", "handled");
  reconnect(rig);
  answerTo(rig, rig.last("mail"), { refusal: { code: "unavailable", retry_after_ms: 10_000 } });
  rig.event({ kind: "end", withinMs: 20_000 }).run();
  expect(rig.acts.filter(({ kind }) => kind === "end-presence")).toHaveLength(0);
  rig.advance(10_000).answer("mail", page());
  expect(rig.calls("receipt").at(-1)?.request.request).toMatchObject({ mailbox_id: "m1" });
});

test.each(ENDS)("rule 14: a stop that is finished takes no %s any more", (kind) => {
  const rig = idle();
  rig.event({ kind: "close", withinMs: 10_000 }).run().event({ kind: "presence-ended" }).run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
  rig.now = 100;
  const before = rig.acts.length;
  rig.event({ kind, withinMs: 10_000 }).run();
  expect(hasEnded(rig.state, rig.now)).toBe(true);
  expect(rig.acts.slice(before)).toEqual([]);
});

test("rule 14: an end waits for no receipt whose sign-in can go only after the bound", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  saveAll(rig);
  rig.word("m1", "handled");
  rig.event({ kind: "rights" }).event({ kind: "up" }).run();
  answerTo(rig, rig.last("list"), { refusal: { code: "unavailable", retry_after_ms: 60_000 } });
  rig.event({ kind: "close", withinMs: 20_000 }).run();
  expect(rig.acts.filter(({ kind }) => kind === "end-presence")).toHaveLength(1);
});

/** The host has finished a message, and a new connection has no page yet. */
function unread(): Rig {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  saveAll(rig);
  rig.word("m1", "handled");
  return reconnect(rig);
}

const refuses = (rig: Rig, call: { readonly call: number }, refusal: SessionCallRefusal): Rig =>
  answerTo(rig, call, { refusal });

const isOver = (rig: Rig): boolean => rig.acts.some(({ kind }) => kind === "end-presence");

test("rule 14: an end waits for no receipt whose first read could go only when the presence has to end", () => {
  const rig = unread();
  refuses(rig, rig.last("mail"), { code: "unavailable", retry_after_ms: 19_000 });
  expect(isOver(rig.event({ kind: "end", withinMs: 20_000 }).run())).toBe(true);
});

test("rule 14: an end waits for no page that a no_list of the list has made worthless", () => {
  const rig = unread();
  const first = rig.last("mail");
  refuses(rig.advance(5_000), rig.last("mail"), { code: "unavailable", retry_after_ms: 60_000 });
  rig.event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }).run();
  rig.answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  rig.answer("list", STORED);
  saveAll(rig);
  expect(rig.state.attempts.map(({ call }) => call)).toContain(first.call);
  expect(isOver(rig.event({ kind: "close", withinMs: 20_000 }).run())).toBe(true);
});

test("rule 14: an end waits for the read that is out when a receipt names another mailbox, since the first page there can follow it", () => {
  const rig = beat(comes(idle(), copy(1)).word("m1", "handled"), { ...known(1n), gaps: true });
  for (const ms of [5_000, 15_000, 35_000]) rig.advance(ms);
  const read = rig.last("mail");
  rig.event({ kind: "end", withinMs: 20_000 }).run();
  refuses(rig, rig.last("receipt"), { code: "other_mailbox", mailbox_id: "m2" });
  expect(isOver(rig)).toBe(false);
  refuses(rig, read, { code: "other_mailbox", mailbox_id: "m2" });
  rig.answer("mail", page([copy(1)], 1n, { mailbox_id: "m2" }));
  expect(rig.last("receipt").request.request).toMatchObject({ mailbox_id: "m2" });
});

test.each([1, 3])(
  "rule 14: an end waits for the heartbeat that lets a refused first read go again, try %d",
  (tries) => {
    const rig = unread();
    for (const at of [5_000, 15_000].slice(0, tries - 1)) {
      refuses(rig, rig.last("mail"), { code: "other_mailbox", mailbox_id: "m1" });
      rig.advance(at);
    }
    refuses(rig, rig.last("mail"), { code: "bad_request" });
    rig.event({ kind: "end", withinMs: 15_000 }).run();
    expect(isOver(rig)).toBe(false);
    const fence = heartbeatFence(rig.state, rig.now);
    rig.event({ kind: "heartbeat", regular: true, fence, mail: known() }).run();
    rig.answer("mail", page([], 1n));
    expect(rig.last("receipt").request.request).toMatchObject({ mailbox_id: "m1" });
  }
);

test.each(ENDS)(
  "rule 14: a %s waits for the answer to a receipt that is out, also where a copy below it has come since",
  (kind) => {
    const rig = beat(idle(), known(2n))
      .answer("mail", page([copy(2)], 2n))
      .word("m2", "handled");
    ack(rig);
    const { message_id, log_seq } = copy(2);
    comes(rig, copy(3, { message_id, log_seq })).word(message_id, "handled-before");
    const { places, handled } = currentReceipt(rig);
    expect([places.get(session)?.seq, handled]).toEqual([3n, null]);
    comes(rig, copy(1));
    const ended = () => rig.acts.some((act) => act.kind === "end-presence");
    rig.event({ kind, withinMs: 10_000 }).run();
    expect(ended()).toBe(false);
    ack(rig);
    expect(ended()).toBe(true);
  }
);

const hasLeft = (rig: Rig) => rig.acts.some((act) => act.kind === "end-presence");

test("rule 14: a stop waits for a receipt that names only a gap and that has no time for another try", () => {
  const rig = beat(idle(), { ...known(), gaps: true });
  rig.answer("mail", page([], 0n, { gaps: [gap()] }));
  giveGap(rig, "handled");
  saveAll(rig);
  const receipt = currentReceipt(rig);
  expect([receipt.gaps.length, receipt.handled]).toEqual([1, null]);
  expect(hasLeft(rig.event({ kind: "close", withinMs: 4_000 }).run())).toBe(false);
  expect(hasLeft(ack(rig))).toBe(true);
});
