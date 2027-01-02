import type {
  CanonicalScope,
  SessionReceiptRequest,
  SessionRefuseRequest,
} from "@legion/contracts/envoy-native";
import { maySee } from "./copies";
import type { Ledger } from "./ledger";
import { readFrom } from "./recovery-view";

/** @internal Bodies already represent stored envelopes; topic fan-out and envelope sanitizing are outside the read-service model. */
export interface StoredMessage {
  readonly id: string;
  readonly body: string;
  readonly project?: string;
  readonly kind?: string;
  readonly isDamaged?: boolean;
  /** @internal The daemon's instruction to this session, which no page of another one names. */
  readonly isInstruction?: true;
  readonly origin_subject?: string;
  /** @internal The sessions that the message mentions. */
  readonly mentions?: readonly string[];
  readonly publisher?: string;
  /** @internal The text of the CI event of which the body is the reference. */
  readonly event?: string;
}

export class Mailbox {
  constructor(readonly ledger: Ledger) {}

  handled(session: string, handled: SessionReceiptRequest["handled"]): void {
    const record = this.ledger.record(session);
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
  }

  refuse(
    scope: CanonicalScope,
    { session, seq, reason }: SessionRefuseRequest
  ): "refused" | "not_here" {
    const record = this.ledger.record(session);
    const entry = this.ledger.entries(session).find((entry) => entry.seq === seq);
    if (
      entry?.type !== "copy" ||
      this.ledger.gone(entry) ||
      entry.seq <= readFrom(record, this.ledger.current(session)).seq ||
      !maySee(entry.copy, scope)
    )
      return "not_here";
    if (!this.ledger.refused(session, seq)) {
      const notice = (++this.ledger.state.noticeSerial).toString(16).padStart(32, "0");
      const item = { seq, reason, notice };
      record.refused.push(item);
      this.ledger.state.notices.push({ session, ...item });
    }
    return "refused";
  }
}
