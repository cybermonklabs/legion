import {
  decodeHeartbeatRequest,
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
  type SessionCallRefusal,
} from "@legion/contracts/envoy-native";
import { noteRefusal, RECORD_GAPS, TRY_AGAIN } from "./gaps";
import type { Ledger } from "./ledger";
import { Lists } from "./lists";
import { Mailbox } from "./mailbox";
import type { Call, Connection, Verb } from "./types";
import { readable, scopeOf } from "./wire";

export class Calls {
  readonly lists: Lists;
  readonly mailbox: Mailbox;

  constructor(readonly ledger: Ledger) {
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
    if (call.verb === "heartbeat")
      return this.#heartbeat(call, connection, request_id, mailUnknown);
    if (scopeOf(call.request, connection) === undefined)
      return this.refusal(call.verb, request_id, { code: "unavailable", retry_after_ms: 60_000 });
    if (this.ledger.state.settings.unavailable !== undefined)
      return this.refusal(call.verb, request_id, {
        code: "unavailable",
        retry_after_ms: this.ledger.state.settings.unavailable,
      });
    switch (call.verb) {
      case "list":
        return this.#list(call, connection, request_id);
      case "mail":
        return this.#mail(call, connection, request_id);
      case "receipt":
        return this.#receipt(call, connection, request_id);
      case "refuse":
        return this.#refuse(call, connection, request_id);
    }
  }

