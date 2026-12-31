import { editBlocks, type FollowedBlocks } from "./block-spans";
import { type AskOptionDraft, type SeededMention, submittedAskOptions } from "./composer-draft";
import type { HeldSend } from "./held-sends";
import {
  EDIT_TRIMS_BODY,
  requestFor,
  type SaveCommentEdit,
  type SentDraft,
  type SentEdit,
  type SentRequest,
  type StatementAnchor,
  saveCommentEdit,
  sentBody,
} from "./send-request";
import type { EditSnapshot } from "./useEditBlocks";

interface ComposerRequestInput
  extends Pick<SentRequest, "anchor" | "kind" | "owner" | "plainDelivery" | "replyTo"> {
  readonly askOptions: readonly AskOptionDraft[];
  readonly multiple: SentRequest["ask"]["multiple"];
  readonly urgency: SentRequest["ask"]["urgency"];
  readonly edit: { readonly body: string; readonly id: string } | undefined;
  readonly saveEdit: SaveCommentEdit | undefined;
  readonly statement: StatementAnchor | undefined;
}

export function composeRequest(
  {
    anchor,
    askOptions,
    edit,
    kind,
    multiple,
    owner,
    plainDelivery,
    replyTo,
    saveEdit,
    statement,
    urgency,
  }: ComposerRequestInput,
  draft: SentDraft,
  followed: FollowedBlocks | undefined,
  seeds: readonly SeededMention[],
  snapshot: EditSnapshot | undefined
): Omit<SentRequest, "sendKey"> {
  return {
    anchor,
    ask: { multiple, options: submittedAskOptions(askOptions), urgency },
    ...(kind === "ask" ? { authoredQuestion: true as const } : {}),
    draft,
    edit: edit === undefined ? undefined : editOf(edit, saveEdit, draft, followed, snapshot),
    ...(edit === undefined ? {} : { trimsBody: EDIT_TRIMS_BODY }),
    kind,
    owner,
    plainDelivery,
    replyTo,
    ...(seeds.length === 0 ? {} : { seeds }),
    ...(statement === undefined ? {} : { statement }),
  };
}

function editOf(
  edit: { readonly body: string; readonly id: string },
  saveEdit: SaveCommentEdit | undefined,
  draft: SentDraft,
  followed: FollowedBlocks | undefined,
  snapshot: EditSnapshot | undefined
): SentEdit {
  if (snapshot?.id !== edit.id) {
    throw new Error("An edit is saved only over a read of its comment's body (useEditBlocks).");
  }
  return {
    base: edit.body,
    blocks: editBlocks(snapshot.etag, followed, sentBody({ draft, trimsBody: EDIT_TRIMS_BODY })),
    id: edit.id,
    ifMatch: snapshot.etag,
    save: saveEdit ?? saveCommentEdit,
  };
}

export function sentRequestOf(
  hosted: boolean,
  refused: HeldSend | undefined,
  composed: Omit<SentRequest, "sendKey">
): SentRequest {
  return requestFor(
    hosted ? undefined : refused?.request,
    !hosted && refused?.status === "refused" ? refused.refusal : undefined,
    composed
  );
}
