import { ApiError } from "../../api/client";
import { postDeletion } from "../refs/post-marks";
import { SendStoppedError } from "../writes/keyed-write";
import type { ComposerKind, ReplyListing, ReplyParent, ReplyTarget } from "./composer-model";
import { COMPOSER_WORDS, type ComposerWords, DISCARD_DRAFT_LABEL } from "./composer-words";
import { addressWords, type DeliveryPlan, type SentDraft, type SentRequest } from "./send-request";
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

/** Why Send refuses a draft kept for another address. */
export function elsewhereReasonOf(
  elsewhere: string | undefined,
  held: SentRequest | undefined,
  listingOf: (reply: ReplyTarget) => ReplyListing,
  words:
    | {
        readonly address: { readonly after: string; readonly before: string };
        readonly gone: Readonly<
          Record<
            ReplyTarget["parentKind"],
            Readonly<Record<Exclude<ReplyListing, "standing">, string>>
          >
        >;
        readonly reply: string;
      }
    | undefined
): string | undefined {
  if (elsewhere === undefined || held === undefined || words === undefined) return elsewhere;
  if (held.replyTo === null) {
    return `${words.address.before}${addressWords(held, "for")}${words.address.after}`;
  }
  const listing = listingOf(held.replyTo);
  return listing === "standing" ? words.reply : words.gone[held.replyTo.parentKind][listing];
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

export function sendRetry(
  refusal: Error | undefined,
  statementTwiceText: string | undefined,
  canSubmit: boolean,
  send: () => void
) {
  // A comment on a statement Dispatch refused because the statement's words stand twice in its
  // document: the host's words for it (`OutlineLook.statementTwice`), and no Retry, which would
  // send the same words to the same refusal.
  const statementTwice =
    refusal instanceof ApiError && refusal.status === 409 && refusal.code === "TARGET_AMBIGUOUS"
      ? statementTwiceText
      : undefined;
  // Retry sends the draft as it stands, so it asks what Send asks of it.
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
  // A closed kind, a send written elsewhere, or a deleted reply can only be discarded. A stopped
  // send and an inline reply also offer Discard; Cancel reply on its own would keep the draft.
  const showDiscard =
    refusedKind ||
    elsewhere !== undefined ||
    deletedReply !== undefined ||
    refusal instanceof SendStoppedError ||
    inline;
  return showDiscard ? (label ?? DISCARD_DRAFT_LABEL) : undefined;
}
