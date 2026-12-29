import {
  type CanonicalScope,
  decodeHeartbeatRequest,
  decodeRoleRequestAuthority,
  decodeSessionListRequest,
  decodeSessionMailRequest,
  decodeSessionReceiptRequest,
  decodeSessionRefuseRequest,
  encodeHeartbeatAnswer,
  encodeSessionListAnswer,
  encodeSessionMailAnswer,
  encodeSessionReceiptAnswer,
  encodeSessionRefuseAnswer,
  type HeartbeatMail,
  ROLE_AUTHORITY_HEADER,
  type SessionCallRefusal,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import type { Callers } from "./callers";
import type { Ledger } from "./ledger";
import { Lists } from "./lists";
import { Mailbox } from "./mailbox";
import type { Call, Connection, Verb } from "./types";

function readable<T>(decode: (body: Uint8Array) => T, body: Uint8Array): T | undefined {
  try {
    return decode(body);
  } catch {
    return undefined;
  }
}

export class Calls {
  readonly lists: Lists;
  readonly mailbox: Mailbox;

  constructor(
    readonly ledger: Ledger,
    readonly callers: Callers
  ) {
    this.lists = new Lists(ledger);
    this.mailbox = new Mailbox(ledger);
  }

  refusal(verb: Verb, request_id: string, refusal: SessionCallRefusal): string {
    const answer = { request_id, refusal };
    switch (verb) {
      case "heartbeat":
        return encodeHeartbeatAnswer(answer);
      case "list":
        return encodeSessionListAnswer(answer);
      case "mail":
        return encodeSessionMailAnswer(answer);
      case "receipt":
        return encodeSessionReceiptAnswer(answer);
      case "refuse":
        return encodeSessionRefuseAnswer(answer);
    }
  }

  serve(call: Call, request_id: string, mailUnknown?: number): string {
    const connection = this.ledger.state.connections[call.connection];
    if (connection === undefined) throw new Error("unknown connection");
    const { session, context } = connection;
    const fail = (refusal: SessionCallRefusal) => this.refusal(call.verb, request_id, refusal);
    if (call.verb === "heartbeat") {
      try {
        return this.#heartbeat(call, connection, request_id, mailUnknown);
      } catch {
        return fail({ code: "bad_request" });
      }
    }
    let scope: CanonicalScope;
    try {
      const headers = call.request.headers.filter(([name]) => name === ROLE_AUTHORITY_HEADER);
      if (headers.length !== 1) throw new Error("missing or repeated authority");
      const authority = decodeRoleRequestAuthority(headers[0]?.[1] ?? "");
      if (!("scope" in authority)) throw new Error("not a session authority");
      scope = authority.scope;
      if (tokenAnswerContextId(scope, session) !== context) throw new Error("unfitting authority");
    } catch {
      this.callers.break("authority", call);
      return fail({ code: "unavailable", retry_after_ms: 60_000 });
    }
    if (this.ledger.state.settings.unavailable !== undefined) {
      return fail({ code: "unavailable", retry_after_ms: this.ledger.state.settings.unavailable });
    }
    switch (call.verb) {
      case "list": {
        const request = readable(decodeSessionListRequest, call.request.body);
        if (request === undefined) return fail({ code: "bad_request" });
        if (!("end" in request) && request.start) {
          if (request.presence?.session_id !== session) return fail({ code: "bad_request" });
          if (!this.ledger.state.settings.canWritePresence)
            return fail({ code: "unavailable", retry_after_ms: 1_000 });
          if (request.presence !== undefined) {
            const { client_instance_id } = request.presence;
            this.ledger.presences(session)[client_instance_id] = {
              presence: request.presence,
              at: this.ledger.clock.now(),
            };
          }
        }
        if (!this.ledger.settle(session))
          return fail({ code: "unavailable", retry_after_ms: 1_000 });
        if ("end" in request) {
          const current = this.ledger.current(session);
          if (current !== undefined && !current.ended && current.list.list_id === request.list_id) {
            this.ledger.write(session, { ...current.list, topics: [] }, current, true);
          }
          return encodeSessionListAnswer({ request_id, result: { status: "ended" } });
        }
        const answer = this.lists.change(session, request, context, scope);
        return "code" in answer
          ? fail(answer)
          : encodeSessionListAnswer({ request_id, result: answer });
      }
      case "mail": {
        const request = readable(decodeSessionMailRequest, call.request.body);
        if (request === undefined) return fail({ code: "bad_request" });
        if (!this.ledger.settle(session))
          return fail({ code: "unavailable", retry_after_ms: 1_000 });
        if (
          request.mailbox_id !== undefined &&
          request.mailbox_id !== this.ledger.state.mailboxes.id
        )
          return fail({ code: "other_mailbox", mailbox_id: this.ledger.state.mailboxes.id });
        const current = this.ledger.current(session);
        if (current === undefined || current.ended) return fail({ code: "no_list" });
        return encodeSessionMailAnswer({
          request_id,
          result: this.mailbox.page(session, scope, request.after.get(session), request.reach),
        });
      }
      case "receipt": {
        const request = readable(decodeSessionReceiptRequest, call.request.body);
        if (request === undefined) return fail({ code: "bad_request" });
        if (!this.ledger.settle(session))
          return fail({ code: "unavailable", retry_after_ms: 1_000 });
        if (request.mailbox_id !== this.ledger.state.mailboxes.id)
          return fail({ code: "other_mailbox", mailbox_id: this.ledger.state.mailboxes.id });
        this.mailbox.receipt(session, context, request);
        return encodeSessionReceiptAnswer({
          request_id,
          result: {
            mailbox_id: this.ledger.state.mailboxes.id,
            log_id: this.ledger.state.log.id,
            places: new Map([[session, this.ledger.place(session)]]),
          },
        });
      }
      case "refuse": {
        const request = readable(decodeSessionRefuseRequest, call.request.body);
        if (request === undefined) return fail({ code: "bad_request" });
        if (!this.ledger.settle(session))
          return fail({ code: "unavailable", retry_after_ms: 1_000 });
        if (request.mailbox_id !== this.ledger.state.mailboxes.id)
          return fail({ code: "other_mailbox", mailbox_id: this.ledger.state.mailboxes.id });
        return encodeSessionRefuseAnswer({
          request_id,
          result: { status: this.mailbox.refuse(session, scope, request) },
        });
      }
    }
  }

  #heartbeat(call: Call, connection: Connection, request_id: string, unknown?: number): string {
    const request = decodeHeartbeatRequest(call.request.body, connection.session);
    const { state, clock } = this.ledger;
    const own = this.ledger.presences(connection.session);
    if (!state.settings.canWritePresence)
      return this.refusal("heartbeat", request_id, { code: "unavailable", retry_after_ms: 1_000 });
    if ("end" in request) {
      delete own[request.end];
      return encodeHeartbeatAnswer({ request_id, result: { presence: "ended" } });
    }
    own[request.presence.client_instance_id] = {
      presence: request.presence,
      at: clock.now(),
      ...(request.mail === undefined ? {} : { mail: request.mail }),
    };
    let mail: HeartbeatMail | undefined;
    if (request.mail_fault !== undefined) mail = { state: "unknown", retry_after_ms: 60_000 };
    else if (request.mail !== undefined) {
      if (unknown !== undefined || !this.ledger.settle(connection.session))
        mail = { state: "unknown", retry_after_ms: unknown ?? 1_000 };
      else {
        this.lists.takeOff(connection.session);
        const current = this.ledger.current(connection.session);
        const record = this.ledger.record(connection.session);
        mail = {
          state: "known",
          mailbox_id: state.mailboxes.id,
          log_id: state.log.id,
          list_seq: current === undefined || current.ended ? null : current.list.list_seq,
          newest: new Map([
            [connection.session, this.ledger.newest(connection.session)?.seq ?? 0n],
          ]),
          taken_off: current?.list.taken_off ?? new Map(),
          gaps: record.gaps.length > 0,
          given_again: false,
          replaces_wanted: record.stated_records_id !== state.records.id,
        };
      }
    }
    return encodeHeartbeatAnswer({
      request_id,
      result: { presence: "stands", ...(mail === undefined ? {} : { mail }) },
    });
  }
}
