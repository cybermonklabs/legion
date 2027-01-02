import { ownWords } from "../../lib/own-words";
import { postDeletion } from "../refs/post-marks";
import { endedWithoutVerdict } from "../writes/keyed-write";
import type { ComposerKind, ReplyParent, ReplyTarget } from "./composer-model";
import { COMPOSER_WORDS, OFFER_REFUSAL, THREAD_UNREAD_REFUSAL } from "./composer-words";
import { commandWithoutTextRefusal, type DeliveryPlan, type SentDraft } from "./send-request";
import type { OfferedDraft } from "./useKeptDrafts";

const DELETED_REPLY_WAY = "Press Cancel reply to send it as a message that answers none.";

const { refusals } = COMPOSER_WORDS;

function draftRefusal(
  kind: ComposerKind,
  body: string,
  replacement: string,
  outbound: DeliveryPlan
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
  standing: boolean
): string | undefined {
  if (replyTo === null || postDeletion(replyParent) === null) return undefined;
  const { parentKind } = replyTo;
  return COMPOSER_WORDS.deletedReply[parentKind] + (standing ? "" : ` ${DELETED_REPLY_WAY}`);
}

export interface SubmitReasonInput {
  readonly awaitingSeed?: boolean;
  readonly refusedKind: boolean;
  readonly deletedReply: string | undefined;
  readonly elsewhere: string | undefined;
  readonly changed: SentDraft | undefined;
  readonly offered: OfferedDraft | undefined;
  readonly kind: ComposerKind;
  readonly body: string;
  readonly replacement: string;
  readonly preparedRefusal: string | null | undefined;
  readonly readPending: boolean;
}

export function resolveSubmitReason(
  outbound: DeliveryPlan,
  {
    awaitingSeed,
    refusedKind,
    deletedReply,
    elsewhere,
    changed,
    offered,
    kind,
    body,
    replacement,
    preparedRefusal,
    readPending,
  }: SubmitReasonInput
): string | undefined {
  if (refusedKind) return "This issue is closed. Reopen it to send.";
  return (
    deletedReply ??
    elsewhere ??
    (changed === undefined ? undefined : refusals.editChanged) ??
    (offered === undefined ? undefined : OFFER_REFUSAL) ??
    preparedRefusal ??
    (awaitingSeed ? undefined : draftRefusal(kind, body, replacement, outbound)) ??
    (readPending ? THREAD_UNREAD_REFUSAL : undefined)
  );
}

export function canSubmitComposer(
  refusal: string | undefined,
  isSaving: boolean,
  pendingUploads: number
): boolean {
  return refusal === undefined && !isSaving && pendingUploads === 0;
}

export function offersDiscard(
  refusedKind: boolean,
  elsewhere: string | undefined,
  deletedReply: string | undefined,
  refusal: Error | undefined,
  inline: boolean
): boolean {
  return (
    refusedKind ||
    elsewhere !== undefined ||
    deletedReply !== undefined ||
    endedWithoutVerdict(refusal) ||
    inline
  );
}
