import { decodeEnvelope, type Envelope } from "@legion/contracts";
import type { HandledIdentity } from "./identity";
import type { ConfirmedOutcome, DurableEffect, OwedPayload } from "./records";

export interface SavedCard {
  readonly identity: HandledIdentity;
  readonly id: string;
  readonly storedAt: number;
  readonly digest: string;
  readonly subject: string;
  readonly project: string;
  readonly from: string | undefined;
  readonly wasNamed: boolean;
  readonly envelope: Envelope;
  readonly elsewhere: "no" | "yes";
}

export function savedCardOf({ debt, identity, messageId }: OwedPayload): SavedCard | undefined {
  if (debt.kind !== "card") return undefined;
  const envelope = decodeEnvelope(debt.raw);
  const { publicationDigest: digest, eventId = envelope.event_id } = identity;
  const card = { identity, subject: debt.subject, envelope };
  if (debt.handledElsewhere === undefined) {
    const id = messageId ?? eventId;
    if (id === undefined) throw new Error("the record of a saved card names no message");
    const unknown = { project: "", from: undefined, storedAt: 0, digest: digest ?? "" };
    return { ...card, ...unknown, id, wasNamed: false, elsewhere: "no" };
  }
  const { from, messageId: id, project, storedAt, wasNamed = false } = debt.handledElsewhere;
  if (digest === undefined) throw new Error(`the record of message ${id} has no digest`);
  return { ...card, id, storedAt, digest, project, from, wasNamed, elsewhere: "yes" };
}

export const inConversation = (effect: DurableEffect): ConfirmedOutcome => ({
  kind: "conversation",
  shown: true,
  effect,
});

export const refusedFor = (reason: string): ConfirmedOutcome => ({
  kind: "refused",
  shown: false,
  reason,
  refusal: { kind: "host_refused" },
});
