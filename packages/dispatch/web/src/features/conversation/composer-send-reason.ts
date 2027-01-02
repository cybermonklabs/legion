import { ApiError } from "../../api/client";
import { postDeletion } from "../refs/post-marks";
import { ownWords } from "../threads/quote-reply";
import { SendStoppedError } from "../writes/keyed-write";
import type { ComposerKind, ReplyListing, ReplyParent, ReplyTarget } from "./composer-model";
import {
  COMPOSER_WORDS,
  type ComposerWords,
  DISCARD_DRAFT_LABEL,
  OFFER_REFUSAL,
  THREAD_UNREAD_REFUSAL,
} from "./composer-words";
import {
  addressWords,
  commandWithoutTextRefusal,
  type DeliveryPlan,
  type SentDraft,
  type SentRequest,
} from "./send-request";
import type { OfferedDraft } from "./useKeptDrafts";

const DELETED_REPLY_WAY = "Press Cancel reply to send it as a message that answers none.";

function draftRefusal(
  kind: ComposerKind,
  body: string,
  replacement: string,
  outbound: DeliveryPlan,
  refusals: ComposerWords["refusals"]
): string | undefined {
  if (kind === "suggestion") {
    return replacement.trim() === "" ? "Type the replacement text first." : undefined;
  }
  if (ownWords(body).trim() === "") {
    return kind === "ask" ? refusals.emptyQuestion : refusals.empty;
  }
  return kind === "comment"
    ? commandWithoutTextRefusal(outbound, refusals.afterCommand)
    : undefined;
}

export function resolveDeletedReply(
  replyTo: Pick<ReplyTarget, "parentKind"> | null,
  replyParent: ReplyParent | undefined,
  answersDeletedReply: ComposerWords["deletedReply"] | undefined,
  standing: boolean
): string | undefined {
  if (replyTo === null || postDeletion(replyParent) === null) return undefined;
  const { parentKind } = replyTo;
  if (answersDeletedReply !== undefined) return answersDeletedReply[parentKind];
  return COMPOSER_WORDS.deletedReply[parentKind] + (standing ? "" : ` ${DELETED_REPLY_WAY}`);
}

export interface ElsewhereWords {
  readonly address: { readonly after: string; readonly before: string };
  readonly gone: Readonly<
    Record<ReplyTarget["parentKind"], Readonly<Record<Exclude<ReplyListing, "standing">, string>>>
  >;
  readonly reply: string;
}

export function elsewhereReasonOf(
  elsewhere: string | undefined,
  held: SentRequest | undefined,
  listingOf: (reply: ReplyTarget) => ReplyListing,
  words: ElsewhereWords | undefined
): string | undefined {
  if (elsewhere === undefined || held === undefined || words === undefined) return elsewhere;
  if (held.replyTo === null) {
    return `${words.address.before}${addressWords(held, "for")}${words.address.after}`;
  }
  const listing = listingOf(held.replyTo);
  return listing === "standing" ? words.reply : words.gone[held.replyTo.parentKind][listing];
}

interface SubmitReasonInput {
  readonly awaitingSeed?: boolean;
  readonly refusedKind: boolean;
  readonly deletedReply: string | undefined;
  readonly elsewhereReason: string | undefined;
  readonly changed: SentDraft | undefined;
  readonly offered: OfferedDraft | undefined;
  readonly kind: ComposerKind;
  readonly body: string;
  readonly replacement: string;
  readonly preparedRefusal: string | null | undefined;
  readonly refusalWords: ComposerWords["refusals"];
  readonly readPending: boolean;
}

export function resolveSubmitReason(
  outbound: DeliveryPlan,
  {
    awaitingSeed,
    refusedKind,
    deletedReply,
    elsewhereReason,
    changed,
    offered,
    kind,
    body,
    replacement,
    preparedRefusal,
    refusalWords,
    readPending,
  }: SubmitReasonInput
): string | undefined {
  if (refusedKind) return "This issue is closed. Reopen it to send.";
  return (
    deletedReply ??
    elsewhereReason ??
    (changed === undefined ? undefined : refusalWords.editChanged) ??
    (offered === undefined ? undefined : OFFER_REFUSAL) ??
    preparedRefusal ??
    (awaitingSeed ? undefined : draftRefusal(kind, body, replacement, outbound, refusalWords)) ??
    (readPending ? THREAD_UNREAD_REFUSAL : undefined)
  );
}

export function resolveOutlineReason(
  outlined: boolean,
  deletedReply: string | undefined,
  elsewhereReason: string | undefined
): string | undefined {
  return outlined ? (deletedReply ?? elsewhereReason) : undefined;
}

export function sendRetry(
  refusal: Error | undefined,
  statementTwiceText: string | undefined,
  canSubmit: boolean,
  send: () => void
) {
  const statementTwice =
    refusal instanceof ApiError && refusal.status === 409 && refusal.code === "TARGET_AMBIGUOUS"
      ? statementTwiceText
      : undefined;
  const retry = canSubmit && statementTwice === undefined ? send : undefined;
  return { statementTwice, retry };
}

export function composerDiscardLabel(
  refusedKind: boolean,
  elsewhere: string | undefined,
  deletedReply: string | undefined,
  refusal: Error | undefined,
  inline: boolean,
  label: string | undefined
): string | undefined {
  const showDiscard =
    refusedKind ||
    elsewhere !== undefined ||
    deletedReply !== undefined ||
    refusal instanceof SendStoppedError ||
    inline;
  return showDiscard ? (label ?? DISCARD_DRAFT_LABEL) : undefined;
}
