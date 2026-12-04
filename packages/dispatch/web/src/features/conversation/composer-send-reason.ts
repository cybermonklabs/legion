import { postDeletion } from "../refs/post-marks";
import type { ComposerKind, ReplyParent, ReplyTarget } from "./composer-model";
import { COMPOSER_WORDS, type ComposerWords } from "./composer-words";
import type { DeliveryPlan, SentDraft } from "./send-request";
import { DELIVERY_COMMANDS } from "./send-words";
import type { OfferedDraft } from "./useKeptDrafts";

/** Where a reply to a deleted post goes instead. The issue page's host says both in one line. */
const DELETED_REPLY_WAY = "Press Cancel reply to send it as a message that answers none.";

/**
 * Why Send refuses a draft it is not busy with, or undefined when it would take it: an empty
 * draft, and a delivery command with nothing after it - `/btw ` alone, where the box holds text
 * and Send is still dead. A save or an upload in flight names itself on the button instead. The
 * words are `refusals`, the host's or the composer's own (`COMPOSER_WORDS`).
 */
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
  if (body.trim() === "") return kind === "ask" ? refusals.emptyQuestion : refusals.empty;
  if (
    kind === "comment" &&
    outbound.delivery !== undefined &&
    outbound.delivery !== "steer" &&
    outbound.body.trim() === ""
  ) {
    return `${refusals.afterCommand.before}${DELIVERY_COMMANDS[outbound.delivery]}${refusals.afterCommand.after}`;
  }
  return undefined;
}

/** A post its author deleted takes no reply (`409 POST_DELETED`). Cancel lets the draft go from
 *  the composer's own address instead, except in a standing reply box, which has no Cancel. */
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

interface SubmitReasonInput {
  readonly refusedKind: boolean;
  readonly deletedReply: string | undefined;
  readonly elsewhereReason: string | undefined;
  readonly changed: SentDraft | undefined;
  readonly offered: OfferedDraft | undefined;
  readonly kind: ComposerKind;
  readonly body: string;
  readonly replacement: string;
  readonly outbound: DeliveryPlan;
  readonly refusalWords: ComposerWords["refusals"];
}

export function resolveSubmitReason({
  refusedKind,
  deletedReply,
  elsewhereReason,
  changed,
  offered,
  kind,
  body,
  replacement,
  outbound,
  refusalWords,
}: SubmitReasonInput): string | undefined {
  if (refusedKind) return "This issue is closed. Reopen it to send.";
  return (
    deletedReply ??
    elsewhereReason ??
    (changed === undefined ? undefined : refusalWords.editChanged) ??
    (offered === undefined ? undefined : "Use your draft or discard it before you send.") ??
    draftRefusal(kind, body, replacement, outbound, refusalWords)
  );
}

/** The issue page shows these reasons before the reader attempts to send. */
export function resolveOutlineReason(
  outlined: boolean,
  deletedReply: string | undefined,
  elsewhereReason: string | undefined
): string | undefined {
  return outlined ? (deletedReply ?? elsewhereReason) : undefined;
}
