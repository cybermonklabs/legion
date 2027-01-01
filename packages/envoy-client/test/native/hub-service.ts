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
  ROLE_AUTHORITY_HEADER,
  type RoleMailCopy,
  roleServiceReplyPrefix,
  sessionLiveSubject,
  sessionServiceReplyPrefix,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { headers, type Msg, type NatsConnection } from "@nats-io/nats-core";
import { type NativeClock, systemClock } from "../../src/native/clock";
import { envelopeText } from "./envelope-text";

const LIVE_MS = 300_000;
const PAGE = 100;
const QUEUE = "envoy-roles";

export type Verb =
  | "heartbeat"
  | "end"
  | "claim"
  | "read"
  | "catchup"
  | "receipt"
  | "refuse"
  | "release";

type LostOrLate = "lost" | { readonly lateBy: number };

interface Holder {
  readonly session: string;
  readonly process: string;
  readonly epoch: bigint;
  readonly at: number;
  context: string;
  released: boolean;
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
}

interface RoleCall {
  readonly role: string;
  readonly project: string;
  readonly holder_epoch?: bigint;
  readonly copy?: string;
}

export class StandInRoleService {
  readonly asked: { readonly at: number; readonly verb: Verb }[] = [];
  readonly faults: string[] = [];
  readonly presences: EnvoyPresence[] = [];
  readonly receipts: string[] = [];
  instead: ((verb: Verb) => string | undefined) | undefined;
  isSilentTo: (verb: Verb) => boolean = () => false;
  readonly #pushes: NatsConnection;
  readonly #heartbeats: NatsConnection;
  readonly #clock: NativeClock;
  readonly #roles = new Map<string, Role>();
  readonly #beats = new Map<string, number>();
  readonly #requests = new Map<Verb, LostOrLate[]>();
  #epoch = 1_800_000_000_000_000n;
  #seq = 0n;

  constructor(
    connections: {
      readonly calls: NatsConnection;
      readonly pushes: NatsConnection;
      readonly heartbeats: NatsConnection;
    },
    clock: NativeClock = systemClock
  ) {
    this.#pushes = connections.pushes;
    this.#heartbeats = connections.heartbeats;
    this.#clock = clock;
    for (const verb of ENVOY_ROLE_CALL_VERBS) {
      connections.calls.subscribe(`${ENVOY_ROLE_SERVICE_PREFIX}${verb}.>`, {
        queue: QUEUE,
        callback: (error, message) => {
          if (error === null) this.#answer(message, verb);
        },
      });
    }
    connections.heartbeats.subscribe(`${ENVOY_CATCHUP_PREFIX}${ENVOY_HEARTBEAT_VERB}.session.*.*`, {
      callback: (_error, message) => this.#answer(message, "heartbeat"),
    });
  }

  get seen(): Verb[] {
    return this.asked.map(({ verb }) => verb);
  }

  planRequests(verb: Verb, ...requests: readonly LostOrLate[]): void {
    this.#requests.set(verb, [...(this.#requests.get(verb) ?? []), ...requests]);
  }

  role(role: string, project = "ACME"): Role {
    const key = `${project}/${role}`;
    const known = this.#roles.get(key) ?? { role, project, holder: undefined, mail: [] };
    this.#roles.set(key, known);
    return known;
  }

