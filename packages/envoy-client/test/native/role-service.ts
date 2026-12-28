import {
  type CanonicalScope,
  decodeHeartbeatRequest,
  decodeRoleCatchupRequest,
  decodeRoleClaimRequest,
  decodeRoleLeaseReadRequest,
  decodeRoleReceiptRequest,
  decodeRoleRefuseRequest,
  decodeRoleReleaseRequest,
  decodeRoleRequestAuthority,
  ENVOY_CATCHUP_PREFIX,
  ENVOY_CATCHUP_REPLY_TOKEN,
  ENVOY_HEARTBEAT_VERB,
  ENVOY_ROLE_CALL_VERBS,
  ENVOY_ROLE_SERVICE_PREFIX,
  type EnvoyPresence,
  encodeHeartbeatAnswer,
  encodeRoleCatchupAnswer,
  encodeRoleClaimAnswer,
  encodeRoleEndAnswer,
  encodeRoleLeaseRead,
  encodeRolePush,
  type HeartbeatRefusal,
  ROLE_AUTHORITY_HEADER,
  type RoleClaimRequest,
  type RoleLeaseHolder,
  type RoleMailCopy,
  roleServiceReplyPrefix,
  sessionLiveSubject,
  sessionReplyPrefix,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { headers, type Msg, type NatsConnection } from "@nats-io/nats-core";
import { type NativeClock, systemClock } from "../../src/native/clock";
import { envelopeText } from "./envelope-text";

const LIVE_MS = 300_000;
const QUEUE = "envoy-roles";

export interface Connections {
  readonly calls: NatsConnection;
  readonly pushes: NatsConnection;
  readonly heartbeats?: NatsConnection;
}

export type Verb =
  | "heartbeat"
  | "end"
  | "claim"
  | "read"
  | "catchup"
  | "receipt"
  | "refuse"
  | "release";

export interface Fault {
  readonly request?: "lost" | { readonly lateBy: number };
  readonly answer?:
    | "lost"
    | { readonly lateBy: number }
    | { readonly raw: string }
    | { readonly refusal: HeartbeatRefusal };
}

export interface Holder {
  readonly session: string;
  readonly process: string;
  readonly epoch: bigint;
  context: string;
  at: number;
  released: boolean;
  handedBack: boolean;
}

interface Stored {
  readonly copy: RoleMailCopy;
  readonly about: string;
}

interface Role {
  readonly role: string;
  readonly project: string;
  holder: Holder | undefined;
  mail: Stored[];
  gapAt: number | null;
}

export interface Asked {
  readonly at: number;
  readonly verb: Verb;
  readonly role: string;
  readonly text: string;
  /** The context that its subject names, which stands for the rights it went out under. */
  readonly context: string;
  /** The answer that went out, if one did, and when. */
  said?: string;
  saidAt?: number;
}

export class StandInRoleService {
  readonly asked: Asked[] = [];
  /** Names the fault of a call as it comes, before the ones that `plan` has set. */
  faultAt: ((verb: Verb) => Fault | undefined) | undefined;
  readonly faults: string[] = [];
  readonly refused: string[] = [];
  pageSize = 100;
  instead: ((verb: Verb) => string | undefined) | undefined;
  isSilentTo: (text: string) => boolean = () => false;
  heartbeatsWait: number | undefined;
  readonly presences: EnvoyPresence[] = [];
  readonly #pushes: NatsConnection;
  readonly #heartbeats: NatsConnection | undefined;
  readonly #clock: NativeClock;
  readonly #roles = new Map<string, Role>();
  readonly #beats = new Map<string, number>();
  readonly #planned = new Map<Verb, Fault[]>();
  #epoch = 1_800_000_000_000_000n;
  #seq = 0n;

  constructor({ calls, pushes, heartbeats }: Connections, clock: NativeClock = systemClock) {
    this.#pushes = pushes;
    this.#heartbeats = heartbeats;
    this.#clock = clock;
    for (const verb of ENVOY_ROLE_CALL_VERBS) {
      calls.subscribe(`${ENVOY_ROLE_SERVICE_PREFIX}${verb}.>`, {
        queue: QUEUE,
        callback: (error, message) => {
          if (error === null) this.#answer(message, verb);
        },
      });
    }
    heartbeats?.subscribe(`${ENVOY_CATCHUP_PREFIX}${ENVOY_HEARTBEAT_VERB}.>`, {
      callback: (_error, message) => this.#answer(message, "heartbeat"),
    });
  }

  get seen(): string[] {
    return this.asked.map(({ verb }) => verb);
  }

  plan(verb: Verb, ...faults: readonly Fault[]): void {
    this.#planned.set(verb, [...(this.#planned.get(verb) ?? []), ...faults]);
  }

  role(role: string, project = "ACME"): Role {
    const key = `${project}/${role}`;
    const known = this.#roles.get(key) ?? {
      role,
      project,
      holder: undefined,
      mail: [],
      gapAt: null,
    };
    this.#roles.set(key, known);
    return known;
  }

  store(
    text: string,
    options: {
      readonly role?: string;
      readonly project?: string;
      readonly about?: string;
      readonly body?: string;
      readonly origin?: string;
      readonly push?: boolean;
    } = {}
  ): void {
    const role = this.role(options.role ?? "reviewer", options.project);
    this.#seq += 1n;
    const digest = this.#seq.toString(16).padStart(64, "0");
    role.mail.push({
      about: options.about ?? role.project,
      copy: {
        copy: digest,
        seq: this.#seq,
        first_at: Math.floor(this.#clock.now()),
        repeat: false,
        publication_digest: digest,
        origin_subject: options.origin ?? "envoy.roles.v1.send.dispatch.dispatch",
        origin_project: options.about ?? role.project,
        body: options.body ?? envelopeText(text),
      },
    });
    if (options.push !== false) this.push(role.role, role.project);
  }

  push(role: string, project = "ACME", epoch?: bigint, header?: Record<string, string>): void {
    const { holder } = this.role(role, project);
    if (holder === undefined) return;
    const made = headers();
    for (const [name, value] of Object.entries(header ?? {})) made.set(name, value);
    this.#pushes.publish(
      sessionLiveSubject(holder.session, holder.context),
      encodeRolePush({ role, holder_epoch: Number(epoch ?? holder.epoch) }),
      header === undefined ? {} : { headers: made }
    );
  }

  pushAgainEvery(ms: number): () => void {
    const again = setInterval(() => {
      for (const { role, project, mail } of this.#roles.values()) {
        if (mail.length > 0) this.push(role, project);
      }
    }, ms);
    return () => clearInterval(again);
  }

  waiting(role = "reviewer", project = "ACME"): number {
    return this.role(role, project).mail.length;
  }

  give(role: string, session: string, process = "other"): Holder {
    this.#epoch += 1n;
    const holder = {
      session,
      process,
      epoch: this.#epoch,
      context: "0".repeat(64),
      at: this.#clock.now(),
      released: false,
      handedBack: false,
    };
    this.role(role).holder = holder;
    this.#beats.set(session + process, Number.POSITIVE_INFINITY);
    return holder;
  }

  loseLeases(): void {
    for (const role of this.#roles.values()) role.holder = undefined;
  }

  isLive(session: string, process: string): boolean {
    const at = this.#beats.get(session + process);
    return at !== undefined && this.#clock.now() - at <= LIVE_MS;
  }

  beat(session: string, process: string): void {
    this.#beats.set(session + process, this.#clock.now());
  }

  #answer(message: Msg, named: Verb): void {
    const { verb, text, role } = this.#read(message, named);
    const { ctx: context } = callerOf(message);
    const asked: Asked = { at: this.#clock.now(), verb, role, text, context };
    this.asked.push(asked);
    if (this.isSilentTo(text)) return;
    const fault = this.faultAt?.(verb) ?? this.#planned.get(verb)?.shift();
    if (fault?.request === "lost") return;
    const send = this.#answersAt(message, named);
    const respond = (answer: string) => {
      asked.said = answer;
      asked.saidAt = this.#clock.now();
      send(answer);
    };
    const serve = () => {
      const answer = fault?.answer;
      const planned = typeof answer === "object" ? answer : undefined;
      let notDone = this.instead?.(verb);
      if (planned !== undefined && "raw" in planned) notDone = planned.raw;
      if (planned !== undefined && "refusal" in planned) {
        notDone = refusalOf(message, planned.refusal);
      }
      const said = notDone ?? this.#serve(message, verb);
      if (answer === "lost") return;
      if (planned !== undefined && "lateBy" in planned) {
        this.#clock.setTimer(planned.lateBy, () => respond(said));
      } else respond(said);
    };
    if (fault?.request === undefined) serve();
    else this.#clock.setTimer(fault.request.lateBy, serve);
  }

  #answersAt(message: Msg, named: Verb): (answer: string) => void {
    if (named !== "heartbeat") return (answer) => message.respond(answer);
    const { sid, ctx } = callerOf(message);
    if (message.reply) this.faults.push(`a heartbeat asks for its answer at ${message.reply}`);
    const { request_id } = decodeHeartbeatRequest(message.data, sid);
    const address = `${sessionReplyPrefix(sid, ctx)}.${ENVOY_CATCHUP_REPLY_TOKEN}.${request_id}`;
    return (answer) => this.#heartbeats?.publish(address, answer);
  }

  #read(message: Msg, named: Verb): { verb: Verb; text: string; role: string } {
    if (named === "heartbeat") {
      const { sid } = callerOf(message);
      const request = decodeHeartbeatRequest(message.data, sid);
      const verb = "end" in request ? "end" : "heartbeat";
      return { verb, text: verb, role: "" };
    }
    const { role, ...rest } = readCall(named, message);
    const words = [
      rest.mode,
      rest.previous_session_id === undefined ? undefined : `after ${rest.previous_session_id}`,
      rest.if_epoch === undefined ? undefined : `seen ${rest.if_epoch}`,
      rest.holder_epoch,
      rest.after === undefined ? undefined : `after ${rest.after}`,
      rest.copy === undefined ? undefined : `m${BigInt(`0x${rest.copy}`)}`,
      rest.reason?.kind,
    ].filter((word) => word !== undefined);
    return { verb: named, role, text: [named, role, ...words].join(" ") };
  }

  #serve(message: Msg, verb: Verb): string {
    const { sid, ctx } = callerOf(message);
    if (verb === "heartbeat" || verb === "end") {
      const request = decodeHeartbeatRequest(message.data, sid);
      if ("end" in request) this.#beats.delete(sid + request.end);
      else {
        this.presences.push(request.presence);
        this.beat(sid, request.presence.client_instance_id);
      }
      if (this.heartbeatsWait !== undefined) {
        return encodeHeartbeatAnswer({
          request_id: request.request_id,
          refusal: { code: "unavailable", retry_after_ms: this.heartbeatsWait },
        });
      }
      const presence = "end" in request ? "ended" : "stands";
      return encodeHeartbeatAnswer({ request_id: request.request_id, result: { presence } });
    }
    this.#replyIsUnder(message, `${roleServiceReplyPrefix("session", sid, ctx)}.`);
    const rights = rightsOf(message, sid, ctx);
    if (rights === undefined) {
      this.faults.push(`${verb} states rights that are not those of its subject`);
      return JSON.stringify({ protocol: 1, result: "unavailable", retry_after_ms: 60_000 });
    }
    const { role: name, project } = readCall(verb, message);
    const role = this.role(name, project);
    const maySee = (about: string) => rights.projects.includes(about);
    if (verb === "claim") {
      return encodeRoleClaimAnswer(
        maySee(project)
          ? this.#claim(role, decodeRoleClaimRequest(message.data), sid, ctx)
          : { result: "refused", reason: "not_allowed" }
      );
    }
    const { holder } = role;
    if (verb === "read") {
      if (!maySee(project) && (holder === undefined || holder.released || holder.session !== sid)) {
        return encodeRoleLeaseRead({ result: "not_allowed" });
      }
      if (holder === undefined) return encodeRoleLeaseRead({ result: "no_lease" });
      return encodeRoleLeaseRead({
        result: "lease",
        holder_epoch: holder.epoch,
        holder: holder.released ? null : this.#shown(holder),
      });
    }
    const { holder_epoch } = readCall(verb, message);
    const isMine =
      holder?.session === sid && holder.epoch === holder_epoch && holder.released === false;
    if (verb === "catchup") {
      if (!maySee(project)) return encodeRoleCatchupAnswer({ result: "not_allowed" });
      if (!isMine) {
        const result = holder === undefined ? "claim_again" : "superseded";
        return encodeRoleCatchupAnswer({ result });
      }
      return this.#page(role, holder, decodeRoleCatchupRequest(message.data).after, maySee);
    }
    if (!isMine) {
      return encodeRoleEndAnswer({ result: holder === undefined ? "claim_again" : "superseded" });
    }
    if (verb === "release") {
      if (decodeRoleReleaseRequest(message.data).mode === "hand_back") holder.handedBack = true;
      else holder.released = true;
      holder.at = this.#clock.now();
    } else {
      const { copy } = readCall(verb, message);
      const isThere = role.mail.some((stored) => stored.copy.copy === copy);
      role.mail = role.mail.filter((stored) => stored.copy.copy !== copy);
      if (verb === "refuse" && isThere)
        this.refused.push(decodeRoleRefuseRequest(message.data).reason.kind);
    }
    return encodeRoleEndAnswer({ result: "done" });
  }

  #claim(role: Role, request: RoleClaimRequest, sid: string, ctx: string) {
    const { holder } = role;
    const process = request.client_instance_id;
    const now = this.#clock.now();
    const isFree =
      holder === undefined || holder.released || (holder.handedBack && now - holder.at > LIVE_MS);
    if (!isFree) {
      const isSame = holder.session === sid && holder.process === process;
      if (isSame && !holder.handedBack) {
        holder.context = ctx;
        return { result: "held", holder_epoch: holder.epoch } as const;
      }
      const isLast = holder.session === request.previous_session_id && holder.process === process;
      const byForce =
        request.mode === "hard" &&
        (request.if_epoch === undefined || request.if_epoch === holder.epoch);
      if (!isSame && !isLast && !byForce && this.isLive(holder.session, holder.process)) {
        return { result: "refused", reason: "held_by_other", holder: this.#shown(holder) } as const;
      }
    }
    this.#epoch += 1n;
    role.holder = {
      session: sid,
      process,
      epoch: this.#epoch,
      context: ctx,
      at: now,
      released: false,
      handedBack: false,
    };
    return { result: "held", holder_epoch: this.#epoch } as const;
  }

  #page(role: Role, holder: Holder, after: bigint, maySee: (about: string) => boolean): string {
    const left = role.mail.filter(({ copy }) => copy.seq > after);
    const looked = left.slice(0, this.pageSize);
    return encodeRoleCatchupAnswer({
      result: "page",
      next: looked.at(-1)?.copy.seq ?? after,
      more: left.length > looked.length,
      gap_at: role.gapAt,
      copies: looked
        .filter(({ about }) => maySee(about))
        .map(({ copy }) => ({ ...copy, repeat: copy.first_at < holder.at })),
    });
  }

  #shown(holder: Holder): RoleLeaseHolder {
    return {
      session: holder.session,
      client_instance_id: holder.process,
      holder_state: this.isLive(holder.session, holder.process) ? "live" : "gone",
      last_seen: null,
      handed_back: holder.handedBack,
    };
  }

  #replyIsUnder(message: Msg, prefix: string): void {
    if (!message.reply?.startsWith(prefix)) {
      this.faults.push(`${message.subject} asks for its answer at ${message.reply}`);
    }
  }
}

