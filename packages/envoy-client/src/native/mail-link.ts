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
  type HeartbeatMailRequest,
  ROLE_AUTHORITY_HEADER,
  roleCallSubject,
  roleServiceReplyPrefix,
  type SessionSend,
  type SessionSendReply,
  sessionLiveSubject,
  sessionServiceReplyPrefix,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import {
  headers,
  type Msg,
  type MsgHdrs,
  type NatsConnection,
  PermissionViolationError,
} from "@nats-io/nats-core";
import { natsFailureReason } from "../errors";
import type { HeartbeatAnswer } from "./heartbeat";
import { MailCalls, sessionCallAnswer, sessionCallBody } from "./mail-calls";
import { liveEvent } from "./mail-live";
import type { SendLink, SendWay } from "./own-sends";
import type { FittedPresence } from "./presence";
import { Listener, ReplyInbox, randomToken } from "./reply-inbox";
import type { RoleAnswer, RoleRequest } from "./role";
import type { SessionAnswer, SessionEvent, SessionRequest } from "./session";

export interface MailLinkEvents {
  readonly up: () => void;
  readonly down: () => void;
  readonly push: (role: string, epoch: bigint) => void;
  readonly warn: (text: string) => void;
  readonly live?: (event: Extract<SessionEvent, { kind: "live" | "live-unreadable" }>) => void;
  readonly refused?: (subject: string) => void;
}

export interface MailLinkOptions extends MailLinkEvents {
  readonly connection: NatsConnection;
  readonly rights: CanonicalScope;
  readonly session: string;
  readonly process: string;
  readonly presence: () => FittedPresence;
  readonly written: (capabilities: readonly string[]) => void;
  readonly pathChange?: (() => bigint | undefined) | undefined;
}

export class MailLink implements SendLink {
  readonly #options: MailLinkOptions;
  readonly context: string;
  readonly #authority: MsgHdrs;
  readonly #roles: ReplyInbox;
  readonly #catchup: ReplyInbox;
  readonly #calls: MailCalls;
  readonly #listeners: Listener[] = [];
  readonly #refused = new Set<string>();
  #isUp = true;
  #isOver = false;

  constructor(options: MailLinkOptions) {
    const { connection, rights, session } = options;
    this.#options = options;
    this.context = tokenAnswerContextId(rights, session);
    this.#authority = headers();
    this.#authority.set(ROLE_AUTHORITY_HEADER, encodeRoleRequestAuthority({ scope: rights }));
    this.#roles = new ReplyInbox(
      connection,
      `${roleServiceReplyPrefix("session", session, this.context)}.${randomToken()}`
    );
    this.#catchup = new ReplyInbox(connection, sessionServiceReplyPrefix(session, this.context));
    this.#calls = new MailCalls(connection, this.#catchup, session, this.context, options.warn);
    this.listen(sessionLiveSubject(session, this.context), (message) => this.#takePush(message));
    void this.#watch();
  }

