import type { AskOption } from "../../api/types";
import { loadedEngine } from "../refs/markdown-engine";
import { partyMention } from "../refs/party-mention";
import { draftParties, partyMentionSpan } from "../refs/party-references";
import type { ComposerOwner, ReplyTarget } from "./composer-model";

/** The composer's draft as its field holds it, and what a draft starts from at an address: the
 *  channel's seed and a new reply's prefill. `MentionComposer` and the hooks that keep its drafts
 *  (`useKeptDrafts.ts`) both read these, so neither of the two imports the other.
 *
 *  A seed is a party's mention, which the one serializer writes (`partyMention`), and who a draft
 *  already names is read by the one parser (`draftParties`). Before the engine has loaded neither
 *  can be done, so a seed writes nothing and the draft is as the reader left it; the composer
 *  writes the seed it owes once the engine loads (`MentionComposer`'s `seedOwed`), in front of
 *  whatever was typed meanwhile, as a seed is always written. */

/** A draft as the composer holds it: the text, and, when it is a suggestion, its replacement.
 *  Who it addresses is in that text, written there as a reference (R4). */
export interface Draft {
  readonly body: string;
  readonly replacement?: string;
}

export interface AskOptionDraft {
  description: string;
  id: number;
  label: string;
}

let nextAskOptionId = 0;

export function emptyAskOption(): AskOptionDraft {
  nextAskOptionId += 1;
  return { description: "", id: nextAskOptionId, label: "" };
}

export function submittedAskOptions(options: readonly AskOptionDraft[]): AskOption[] {
  const submitted: AskOption[] = [];
  for (const option of options) {
    const label = option.label.trim();
    const description = option.description.trim();
    if (label !== "") {
      submitted.push(description === "" ? { label } : { description, label });
    }
  }
  return submitted;
}

/** The target a message in this channel already reaches: mentioning it says nothing. */
function ownTarget(owner: ComposerOwner): string | null {
  return owner.kind === "session" ? `session:${owner.sessionId}` : null;
}

/** `mentions` written in front of `body`, each followed by one space. The space after the last
 *  one is there even where `body` is empty, which is the draft a seed or a reply's prefill
 *  starts, so a word the reader types at once stands as a word of its own after the mention, as
 *  a renderer draws it, rather than joined to the link's words. With no mention, `body` is the
 *  text as it stands. */
function writtenInFront(mentions: readonly string[], body: string): string {
  return mentions.map((mention) => `${mention} `).join("") + body;
}

/**
 * What a draft's text becomes under a channel's seed: the reader's prose with the channel's own
 * mentions written in front of whatever it does not already name, each followed by one space
 * (`writtenInFront`). A draft that held nothing is the seed alone and ends in that space; the
 * reader's own words after the seed are kept as they stand. A mount applies it to no draft at
 * all; a host that changes the seed - an Agents row's issue pick, or a reply that moves the
 * message to another channel - has it applied to the live draft in place, so the draft never
 * parts from the composer, or from a send it has in flight.
 *
 * Both rules read the text itself (`draftParties`), which is the whole record of who a draft
 * names (R4):
 *
 * - The channel's own mention belongs to the channel. Entering one that seeds none - a direct
 *   message, which already reaches its session - takes that session's mention out of the text,
 *   its words and its separating space with it. A trip back seeds it again.
 * - Seeding is by party, not by position: a mention this channel owes is added only when the
 *   text does not name that party already, wherever in it that mention sits.
 *
 * Before the engine has loaded the draft is returned as it is (the module's note).
 */
export function seededDraft(
  seedMentions: readonly { readonly target: string; readonly title: string }[],
  draft: string,
  owner: ComposerOwner
): string {
  const engine = loadedEngine();
  if (engine === undefined) return draft;
  let body = draft;
  const own = ownTarget(owner);
  const addressed = own === null ? undefined : partyMentionSpan(body, own);
  if (addressed !== undefined) {
    const cut =
      body.slice(addressed.end, addressed.end + 1) === " " ? addressed.end + 1 : addressed.end;
    body = body.slice(0, addressed.start) + body.slice(cut);
  }
  const named = new Set(draftParties(body).targets);
  const owed = seedMentions.flatMap((mention) =>
    named.has(mention.target) ? [] : (partyMention(engine, mention.target, mention.title) ?? [])
  );
  return writtenInFront(owed, body);
}

/** What a new reply to `replyTo` starts with: the parties its parent was delivered to, each
 *  mentioned once, as the links that name them, and the one space after them that a seed ends
 *  with (`writtenInFront`). They are written in front of `typed`, which is what the reader wrote
 *  before the prefill could be written (the module's note), and a party `typed` names is not
 *  mentioned again. The reply's own mentions are its words, and the reader edits them as words.
 *  A mention the parent was delivered to twice is one party, and the draft they are written into
 *  is otherwise empty, which is what a channel's own seed is written into (`seededDraft`). */
