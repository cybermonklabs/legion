import { expect, test } from "bun:test";
import {
  answerTo,
  copy,
  idle,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  session,
  under,
} from "../../test/native/session-bench";
import { Actor, type TimeEvent } from "../native/actor";
import { hasEnded, newSession, openCalls, step } from "../native/session";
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
