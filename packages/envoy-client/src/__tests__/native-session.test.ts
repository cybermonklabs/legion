import { expect, test } from "bun:test";
import type { SessionList, SessionMailCopy, SessionMailPage } from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import {
  newSession,
  type Session,
  type SessionAct,
  type SessionEvent,
  step,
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

test("FO1: presence readiness is followed by sign-in alone and then the first read", () => {
  const rig = new Rig().event({ kind: "time" });
  expect(rig.calls("list")).toHaveLength(0);
  rig.event({ kind: "up" }).run();
  expect(rig.calls("mail")).toHaveLength(0);
  expect(rig.last("list").request).toMatchObject({
    verb: "list",
    request: { start: true, add: [], whole: false },
  });
  rig.answer("list", { status: "stored", list, added: [], refused: [] });
  expect(rig.acts.some((act) => act.kind === "ready")).toBe(true);
  expect(rig.last("mail").request).toMatchObject({ verb: "mail", request: { after: new Map() } });
});

test("LV1: consecutive live copies are given without reading each one", () => {
  const rig = new Rig().start().answer("mail", page());
  for (const seq of [1, 2, 3])
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(seq) } }).run();
  expect(
    rig
      .given()
      .map((act) =>
        act.kind === "give" && act.item.kind === "message" ? act.item.mail.message_id : "other"
      )
  ).toEqual(["m1", "m2", "m3"]);
  expect(rig.calls("mail")).toHaveLength(1);
});

test("LV7: live mail before the first page is discarded and remembered as reach", () => {
  const rig = new Rig().start();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(rig.given()).toEqual([]);
  rig.answer("mail", page([copy(1)]));
  expect(rig.given()).toHaveLength(1);
});

test("RC14: an empty visible page is receipted immediately with its own through", () => {
  const rig = new Rig().start().answer("mail", page([], 43n));
  expect(rig.calls("receipt")).toHaveLength(1);
  expect(rig.last("receipt").request).toMatchObject({
    verb: "receipt",
    request: {
      handled: null,
      places: new Map([[session, { seq: 43n, log_seq: 430n, log_id: "l1" }]]),
    },
  });
});

test("RC1: a receipt cannot pass an open copy and handled can lie beyond the place", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  rig.word("m3", "handled");
  expect(rig.last("receipt").request).toMatchObject({
    verb: "receipt",
    request: { places: new Map(), handled: { message_id: "m3", log_seq: 30n, log_id: "l1" } },
  });
  rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places: new Map() });
  rig.word("m1", "handled");
  expect(rig.last("receipt").request).toMatchObject({
    verb: "receipt",
    request: { places: new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]]) },
  });
});

export { copy, list, page, Rig, session };