  store(
    text: string,
    options: {
      readonly project?: string;
      readonly about?: string;
      readonly push?: boolean;
      readonly payload?: string;
    } = {}
  ): void {
    const role = this.role("reviewer", options.project);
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
        origin_subject: "envoy.roles.v1.send.dispatch.dispatch",
        origin_project: options.about ?? role.project,
        body: JSON.stringify({ ...JSON.parse(envelopeText(text)), payload: options.payload }),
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

  waiting(): number {
    return this.role("reviewer").mail.length;
  }

  isLive(session: string, process: string): boolean {
    const at = this.#beats.get(session + process);
    return at !== undefined && this.#clock.now() - at <= LIVE_MS;
  }

  #answer(message: Msg, named: Verb): void {
    const verb = this.#verbOf(message, named);
    this.asked.push({ at: this.#clock.now(), verb });
    if (this.isSilentTo(verb)) return;
    const request = this.#requests.get(verb)?.shift();
    if (request === "lost") return;
    const respond = this.#answersAt(message, named);
    const serve = () => respond(this.instead?.(verb) ?? this.#serve(message, verb));
    if (request === undefined) serve();
    else this.#clock.setTimer(request.lateBy, serve);
  }

  #answersAt(message: Msg, named: Verb): (answer: string) => void {
    if (named !== "heartbeat") return (answer) => message.respond(answer);
    const { sid, ctx } = callerOf(message);
    if (message.reply) this.faults.push(`a heartbeat asks for its answer at ${message.reply}`);
    const { request_id } = decodeHeartbeatRequest(message.data, sid);
    const address = `${sessionServiceReplyPrefix(sid, ctx)}.${request_id}`;
    return (answer) => this.#heartbeats.publish(address, answer);
  }

  #verbOf(message: Msg, named: Verb): Verb {
    if (named !== "heartbeat") return named;
    return "end" in decodeHeartbeatRequest(message.data, callerOf(message).sid) ? "end" : named;
  }

  #serve(message: Msg, verb: Verb): string {
    const { sid, ctx } = callerOf(message);
    if (verb === "heartbeat" || verb === "end") {
      const request = decodeHeartbeatRequest(message.data, sid);
      const { request_id } = request;
      if ("end" in request) {
        this.#beats.delete(sid + request.end);
        return encodeHeartbeatAnswer({ request_id, result: { presence: "ended" } });
      }
      this.presences.push(request.presence);
      this.#beats.set(sid + request.presence.client_instance_id, this.#clock.now());
      return encodeHeartbeatAnswer({ request_id, result: { presence: "stands" } });
    }
    if (!message.reply?.startsWith(`${roleServiceReplyPrefix("session", sid, ctx)}.`)) {
      this.faults.push(`${message.subject} asks for its answer at ${message.reply}`);
    }
    const rights = rightsOf(message, sid, ctx);
    if (rights === undefined) {
      this.faults.push(`${verb} states rights that are not those of its subject`);
      return JSON.stringify({ protocol: 1, result: "unavailable", retry_after_ms: 60_000 });
    }
    const call = readCall(verb, message);
    const role = this.role(call.role, call.project);
    const maySee = (about: string) => rights.projects.includes(about);
    if (verb === "claim") {
      if (!maySee(call.project)) {
        return encodeRoleClaimAnswer({ result: "refused", reason: "not_allowed" });
      }
      const process = decodeRoleClaimRequest(message.data).client_instance_id;
      return encodeRoleClaimAnswer({
        result: "held",
        holder_epoch: this.#claim(role, sid, process, ctx).epoch,
      });
    }
    const { holder } = role;
    if (verb === "read") {
      if (!maySee(call.project)) return encodeRoleLeaseRead({ result: "not_allowed" });
      if (holder === undefined) return encodeRoleLeaseRead({ result: "no_lease" });
      return encodeRoleLeaseRead({
        result: "lease",
        holder_epoch: holder.epoch,
        holder: holder.released
          ? null
          : {
              session: holder.session,
              client_instance_id: holder.process,
              holder_state: this.isLive(holder.session, holder.process) ? "live" : "gone",
              last_seen: null,
              handed_back: false,
            },
      });
    }
    const isMine =
      holder?.session === sid && holder.epoch === call.holder_epoch && holder.released === false;
    if (verb === "catchup") {
      if (!maySee(call.project)) return encodeRoleCatchupAnswer({ result: "not_allowed" });
      if (!isMine) {
        const result = holder === undefined ? "claim_again" : "superseded";
        return encodeRoleCatchupAnswer({ result });
      }
      const { after } = decodeRoleCatchupRequest(message.data);
      const left = role.mail.filter(({ copy }) => copy.seq > after);
      const looked = left.slice(0, PAGE);
      return encodeRoleCatchupAnswer({
        result: "page",
        next: looked.at(-1)?.copy.seq ?? after,
        more: left.length > looked.length,
        gap_at: null,
        copies: looked
          .filter(({ about }) => maySee(about))
          .map(({ copy }) => ({ ...copy, repeat: copy.first_at < holder.at })),
      });
    }
    if (!isMine) {
      return encodeRoleEndAnswer({ result: holder === undefined ? "claim_again" : "superseded" });
    }
    if (verb === "release") holder.released = true;
    else {
      if (verb === "receipt" && role.mail.some(({ copy }) => copy.copy === call.copy)) {
        this.receipts.push(decodeRoleReceiptRequest(message.data).copy);
      }
      role.mail = role.mail.filter(({ copy }) => copy.copy !== call.copy);
    }
    return encodeRoleEndAnswer({ result: "done" });
  }

  #claim(role: Role, session: string, process: string, context: string): Holder {
    const { holder } = role;
    if (holder !== undefined && !holder.released && holder.session === session) {
      holder.context = context;
      return holder;
    }
    this.#epoch += 1n;
    const next = {
      session,
      process,
      epoch: this.#epoch,
      at: this.#clock.now(),
      context,
      released: false,
    };
    role.holder = next;
    return next;
  }
}

function readCall(verb: Verb, { data }: Msg): RoleCall {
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
