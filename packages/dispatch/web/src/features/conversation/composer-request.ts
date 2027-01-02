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
  saveCommentEdit,
  sentBody,
  unedited,
} from "./send-request";
import type { EditSnapshot } from "./useEditBlocks";

export type ComposedRequest = Omit<SentRequest, "sendKey">;

interface ComposerRequestInput
  extends Pick<SentRequest, "anchor" | "kind" | "owner" | "plainDelivery" | "replyTo"> {
  readonly askOptions: readonly AskOptionDraft[];
  readonly multiple: SentRequest["ask"]["multiple"];
  readonly urgency: SentRequest["ask"]["urgency"];
  readonly edit: { readonly body: string; readonly id: string } | undefined;
  readonly saveEdit: SaveCommentEdit | undefined;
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
    urgency,
  }: ComposerRequestInput,
  draft: SentDraft,
  followed: FollowedBlocks | undefined,
  seeds: readonly SeededMention[],
  snapshot: EditSnapshot | undefined
): ComposedRequest {
  return {
    anchor,
    ask: { multiple, options: submittedAskOptions(askOptions), urgency },
    draft,
    edit: edit === undefined ? undefined : editOf(edit, saveEdit, draft, followed, snapshot),
    ...(edit === undefined ? {} : { trimsBody: EDIT_TRIMS_BODY }),
    kind,
    owner,
    plainDelivery,
    replyTo,
    ...(seeds.length === 0 ? {} : { seeds }),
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

export function pickedDeliveryOf(
  held: SentRequest | undefined,
  compose: () => ComposedRequest
): SentRequest["pickedDelivery"] {
  return held?.pickedDelivery !== undefined && unedited(held, compose())
    ? held.pickedDelivery
    : undefined;
}

export function sentRequestOf(
  hosted: boolean,
  refused: HeldSend | undefined,
  composed: ComposedRequest
): SentRequest {
  return requestFor(
    hosted ? undefined : refused?.request,
    !hosted && refused?.status === "refused" ? refused.refusal : undefined,
    composed
  );
}
