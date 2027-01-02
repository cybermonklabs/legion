import { createHash } from "node:crypto";
import { DELIVERY_DUPLICATE_WINDOW_MS, dedupeKeyNamesItsEvent } from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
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

type NamedFields<Value> = Value extends readonly unknown[]
  ? Value
  : Value extends object
    ? { [Key in keyof Value as string extends Key ? never : Key]: NamedFields<Value[Key]> }
    : Value;

export const PersonIdentitySchema = /* @__PURE__ */ lazySchema("PersonIdentitySchema", () =>
  z
    .object({
      resource: z.enum(["message", "comment"]),
      id: z.string().min(1),
      target: z.string().min(1),
      mode: z.enum(["aside", "btw", "steer"]),
      attempt: z.number().int().positive(),
      edited_at: z.iso.datetime({ offset: true }).optional(),
      direct: z.literal(true).optional(),
    })
    .passthrough()
);
export type PersonIdentity = NamedFields<z.infer<typeof PersonIdentitySchema>>;
export const HandledIdentitySchema = /* @__PURE__ */ lazySchema("HandledIdentitySchema", () =>
  z
    .object({
      sessionId: z.string().min(1),
      source: z.string().min(1),
      sessionMail: z.boolean().optional(),
      eventId: z.string().min(1).optional(),
      moreEventIds: z.array(z.string().min(1)).optional(),
      sourceEventId: z.string().min(1).optional(),
      dedupeKey: z.string().min(1).optional(),
      publicationDigest: z.string().min(1).optional(),
      sender: z.string().optional(),
      wordsDigest: z.string().min(1).optional(),
      once: z.string().min(1).optional(),
      silent: z.literal(true).optional(),
      person: PersonIdentitySchema.optional(),
    })
    .passthrough()
);
export type HandledIdentity = NamedFields<z.infer<typeof HandledIdentitySchema>>;

export function digestOfWords(words: string): string {
  return createHash("sha256").update(words).digest("hex");
}

export interface Name {
  readonly rule: "publication" | "event" | "attempt" | "message" | "later-attempt" | "once";
  readonly text: string;
  readonly editedAt?: number | undefined;
}

export interface Held {
  holds(name: Name): boolean;
  readonly seenAt: number | undefined;
  readonly silent?: true | undefined;
  readonly mode?: PersonIdentity["mode"] | undefined;
}

export const STILL_HELD = Infinity;

export function namesOf(identity: HandledIdentity): readonly Name[] {
  const { sessionId, source, person, sender, wordsDigest } = identity;
  const isSessionMail = identity.sessionMail === true || source === "agent" || source === "envoy";
  if (isSessionMail && (sender === undefined || wordsDigest === undefined)) return [];
  const spoken = isSessionMail ? [sender, wordsDigest] : [];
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
  for (const eventId of [identity.eventId, ...(identity.moreEventIds ?? [])])
    if (eventId !== undefined) names.push(name("event", origin, eventId));
  const editedAt = person?.edited_at === undefined ? undefined : Date.parse(person.edited_at);
  if (person !== undefined) {
    const { id, target, attempt } = person;
    names.push({ ...name("attempt", origin, id, target, attempt), editedAt });
  } else if (key !== undefined) names.push(name("message", origin, key));
  if (key !== undefined && (person !== undefined || source === "dispatch"))
    names.push({ ...name("later-attempt", origin, "key", key), editedAt });
  else if (person !== undefined)
    names.push({ ...name("later-attempt", origin, person.id), editedAt });
  if (identity.once !== undefined)
    names.push({
      rule: "once",
      text: JSON.stringify(["once", sessionId, source, sender ?? null, identity.once]),
    });
  return names;
}

export function exactName({ text, editedAt }: Name): string {
  return JSON.stringify([text, editedAt]);
}

const editTime = ({ editedAt }: Name): number => editedAt ?? -Infinity;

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

export function repeats(held: Held, next: HandledIdentity, now: number): boolean {
  if (held.silent === true && next.silent !== true) return false;
  const { seenAt, mode } = held;
  if (mode !== undefined && next.person !== undefined && next.person.mode !== mode) return false;
  return namesOf(next).some((name) => {
    if (seenAt === undefined && next.person !== undefined && name.rule !== "attempt") return false;
    if (name.rule === "once" && (seenAt === undefined || seenAt === STILL_HELD)) return false;
    if (
      name.rule === "later-attempt" &&
      (seenAt === undefined || !(now - seenAt < DELIVERY_DUPLICATE_WINDOW_MS))
    )
      return false;
    return held.holds(name);
  });
}

