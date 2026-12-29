import {
  type CanonicalScope,
  decodeHeartbeatAnswer,
  decodeRoleCatchupAnswer,
  decodeRoleClaimAnswer,
  decodeRoleEndAnswer,
  decodeRoleLeaseRead,
  decodeRolePush,
  ENVOY_HEARTBEAT_VERB,
  encodeHeartbeatRequest,
  encodeRoleCatchupRequest,
  encodeRoleClaimRequest,
  encodeRoleLeaseReadRequest,
  encodeRoleReceiptRequest,
  encodeRoleRefuseRequest,
  encodeRoleReleaseRequest,
  encodeRoleRequestAuthority,
  ROLE_AUTHORITY_HEADER,
  roleCallSubject,
  roleServiceReplyPrefix,
  sessionLiveSubject,
  sessionServiceReplyPrefix,
  sessionServiceSubject,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import {
  headers,
  type Msg,
  type MsgHdrs,
  type NatsConnection,
  PermissionViolationError,
} from "@nats-io/nats-core";
import { NatsConnectionImpl } from "@nats-io/nats-core/internal";
import type { HeartbeatAnswer } from "./heartbeat";
import type { FittedPresence } from "./presence";
import { Listener, ReplyInbox, randomToken } from "./reply-inbox";
import type { RoleAnswer, RoleRequest } from "./role";
import type { RoleMailOptions } from "./role-mail";

const FRAME_HEADER = "Nats-Stream";

type RoleWire = RoleMailOptions["wire"];

export interface RoleLinkEvents {
  readonly up: () => void;
  readonly down: () => void;
  readonly push: (role: string, epoch: bigint) => void;
  readonly warn: (text: string) => void;
}

export interface RoleLinkOptions extends RoleLinkEvents {
  readonly connection: NatsConnection;
  readonly rights: CanonicalScope;
  readonly session: string;
  readonly process: string;
  readonly presence: () => FittedPresence;
  readonly written: (capabilities: readonly string[]) => void;
}

export class RoleLink implements Omit<RoleWire, "close"> {
  readonly #options: RoleLinkOptions;
  readonly #context: string;
  readonly #authority: MsgHdrs;
  readonly #roles: ReplyInbox;
  readonly #catchup: ReplyInbox;
  readonly #pushes: Listener;
  readonly #refused = new Set<string>();
  #isOver = false;

  constructor(options: RoleLinkOptions) {
    const { connection, rights, session } = options;
    this.#options = options;
    this.#context = tokenAnswerContextId(rights, session);
    this.#authority = headers();
    this.#authority.set(ROLE_AUTHORITY_HEADER, encodeRoleRequestAuthority({ scope: rights }));
    this.#roles = new ReplyInbox(
      connection,
      `${roleServiceReplyPrefix("session", session, this.#context)}.${randomToken()}`
    );
    this.#catchup = new ReplyInbox(connection, sessionServiceReplyPrefix(session, this.#context));
    this.#pushes = new Listener(connection, sessionLiveSubject(session, this.#context), (message) =>
      this.#takePush(message)
    );
    void this.#watch();
  }

  send(call: RoleRequest, answer: (answer: RoleAnswer) => void): () => void {
    const { connection, session } = this.#options;
    const drop = this.#roles.request(
      randomToken(),
      (body) => {
        const read = this.#read(`a ${call.verb}`, () => answerOf(call.verb, body));
        if (read === undefined) return false;
        answer(read);
        return true;
      },
      (reply) =>
        connection.publish(roleCallSubject(call.verb, session, this.#context), bodyOf(call), {
          reply,
          headers: this.#authority,
        })
    );
    if (
      connection instanceof NatsConnectionImpl &&
      connection.protocol.transport.isClosed
    ) this.#options.down();
    return drop;
  }

  beat(end: boolean, answer: (answer: HeartbeatAnswer) => void): () => void {
    const { connection, session, process, presence } = this.#options;
    const said = end ? { end: process } : presence();
    if ("unfit" in said) {
      let isDropped = false;
      queueMicrotask(() => {
        if (!isDropped) answer({ result: "unfit", field: said.unfit });
      });
      return () => {
        isDropped = true;
      };
    }
    const request_id = randomToken();
    return this.#catchup.request(
      request_id,
      (body) => {
        const read = this.#read("a heartbeat", () => decodeHeartbeatAnswer(body));
        if (read === undefined || read.request_id !== request_id) return false;
        if ("result" in read) answer({ result: read.result.presence });
        else if (read.refusal.code === "unavailable") {
          answer({ result: "unavailable", retry_after_ms: read.refusal.retry_after_ms ?? 0 });
        } else answer({ result: "refused", code: read.refusal.code });
        return true;
      },
      () => {
        connection.publish(
          sessionServiceSubject(ENVOY_HEARTBEAT_VERB, session, this.#context),
          encodeHeartbeatRequest({ request_id, ...said })
        );
        if ("presence" in said) this.#options.written([...said.presence.capabilities]);
      }
    );
  }

  async close(): Promise<void> {
    this.#isOver = true;
    this.#roles.close();
    this.#catchup.close();
    this.#pushes.close();
    await this.#options.connection.close();
  }

  #read<T>(what: string, decode: () => T): T | undefined {
    try {
      return decode();
    } catch (error) {
      this.#options.warn(`the answer to ${what} cannot be read: ${String(error)}`);
      return undefined;
    }
  }

  #takePush(message: Msg): void {
    if (message.headers?.has(FRAME_HEADER)) return;
    const push = this.#read("a push", () => decodeRolePush(message.data));
    if (push !== undefined) this.#options.push(push.role, BigInt(push.holder_epoch));
  }

  async #watch(): Promise<void> {
    for await (const status of this.#options.connection.status()) {
      if (this.#isOver) return;
      if (status.type === "disconnect") this.#options.down();
      else if (status.type === "reconnect") {
        for (const heard of [this.#roles, this.#catchup, this.#pushes]) heard.listen();
        this.#options.up();
      } else if (status.type === "error") this.#warnOf(status.error);
    }
  }

  #warnOf(error: Error): void {
    if (error instanceof PermissionViolationError) {
      const refused = `${error.operation} ${error.subject}`;
      if (this.#refused.has(refused)) return;
      this.#refused.add(refused);
    }
    this.#options.warn(`the role connection has an error: ${error.message}`);
  }
}

function bodyOf({ verb, request }: RoleRequest): string {
  switch (verb) {
    case "claim":
      return encodeRoleClaimRequest(request);
    case "read":
      return encodeRoleLeaseReadRequest(request);
    case "catchup":
      return encodeRoleCatchupRequest(request);
    case "receipt":
      return encodeRoleReceiptRequest(request);
    case "refuse":
      return encodeRoleRefuseRequest(request);
    case "release":
      return encodeRoleReleaseRequest(request);
  }
}

function answerOf(verb: RoleRequest["verb"], body: Uint8Array): RoleAnswer {
  switch (verb) {
    case "claim":
      return decodeRoleClaimAnswer(body);
    case "read": {
      const read = decodeRoleLeaseRead(body);
      if (read === undefined) throw new Error("no role lease read");
      return read;
    }
    case "catchup":
      return decodeRoleCatchupAnswer(body);
    default:
      return decodeRoleEndAnswer(body);
  }
}
