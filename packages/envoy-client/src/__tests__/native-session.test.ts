import { expect, test } from "bun:test";
import type {
  HeartbeatMail,
  SessionList,
  SessionMailCopy,
  SessionMailGap,
  SessionMailPage,
} from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import type { SessionMailOptions } from "../native/follows";
import {
  newSession,
  type Session,
  type SessionAct,
  type SessionEvent,
  step,
  textOf,
} from "../native/session";

const session = "01a267a6-17fb-7979-a5bc-036fb89fb69a";

const list: SessionList = {
  log_id: "l1",
  list_seq: 1n,
  list_id: "list1",
  topics: [],
  leaves_out: [],
  taken_off: new Map(),
};

const copy = (seq: number, change: Partial<SessionMailCopy> = {}): SessionMailCopy =>
  ({
    session,
    seq: BigInt(seq),
    before: BigInt(seq - 1),
    log_id: "l1",
    log_seq: BigInt(seq * 10),
    list_seq: 1n,
    message_id: `m${seq}`,
    kind: "message",
    first_at: 0,
    publication_digest: "a".repeat(64),
    publisher: "publisher",
    mention_dedupe_keys: new Map(),
    origin_subject: `notifications.agent.ACME.${session}`,
    origin_project: "ACME",
    body: envelopeText(`m${seq}`),
    ...change,
  }) as SessionMailCopy;

const page = (
  copies: readonly SessionMailCopy[] = [],
  through = copies.at(-1)?.seq ?? 0n,
  rest: Partial<SessionMailPage> = {}
): SessionMailPage => ({
  mailbox_id: "m1",
  log_id: "l1",
  through: new Map([[session, { seq: through, log_seq: through * 10n, log_id: "l1" }]]),
  copies,
  gaps: [],
  given_again: [],
  more: false,
  ...rest,
});

class Rig {
  state: Session;
  now = 0;
  at: number | undefined;
  readonly acts: SessionAct[] = [];
  constructor(limit = 16) {
    this.state = newSession({
      session,
      options: { changes: [], isNew: false },
      capabilities: ["steer"],
      limits: { hostCalls: limit },
    });
  }
  event(event: SessionEvent): this {
    const result = step(this.state, event, this.now, () => 0);
    this.state = result.state;
    this.at = result.at;
    this.acts.push(...result.acts);
    return this;
  }
  run(): this {
    for (let n = 0; this.at !== undefined && this.at <= this.now; n++) {
      if (n > 1000) throw new Error("session spins");
      this.event({ kind: "time" });
    }
    return this;
  }
  advance(now: number): this {
    this.now = now;
    return this.run();
  }
  calls(verb: "list" | "mail" | "receipt" | "refuse") {
    return this.acts.filter((act) => act.kind === "call" && act.request.verb === verb);
  }
  last(verb: "list" | "mail" | "receipt" | "refuse") {
    const call = this.calls(verb).at(-1);
    if (call?.kind !== "call") throw new Error(`missing ${verb}`);
    return call;
  }
  answer(verb: "list" | "mail" | "receipt" | "refuse", result: unknown): this {
    const call = this.last(verb);
    return this.event({
      kind: "answer",
      call: call.call,
      answer: { request_id: `${call.call}`, result },
    } as SessionEvent).run();
  }
  start(): this {
    return this.event({ kind: "up" })
      .run()
      .answer("list", { status: "stored", list, added: [], refused: [] });
  }
  given() {
    return this.acts.filter((act) => act.kind === "give");
  }
  word(id: string, word: "handled" | "handled-before" | "not-now" | "never"): this {
    const given = this.given()
      .reverse()
      .find(
        (act) =>
          act.kind === "give" && act.item.kind === "message" && act.item.mail.message_id === id
      );
    if (given?.kind !== "give") throw new Error(`not given ${id}`);
    return this.event({ kind: "word", call: given.call, word }).run();
  }
}

const STORED = { status: "stored", list, added: [], refused: [] };

const zero = { seq: 0n, log_seq: 0n, log_id: "l1" };

const idle = (limit = 16) =>
  new Rig(limit)
    .start()
    .answer("mail", page())
    .answer("receipt", { mailbox_id: "m1", log_id: "l1", places: new Map([[session, zero]]) });

const messages = (rig: Rig) =>
  rig
    .given()
    .flatMap((act) =>
      act.kind === "give" && act.item.kind === "message" ? [act.item.mail.message_id] : []
    );

const currentReceipt = (rig: Rig) => {
  const act = rig.last("receipt");
  if (act.request.verb !== "receipt") throw new Error("not receipt");
  return act.request.request;
};

const ack = (rig: Rig) => {
  const receipt = currentReceipt(rig);
  return rig.answer("receipt", {
    mailbox_id: receipt.mailbox_id,
    log_id: receipt.log_id,
    places: receipt.places,
  });
};

const gap = (since = 10): SessionMailGap => ({ kind: "lost", session, mailbox_id: "m1", since });

const giveGap = (rig: Rig, word: "handled" | "not-now" | "never") => {
  const act = rig
    .given()
    .filter((act) => act.kind === "give" && act.item.kind === "gap")
    .at(-1);
  if (act?.kind !== "give") throw new Error("no gap");
  return rig.event({ kind: "word", call: act.call, word }).run();
};

const reconnect = (rig: Rig) => rig.event({ kind: "down" }).event({ kind: "up" }).run();

const known = (newest = 0n): Extract<HeartbeatMail, { state: "known" }> => ({
  state: "known",
  mailbox_id: "m1",
  log_id: "l1",
  list_seq: 1n,
  newest: new Map([[session, newest]]),
  taken_off: new Map(),
  gaps: false,
  given_again: false,
  replaces_wanted: false,
});

function withOptions(options: SessionMailOptions): Rig {
  const rig = new Rig();
  rig.state = newSession({ session, options, capabilities: ["steer"] });
  return rig;
}

function saves(rig: Rig) {
  return rig.acts.filter((act) => act.kind === "save");
}

function saveAll(rig: Rig): void {
  while (rig.state.saving !== undefined) {
    const id = rig.state.saving.id;
    rig.event({ kind: "saved", id }).run();
  }
}

test("state text is canonical for maps and sets and contains no functions", () => {
  const state = newSession({ session, capabilities: [], options: { changes: [], isNew: false } });
  const a = { ...state, unfit: new Set(["mail", "list"] as const) };
  const b = { ...state, unfit: new Set(["list", "mail"] as const) };
  expect(textOf(a)).toBe(textOf(b));
  expect(textOf(state)).toContain('"bigint":"0"');
});

export {
  ack,
  copy,
  currentReceipt,
  gap,
  giveGap,
  idle,
  known,
  list,
  messages,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  saves,
  session,
  withOptions,
  zero,
};