export function sharesOnce(live: HandledIdentity, next: HandledIdentity): boolean {
  const once = namesOf(next).find(({ rule }) => rule === "once");
  return (
    once !== undefined &&
    namesOf(live).some(({ rule, text }) => rule === "once" && text === once.text)
  );
}

export function mayRepeat(held: HandledIdentity, next: HandledIdentity): boolean {
  if (repeats(heldAs(held, STILL_HELD), next, 0)) return true;
  const { person } = next;
  const earlier = held.person;
  return (
    earlier !== undefined &&
    person !== undefined &&
    earlier.resource === person.resource &&
    earlier.id === person.id &&
    earlier.target === person.target &&
    earlier.attempt < person.attempt &&
    (person.edited_at === undefined ||
      (earlier.edited_at !== undefined &&
        Date.parse(person.edited_at) <= Date.parse(earlier.edited_at)))
  );
}

export function isSameAttempt({ person }: HandledIdentity, other: HandledIdentity): boolean {
  return (
    person !== undefined &&
    person.id === other.person?.id &&
    person.attempt === other.person.attempt
  );
}

export function findRepeat<Candidate>(
  candidates: readonly Candidate[],
  heldBy: (candidate: Candidate) => Held,
  next: HandledIdentity,
  now: number
): Candidate | undefined {
  const { once: _, ...own } = next;
  const isOwn = (candidate: Candidate): boolean => repeats(heldBy(candidate), own, Infinity);
  if (now === Infinity) return candidates.find(isOwn);
  const found = candidates.filter((candidate) => repeats(heldBy(candidate), next, now));
  return found.find(isOwn) ?? found[0];
}

export function attemptKey(identity: HandledIdentity): string | undefined {
  return namesOf(identity).find(({ rule }) => rule === "attempt")?.text;
}

declare const wordsBrand: unique symbol;
export type WordsKey = string & { readonly [wordsBrand]: true };

export function wordsKey(identity: HandledIdentity): WordsKey | undefined {
  const attempt = namesOf(identity).find(({ rule }) => rule === "attempt");
  return attempt === undefined ? undefined : (exactName(attempt) as WordsKey);
}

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

export function isSameMessage(held: HandledIdentity, next: HandledIdentity): boolean {
  return wordsKey(held) === wordsKey(next) && repeats(heldAs(held, STILL_HELD), next, 0);
}

export function joins(live: HandledIdentity, next: HandledIdentity): boolean {
  return live.person?.mode === next.person?.mode && isSameMessage(live, next);
}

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

export function isHeldElsewhere(outcome: RecordedOutcome): boolean {
  return outcome.kind === "passed-over" && outcome.heldElsewhere === true;
}

export function heldOf(completion: ProjectedCompletion): Held {
  const { identity, outcome } = completion;
  const seenAt = completionEffectTime(completion);
  const held = heldAs(identity, seenAt);
  if (seenAt !== undefined || outcome.kind !== "passed-over") return held;
  return {
    ...held,
    mode: identity.person?.mode,
    silent: isHeldElsewhere(outcome) || held.silent,
  };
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
      readonly forNow?: true;
      readonly command?: CommandPayload;
    };

export const MAY_BE_A_REPEAT =
  "This may be a repeat: you or another session may have handled this message already.";
/** Every line that says so, this release's own first. A saved text keeps the line of the release that wrote it. */
export const REPEAT_LINES: readonly string[] = [
  MAY_BE_A_REPEAT,
  "This may be a repeat: the session ended before it could tell whether you had this message.",
];
export const SHOWN_BEFORE_UPDATE_REFUSAL =
  "This message reached the agent's session before its plugin was updated, so it was not shown again. If the agent did not act on it, or you want it to act once more, send the words as a new message.";

export const sayingRepeat = (text: string): string =>
  REPEAT_LINES.some((line) => text.endsWith(`\n${line}`)) ? text : `${text}\n${MAY_BE_A_REPEAT}`;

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
    newest((open) => repeats(heldAs(open, STILL_HELD), identity, now)) ??
    newest((open) => sharesOnce(open, identity));
  return delivery === undefined ? { kind: "unseen" } : { kind: "pending", delivery };
}