export function replyPrefill(replyTo: ReplyTarget, typed = ""): Draft {
  return {
    body: writtenInFront(
      prefillMentions(replyTo, typed).map((mention) => mention.text),
      typed
    ),
  };
}

/** A mention the issue page's box wrote into a reply's draft: the party, and the link written for
 *  it (`partyMention`), as its send keeps it (`SentRequest.seeds`). */
export type SeededMention = { readonly target: string; readonly text: string };

/** The mentions a new reply to `replyTo` starts with: the parties its parent was delivered to,
 *  each mentioned once, as the link that names it, but for one `typed` already names. A mention
 *  the parent was delivered to twice is one party. The issue page's box remembers exactly these,
 *  while they open the draft (`openingSeeds`), for the reader's own move off the reply to take
 *  out (`useKeptDrafts`' `seeds`). None before the engine has loaded (the module's note). */
export function prefillMentions(replyTo: ReplyTarget, typed = ""): readonly SeededMention[] {
  const engine = loadedEngine();
  if (engine === undefined) return [];
  const carried = replyTo.mentions ?? [];
  const named = typed === "" ? [] : draftParties(typed).targets;
  return carried.flatMap((mention, index) => {
    if (carried.findIndex((candidate) => candidate.target === mention.target) !== index) return [];
    if (named.includes(mention.target)) return [];
    const text = partyMention(engine, mention.target, mention.title);
    return text === undefined ? [] : [{ target: mention.target, text }];
  });
}

/** What is left of `body`, which `seed` opens, once that seed is taken out: its link as the box
 *  wrote it, with the space after it where one parts it from what follows, as the box joins them
 *  (`replyPrefill`). */
function afterSeed(body: string, seed: SeededMention): string {
  const end = seed.text.length;
  return body.slice(body.slice(end, end + 1) === " " ? end + 1 : end);
}

/**
 * The seeds of `seeds` that still open `draft` as the issue page's box wrote them. Each seed in
 * turn is read against the start of what is left: one whose link stands there exactly as written
 * opens it, and the start moves past it (`afterSeed`). The link is matched as text: at the start
 * nothing before it can make it other than the link it was written as, and words the reader typed
 * straight after its `)` - which the draft's reference reader takes into its address - leave it
 * that link. The start moves past nothing else, so from the first text that is no seed on - the
 * reader's words before the seeds, after them or in place of them - no seed opens the draft, and
 * a seed the reader deleted, changed or moved behind their own words is not one of them.
 *
 * The box reads it at each of the reader's own edits of the field and keeps these alone
 * (`MentionComposer`'s `onBodyChange`): a seed stops being the box's the first time the reader's
 * edit leaves a draft it no longer opens, and never comes back, so a link the reader writes after
 * that - the same link at the very start included - is the reader's own.
 */
export function openingSeeds(
  draft: string,
  seeds: readonly SeededMention[]
): readonly SeededMention[] {
  const opening: SeededMention[] = [];
  let rest = draft;
  for (const seed of seeds) {
    if (!rest.startsWith(seed.text)) continue;
    opening.push(seed);
    rest = afterSeed(rest, seed);
  }
  return opening;
}

/** What is left of `draft` once the seeds of `seeds` that still open it (`openingSeeds`) are
 *  taken out, as the reader's own end of the issue page's box's reply carries it
 *  (`useKeptDrafts`). The seeds the box holds then are those that opened the draft at every edit
 *  of the reader's since the box wrote them, so a link the reader wrote stays wherever it stands,
 *  one that matches a seed's included. */
export function withoutOpeningSeeds(draft: string, seeds: readonly SeededMention[]): string {
  return openingSeeds(draft, seeds).reduce(afterSeed, draft);
}

/** The one visible address an Inbox issue draft starts with, if the box actually wrote it: none
 *  before the engine has loaded (the module's note), or where `body` names the party already. */
export function seedHostedDraft(
  body: string,
  mention: { readonly target: string; readonly title: string } | undefined
): { body: string; seeds: readonly SeededMention[] } {
  const engine = loadedEngine();
  if (
    engine !== undefined &&
    mention !== undefined &&
    !draftParties(body).targets.includes(mention.target)
  ) {
    const text = partyMention(engine, mention.target, mention.title);
    if (text !== undefined) {
      return { body: `${text} ${body}`, seeds: [{ target: mention.target, text }] };
    }
  }
  return { body, seeds: [] };
}
