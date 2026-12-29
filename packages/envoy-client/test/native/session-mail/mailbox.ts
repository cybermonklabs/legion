import type {
  CanonicalScope,
  SessionMailCopy,
  SessionMailPage,
  SessionPlace,
  SessionReceiptRequest,
  SessionRefuseRequest,
} from "@legion/contracts/envoy-native";
import { maySee } from "./copies";
import { sameGap } from "./gaps";
import type { Ledger } from "./ledger";

const bytes = new TextEncoder();

/** @internal Bodies already represent stored envelopes; topic fan-out and envelope sanitizing are outside the read-service model. */
export interface StoredMessage {
  readonly id: string;
  readonly body: string;
  readonly project?: string;
  readonly kind?: string;
  readonly isDamaged?: boolean;
  readonly origin_subject?: string;
  readonly publisher?: string;
}

export class Mailbox {
  constructor(readonly ledger: Ledger) {}

  page(session: string, scope: CanonicalScope, after?: bigint, reach?: bigint): SessionMailPage {
    const { state } = this.ledger;
    const record = this.ledger.record(session);
    const entries = this.ledger.entries(session);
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
        !this.ledger.gone(entry) &&
        maySee(entry.copy, scope) &&
        !this.ledger.refused(session, entry.seq)
      ) {
        const copySize =
          bytes.encode(
            JSON.stringify(entry.message.body) +
              JSON.stringify(entry.message.origin_subject) +
              JSON.stringify(entry.message.publisher)
          ).length + 1_500;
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
    const newest = this.ledger.newest(session) ?? record.place;
    const asked = request.places.get(session);
    const next =
      asked !== undefined && asked.seq > newest.seq
        ? { seq: newest.seq, log_id: newest.log_id, log_seq: newest.log_seq }
        : asked;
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
    const entry = this.ledger.entries(session).find(({ seq }) => seq === request.seq);
    if (
      request.session !== session ||
      entry?.type !== "copy" ||
      this.ledger.gone(entry) ||
      entry.seq <= record.place.seq ||
      !maySee(entry.copy, scope)
    )
      return "not_here";
    if (!this.ledger.refused(session, request.seq)) {
      const notice = (++this.ledger.state.noticeSerial).toString(16).padStart(32, "0");
      const item = { seq: request.seq, reason: request.reason, notice };
      record.refused.push(item);
      this.ledger.state.notices.push({ session, ...item });
    }
    return "refused";
  }
}
