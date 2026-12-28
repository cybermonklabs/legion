import { DELIVERY_DUPLICATE_WINDOW_MS, dedupeKeyNamesItsEvent } from "@legion/contracts";
import { z } from "zod";
import type {
  CommandPayload,
  ConfirmedOutcome,
  DeliveryWork,
  DurableEffect,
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
    silent: z.literal(true).optional(),
    person: PersonIdentitySchema.optional(),
  })
  .passthrough();
export type HandledIdentity = z.infer<typeof HandledIdentitySchema>;

/**
 * A name by which a second copy of a message shows itself. `later-attempt` hides a copy for 72 hours
 * from when the agent saw the first one, and every other rule for as long as the host remembers it.
 */
export interface Name {
  readonly rule: "publication" | "event" | "attempt" | "message" | "later-attempt";
  readonly text: string;
  /**
   * When the person last changed the words of this attempt, in milliseconds. Newer words are a message
   * of their own.
   */
  readonly editedAt?: number | undefined;
}

/** What a host holds of a message that has already come. */
export interface Held {
  holds(name: Name): boolean;
  /** When the agent saw the message, or nothing where it never did. */
  readonly seenAt: number | undefined;
  /** Whether the message shows to nobody by rule, so that it says nothing about a copy that shows. */
  readonly silent?: true | undefined;
  /**
   * The mode of an attempt that was passed over, which hides only a copy in the same mode: nobody saw
   * it and it started nothing, so a person who sends it in another mode still has to be heard.
   */
  readonly mode?: PersonIdentity["mode"] | undefined;
}

/** The `seenAt` of a message in work and of a started command: neither ages. */
export const STILL_HELD = Infinity;

/**
 * Every name that a message has, which is the only thing that two copies are compared by. The names of
 * a session's message leave its source out, since its card does not print one. The names of an attempt
 * leave out its mode and whether it is a message or a comment: neither makes it another attempt.
 *
 * The names are a stored form. The cards of a shipped build hold marks of them, and a name that
 * changes shows each message once more that only its card remembers.
 */
export function namesOf(identity: HandledIdentity): readonly Name[] {
  const { sessionId, source, person, sender, words } = identity;
  const isSessionMail = identity.sessionMail === true || source === "agent" || source === "envoy";
  if (isSessionMail && (sender === undefined || words === undefined)) return [];
  const spoken = isSessionMail ? [sender, words] : [];
  const origin = isSessionMail ? "session" : source;
  const name = (rule: Name["rule"], ...parts: readonly unknown[]): Name => ({
    rule,
    text: JSON.stringify([rule, sessionId, ...spoken, ...parts]),
  });
  const key = dedupeKeyNamesItsEvent({
    source,
    source_event_id: identity.sourceEventId,
    dedupe_key: identity.dedupeKey,
  })
    ? identity.dedupeKey
    : undefined;
  const names: Name[] = [];
  if (identity.publicationDigest !== undefined)
    names.push(name("publication", identity.publicationDigest));
  if (identity.eventId !== undefined) names.push(name("event", origin, identity.eventId));
  if (person !== undefined) {
    const { id, target, attempt, edited_at } = person;
    names.push({
      ...name("attempt", origin, id, target, attempt),
      editedAt: edited_at === undefined ? undefined : Date.parse(edited_at),
    });
  } else if (key !== undefined) names.push(name("message", origin, key));
  if (key !== undefined && (person !== undefined || source === "dispatch"))
    names.push(name("later-attempt", origin, "key", key));
  else if (person !== undefined) names.push(name("later-attempt", origin, person.id));
  return names;
}

/** A name with the edit time of its words, which is what a card's mark and a kept text hold of it. */
export function exactName({ text, editedAt }: Name): string {
  return JSON.stringify([text, editedAt]);
}

const editTime = ({ editedAt }: Name): number => editedAt ?? -Infinity;

/** What a host holds of a message whose whole identity it kept. */
export function heldAs(identity: HandledIdentity, seenAt: number | undefined): Held {
  const names = namesOf(identity).filter(
    ({ rule }) => seenAt !== undefined || identity.person === undefined || rule === "attempt"
  );
  const isUnseen = seenAt === undefined || seenAt === STILL_HELD;
  return {
    seenAt,
    silent: isUnseen ? identity.silent : undefined,
    holds: (name) => names.some((own) => own.text === name.text && editTime(name) <= editTime(own)),
  };
}

/** Whether `next` is a message that the host already holds. Every place that compares two copies asks this. */
export function repeats(held: Held, next: HandledIdentity, now: number): boolean {
  if (held.silent === true && next.silent !== true) return false;
  const { seenAt, mode } = held;
  if (mode !== undefined && next.person !== undefined && next.person.mode !== mode) return false;
  return namesOf(next).some((name) => {
    if (seenAt === undefined && next.person !== undefined && name.rule !== "attempt") return false;
    if (
      name.rule === "later-attempt" &&
      (seenAt === undefined || !(now - seenAt < DELIVERY_DUPLICATE_WINDOW_MS))
    )
      return false;
    return held.holds(name);
  });
}

/** The first candidate that hides `next` for good, or else the first one that hides it for now. */
export function findRepeat<Candidate>(
  candidates: readonly Candidate[],
  heldBy: (candidate: Candidate) => Held,
  next: HandledIdentity,
  now: number
): Candidate | undefined {
  const found = candidates.filter((candidate) => repeats(heldBy(candidate), next, now));
  return found.find((candidate) => repeats(heldBy(candidate), next, Infinity)) ?? found[0];
}

