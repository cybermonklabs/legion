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
  type SessionMailPage,
} from "@legion/contracts/envoy-native";
import { listBase } from "./base";
import type { Ledger } from "./ledger";
import { Lists } from "./lists";
import { Mailbox, PAGE_WAIT_MS } from "./mailbox";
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
    const unavailable = () => fail(this.ledger.unavailable(session));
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
    const { state, clock } = this.ledger;
    const { current, floor } = this.ledger.view(session);
    const highest = floor > state.log.last ? floor : state.log.last;
    const basis = listBase(state, session, request.base, current, highest, clock.now());
    if (basis.look?.isEmpty === false) state.emptyLooks.delete(basis.look.at);
    else if (basis.look !== undefined && !state.emptyLooks.has(basis.look.at))
      state.emptyLooks.set(basis.look.at, clock.now());
    if (basis.unavailable) return unavailable();
    const { base, tooHigh: isTooHigh } = basis;
    const change = { ...request, base };
    const { start, whole, presence } = change;
    if (start && presence?.session_id !== session) return fail({ code: "bad_request" });
    const owesGap = ({ record }: Pick<ServiceView, "record">) =>
      start && !whole && isTooHigh && !record.gaps.some(({ kind }) => kind === "lost");
    const isAdmitted = this.ledger.discover(
      session,
      { named: basis.named, baseLoss: basis.lost },
      (view) => {
        const { isStored, needsGap } = this.lists.plan(session, change, view);
        const isPresent = !(start && isStored) || state.settings.canWritePresence;
        return isPresent && (view.canNote || !(owesGap(view) || needsGap));
      }
    );
    if (!isAdmitted) return unavailable();
    if (owesGap(this.ledger.view(session))) this.ledger.note(session, { open_start: true });
    const answer = this.lists.change(
      session,
      change,
      context,
      rights,
      basis.lost === undefined ? undefined : isAdmitted.gap
    );
    if ("code" in answer) return fail(answer);
    this.ledger.refresh(session);
    if (start && presence !== undefined && answer.status === "stored")
      this.ledger
        .presences(session)
        .set(presence.client_instance_id, { presence, at: this.ledger.clock.now() });
    const result =
      answer.status === "changed" && basis.lost !== undefined
        ? { ...answer, gap: isAdmitted.gap }
        : answer;
    return encodeSessionListAnswer({ request_id, result });
  }

  #mail(call: Call, connection: Connection, request_id: string): string {
    const request = readable(decodeSessionMailRequest, call.request.body);
    const fail = (code: SessionCallRefusal) => this.refusal("mail", request_id, code);
    if (request === undefined) return fail({ code: "bad_request" });
    if (request.mailbox_id !== undefined && request.mailbox_id !== this.ledger.state.mailboxes.id)
      return fail({ code: "other_mailbox", mailbox_id: this.ledger.state.mailboxes.id });
    const { session } = connection;
    const settled = this.ledger.settle(session);
    const { current, isLacking, record } = this.ledger.view(session);
    const hasNoList = !isLacking && (current === undefined || current.ended);
    if (record.gaps.length === 32 && (!settled || hasNoList))
      return encodeSessionMailAnswer({ request_id, result: this.#fullPage(session) });
    if (!settled || isLacking) return fail(this.ledger.unavailable(session));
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

  #fullPage(session: string): SessionMailPage {
    const { state } = this.ledger;
    return {
      mailbox_id: state.mailboxes.id,
      log_id: state.log.id,
      through: new Map(),
      more: false,
      gaps: this.ledger.record(session).gaps,
      given_again: [],
      copies: [],
      retry_after_ms: PAGE_WAIT_MS,
      gaps_full: true,
    };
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
      return fail(this.ledger.unavailable(session));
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
      return fail(this.ledger.unavailable(connection.session));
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
      return {
        state: "unknown",
        retry_after_ms: unknown ?? 1_000,
        ...(this.ledger.gapsFull(session) ? { gaps_full: true } : {}),
      };
    const { record, current, isLacking, isRead, takenOff } = this.ledger.view(session);
    if (isLacking) return { state: "unknown", retry_after_ms: 1_000 };
    const { state } = this.ledger;
    return {
      state: "known",
      mailbox_id: state.mailboxes.id,
      log_id: state.log.id,
      list_seq: current === undefined || current.ended ? null : current.list.list_seq,
      list_write: current === undefined || current.ended ? null : current.list.write,
      list_read: isRead,
      newest: new Map([[session, this.ledger.newest(session)?.seq ?? 0n]]),
      taken_off: takenOff,
      gaps: record.gaps.length > 0,
      given_again: false,
      replaces_wanted: record.stated_records_id !== state.records.id,
    };
  }
}
