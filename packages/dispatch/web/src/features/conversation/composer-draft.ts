import type { Actor, AskOption } from "@legion/contracts";
import { type DraftPartyReader, readDraftParties } from "../refs/draft-party-reader";
import { partyMention, sessionOfAddress } from "../refs/party-mention";
import { partyReferenceCandidates } from "../refs/party-references";
import type { ComposerOwner, ReplyTarget } from "./composer-model";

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
    if (label !== "") {
      const { description } = option;
      submitted.push(description.trim() === "" ? { label } : { description, label });
    }
  }
  return submitted;
}

function ownTarget(owner: ComposerOwner): string | null {
  return owner.kind === "session" ? `session:${owner.sessionId}` : null;
}

type SeedMention = { readonly target: string; readonly title: string };

function writtenInFront(mentions: readonly string[], body: string): string {
  if (mentions.length === 0) return body;
  const separator = /^\uFEFF? {0,3}>/.test(body) ? "\n\n" : " ";
  return `${mentions.join(" ")}${separator}${body}`;
}

function writeSeeds(
  seedMentions: readonly SeedMention[],
  body: string,
  targets: readonly string[]
) {
  const named = new Set(targets);
  const owed = seedMentions.flatMap((mention) =>
    named.has(mention.target) ? [] : (partyMention(mention.target, mention.title) ?? [])
  );
  return writtenInFront(owed, body);
}

export function freshSeededDraft(seedMentions: readonly SeedMention[]): string {
  return writeSeeds(seedMentions, "", []);
}

export function seededDraft(
  seedMentions: readonly SeedMention[],
  draft: string,
  owner: ComposerOwner,
  reader: DraftPartyReader | undefined
): string | undefined {
  const own = ownTarget(owner);
  if (own === null && seedMentions.length === 0) return draft;
  if (partyReferenceCandidates(draft).length === 0) return writeSeeds(seedMentions, draft, []);
  if (reader === undefined) return undefined;
  let body = draft;
  const addressed = own === null ? undefined : reader.partyMentionSpan(body, own);
  if (addressed !== undefined) {
    const cut =
      body.slice(addressed.end, addressed.end + 1) === " " ? addressed.end + 1 : addressed.end;
    body = body.slice(0, addressed.start) + body.slice(cut);
  }
  if (seedMentions.length === 0) return body;
  return writeSeeds(seedMentions, body, reader.draftParties(body).targets);
}

export function commentReplyMentions(
  author: Actor,
  stored: readonly { readonly target: string }[],
  authorLabel: (actor: Actor) => string
): NonNullable<ReplyTarget["mentions"]> {
  const targets =
    author.kind === "session" ? [`session:${author.id}`] : stored.map((mention) => mention.target);
  return [...new Set(targets)].map((target) => {
    const sessionId = sessionOfAddress(target);
    const session: Actor =
      author.kind === "session" && author.id === sessionId
        ? author
        : { id: sessionId ?? "", kind: "session" };
    return {
      target,
      title: sessionId === undefined ? target.slice("role:".length) : authorLabel(session),
    };
  });
}

export function replyPrefill(replyTo: ReplyTarget): Draft {
  const carried = replyTo.mentions ?? [];
  const deduplicated = carried.filter(
    (mention, index) =>
      carried.findIndex((candidate) => candidate.target === mention.target) === index
  );
  return {
    body: writtenInFront(
      deduplicated.flatMap((mention) => partyMention(mention.target, mention.title) ?? []),
      ""
    ),
  };
}

export type SeededMention = { readonly target: string; readonly text: string };

export function prefillMentions(replyTo: ReplyTarget): readonly SeededMention[] {
  const carried = replyTo.mentions ?? [];
  return carried.flatMap((mention, index) => {
    if (carried.findIndex((candidate) => candidate.target === mention.target) !== index) return [];
    const text = partyMention(mention.target, mention.title);
    return text === undefined ? [] : [{ target: mention.target, text }];
  });
}

function afterSeed(body: string, seed: SeededMention): string {
  const end = seed.text.length;
  return body.slice(body.slice(end, end + 1) === " " ? end + 1 : end);
}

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

export function withoutOpeningSeeds(draft: string, seeds: readonly SeededMention[]): string {
  return openingSeeds(draft, seeds).reduce(afterSeed, draft);
}

export function seedHostedDraft(
  body: string,
  mention: SeedMention | undefined,
  reader?: DraftPartyReader
): { body: string; seeds: readonly SeededMention[] } | undefined {
  if (mention !== undefined) {
    const parties = readDraftParties(body, reader);
    if (parties === undefined) return undefined;
    if (parties.targets.includes(mention.target)) return { body, seeds: [] };
  }
  return freshHostedDraft(mention, body);
}

export function freshHostedDraft(
  mention: SeedMention | undefined,
  body = ""
): {
  body: string;
  seeds: readonly SeededMention[];
} {
  if (mention === undefined) return { body, seeds: [] };
  const text = partyMention(mention.target, mention.title);
  return text === undefined
    ? { body, seeds: [] }
    : { body: `${text} ${body}`, seeds: [{ target: mention.target, text }] };
}
