import type { Actor, AskOption } from "../../api/types";
import { partyMention, sessionOfAddress } from "../refs/party-mention";
import { draftParties, partyMentionSpan } from "../refs/party-references";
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

function writtenInFront(mentions: readonly string[], body: string): string {
  return mentions.map((mention) => `${mention} `).join("") + body;
}

export function seededDraft(
  seedMentions: readonly { readonly target: string; readonly title: string }[],
  draft: string,
  owner: ComposerOwner
): string {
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
    named.has(mention.target) ? [] : (partyMention(mention.target, mention.title) ?? [])
  );
  return writtenInFront(owed, body);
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
  mention: { readonly target: string; readonly title: string } | undefined
): { body: string; seeds: readonly SeededMention[] } {
  if (mention !== undefined && !draftParties(body).targets.includes(mention.target)) {
    const text = partyMention(mention.target, mention.title);
    if (text !== undefined) {
      return { body: `${text} ${body}`, seeds: [{ target: mention.target, text }] };
    }
  }
  return { body, seeds: [] };
}