function refusalOf(message: Msg, refusal: HeartbeatRefusal): string {
  const { request_id } = decodeHeartbeatRequest(message.data, callerOf(message).sid);
  return encodeHeartbeatAnswer({ request_id, refusal });
}

interface AnyCall {
  readonly role: string;
  readonly project: string;
  readonly mode?: string;
  readonly previous_session_id?: string;
  readonly if_epoch?: bigint;
  readonly holder_epoch?: bigint;
  readonly after?: bigint;
  readonly copy?: string;
  readonly reason?: { readonly kind: string };
}

function readCall(verb: Verb, { data }: Msg): AnyCall {
  switch (verb) {
    case "claim":
      return decodeRoleClaimRequest(data);
    case "read": {
      const request = decodeRoleLeaseReadRequest(data);
      if (request === undefined) throw new Error("no read of a holder");
      return request;
    }
    case "catchup":
      return decodeRoleCatchupRequest(data);
    case "receipt":
      return decodeRoleReceiptRequest(data);
    case "refuse":
      return decodeRoleRefuseRequest(data);
    case "release":
      return decodeRoleReleaseRequest(data);
    default:
      throw new Error(`${verb} is no call of a role`);
  }
}

function callerOf({ subject }: Msg): { sid: string; ctx: string } {
  const [sid = "", ctx = ""] = subject.split(".").slice(5);
  return { sid, ctx };
}

function rightsOf(message: Msg, sid: string, ctx: string): CanonicalScope | undefined {
  const authority = decodeRoleRequestAuthority(message.headers?.get(ROLE_AUTHORITY_HEADER) ?? "");
  if (!("scope" in authority)) return undefined;
  return tokenAnswerContextId(authority.scope, sid) === ctx ? authority.scope : undefined;
}
