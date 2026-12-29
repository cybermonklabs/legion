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
import type { Ledger } from "./ledger";
import { Lists } from "./lists";
import { Mailbox } from "./mailbox";
import type { Call, Connection, Verb } from "./types";
import type { ServiceView } from "./view";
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
    const unavailable = () => fail({ code: "unavailable", retry_after_ms: 1_000 });
    if (!this.ledger.isPlaced()) return unavailable();
    if ("end" in request) {
      if (!this.ledger.discover(session) || this.ledger.view(session).isLacking)
        return unavailable();
      const current = this.ledger.current(session);
      if (
        current !== undefined &&
        !current.ended &&
        current.list.list_id === request.list_id &&
        this.ledger.write(session, { ...current.list, topics: [] }, current, true) === undefined
      )
        return unavailable();
      this.ledger.refresh(session);
      return encodeSessionListAnswer({ request_id, result: { status: "ended" } });
    }
    const base = this.ledger.base(session, request.base);
    const isTooHigh = request.base?.log_id === this.ledger.state.log.id && base === null;
    const change = { ...request, base };
    const { start, whole, presence } = change;
    if (start && presence?.session_id !== session) return fail({ code: "bad_request" });
    if (start && !this.ledger.state.settings.canWritePresence) return unavailable();
    const owesGap = ({ record }: Pick<ServiceView, "record">) =>
      start && !whole && isTooHigh && !record.gaps.some(({ kind }) => kind === "lost");
    const isAdmitted = this.ledger.discover(
      session,
      { base: base ?? undefined },
      (view) => view.canNote || !(owesGap(view) || this.lists.needsGap(session, change, view))
    );
    if (!isAdmitted) return unavailable();
    if (owesGap(this.ledger.view(session))) this.ledger.note(session, { open_start: true });
    const answer = this.lists.change(session, change, context, rights);
    if ("code" in answer) return fail(answer);
    this.ledger.refresh(session);
    if (start && presence !== undefined)
      this.ledger
        .presences(session)
        .set(presence.client_instance_id, { presence, at: this.ledger.clock.now() });
    return encodeSessionListAnswer({ request_id, result: answer });
  }

  #mail(call: Call, connection: Connection, request_id: string): string {
    const request = readable(decodeSessionMailRequest, call.request.body);
    const fail = (code: SessionCallRefusal) => this.refusal("mail", request_id, code);
    if (request === undefined) return fail({ code: "bad_request" });
    if (request.mailbox_id !== undefined && request.mailbox_id !== this.ledger.state.mailboxes.id)
      return fail({ code: "other_mailbox", mailbox_id: this.ledger.state.mailboxes.id });
    if (!this.ledger.settle(connection.session))
      return fail({ code: "unavailable", retry_after_ms: 1_000 });
    const { current, isLacking } = this.ledger.view(connection.session);
    if (isLacking) return fail({ code: "unavailable", retry_after_ms: 1_000 });
    if (current === undefined || current.ended) return fail({ code: "no_list" });
    return encodeSessionMailAnswer({
      request_id,
      result: this.mailbox.page(
        connection.session,
        connection.rights,
        request.after.get(connection.session),
        request.reach
      ),
    });
  }

  #receipt(call: Call, connection: Connection, request_id: string): string {
    const request = readable(decodeSessionReceiptRequest, call.request.body);
    const fail = (code: SessionCallRefusal) => this.refusal("receipt", request_id, code);
    if (request === undefined) return fail({ code: "bad_request" });
    if (request.mailbox_id !== this.ledger.state.mailboxes.id)
      return fail({ code: "other_mailbox", mailbox_id: this.ledger.state.mailboxes.id });
    const { session, context } = connection;
    const confirmed = { place: request.places.get(session), context };
    if (!this.ledger.settle(session, { ended: request.gaps, confirmed }))
      return fail({ code: "unavailable", retry_after_ms: 1_000 });
    this.mailbox.handled(session, request.handled);
    return encodeSessionReceiptAnswer({
      request_id,
      result: {
        mailbox_id: this.ledger.state.mailboxes.id,
        log_id: this.ledger.state.log.id,
        places: new Map([[session, this.ledger.place(session)]]),
      },
    });
  }

  #refuse(call: Call, connection: Connection, request_id: string): string {
    const request = readable(decodeSessionRefuseRequest, call.request.body);
    const fail = (code: SessionCallRefusal) => this.refusal("refuse", request_id, code);
    if (request === undefined) return fail({ code: "bad_request" });
    if (request.mailbox_id !== this.ledger.state.mailboxes.id)
      return fail({ code: "other_mailbox", mailbox_id: this.ledger.state.mailboxes.id });
    if (!this.ledger.settle(connection.session))
      return fail({ code: "unavailable", retry_after_ms: 1_000 });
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
    if (unknown !== undefined || !this.ledger.settle(session) || !this.lists.takeOff(session))
      return { state: "unknown", retry_after_ms: unknown ?? 1_000 };
    const { record, current, isLacking, isRead, takenOff } = this.ledger.view(session);
    if (isLacking) return { state: "unknown", retry_after_ms: 1_000 };
    const { state } = this.ledger;
    return {
      state: "known",
      mailbox_id: state.mailboxes.id,
      log_id: state.log.id,
      list_seq: current === undefined || current.ended ? null : current.list.list_seq,
      list_read: isRead,
      newest: new Map([[session, this.ledger.newest(session)?.seq ?? 0n]]),
      taken_off: takenOff,
      gaps: record.gaps.length > 0,
      given_again: false,
      replaces_wanted: record.stated_records_id !== state.records.id,
    };
  }
}
