import {
  type CanonicalScope,
  decodeHeartbeatAnswer,
  decodeRoleRequestAuthority,
  decodeSessionListAnswer,
  decodeSessionListRequest,
  decodeSessionLiveCopy,
  decodeSessionMailAnswer,
  decodeSessionMailRequest,
  decodeSessionReceiptAnswer,
  decodeSessionReceiptRequest,
  decodeSessionRefuseAnswer,
  decodeSessionRefuseRequest,
  ROLE_AUTHORITY_HEADER,
  type SessionMailPage,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { type Ledger, maySee, sameGap } from "./ledger";
import type { Call, Connection, Delivery, Frame, ProgramState } from "./types";

const text = new TextDecoder();

export function requestIdOf(body: Uint8Array): string | undefined {
  try {
    const value: unknown = JSON.parse(text.decode(body));
    if (value === null || typeof value !== "object" || !("request_id" in value)) return undefined;
    const { request_id } = value;
    return typeof request_id === "string" && /^[a-f0-9]{32}$/.test(request_id)
      ? request_id
      : undefined;
  } catch {
    return undefined;
  }
}

export function scopeOf(
  { headers }: Frame,
  { session, context }: Connection
): CanonicalScope | undefined {
  const values = headers.filter(([name]) => name === ROLE_AUTHORITY_HEADER);
  if (values.length !== 1) return undefined;
  try {
    const authority = decodeRoleRequestAuthority(values[0]?.[1] ?? "");
    if (!("scope" in authority)) return undefined;
    return tokenAnswerContextId(authority.scope, session) === context ? authority.scope : undefined;
  } catch {
    return undefined;
  }
}

export class Callers {
  constructor(readonly ledger: Ledger) {}

  program(connection: Connection): ProgramState {
    const { programs } = this.ledger.state;
    const name = `${connection.session}/${connection.program}`;
    programs[name] ??= {
      started: false,
      contexts: [],
      whole: false,
      waits: {},
      refused: [],
      bad: [],
    };
    return programs[name];
  }

  break(rule: string, call: Pick<Call, "connection" | "verb">, seq?: bigint): void {
    this.ledger.state.broken.push({
      at: this.ledger.clock.now(),
      rule,
      connection: call.connection,
      verb: call.verb,
      ...(seq === undefined ? {} : { seq }),
    });
  }

  asked(call: Call): void {
    const connection = this.ledger.state.connections[call.connection];
    if (connection === undefined) throw new Error("unknown caller");
    const program = this.program(connection);
    const { verb } = call;
    const now = this.ledger.clock.now();
    connection.outstanding[verb] ??= {};
    const open = connection.outstanding[verb];
    if (
      (verb === "list" || verb === "mail" || verb === "receipt") &&
      Object.values(open).some((at) => now - at < 5_000)
    )
      this.break("one_at_a_time", call);
    open[this.ledger.state.asked.length] = now;
    const { pageWait } = program;
    const waitsForPage =
      verb === "mail" &&
      pageWait !== undefined &&
      pageWait.until > now &&
      pageWait.mailbox === (connection.mailbox ?? pageWait.mailbox);
    if ((program.waits[verb] ?? 0) > now || waitsForPage) this.break("before_wait", call);
    if (verb === "heartbeat") {
      program.bad = [];
      return;
    }
    if (program.bad.includes(verb)) this.break("after_bad_request", call);
    if (scopeOf(call.request, connection) === undefined) this.break("authority", call);
    try {
      if (verb === "list") {
        const list = decodeSessionListRequest(call.request.body);
        if ("end" in list) return;
        if (!program.started && !list.start) this.break("no_start", call);
        if (list.whole && !program.whole) this.break("whole", call);
        if (list.new_session && program.started) this.break("new_session", call);
      } else if (verb === "mail") {
        const mail = decodeSessionMailRequest(call.request.body);
        if (!program.contexts.includes(connection.context)) this.break("mail_before_list", call);
        const after = mail.after.get(connection.session);
        if (
          mail.mailbox_id === connection.mailbox &&
          after !== undefined &&
          after > connection.reading
        )
          this.break("beyond_reading", call);
        const newest = this.ledger.state.mailboxes.entries[connection.session]?.at(-1)?.seq ?? 0n;
        if (
          mail.mailbox_id === this.ledger.state.mailboxes.id &&
          mail.reach !== undefined &&
          mail.reach > newest
        )
          this.break("reach", call);
      } else if (verb === "receipt") this.#receipt(call, connection);
      else {
        const refusal = decodeSessionRefuseRequest(call.request.body);
        const entry = refusal.mailbox_id === this.ledger.state.mailboxes.id
          ? this.ledger.entries(connection.session).find((entry) => entry.seq === refusal.seq)
          : undefined;
        call.refusal = { mailbox_id: refusal.mailbox_id, seq: refusal.seq,
          ...(entry?.type === "copy" ? { message_id: entry.copy.message_id } : {}) };
        if (
          refusal.mailbox_id === this.ledger.state.mailboxes.id &&
          (!connection.firstPage || connection.mailbox !== refusal.mailbox_id)
        )
          this.break("before_page", call);
      }
    } catch {
      this.break("malformed", call);
    }
  }

  #receipt(call: Call, connection: Connection): void {
    const request = decodeSessionReceiptRequest(call.request.body);
    const host = this.ledger.state.hosts[connection.session];
    const { refused } = this.program(connection);
    if (request.mailbox_id !== this.ledger.state.mailboxes.id) return;
    if (!connection.firstPage || connection.mailbox !== request.mailbox_id)
      this.break("before_page", call);
    const entries = this.ledger.state.mailboxes.entries[connection.session] ?? [];
    const next = request.places.get(connection.session);
    if (next !== undefined && connection.firstPage) {
      if (next.seq > connection.reading) this.break("beyond_reading", call);
      for (const entry of entries) {
        if (
          entry.type !== "copy" ||
          entry.seq <= this.ledger.place(connection.session).seq ||
          entry.seq > next.seq
        )
          continue;
        const id = entry.copy.message_id;
        if (!host?.open.includes(id) && !maySee(entry.copy, connection.rights)) continue;
        if ((entry.lost || this.ledger.expired(entry)) && !host?.open.includes(id)) continue;
        const isRefused = connection.refused.includes(entry.seq) || refused.includes(id);
        if (!host?.handled.includes(id) && !isRefused) this.break("unfinished", call, entry.seq);
      }
      const target = entries.find(({ seq }) => seq === next.seq);
      if (
        target !== undefined &&
        (target.log_id !== next.log_id || target.log_seq !== next.log_seq)
      )
        this.break("place_number", call);
    }
    if (request.handled !== null) {
      if (!host?.handled.includes(request.handled.message_id)) this.break("handled", call);
      else {
        const target = request.handled;
        if (
          !entries.some(
            (entry) =>
              entry.type === "copy" &&
              entry.copy.message_id === target.message_id &&
              entry.log_id === target.log_id &&
              entry.log_seq === target.log_seq
          )
        )
          this.break("handled_number", call);
      }
    }
    for (const gap of request.gaps) {
      if (!host?.gaps.some((saved) => sameGap(saved, gap))) this.break("gap_not_saved", call);
    }
  }

  heard(frame: Delivery, call?: Call): void {
    const connection = this.ledger.state.connections[frame.connection];
    if (connection === undefined) throw new Error("unknown reader");
    const program = this.program(connection);
    try {
      if (frame.kind === "live") {
        const live = decodeSessionLiveCopy(connection.session, frame.headers, frame.body);
        this.#mailbox(connection, live.mailbox_id);
        const copy = live.copy;
        if (
          copy.kind !== "gap" &&
          copy.before === connection.reading &&
          copy.list_seq !== undefined &&
          connection.firstPage
        )
          connection.reading = copy.seq;
        return;
      }
      if (call === undefined) return;
      const answered = requestIdOf(frame.body);
      if (answered !== undefined && answered !== requestIdOf(call.request.body)) return;
      delete connection.outstanding[call.verb]?.[this.ledger.state.asked.indexOf(call)];
      const answer =
        call.verb === "list"
          ? decodeSessionListAnswer(frame.body)
          : call.verb === "mail"
            ? decodeSessionMailAnswer(frame.body)
            : call.verb === "receipt"
              ? decodeSessionReceiptAnswer(frame.body)
              : call.verb === "refuse"
                ? decodeSessionRefuseAnswer(frame.body)
                : decodeHeartbeatAnswer(frame.body);
      if ("refusal" in answer) {
        const refusal = answer.refusal;
        if (refusal.code === "unavailable")
          program.waits[call.verb] =
            this.ledger.clock.now() +
            Math.max(1_000, Math.min(86_400_000, refusal.retry_after_ms ?? 1_000));
        else if (
          refusal.code === "other_mailbox" &&
          "mailbox_id" in refusal &&
          typeof refusal.mailbox_id === "string"
        )
          this.#mailbox(connection, refusal.mailbox_id);
        else if (refusal.code !== "no_list" && refusal.code !== "list_too_large") {
          if (!program.bad.includes(call.verb)) program.bad.push(call.verb);
        }
        return;
      }
      program.bad = program.bad.filter((verb) => verb !== call.verb);
      if (call.verb === "list") {
        const list = decodeSessionListAnswer(frame.body);
        if (!("result" in list)) return;
        if (list.result.status === "no_list") program.whole = true;
        if (list.result.status === "stored") {
          program.started = true;
          program.whole = false;
          if (!program.contexts.includes(connection.context))
            program.contexts.push(connection.context);
        }
      } else if (call.verb === "mail") {
        const page = decodeSessionMailAnswer(frame.body);
        if (!("result" in page)) return;
        this.#page(connection, page.result);
        const { mailbox_id, retry_after_ms } = page.result;
        if (retry_after_ms !== undefined)
          program.pageWait = {
            mailbox: mailbox_id,
            until: this.ledger.clock.now() + Math.max(1_000, Math.min(86_400_000, retry_after_ms)),
          };
      } else if (call.verb === "refuse") {
        const refusal = decodeSessionRefuseAnswer(frame.body);
        if ("result" in refusal) {
          const settled = call.refusal;
          if (settled === undefined) return;
          if (settled.mailbox_id === connection.mailbox) connection.refused.push(settled.seq);
          if (settled.message_id !== undefined) program.refused.push(settled.message_id);
        }
      } else if (call.verb === "heartbeat") {
        const heartbeat = decodeHeartbeatAnswer(frame.body);
        if ("result" in heartbeat && heartbeat.result.mail?.state === "known")
          this.#mailbox(connection, heartbeat.result.mail.mailbox_id);
      }
    } catch {}
  }

  #page(connection: Connection, page: SessionMailPage): void {
    this.#mailbox(connection, page.mailbox_id);
    const through = page.through.get(connection.session);
    if (through !== undefined) {
      connection.firstPage = true;
      if (through.seq > connection.reading) connection.reading = through.seq;
    }
    const record = this.ledger.state.records.sessions[connection.session];
    for (const entry of this.ledger.state.mailboxes.entries[connection.session] ?? []) {
      if (
        entry.seq <= connection.reading &&
        record?.refused.some(({ seq }) => seq === entry.seq) &&
        !page.copies.some(({ seq }) => seq === entry.seq)
      )
        connection.refused.push(entry.seq);
    }
  }

  #mailbox(connection: Connection, mailbox: string): void {
    if (connection.mailbox === mailbox) return;
    connection.mailbox = mailbox;
    connection.firstPage = false;
    connection.reading = 0n;
    connection.refused = [];
  }
}
