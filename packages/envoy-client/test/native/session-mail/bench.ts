import {
  type CanonicalScope,
  decodeHeartbeatAnswer,
  decodeSessionListAnswer,
  decodeSessionLiveCopy,
  decodeSessionMailAnswer,
  decodeSessionReceiptAnswer,
  decodeSessionRefuseAnswer,
  type EnvoyPresence,
  encodeHeartbeatRequest,
  encodeRoleRequestAuthority,
  encodeSessionListRequest,
  encodeSessionMailRequest,
  encodeSessionReceiptRequest,
  encodeSessionRefuseRequest,
  type HeartbeatMailRequest,
  ROLE_AUTHORITY_HEADER,
  type SessionListChange,
  type SessionMailGap,
  type SessionMailPageGap,
  type SessionMailPage,
  type SessionPlace,
  type SessionReceiptRequest,
  type SessionRefuseReason,
  sessionServiceSubject,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { envelopeText } from "../envelope-text";
import { Timeline } from "../role-mail-runs/timeline";
import { SessionService } from "./service";
import type { Delivery, Frame, Verb } from "./types";

export {
  A,
  at,
  B,
  bench,
  C,
  digest,
  gapName,
  HOUR,
  lost,
  numbers,
  openLost,
  Program,
  rightsTo,
  rules,
  SESSION,
  START,
  TRY_AGAIN,
};

const SESSION = "01a2a80a-e8ad-7241-9081-1218b905fe00";
const START = 1_800_000_000_000;
const HOUR = 3_600_000;
const A = "notifications.dispatch.ACME-1.>";
const B = "notifications.dispatch.ACME-2.>";
const C = "notifications.dispatch.ACME-3.>";
const TRY_AGAIN = { code: "unavailable", retry_after_ms: 1_000 };

const digest = (n: number) => n.toString(16).padStart(64, "0");
const at = (seq: number, log_seq: number, log_id = "log-1"): SessionPlace => ({
  seq: BigInt(seq),
  log_id,
  log_seq: BigInt(log_seq),
});
const lost = (since: number, last?: number, mailbox_id = "mailbox-1") => ({
  kind: "lost",
  session: SESSION,
  mailbox_id,
  since: START + since,
  ...(last === undefined ? {} : { last_lost: BigInt(last) }),
});
const openLost = (atMs: number, last?: number, mailbox_id = "mailbox-1"): SessionMailPageGap => ({
  ...lost(atMs - 72 * HOUR, last, mailbox_id),
  open_start: true,
});
function gapName(gap: SessionMailPageGap): SessionMailGap {
  const { open_start: _, ...name } = gap;
  return name;
}

function rightsTo(...projects: readonly string[]): CanonicalScope {
  return {
    scope: "named",
    read_only: false,
    approve_only: false,
    projects,
    binding_generation: 0,
    on_behalf_of: "person:someone",
  };
}

class Program {
  static asked = 0;
  readonly frames: Delivery[] = [];
  readonly context: string;
  readonly connection: string;
  readonly presence: EnvoyPresence;

  constructor(
    readonly service: SessionService,
    readonly clock: Timeline,
    readonly name = "program-1",
    readonly rights = rightsTo("ACME")
  ) {
    this.context = tokenAnswerContextId(rights, SESSION);
    this.connection = service.connect({ session: SESSION, program: name, rights }, (frame) =>
      this.frames.push(frame)
    );
    this.presence = {
      protocol: 1,
      session_id: SESSION,
      client_instance_id: name,
      instance_missing: false,
      plugin: "test",
      plugin_version: "1",
      machine_id: "machine",
      host: "host",
      dir: "/work",
      title: "session",
      capabilities: [],
    };
  }

  id(): string {
    Program.asked += 1;
    return Program.asked.toString(16).padStart(32, "0");
  }

  send(verb: Verb, body: string, change: Partial<Frame> = {}): void {
    const authority = encodeRoleRequestAuthority({ scope: this.rights });
    this.service.send(this.connection, {
      subject: sessionServiceSubject(verb, SESSION, this.context),
      headers: verb === "heartbeat" ? [] : [[ROLE_AUTHORITY_HEADER, authority]],
      body: new TextEncoder().encode(body),
      ...change,
    });
  }

  async ask(verb: Verb, body: string, change?: Partial<Frame>): Promise<Uint8Array> {
    const before = this.answers().length;
    this.send(verb, body, change);
    await this.clock.runUntil(this.clock.now());
    const answer = this.answers()[before];
    if (answer === undefined) throw new Error(`no answer to ${verb}`);
    return answer.body;
  }

  answers(): Delivery[] {
    return this.frames.filter(({ kind }) => kind === "answer");
  }

  live() {
    return this.frames
      .filter(({ kind }) => kind === "live")
      .map(({ headers, body }) => decodeSessionLiveCopy(SESSION, headers, body).copy);
  }

  listBody(change: Partial<SessionListChange> = {}): string {
    const { start = true } = change;
    return encodeSessionListRequest({
      request_id: this.id(),
      start,
      base: null,
      add: [],
      remove: [],
      whole: false,
      saved: [],
      new_session: false,
      ...(start ? { presence: this.presence } : {}),
      ...change,
    });
  }

  async list(change: Partial<SessionListChange> = {}) {
    const answer = decodeSessionListAnswer(await this.ask("list", this.listBody(change)));
    return "result" in answer ? answer.result : answer.refusal;
  }

  async stored(change: Partial<SessionListChange> = {}) {
    const answer = await this.list(change);
    if (!("status" in answer) || answer.status !== "stored") {
      throw new Error(`the list is ${"status" in answer ? answer.status : answer.code}`);
    }
    return answer;
  }

  async signIn(topics: readonly string[] = [A]) {
    await this.list({ new_session: true });
    return (await this.stored({ whole: true, new_session: true, add: topics })).list;
  }

  async end(list_id: string) {
    const body = encodeSessionListRequest({ request_id: this.id(), end: true, list_id });
    const answer = decodeSessionListAnswer(await this.ask("list", body));
    return "result" in answer ? answer.result : answer.refusal;
  }

  mailBody(from: { after?: number; reach?: number; mailbox_id?: string } = {}): string {
    const { after, reach, mailbox_id = "mailbox-1" } = from;
    return encodeSessionMailRequest({
      request_id: this.id(),
      after: new Map(after === undefined ? [] : [[SESSION, BigInt(after)]]),
      ...(reach === undefined ? {} : { reach: BigInt(reach) }),
      ...(after === undefined && reach === undefined ? {} : { mailbox_id }),
    });
  }

  async mail(from?: { after?: number; reach?: number; mailbox_id?: string }) {
    const answer = decodeSessionMailAnswer(await this.ask("mail", this.mailBody(from)));
    return "result" in answer ? answer.result : answer.refusal;
  }

  async page(from?: { after?: number; reach?: number; mailbox_id?: string }) {
    const answer = await this.mail(from);
    if ("code" in answer) throw new Error(`the page is ${answer.code}`);
    return answer;
  }

  receiptBody(
    change: Omit<Partial<SessionReceiptRequest>, "gaps"> & {
      readonly place?: SessionPlace;
      readonly gaps?: readonly SessionMailPageGap[];
    }
  ): string {
    const { place, gaps = [], ...rest } = change;
    return encodeSessionReceiptRequest({
      request_id: this.id(),
      mailbox_id: "mailbox-1",
      log_id: "log-1",
      places: new Map(place === undefined ? [] : [[SESSION, place]]),
      handled: null,
      gaps: gaps.map(gapName),
      given_again: [],
      ...rest,
    });
  }

  async receipt(
    change: Omit<Partial<SessionReceiptRequest>, "gaps"> & {
      readonly place?: SessionPlace;
      readonly gaps?: readonly SessionMailPageGap[];
    }
  ) {
    const answer = decodeSessionReceiptAnswer(await this.ask("receipt", this.receiptBody(change)));
    return "result" in answer ? answer.result.places.get(SESSION) : answer.refusal;
  }

  refuseBody(seq: number, reason: SessionRefuseReason, mailbox_id = "mailbox-1"): string {
    return encodeSessionRefuseRequest({
      request_id: this.id(),
      mailbox_id,
      session: SESSION,
      seq: BigInt(seq),
      reason,
    });
  }

  async refuse(
    seq: number,
    reason: SessionRefuseReason = { kind: "unreadable" },
    mailbox_id?: string
  ) {
    const body = this.refuseBody(seq, reason, mailbox_id);
    const answer = decodeSessionRefuseAnswer(await this.ask("refuse", body));
    return "result" in answer ? answer.result.status : answer.refusal;
  }

  async beat(mail: HeartbeatMailRequest | undefined = {}) {
    const body = encodeHeartbeatRequest({
      request_id: this.id(),
      presence: this.presence,
      ...(mail === undefined ? {} : { mail }),
    });
    const answer = decodeHeartbeatAnswer(await this.ask("heartbeat", body));
    if ("refusal" in answer) throw new Error(`the heartbeat is ${answer.refusal.code}`);
    return answer.result;
  }

  async known() {
    const { mail } = await this.beat();
    if (mail?.state !== "known") throw new Error("the mail part is unknown");
    return mail;
  }
}

function bench() {
  const clock = new Timeline(START);
  const service = new SessionService(clock);
  const store = (n: number, about: { readonly project?: string; readonly kind?: string } = {}) =>
    service.store(SESSION, { id: digest(n), body: envelopeText(`m${n}`), ...about });
  return {
    clock,
    service,
    store,
    program: new Program(service, clock),
    pass: (ms: number) => clock.runUntil(clock.now() + ms),
  };
}

const numbers = (page: SessionMailPage) => page.copies.map(({ seq }) => Number(seq));
const rules = (service: SessionService) => service.broken.map(({ rule }) => rule);
