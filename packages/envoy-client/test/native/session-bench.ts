import type {
  HeartbeatMail,
  SessionCallRefusal,
  SessionList,
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailPage,
  SessionMailPageGap,
} from "@legion/contracts/envoy-native";
import type { SessionMailOptions } from "../../src/native/follows";
import type { HostWord } from "../../src/native/host";
import {
  heartbeatFence,
  newSession,
  type Session,
  type SessionAct,
  type SessionEvent,
  step,
} from "../../src/native/session";
import type { SessionUnder } from "../../src/native/session-rights";
import { envelopeText } from "./envelope-text";
import { hexId } from "./hex-id";
import { rightsTo } from "./rights";

export const session = "01a267a6-17fb-7979-a5bc-036fb89fb69a";

export const under: SessionUnder = { context_id: "c", rights: rightsTo("ACME") };

export type RigOptions = Omit<SessionMailOptions, "listConfirmedAt"> &
  Partial<Pick<SessionMailOptions, "listConfirmedAt">>;

export const list: SessionList = {
  log_id: "l1",
  list_seq: 1n,
  write: hexId("list"),
  list_id: "list1",
  topics: [],
  leaves_out: [],
  taken_off: new Map(),
};

export const copy = (seq: number, change: Partial<SessionMailCopy> = {}): SessionMailCopy =>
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

