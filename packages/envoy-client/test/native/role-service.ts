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
  encodeHeartbeatAnswer,
  encodeRoleCatchupAnswer,
  encodeRoleClaimAnswer,
  encodeRoleEndAnswer,
  encodeRoleLeaseRead,
  encodeRolePush,
  type RoleMailCopy,
  roleServiceReplyPrefix,
  sessionLiveSubject,
  sessionReplyPrefix,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { headers, type Msg, type NatsConnection } from "@nats-io/nats-core";
import { envelopeText } from "./envelope-text";

interface Holder {
  readonly session: string;
  readonly process: string;
  readonly epoch: bigint;
  context: string;
}

interface Role {
  holder: Holder | undefined;
  readonly mail: { readonly copy: RoleMailCopy; readonly project: string }[];
}

export class StandInRoleService {
  readonly seen: string[] = [];
  readonly faults: string[] = [];
  readonly #connection: NatsConnection;
  readonly #roles = new Map<string, Role>();
  #epoch = 1_800_000_000_000_000n;
  #seq = 0n;
  instead: ((verb: string) => string | "nothing" | undefined) | undefined;

  constructor(connection: NatsConnection) {
    this.#connection = connection;
    const answer = (message: Msg, serve: () => string) => {
      const verb = message.subject.split(".")[3] ?? "";
      this.seen.push(verb);
      const raw = this.instead?.(verb) ?? serve();
      if (raw !== "nothing") message.respond(raw);
    };
    connection.subscribe("envoy.roles.v1.>", {
      callback: (_error, message) => answer(message, () => this.#serve(message)),
    });
    connection.subscribe("envoy.catchup.v1.heartbeat.>", {
      callback: (_error, message) =>
        answer(message, () => {
          const [session = "", context = ""] = message.subject.split(".").slice(5);
          this.#replyIsUnder(message, `${sessionReplyPrefix(session, context)}.catchup.`);
          const request = decodeHeartbeatRequest(message.data, session);
          const presence = "end" in request ? "ended" : "stands";
          if (presence === "ended") this.seen[this.seen.length - 1] = "end";
          return encodeHeartbeatAnswer({ request_id: request.request_id, result: { presence } });
        }),
    });
  }

  store(role: string, project: string, text: string, about = project): void {
    this.#seq += 1n;
    const digest = this.#seq.toString(16).padStart(64, "0");
    const { mail } = this.#role(role, project);
    mail.push({
      project: about,
      copy: {
        copy: digest,
        seq: this.#seq,
        first_at: 1,
        repeat: false,
        publication_digest: digest,
        origin_subject: "envoy.roles.v1.send.session.ses_a.c",
        origin_project: about,
        body: envelopeText(text),
      },
    });
    this.push(role, project);
  }

  push(role: string, project: string, epoch = this.#role(role, project).holder?.epoch): void {
    const { holder } = this.#role(role, project);
    if (holder === undefined || epoch === undefined) return;
    this.#connection.publish(
      sessionLiveSubject(holder.session, holder.context),
      encodeRolePush({ role, holder_epoch: Number(epoch) })
    );
  }

  frame(role: string, project: string): void {
    const { holder } = this.#role(role, project);
    if (holder === undefined) return;
    const header = headers();
    header.set("Nats-Stream", "ENVOY_NOTIFICATIONS");
    this.#connection.publish(
      sessionLiveSubject(holder.session, holder.context),
      encodeRolePush({ role, holder_epoch: Number(holder.epoch) }),
      { headers: header }
    );
  }

  waiting(role: string, project: string): number {
    return this.#role(role, project).mail.length;
  }

  #role(role: string, project: string): Role {
    const key = `${project}/${role}`;
    const known = this.#roles.get(key) ?? { holder: undefined, mail: [] };
    this.#roles.set(key, known);
    return known;
  }

  #replyIsUnder(message: Msg, prefix: string): void {
    if (!message.reply?.startsWith(prefix)) {
      this.faults.push(`${message.subject} asks for its answer at ${message.reply}`);
    }
  }

  #rightsOf(message: Msg, session: string, context: string): CanonicalScope | undefined {
    const authority = decodeRoleRequestAuthority(
      message.headers?.get("Envoy-Role-Authority") ?? ""
    );
    if (!("scope" in authority)) return undefined;
    return tokenAnswerContextId(authority.scope, session) === context ? authority.scope : undefined;
  }

  #serve(message: Msg): string {
    const [verb = "", , session = "", context = ""] = message.subject.split(".").slice(3);
    this.#replyIsUnder(message, `${roleServiceReplyPrefix("session", session, context)}.`);
    const rights = this.#rightsOf(message, session, context);
    if (rights === undefined) {
      this.faults.push(`${verb} states rights that are not those of its subject`);
      return encodeRoleEndAnswer({ result: "unavailable", retry_after_ms: 60_000 });
    }
    const maySee = (project: string) => rights.projects.includes(project);
    switch (verb) {
      case "claim": {
        const request = decodeRoleClaimRequest(message.data);
        if (!maySee(request.project)) {
          return encodeRoleClaimAnswer({ result: "refused", reason: "not_allowed" });
        }
        const role = this.#role(request.role, request.project);
        if (role.holder?.process !== request.client_instance_id) {
          this.#epoch += 1n;
          role.holder = {
            session,
            process: request.client_instance_id,
            epoch: this.#epoch,
            context,
          };
        }
        role.holder.context = context;
        return encodeRoleClaimAnswer({ result: "held", holder_epoch: role.holder.epoch });
      }
      case "read": {
        const request = decodeRoleLeaseReadRequest(message.data);
        if (request === undefined) throw new Error("no read");
        const { holder } = this.#role(request.role, request.project);
        if (holder === undefined) return encodeRoleLeaseRead({ result: "no_lease" });
        return encodeRoleLeaseRead({
          result: "lease",
          holder_epoch: holder.epoch,
          holder: {
            session: holder.session,
            client_instance_id: holder.process,
            holder_state: "live",
            last_seen: null,
            handed_back: false,
          },
        });
      }
      case "catchup": {
        const request = decodeRoleCatchupRequest(message.data);
        const { mail } = this.#role(request.role, request.project);
        const after = mail.filter(({ copy }) => copy.seq > request.after);
        return encodeRoleCatchupAnswer({
          result: "page",
          next: after.at(-1)?.copy.seq ?? request.after,
          more: false,
          gap_at: null,
          copies: after.filter(({ project }) => maySee(project)).map(({ copy }) => copy),
        });
      }
      case "release": {
        const request = decodeRoleReleaseRequest(message.data);
        this.#role(request.role, request.project).holder = undefined;
        return encodeRoleEndAnswer({ result: "done" });
      }
      default: {
        const request =
          verb === "receipt"
            ? decodeRoleReceiptRequest(message.data)
            : decodeRoleRefuseRequest(message.data);
        const { mail } = this.#role(request.role, request.project);
        const index = mail.findIndex(({ copy }) => copy.copy === request.copy);
        if (index !== -1) mail.splice(index, 1);
        return encodeRoleEndAnswer({ result: "done" });
      }
    }
  }
}
