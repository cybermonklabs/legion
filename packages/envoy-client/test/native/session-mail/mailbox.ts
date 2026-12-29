import {
  type CanonicalScope,
  decodeSessionLiveCopy,
  encodeSessionLiveCopy,
  formatNatsTimeStamp,
  type NativeHeaders,
  type SessionMailCopy,
  type SessionMailPage,
  type SessionPlace,
  type SessionReceiptRequest,
  type SessionRefuseRequest,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { type Ledger, maySee, sameGap } from "./ledger";
import type { Delivery, Entry, Message } from "./types";

const bytes = new TextEncoder();

/** @internal Bodies already represent stored envelopes; topic fan-out and envelope sanitizing are outside the read-service model. */
export interface StoredMessage {
  readonly id: string;
  readonly body: string;
  readonly project?: string;
  readonly kind?: string;
  readonly isDamaged?: boolean;
}

export class Mailbox {
  constructor(readonly ledger: Ledger) {}

  store(session: string, input: StoredMessage): Entry | undefined {
    const { state, clock } = this.ledger;
    const message: Message = {
      id: input.id,
      body: input.body,
      project: input.project ?? "ACME",
      kind: input.kind ?? "message",
      isDamaged: input.isDamaged ?? false,
      first_at: clock.now(),
      log_id: state.log.id,
      log_seq: ++state.log.last,
    };
    state.log.messages[message.id] = message;
    return this.copy(session, message);
  }

  copy(session: string, message: Message): Entry | undefined {
    const { state } = this.ledger;
    const entry = this.ledger.current(session);
    if (entry === undefined) return undefined;
    const own = this.ledger.entries(session);
    const before = own.at(-1)?.seq ?? 0n;
    const name = {
      session,
      seq: ++state.mailboxes.last,
      before,
      log_id: message.log_id,
      log_seq: message.log_seq,
      list_seq: entry.list.list_seq,
      message_id: message.id,
    };
    let copy: SessionMailCopy;
    if (message.isDamaged)
      copy = {
        ...name,
        kind: "unreadable",
        word: message.kind,
        fault: "stored copy cannot be read",
      };
    else if (message.kind === "project_removed")
      copy = {
        ...name,
        kind: "project_removed",
        handled_elsewhere: "no",
        first_at: message.first_at,
        origin_project: message.project,
      };
    else if (message.kind === "message" || message.kind === "too_large") {
      copy = {
        ...name,
        kind: message.kind,
        handled_elsewhere: "no",
        first_at: message.first_at,
        origin_project: message.project,
        origin_subject: `notifications.dispatch.${message.project}-1.changed`,
        publication_digest: message.id,
        publisher: "dispatch",
        mention_dedupe_keys: new Map(),
        body: message.body,
      };
    } else copy = { ...name, kind: "newer_format", word: message.kind };
    const stored: Entry = {
      type: "copy",
      seq: copy.seq,
      log_id: copy.log_id,
      log_seq: copy.log_seq,
      copy,
      message,
      context: entry.context,
      lost: false,
    };
    own.push(stored);
    return stored;
  }

  gap(session: string, last_lost_log_seq?: bigint): Entry {
    const { state, clock } = this.ledger;
    const current = this.ledger.current(session);
    if (current === undefined) throw new Error("a gap entry needs a list");
    const own = this.ledger.entries(session);
    const before = own.at(-1);
    const entry: Entry = {
      type: "gap",
      seq: ++state.mailboxes.last,
      before: before?.seq ?? 0n,
      log_id: state.log.id,
      log_seq: last_lost_log_seq ?? before?.log_seq ?? 0n,
      context: current.context,
      list_seq: current.list.list_seq,
      first_at: clock.now(),
    };
    own.push(entry);
    return entry;
  }

  frames(session: string, entry: Entry): Delivery[] {
    const { state, clock } = this.ledger;
    const current = this.ledger.current(session);
    if (current === undefined || (entry.type === "copy" && !maySee(entry.copy, current.scope)))
      return [];
    const subject = sessionMailboxSubject(session, entry.context);
    const own = state.mailboxes.entries[session] ?? [];
    let previous = 0n;
    for (const other of own) {
      if (other.seq >= entry.seq) break;
      if (other.context === entry.context) previous = other.seq;
    }
    let headers: NativeHeaders;
    let body: string;
    if (entry.type === "gap") {
      headers = [
        ["Envoy-Mailbox-Id", state.mailboxes.id],
        ["Envoy-Mailbox-Before", entry.before.toString()],
        ["Envoy-Log-Id", entry.log_id],
        ["Envoy-Log-Seq", entry.log_seq.toString()],
        ["Envoy-List-Seq", entry.list_seq.toString()],
        ["Envoy-Kind", "gap"],
      ];
      body = "{}";
    } else {
      const { copy, message } = entry;
      const encoded = encodeSessionLiveCopy(state.mailboxes.id, {
        session,
        before: copy.before ?? 0n,
        log_id: copy.log_id,
        log_seq: copy.log_seq,
        list_seq: copy.list_seq ?? 1n,
        message_id: copy.message_id,
        kind: message.kind === "too_large" ? "too_large" : "message",
        first_at: message.first_at,
        publication_digest: message.id,
        publisher: "dispatch",
        mention_dedupe_keys: new Map(),
        origin_subject: `notifications.dispatch.${message.project}-1.changed`,
        origin_project: message.project,
        body: message.body,
      });
      if (copy.kind === "project_removed") {
        const removed = encodeSessionLiveCopy(state.mailboxes.id, {
          session,
          before: copy.before,
          log_id: copy.log_id,
          log_seq: copy.log_seq,
          list_seq: copy.list_seq,
          message_id: copy.message_id,
          kind: copy.kind,
          first_at: copy.first_at,
          origin_project: copy.origin_project,
        });
        headers = removed.headers;
        body = removed.body;
      } else {
        headers = encoded.headers.map(([key, value]) => [
          key,
          key === "Envoy-Kind" ? message.kind : value,
        ]);
        body = message.isDamaged ? "{" : encoded.body;
      }
    }
    const firstAt = entry.type === "copy" ? entry.message.first_at : entry.first_at;
    headers = [
      ...headers,
      ["Nats-Stream", "ENVOY_MAILBOXES"],
      ["Nats-Subject", subject],
      ["Nats-Sequence", entry.seq.toString()],
      ["Nats-Last-Sequence", previous.toString()],
      ["Nats-Time-Stamp", formatNatsTimeStamp(BigInt(firstAt) * 1_000_000n)],
      ["Envoy-Log-Time", (BigInt(firstAt) * 1_000_000n).toString()],
      ["Envoy-Change", "0"],
    ];
    decodeSessionLiveCopy(session, headers, body);
    const result: Delivery[] = [];
    for (const [name, connection] of Object.entries(state.connections)) {
      if (!connection.up || connection.session !== session || connection.context !== entry.context)
        continue;
      const fault = state.liveFaults[name]?.shift();
      if (fault === "lost") continue;
      let changed = [...headers];
      if (fault?.headers !== undefined) {
        for (const [key, value] of Object.entries(fault.headers)) {
          changed = changed.filter(([name]) => name !== key);
          if (value !== null) changed.push([key, value]);
        }
      }
      const at = Math.max(clock.now() + (fault?.lateBy ?? 0), connection.liveAt);
      connection.liveAt = at;
      result.push({
        kind: "live",
        connection: name,
        at,
        subject: sessionLiveSubject(session, entry.context),
        headers: changed,
        body: bytes.encode(fault?.body ?? body),
      });
    }
    return result;
  }

  page(session: string, scope: CanonicalScope, after?: bigint, reach?: bigint): SessionMailPage {
    const { state } = this.ledger;
    const record = this.ledger.record(session);
    const entries = state.mailboxes.entries[session] ?? [];
    const start = after ?? record.place.seq;
    const prior = entries.find((entry) => entry.seq === start);
    let through: SessionPlace =
      prior ??
      (start === record.place.seq
        ? record.place
        : { seq: start, log_id: state.log.id, log_seq: 0n });
    const copies: SessionMailCopy[] = [];
    let more = false;
    let retry: number | undefined;
    let size = 32_000;
    for (const entry of entries) {
      if (entry.seq <= start) continue;
      if (state.settings.seesUpTo !== undefined && entry.seq > state.settings.seesUpTo) break;
      const held = state.holds[`${state.mailboxes.id}/${entry.seq}`];
      if (held !== undefined) {
        retry = held;
        break;
      }
      if (
        entry.type === "copy" &&
        !entry.lost &&
        !this.ledger.expired(entry) &&
        maySee(entry.copy, scope) &&
        !record.refused.some(({ seq }) => seq === entry.seq)
      ) {
        const copySize = bytes.encode(JSON.stringify(entry.message.body)).length + 1_500;
        if (
          copies.length >= Math.min(state.settings.pageSize, 100) ||
          size + copySize > 1_048_576
        ) {
          more = true;
          break;
        }
        size += copySize;
        copies.push(entry.copy);
      }
      through = { seq: entry.seq, log_id: entry.log_id, log_seq: entry.log_seq };
    }
    if (!more && reach !== undefined && reach > through.seq) retry ??= 1_000;
    return {
      mailbox_id: state.mailboxes.id,
      log_id: state.log.id,
      through: new Map([
        [session, { seq: through.seq, log_id: through.log_id, log_seq: through.log_seq }],
      ]),
      more,
      ...(retry === undefined ? {} : { retry_after_ms: retry }),
      gaps: record.gaps,
      given_again: [],
      copies,
      ...(after === undefined && record.handled !== undefined
        ? { host_handled: record.handled }
        : {}),
    };
  }

  receipt(session: string, context: string, request: SessionReceiptRequest): void {
    const record = this.ledger.record(session);
    const next = request.places.get(session);
    if (next !== undefined && next.seq > record.place.seq && record.context === context) {
      record.place = next;
      record.refused = record.refused.filter(({ seq }) => seq > next.seq);
    }
    const handled = request.handled;
    if (handled !== null) {
      const before = record.handled;
      if (
        before === undefined ||
        (before.log_id === handled.log_id
          ? handled.log_seq > before.log_seq
          : handled.log_id === this.ledger.state.log.id)
      )
        record.handled = handled;
    }
    record.gaps = record.gaps.filter((gap) => !request.gaps.some((saved) => sameGap(gap, saved)));
  }

  refuse(
    session: string,
    scope: CanonicalScope,
    request: SessionRefuseRequest
  ): "refused" | "not_here" {
    const record = this.ledger.record(session);
    const entry = this.ledger.state.mailboxes.entries[session]?.find(
      ({ seq }) => seq === request.seq
    );
    if (
      request.session !== session ||
      entry?.type !== "copy" ||
      entry.lost ||
      this.ledger.expired(entry) ||
      entry.seq <= record.place.seq ||
      !maySee(entry.copy, scope)
    )
      return "not_here";
    if (!record.refused.some(({ seq }) => seq === request.seq)) {
      const notice = (++this.ledger.state.noticeSerial).toString(16).padStart(32, "0");
      const item = { seq: request.seq, reason: request.reason, notice };
      record.refused.push(item);
      this.ledger.state.notices.push({ session, ...item });
    }
    return "refused";
  }
}