  send(call: RoleRequest, answer: (answer: RoleAnswer) => void): () => void {
    const { connection, session } = this.#options;
    return this.#roles.request(
      randomToken(),
      (body) => {
        const read = this.#read(`a ${call.verb}`, () => answerOf(call.verb, body));
        if (read === undefined) return false;
        answer(read);
        return true;
      },
      (reply) =>
        connection.publish(roleCallSubject(call.verb, session, this.context), bodyOf(call), {
          reply,
          headers: this.#authority,
        })
    );
  }

  ask(
    call: SessionRequest,
    answer: (answer: SessionAnswer) => void,
    malformed: () => void
  ): () => void {
    const said =
      call.verb === "list" && "start" in call.request && call.request.start
        ? this.#options.presence()
        : undefined;
    if (said !== undefined && "unfit" in said) return () => {};
    const presence = said?.presence;
    return this.#calls.request({
      verb: call.verb,
      encode: (id) => sessionCallBody(call, id, presence, this.#options.pathChange?.()),
      decode: (body) => sessionCallAnswer(call.verb, body, this.#options.warn),
      answer,
      malformed,
      authority: this.#authority,
      ...(presence === undefined
        ? {}
        : { written: () => this.#options.written([...presence.capabilities]) }),
    });
  }

  beat(
    end: boolean,
    answer: (answer: HeartbeatAnswer) => void,
    mail?: HeartbeatMailRequest
  ): () => void {
    const { process, presence } = this.#options;
    const said = end ? { end: process } : presence();
    if ("unfit" in said) {
      let dropped = false;
      queueMicrotask(() => {
        if (!dropped) answer({ result: "unfit", field: said.unfit });
      });
      return () => {
        dropped = true;
      };
    }
    return this.#calls.request({
      verb: ENVOY_HEARTBEAT_VERB,
      encode: (request_id) =>
        encodeHeartbeatRequest({
          request_id,
          ...said,
          ...("presence" in said && mail !== undefined ? { mail } : {}),
        }),
      decode: decodeHeartbeatAnswer,
      answer: (read) => {
        if ("result" in read)
          answer({
            result: read.result.presence,
            ...(mail === undefined || read.result.mail === undefined
              ? {}
              : { mail: read.result.mail }),
          });
        else if (read.refusal.code === "unavailable")
          answer({ result: "unavailable", retry_after_ms: read.refusal.retry_after_ms ?? 0 });
        else answer({ result: "refused", code: read.refusal.code });
      },
      ...("presence" in said
        ? { written: () => this.#options.written([...said.presence.capabilities]) }
        : {}),
    });
  }

  listen(subject: string, take: (message: Msg) => void): void {
    this.#listeners.push(new Listener(this.#options.connection, subject, take));
  }

  endMail(): void {
    for (const listener of this.#listeners.splice(0)) listener.close();
  }

  get rights(): CanonicalScope {
    return this.#options.rights;
  }

  post(
    way: SendWay,
    word: string,
    send: SessionSend,
    answer: (reply: SessionSendReply) => void
  ): () => void {
    const inbox = way === "role" ? this.#roles : this.#catchup;
    const fields = headers();
    for (const [name, value] of send.headers) fields.append(name, value);
    return inbox.request(
      word,
      (_body, message) => {
        answer(replyOf(message));
        return false;
      },
      (reply) =>
        this.#options.connection.publish(send.subject, send.body, {
          reply,
          ...(send.headers.length === 0 ? {} : { headers: fields }),
        }),
      true
    );
  }

  publish(subject: string, data: Uint8Array): boolean {
    if (!this.#isUp || this.#isOver) return false;
    try {
      this.#options.connection.publish(subject, data);
      return true;
    } catch {
      return false;
    }
  }

  async close(): Promise<void> {
    this.#isOver = true;
    this.#roles.close();
    this.#catchup.close();
    for (const listener of this.#listeners) listener.close();
    await this.#options.connection.close();
  }

  #read<T>(what: string, decode: () => T): T | undefined {
    try {
      return decode();
    } catch (error) {
      this.#options.warn(`the answer to ${what} cannot be read: ${natsFailureReason(error)}`);
      return undefined;
    }
  }

  #takePush(message: Msg): void {
    if (message.headers?.has("Nats-Stream")) {
      this.#options.live?.(liveEvent(this.#options.session, this.context, message));
      return;
    }
    const push = this.#read("a push", () => decodeRolePush(message.data));
    if (push !== undefined) this.#options.push(push.role, BigInt(push.holder_epoch));
  }

  async #watch(): Promise<void> {
    for await (const status of this.#options.connection.status()) {
      if (this.#isOver) return;
      if (status.type === "disconnect") {
        this.#isUp = false;
        this.#options.down();
      } else if (status.type === "reconnect") {
        this.#isUp = true;
        for (const heard of [this.#roles, this.#catchup, ...this.#listeners]) heard.listen();
        this.#options.up();
      } else if (status.type === "error") this.#warnOf(status.error);
    }
  }

  #warnOf(error: Error): void {
    if (error instanceof PermissionViolationError) {
      if (error.operation === "publish") this.#options.refused?.(unquoted(error.subject));
      const refused = `${error.operation} ${error.subject}`;
      if (this.#refused.has(refused)) return;
      this.#refused.add(refused);
    }
    this.#options.warn(`the connection has an error: ${natsFailureReason(error)}`);
  }
}

const QUOTED = /\\(?:x([0-9a-f]{2})|u([0-9a-f]{4})|U([0-9a-f]{8})|(.))/g;
const QUOTED_CONTROLS: Readonly<Record<string, string>> = { a: "\x07", b: "\b", v: "\v" };

function unquoted(subject: string): string {
  return subject.replace(QUOTED, (_all, two, four, eight, letter) =>
    letter === undefined
      ? String.fromCodePoint(Number.parseInt(two ?? four ?? eight, 16))
      : (QUOTED_CONTROLS[letter] ?? letter)
  );
}

function replyOf({ headers: fields, data }: Msg): SessionSendReply {
  const error_code = fields?.get("Nats-Service-Error-Code");
  return {
    ...(fields?.code ? { status: String(fields.code) } : {}),
    ...(error_code ? { error_code } : {}),
    body: new TextDecoder().decode(data),
  };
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