/**
 * One attempt of a person's message, as Dispatch's own key names it: by the message, its recipient and
 * the number. Dispatch lets a session take an attempt once, whatever its mode and its words.
 */
export function attemptKey(identity: HandledIdentity): string | undefined {
  return namesOf(identity).find(({ rule }) => rule === "attempt")?.text;
}

declare const wordsBrand: unique symbol;
export type WordsKey = string & { readonly [wordsBrand]: true };

/**
 * One text of one attempt. A corrected text is a message of its own, so what a host keeps of an
 * attempt's words, such as the row and the input that carry them, is kept under this key.
 */
export function wordsKey(identity: HandledIdentity): WordsKey | undefined {
  const attempt = namesOf(identity).find(({ rule }) => rule === "attempt");
  return attempt === undefined ? undefined : (exactName(attempt) as WordsKey);
}

/**
 * The key in `commands` of the command that this copy repeats. A started command does not age, so a
 * Retry under its key repeats it for as long as the record lasts.
 */
export function commandKey(
  commandsByName: RecordView["commandsByName"],
  identity: HandledIdentity
): string | undefined {
  for (const { text } of namesOf(identity)) {
    const held = commandsByName.get(text);
    if (held !== undefined && repeats(heldAs(held.identity, STILL_HELD), identity, 0))
      return held.key;
  }
  return undefined;
}

/** Whether both are one message with the same words, in whatever mode each came. */
export function isSameMessage(held: HandledIdentity, next: HandledIdentity): boolean {
  return wordsKey(held) === wordsKey(next) && repeats(heldAs(held, STILL_HELD), next, 0);
}

/**
 * Whether one outcome answers both copies, so that `next` needs no decision of its own. A copy in
 * another mode always needs one, since it shows where the first one is passed over.
 */
export function joins(live: HandledIdentity, next: HandledIdentity): boolean {
  return live.person?.mode === next.person?.mode && isSameMessage(live, next);
}

/** When the agent saw a line: the line's own time, or the time of its confirmation where it has none. */
export function effectTime(effect: DurableEffect): number {
  return effect.seenAt ?? effect.confirmedAt;
}

export function completionEffectTime(completion: ProjectedCompletion): number | undefined {
  const outcome = completion.outcome;
  switch (outcome.kind) {
    case "conversation":
      return "effect" in outcome ? effectTime(outcome.effect) : outcome.writtenAt;
    case "answered-side-question":
      return outcome.answer.confirmedAt;
    case "legacy-unknown":
      switch (outcome.evidence.kind) {
        case "conversation":
          return effectTime(outcome.evidence.effect);
        case "take":
          return outcome.evidence.takenAt;
        default:
          return undefined;
      }
    default:
      return completion.firstDisplayAt;
  }
}

/** What a host holds of a message by what became of it. */
export function heldOf(completion: ProjectedCompletion): Held {
  const { identity, outcome } = completion;
  const seenAt = completionEffectTime(completion);
  const held = heldAs(identity, seenAt);
  return seenAt === undefined && outcome.kind === "passed-over"
    ? { ...held, mode: identity.person?.mode }
    : held;
}

export type RecordedOutcome = ConfirmedOutcome | UnconfirmedOutcome | ImportedOutcome;
export type LiveDelivery<Outcome = RecordedOutcome> = {
  readonly identity: HandledIdentity;
  readonly work: DeliveryWork<Outcome>;
};
export type DeliveryDecision<Outcome = RecordedOutcome> =
  | { readonly kind: "unseen" }
  | { readonly kind: "pending"; readonly delivery: LiveDelivery<Outcome> }
  | {
      readonly kind: "handled";
      readonly completion?: ProjectedCompletion;
      /** Set where only the 72 hours hide this copy, so that the record needs an entry of its own. */
      readonly forNow?: true;
      readonly command?: CommandPayload;
    };

export function decideDelivery<Outcome = RecordedOutcome>(
  view: RecordView,
  identity: HandledIdentity,
  live: readonly LiveDelivery<Outcome>[] | undefined,
  now: number
): DeliveryDecision<Outcome> {
  const names = namesOf(identity);
  const recorded = names.flatMap(({ text }) => view.completionsByName.get(text) ?? []);
  const repeated = (at: number): ProjectedCompletion | undefined => {
    const same = recorded.filter((completion) => repeats(heldOf(completion), identity, at));
    return (
      same.find((completion) => completionEffectTime(completion) !== undefined) ??
      same.find(({ outcome }) => outcome.kind !== "withdrawn") ??
      same[0]
    );
  };
  const lasting = repeated(Infinity);
  if (lasting !== undefined) return { kind: "handled", completion: lasting };
  const key = commandKey(view.commandsByName, identity);
  const command = key === undefined ? undefined : view.commands.get(key);
  if (command !== undefined && command.state !== "queued") return { kind: "handled", command };
  const recent = repeated(now);
  if (recent !== undefined) return { kind: "handled", completion: recent, forNow: true };
  const newest = (isSame: (open: HandledIdentity) => boolean): LiveDelivery<Outcome> | undefined =>
    live?.filter((open) => isSame(open.identity)).at(-1);
  const delivery =
    newest((open) => joins(open, identity)) ??
    newest((open) => repeats(heldAs(open, STILL_HELD), identity, now));
  return delivery === undefined ? { kind: "unseen" } : { kind: "pending", delivery };
}
