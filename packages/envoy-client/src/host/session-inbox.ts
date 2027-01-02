import { type InboundEnvelope, inboundTimestamp } from "../delivery";
import { type HandledIdentity, type Held, heldAs, repeats } from "./identity";

export const INBOX_LIMIT = 50;

export interface InboxEntry {
  readonly event_id: string;
  readonly at: string;
  readonly from: string;
  readonly summary: string;
}

export interface SessionInbox {
  note(
    envelope: InboundEnvelope,
    from: string,
    once?: { readonly identity: HandledIdentity; readonly now: number },
    privateTo?: string
  ): boolean;
  /** Entries noted for every session, and the entries noted privately to viewer. */
  deliveries(viewer?: string): readonly InboxEntry[];
}

export function createSessionInbox(): SessionInbox {
  const noted: {
    readonly entry: InboxEntry;
    readonly held: Held | undefined;
    readonly privateTo: string | undefined;
  }[] = [];
  return {
    note(envelope, from, once, privateTo) {
      const isRepeat = noted.some(
        ({ held }) =>
          held !== undefined && once !== undefined && repeats(held, once.identity, once.now)
      );
      if (isRepeat) return false;
      const entry = {
        event_id: envelope.event_id ?? "unknown",
        at: inboundTimestamp(envelope.issued_at),
        from,
        summary: envelope.payload_summary ?? "unknown",
      };
      noted.unshift({ entry, held: once && heldAs(once.identity, once.now), privateTo });
      if (noted.length > INBOX_LIMIT) noted.pop();
      return true;
    },
    deliveries: (viewer) =>
      noted.flatMap(({ entry, privateTo }) =>
        privateTo === undefined || privateTo === viewer ? [entry] : []
      ),
  };
}
