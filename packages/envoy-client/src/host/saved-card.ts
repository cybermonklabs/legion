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

/** The card that a debt keeps for a message that another session handled. */
export function savedCardOf({
  debt,
  identity,
  messageId: id,
  logStoredAt: storedAt,
}: OwedPayload): SavedCard | undefined {
  const digest = identity.publicationDigest;
  if (debt.kind !== "card" || debt.handledElsewhere === undefined) return undefined;
  if (id === undefined || storedAt === undefined || digest === undefined) return undefined;
  const { from, project } = debt.handledElsewhere;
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
