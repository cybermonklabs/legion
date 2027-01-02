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
  readonly envelope: Envelope;
}

export function savedCardOf({ debt, identity }: OwedPayload): SavedCard | undefined {
  if (debt.kind !== "card" || debt.handledElsewhere === undefined) return undefined;
  const { from, messageId: id, project, storedAt } = debt.handledElsewhere;
  const digest = identity.publicationDigest;
  if (digest === undefined) throw new Error(`the record of message ${id} has no digest`);
  const envelope = decodeEnvelope(debt.raw);
  return { identity, id, storedAt, digest, subject: debt.subject, project, from, envelope };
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