export const page = (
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

export function textOf(state: unknown): string {
  return JSON.stringify(state, (_key, value: unknown) =>
    typeof value === "bigint"
      ? { bigint: `${value}` }
      : value instanceof Map
        ? { map: [...value] }
        : value instanceof Set
          ? { set: [...value].sort() }
          : value
  );
}

export class Rig {
  state: Session;
  #now = 0;
  random = () => 0;
  at: number | undefined;
  readonly acts: SessionAct[] = [];
  constructor(limit = 16) {
    this.state = newSession({
      session,
      options: { changes: [], isNew: false, listConfirmedAt: this.now },
      limits: { hostCalls: limit },
    });
    this.event({ kind: "capabilities", capabilities: ["steer"] });
  }
  event(
    event:
      | SessionEvent
      | { readonly kind: "up"; readonly under?: SessionUnder }
      | { readonly kind: "rights"; readonly under?: SessionUnder }
  ): this {
    const input =
      event.kind === "up" || event.kind === "rights"
        ? { kind: event.kind, under: event.under ?? under }
        : event;
    const result = step(this.state, input, this.now, this.random);
    this.state = result.state;
    this.at = result.at;
    this.acts.push(...result.acts);
    return input.kind === "end" || input.kind === "close"
      ? this.event({ kind: "roles-ended" })
      : this;
  }
  run(): this {
    for (let n = 0; this.at !== undefined && this.at <= this.now; n++) {
      if (n > 1000) throw new Error("session spins");
      this.event({ kind: "time" });
    }
    return this;
  }
  get now(): number {
    return this.#now;
  }

  set now(now: number) {
    if (now < this.#now) throw new Error(`the clock goes back from ${this.#now} to ${now}`);
    this.#now = now;
  }

  advance(now: number): this {
    this.now = now;
    return this.run();
  }
  calls(verb: "list" | "mail" | "receipt" | "refuse") {
    return this.acts.filter(
      (act): act is Extract<SessionAct, { kind: "call" }> =>
        act.kind === "call" && act.request.verb === verb
    );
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
  word(id: string, word: HostWord): this {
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

export const STORED = { status: "stored", list, added: [], refused: [] };

export const zero = { seq: 0n, log_seq: 0n, log_id: "l1" };

export const idle = (limit = 16) =>
  new Rig(limit)
    .start()
    .answer("mail", page())
    .answer("receipt", { mailbox_id: "m1", log_id: "l1", places: new Map([[session, zero]]) });

export const messages = (rig: Rig) =>
  rig
    .given()
    .flatMap((act) =>
      act.kind === "give" && act.item.kind === "message" ? [act.item.mail.message_id] : []
    );

export const currentReceipt = (rig: Rig) => {
  const act = rig.last("receipt");
  if (act.request.verb !== "receipt") throw new Error("not receipt");
  return act.request.request;
};

export const ack = (rig: Rig) => {
  const receipt = currentReceipt(rig);
  return rig.answer("receipt", {
    mailbox_id: receipt.mailbox_id,
    log_id: receipt.log_id,
    places: receipt.places,
  });
};

export const gap = (since = 10): SessionMailPageGap => ({
  gap_id: hexId("gap", since),
  kind: "lost",
  session,
  mailbox_id: "m1",
  since,
});

export const giveGap = (rig: Rig, word: "handled" | "not-now" | "never") => {
  const act = rig
    .given()
    .filter((act) => act.kind === "give" && act.item.kind === "gap")
    .at(-1);
  if (act?.kind !== "give") throw new Error("no gap");
  return rig.event({ kind: "word", call: act.call, word }).run();
};

export const reconnect = (rig: Rig) => rig.event({ kind: "down" }).event({ kind: "up" }).run();

export const known = (newest = 0n): Extract<HeartbeatMail, { state: "known" }> => ({
  state: "known",
  mailbox_id: "m1",
  log_id: "l1",
  list_seq: 1n,
  list_write: list.write,
  list_read: true,
  newest: new Map([[session, newest]]),
  taken_off: new Map(),
  gaps: false,
  given_again: false,
  replaces_wanted: false,
});

export function moves(rig: Rig, mail: SessionMailPage): Rig {
  const refusal = { code: "other_mailbox", mailbox_id: mail.mailbox_id } as const;
  return answerTo(reconnect(rig), rig.last("mail"), { refusal }).answer("mail", mail);
}

export const beat = (rig: Rig, mail: HeartbeatMail = known()) =>
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();

export const comes = (rig: Rig, copy: SessionLiveCopy["copy"], mailbox_id = "m1") =>
  rig.event({ kind: "live", own: true, live: { mailbox_id, copy } }).run();

export const answerTo = (
  rig: Rig,
  { call }: { readonly call: number },
  answer: { readonly result: unknown } | { readonly refusal: SessionCallRefusal }
) =>
  rig
    .event({ kind: "answer", call, answer: { request_id: `${call}`, ...answer } } as SessionEvent)
    .run();

export function withOptions(options: RigOptions): Rig {
  const rig = new Rig();
  rig.state = newSession({ session, options: { listConfirmedAt: rig.now, ...options } });
  rig.event({ kind: "capabilities", capabilities: ["steer"] });
  return rig;
}

export function saves(rig: Rig) {
  return rig.acts.filter((act) => act.kind === "save");
}

export function saveAll(rig: Rig): void {
  while (rig.state.saving !== undefined) {
    const id = rig.state.saving.id;
    rig.event({ kind: "saved", id }).run();
  }
}

export function serve(rig: Rig, standing: SessionList): SessionList {
  const { request } = rig.last("list");
  if (request.verb !== "list" || "end" in request.request) throw new Error("no change of a list");
  const { base, add, remove, saved } = request.request;
  if (base?.log_id !== standing.log_id || base.list_seq !== standing.list_seq) {
    rig.answer("list", { status: "changed", context_id: "c", list: standing });
    return standing;
  }
  const kept = standing.topics.filter((topic) => !remove.includes(topic) && !add.includes(topic));
  const next: SessionList = {
    ...standing,
    list_seq: standing.list_seq + 1n,
    topics: [...kept, ...add],
    taken_off: new Map(
      [...standing.taken_off]
        .map(
          ([reason, topics]) => [reason, topics.filter((topic) => !saved.includes(topic))] as const
        )
        .filter(([, topics]) => topics.length > 0)
    ),
  };
  rig.answer("list", { ...STORED, list: next });
  return next;
}