  #list(call: Call, connection: Connection, request_id: string): string {
    const { session, context, rights } = connection;
    const request = readable(decodeSessionListRequest, call.request.body);
    const fail = (code: SessionCallRefusal) => this.refusal("list", request_id, code);
    if (request === undefined) return fail({ code: "bad_request" });
    if ("end" in request) {
      const settled = this.ledger.settle(session);
      if ("code" in settled) return fail(settled);
      const current = this.ledger.current(session);
      if (current !== undefined && !current.ended && current.list.list_id === request.list_id) {
        const written = this.ledger.write(session, { ...current.list, topics: [] }, current, true);
        if ("code" in written) return fail(written);
      }
      return encodeSessionListAnswer({ request_id, result: { status: "ended" } });
    }
    if (request.start) {
      if (request.presence?.session_id !== session) return fail({ code: "bad_request" });
      if (!this.ledger.state.settings.canWritePresence) return fail(TRY_AGAIN);
      this.ledger.presences(session).set(request.presence.client_instance_id, {
        presence: request.presence,
        at: this.ledger.clock.now(),
      });
    }
    const settled = this.ledger.settle(session, { base: request.base });
    if ("code" in settled) return fail(settled);
    const { gaps } = this.ledger.record(session);
    if (
      request.start &&
      !request.whole &&
      settled.isFar &&
      !gaps.some((gap) => gap.kind === "lost")
    ) {
      const refusal = noteRefusal(this.ledger.state, gaps);
      if (refusal !== undefined) return fail(refusal);
      this.ledger.note(session, { open_start: true });
    }
    const change = { ...request, base: settled.base };
    const answer = this.lists.change(session, change, context, rights, settled);
    return "code" in answer
      ? fail(answer)
      : encodeSessionListAnswer({ request_id, result: answer });
  }

  #mail(call: Call, connection: Connection, request_id: string): string {
    const request = readable(decodeSessionMailRequest, call.request.body);
    const fail = (code: SessionCallRefusal) => this.refusal("mail", request_id, code);
    if (request === undefined) return fail({ code: "bad_request" });
    const { session, rights } = connection;
    const settled = this.ledger.settle(session);
    if ("code" in settled)
      return settled.gaps_full ? this.#gapsAlone(session, request_id) : fail(settled);
    if (request.mailbox_id !== undefined && request.mailbox_id !== this.ledger.state.mailboxes.id)
      return fail({ code: "other_mailbox", mailbox_id: this.ledger.state.mailboxes.id });
    const { current, isOutOfPlace, record } = this.ledger.view(session);
    if (current === undefined || current.ended)
      return record.gaps.length < RECORD_GAPS
        ? fail({ code: "no_list" })
        : this.#gapsAlone(session, request_id);
    if (isOutOfPlace) return fail(TRY_AGAIN);
    return encodeSessionMailAnswer({
      request_id,
      result: this.mailbox.page(session, rights, request.after.get(session), request.reach),
    });
  }

  #gapsAlone(session: string, request_id: string): string {
    const { state } = this.ledger;
    return encodeSessionMailAnswer({
      request_id,
      result: {
        mailbox_id: state.mailboxes.id,
        log_id: state.log.id,
        through: new Map(),
        more: false,
        retry_after_ms: 1_000,
        gaps_full: true,
        gaps: this.ledger.record(session).gaps,
        given_again: [],
        copies: [],
      },
    });
  }

  #receipt(call: Call, connection: Connection, request_id: string): string {
    const request = readable(decodeSessionReceiptRequest, call.request.body);
    const fail = (code: SessionCallRefusal) => this.refusal("receipt", request_id, code);
    if (request === undefined) return fail({ code: "bad_request" });
    const { session, context } = connection;
    const { mailboxes, log } = this.ledger.state;
    const isOwn = request.mailbox_id === mailboxes.id;
    const newest = this.ledger.newest(session) ?? this.ledger.place(session);
    if (isOwn && (request.places.get(session)?.seq ?? 0n) > newest.seq) return fail(TRY_AGAIN);
    const ended = isOwn ? request.gaps.map(({ gap_id }) => gap_id) : [];
    const settled = this.ledger.settle(session, { ended });
    if ("code" in settled) return fail(settled);
    if (!isOwn) return fail({ code: "other_mailbox", mailbox_id: mailboxes.id });
    this.mailbox.receipt(session, context, request);
    return encodeSessionReceiptAnswer({
      request_id,
      result: {
        mailbox_id: mailboxes.id,
        log_id: log.id,
        places: new Map([[session, this.ledger.place(session)]]),
      },
    });
  }

  #refuse(call: Call, connection: Connection, request_id: string): string {
    const request = readable(decodeSessionRefuseRequest, call.request.body);
    const fail = (code: SessionCallRefusal) => this.refusal("refuse", request_id, code);
    if (request === undefined) return fail({ code: "bad_request" });
    const settled = this.ledger.settle(connection.session);
    if ("code" in settled) return fail(settled);
    if (request.mailbox_id !== this.ledger.state.mailboxes.id)
      return fail({ code: "other_mailbox", mailbox_id: this.ledger.state.mailboxes.id });
    return encodeSessionRefuseAnswer({
      request_id,
      result: { status: this.mailbox.refuse(connection.session, connection.rights, request) },
    });
  }

  #heartbeat(call: Call, connection: Connection, request_id: string, unknown?: number): string {
    const request = readable(
      (body) => decodeHeartbeatRequest(body, connection.session),
      call.request.body
    );
    if (request === undefined)
      return this.refusal("heartbeat", request_id, { code: "bad_request" });
    const { state, clock } = this.ledger;
    const own = this.ledger.presences(connection.session);
    if (!state.settings.canWritePresence)
      return this.refusal("heartbeat", request_id, { code: "unavailable", retry_after_ms: 1_000 });
    if ("end" in request) {
      own.delete(request.end);
      return encodeHeartbeatAnswer({ request_id, result: { presence: "ended" } });
    }
    own.set(request.presence.client_instance_id, {
      presence: request.presence,
      at: clock.now(),
      ...(request.mail === undefined ? {} : { mail: request.mail }),
    });
    let mail: HeartbeatMail | undefined;
    if (request.mail_fault !== undefined) mail = { state: "unknown", retry_after_ms: 60_000 };
    else if (request.mail !== undefined) mail = this.#mailPart(connection, unknown);
    return encodeHeartbeatAnswer({
      request_id,
      result: { presence: "stands", ...(mail === undefined ? {} : { mail }) },
    });
  }

  #mailPart(connection: Connection, unknown?: number): HeartbeatMail {
    const { session } = connection;
    if (unknown !== undefined) return { state: "unknown", retry_after_ms: unknown };
    const settled = this.ledger.settle(session);
    const refusal = "code" in settled ? settled : this.lists.takeOff(session);
    if (refusal !== undefined)
      return {
        state: "unknown",
        retry_after_ms: 1_000,
        ...(refusal.gaps_full ? { gaps_full: true } : {}),
      };
    const { record, current, isOutOfPlace, takenOff } = this.ledger.view(session);
    const { state } = this.ledger;
    return {
      state: "known",
      mailbox_id: state.mailboxes.id,
      log_id: state.log.id,
      list_seq: current === undefined || current.ended ? null : current.list.list_seq,
      list_write: current === undefined || current.ended ? null : current.list.write,
      list_read: current !== undefined && !current.ended && !isOutOfPlace,
      newest: new Map([[session, this.ledger.newest(session)?.seq ?? 0n]]),
      taken_off: takenOff,
      gaps: record.gaps.length > 0,
      given_again: false,
      replaces_wanted: record.stated_records_id !== state.records.id,
    };
  }
}
