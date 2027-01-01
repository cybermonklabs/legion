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
  type SessionMailPage,
  type SessionMailPageGap,
  type SessionPlace,
  type SessionReceiptRequest,
  type SessionRefuseReason,
  sessionServiceSubject,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { envelopeText } from "../envelope-text";
import { Timeline } from "../role-mail-runs/timeline";
import type { StoredMessage } from "./mailbox";
import { presenceOf } from "./presence";
import { SessionService } from "./service";
import type { Delivery, Frame, Verb } from "./types";
import { HOUR, SESSION, START } from "./words";

export { at, lost, noList, openLost, sessionNo } from "./words";

export { A, B, bench, C, digest, HOUR, numbers, Program, rightsTo, SESSION, START, TRY_AGAIN };

const A = "notifications.dispatch.ACME-1.>";
const B = "notifications.dispatch.ACME-2.>";
const C = "notifications.dispatch.ACME-3.>";
const TRY_AGAIN = { code: "unavailable", retry_after_ms: 1_000 };

const digest = (n: number) => n.toString(16).padStart(64, "0");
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

interface MailFrom {
  readonly after?: number | Readonly<Record<string, number>>;
  readonly reach?: number;
  readonly mailbox_id?: string;
}

class Program {
  static asked = 0;
  readonly frames: Delivery[] = [];
  readonly context: string;
  readonly connection: string;
  readonly presence: EnvoyPresence;
  lastNone: Pick<SessionListChange, "last_write" | "came_by"> = { last_write: null, came_by: null };

  constructor(
    readonly service: SessionService,
    readonly clock: Timeline,
    readonly name = "program-1",
    readonly rights = rightsTo("ACME"),
    readonly session = SESSION
  ) {
    this.context = tokenAnswerContextId(rights, session);
    this.connection = service.connect({ session, program: name, rights }, (frame) =>
      this.frames.push(frame)
    );
    this.presence = presenceOf(session, name);
  }

  id(): string {
    Program.asked += 1;
    return Program.asked.toString(16).padStart(32, "0");
  }

  send(verb: Verb, body: string, change: Partial<Frame> = {}): void {
    const authority = encodeRoleRequestAuthority({ scope: this.rights });
    this.service.send(this.connection, {
      subject: sessionServiceSubject(verb, this.session, this.context),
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
      .map(({ headers, body }) => decodeSessionLiveCopy(this.session, headers, body).copy);
  }

  listBody(change: Partial<SessionListChange> = {}): string {
    const { start = true, whole = false } = change;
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
      ...(whole ? this.lastNone : {}),
      ...change,
    });
  }

  async list(change: Partial<SessionListChange> = {}) {
    const answer = decodeSessionListAnswer(await this.ask("list", this.listBody(change)));
    if (!("result" in answer)) return answer.refusal;
    const { result } = answer;
    if (result.status === "no_list")
      this.lastNone = { last_write: result.last_write, came_by: result.came_by ?? null };
    return result;
  }

  async stored(change: Partial<SessionListChange> = {}) {
    const answer = await this.list(change);
    if (!("status" in answer) || answer.status !== "stored") {
      throw new Error(`the list is ${"status" in answer ? answer.status : answer.code}`);
    }
    return answer;
  }

  async signIn(topics: readonly string[] = [A], replaces?: readonly string[]) {
    return (await this.replaces(replaces, topics)).list;
  }

  /** @internal The first list of a new session that takes the place of others, and the answer to it. */
  async replaces(names: readonly string[] | undefined, topics: readonly string[] = [A]) {
    const replaces = names === undefined ? {} : { replaces: names };
    await this.list({ new_session: true, ...replaces });
    return this.stored({ whole: true, new_session: true, add: topics, ...replaces });
  }

  async end(list_id: string) {
    const body = encodeSessionListRequest({ request_id: this.id(), end: true, list_id });
    const answer = decodeSessionListAnswer(await this.ask("list", body));
    return "result" in answer ? answer.result : answer.refusal;
  }

  /** @internal A number in `after` is one of the own mailbox. */
  mailBody(from: MailFrom = {}): string {
    const { after = {}, reach, mailbox_id = "mailbox-1" } = from;
    const numbers = Object.entries(typeof after === "number" ? { [this.session]: after } : after);
    return encodeSessionMailRequest({
      request_id: this.id(),
      after: new Map(numbers.map(([session, seq]) => [session, BigInt(seq)])),
      ...(reach === undefined ? {} : { reach: BigInt(reach) }),
      ...(numbers.length === 0 && reach === undefined ? {} : { mailbox_id }),
    });
  }

  async mail(from?: MailFrom) {
    const answer = decodeSessionMailAnswer(await this.ask("mail", this.mailBody(from)));
    return "result" in answer ? answer.result : answer.refusal;
  }

  async page(from?: MailFrom) {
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
      places: new Map(place === undefined ? [] : [[this.session, place]]),
      handled: null,
      gaps: gaps.map(({ session, gap_id }) => ({ session, gap_id })),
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
    return "result" in answer ? answer.result.places.get(this.session) : answer.refusal;
  }

  /** @internal The places that the answer names, for each mailbox that the session reads. */
  async places(
    places: Readonly<Record<string, SessionPlace>>,
    gaps: readonly SessionMailPageGap[] = []
  ) {
    const body = this.receiptBody({ places: new Map(Object.entries(places)), gaps });
    const answer = decodeSessionReceiptAnswer(await this.ask("receipt", body));
    return "result" in answer ? answer.result.places : answer.refusal;
  }

  refuseBody(
    seq: number,
    reason: SessionRefuseReason,
    mailbox_id = "mailbox-1",
    session = this.session
  ): string {
    return encodeSessionRefuseRequest({
      request_id: this.id(),
      mailbox_id,
      session,
      seq: BigInt(seq),
      reason,
    });
  }

  async refuse(
    seq: number,
    reason: SessionRefuseReason = { kind: "unreadable" },
    mailbox_id?: string,
    session?: string
  ) {
    const body = this.refuseBody(seq, reason, mailbox_id, session);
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

  /** @internal The program stops: its presence ends, and its list stands. */
  async leave() {
    const body = encodeHeartbeatRequest({ request_id: this.id(), end: this.name });
    return decodeHeartbeatAnswer(await this.ask("heartbeat", body));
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
    /** @internal A program of another session. */
    another: (session: string, rights = rightsTo("ACME")) =>
      new Program(service, clock, `program-of-${session.slice(-2)}`, rights, session),
    /** @internal Mail for a session that the bench does not run, one after another. */
    storeFor: (
      session: string,
      n: number,
      about: Omit<Partial<StoredMessage>, "id" | "body"> = {}
    ) => service.store(session, { id: digest(n), body: envelopeText(`m${n}`), ...about }),
    pass: (ms: number) => clock.runUntil(clock.now() + ms),
  };
}

const numbers = (page: SessionMailPage) => page.copies.map(({ seq }) => Number(seq));
