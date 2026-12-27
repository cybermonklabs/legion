import { DELIVERY_DUPLICATE_WINDOW_MS, dedupeKeyNamesItsEvent } from "@legion/contracts";
import { z } from "zod";
import type {
  CommandPayload,
  ConfirmedOutcome,
  DeliveryWork,
  ImportedOutcome,
  ProjectedCompletion,
  RecordView,
  UnconfirmedOutcome,
} from "./records";

export const PersonIdentitySchema = z
  .object({
    resource: z.enum(["message", "comment"]),
    id: z.string().min(1),
    target: z.string().min(1),
    mode: z.enum(["aside", "btw", "steer"]),
    attempt: z.number().int().positive(),
    edited_at: z.iso.datetime({ offset: true }).optional(),
    /** Set on a comment that is a direct post. A comment without it only mentions the session. */
    direct: z.literal(true).optional(),
  })
  .passthrough();
export type PersonIdentity = z.infer<typeof PersonIdentitySchema>;
export const HandledIdentitySchema = z
  .object({
    sessionId: z.string().min(1),
    source: z.string().min(1),
    sessionMail: z.boolean().optional(),
    eventId: z.string().min(1).optional(),
    sourceEventId: z.string().min(1).optional(),
    dedupeKey: z.string().min(1).optional(),
    publicationDigest: z.string().min(1).optional(),
    sender: z.string().optional(),
    words: z.string().optional(),
    person: PersonIdentitySchema.optional(),
  })
  .passthrough();
export type HandledIdentity = z.infer<typeof HandledIdentitySchema>;

function scope(identity: HandledIdentity): readonly string[] | undefined {
  if (identity.sessionMail !== true && identity.source !== "agent" && identity.source !== "envoy") {
    return [identity.sessionId, identity.source];
  }
  if (identity.sender === undefined || identity.words === undefined) return undefined;
  return [identity.sessionId, identity.source, identity.sender, identity.words];
}

export function attemptKey(identity: HandledIdentity): string | undefined {
  const family = scope(identity);
  const person = identity.person;
  return family === undefined || person === undefined
    ? undefined
    : JSON.stringify([
        ...family,
        "person",
        person.resource,
        person.id,
        person.target,
        person.mode,
        person.attempt,
      ]);
}

export function eventIdentityKeys(identity: HandledIdentity): readonly string[] {
  const family = scope(identity);
  if (family === undefined) return [];
  const keys: string[] = [];
  if (identity.publicationDigest !== undefined)
    keys.push(JSON.stringify([...family, "publication", identity.publicationDigest]));
  if (identity.eventId !== undefined)
    keys.push(JSON.stringify([...family, "event", identity.eventId]));
  return keys;
}

export function commandKey(identity: HandledIdentity): string | undefined {
  const family = scope(identity);
  if (family === undefined) return undefined;
  if (
    dedupeKeyNamesItsEvent({
      source: identity.source,
      source_event_id: identity.sourceEventId,
      dedupe_key: identity.dedupeKey,
    })
  ) {
    return JSON.stringify([...family, "key", identity.dedupeKey]);
  }
  if (identity.person !== undefined)
    return JSON.stringify([
      ...family,
      "person-message",
      identity.person.resource,
      identity.person.id,
    ]);
  return eventIdentityKeys(identity)[0];
}

export function identityKeys(identity: HandledIdentity): readonly string[] {
  const keys = [...eventIdentityKeys(identity)];
  const attempt = attemptKey(identity);
  if (attempt !== undefined) keys.push(attempt);
  const key = commandKey(identity);
  if (key !== undefined && !keys.includes(key)) keys.push(key);
  return keys;
}

export function textVersion(identity: HandledIdentity): number {
  return identity.person?.edited_at === undefined
    ? -Infinity
    : Date.parse(identity.person.edited_at);
}

export function identitiesMatch(recorded: HandledIdentity, incoming: HandledIdentity): boolean {
  const events = eventIdentityKeys(recorded);
  if (eventIdentityKeys(incoming).some((key) => events.includes(key))) return true;
  const attempt = attemptKey(recorded);
  if (attempt !== undefined || incoming.person !== undefined) {
    return (
      attempt !== undefined &&
      attempt === attemptKey(incoming) &&
      textVersion(incoming) <= textVersion(recorded)
    );
  }
  const key = commandKey(recorded);
  return key !== undefined && key === commandKey(incoming);
}

export function completionEffectTime(completion: ProjectedCompletion): number | undefined {
  const outcome = completion.outcome;
  switch (outcome.kind) {
    case "conversation":
      return "effect" in outcome ? outcome.effect.confirmedAt : outcome.writtenAt;
    case "answered-side-question":
      return outcome.answer.confirmedAt;
    case "legacy-unknown":
      switch (outcome.evidence.kind) {
        case "conversation":
          return outcome.evidence.effect.confirmedAt;
        case "take":
          return outcome.evidence.takenAt;
        default:
          return undefined;
      }
    default:
      return completion.firstDisplayAt;
  }
}

export type RecordedOutcome = ConfirmedOutcome | UnconfirmedOutcome | ImportedOutcome;
export type LiveDelivery<Outcome = RecordedOutcome> = {
  readonly identity: HandledIdentity;
  readonly work: DeliveryWork<Outcome>;
};
export type LiveDeliveries<Outcome = RecordedOutcome> = ReadonlyMap<string, LiveDelivery<Outcome>>;
export type DeliveryDecision<Outcome = RecordedOutcome> =
  | { readonly kind: "unseen" }
  | { readonly kind: "pending"; readonly completion: DeliveryWork<Outcome> }
  | {
      readonly kind: "handled";
      readonly completion?: ProjectedCompletion;
      readonly command?: CommandPayload;
    };

export function decideDelivery<Outcome = RecordedOutcome>(
  view: RecordView,
  identity: HandledIdentity,
  live: LiveDeliveries<Outcome> | undefined,
  now: number
): DeliveryDecision<Outcome> {
  const attempt = attemptKey(identity);
  if (attempt !== undefined) {
    const completion = view.handledByIdentity.get(attempt);
    if (completion !== undefined && textVersion(identity) <= textVersion(completion.identity))
      return { kind: "handled", completion };
  } else {
    for (const key of identityKeys(identity)) {
      const completion = view.handledByIdentity.get(key);
      if (completion !== undefined && completion.identity.person === undefined)
        return { kind: "handled", completion };
    }
  }
  for (const key of eventIdentityKeys(identity)) {
    const completion = view.shownByIdentity.get(key);
    if (completion !== undefined) return { kind: "handled", completion };
  }
  const key = commandKey(identity);
  const command = key === undefined ? undefined : view.commands.get(key);
  if (command !== undefined && command.state !== "queued") return { kind: "handled", command };
  const recent = key === undefined ? undefined : view.recentByCommandKey.get(key);
  if (recent !== undefined) {
    const at = completionEffectTime(recent);
    if (at !== undefined && now - at < DELIVERY_DUPLICATE_WINDOW_MS)
      return { kind: "handled", completion: recent };
  }
  for (const candidate of identityKeys(identity)) {
    const pending = live?.get(candidate);
    if (pending === undefined) continue;
    if (
      identitiesMatch(pending.identity, identity) ||
      (key !== undefined && key === commandKey(pending.identity))
    ) {
      return { kind: "pending", completion: pending.work };
    }
  }
  return { kind: "unseen" };
}
