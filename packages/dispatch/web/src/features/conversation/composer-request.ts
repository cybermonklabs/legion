import { editBlocks, type FollowedBlocks } from "./block-spans";
import { type AskOptionDraft, type SeededMention, submittedAskOptions } from "./composer-draft";
import type { HeldSend } from "./held-sends";
import {
  requestFor,
  type SaveCommentEdit,
  type SentDraft,
  type SentEdit,
  type SentRequest,
  type StatementAnchor,
  saveCommentEdit,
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

/** The send as the composer's own state addresses and shapes it: what Send puts on the wire,
 *  and what a held send is compared with to tell an untouched draft from an edited one. The
 *  edited comment's blocks as the field followed them (`followed`), the mentions the issue
 *  page's line wrote for its reply (`seeds`) and the read of the edited comment's body the save
 *  is held to (`snapshot`) are read where the composer keeps them. */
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
    draft,
    edit: edit === undefined ? undefined : editOf(edit, saveEdit, draft, followed, snapshot),
    // An edit goes trimmed, its blocks measured in the trimmed text (`editBlocks`), as the build
    // before this one sends it: that build takes up a save this page kept after a reload in the
    // same tab - a rollback, or a page of it served during the roll - and makes it again from
    // the record, trimmed, with the ids the record keeps, so only a save made the same way is
    // the one its press made. The record keeps no mark of a send that goes as written
    // (`HeldSends`, `asWritten`). An ask goes as written: that build sends an ask that went out
    // again as the request it went out as. A release may send edits as written again once its
    // rollback target resumes a held edit marked as written without trimming it, as this build
    // does (`restoredRequest`): so a release whose rollback target is this build may.
    ...(edit === undefined ? {} : { trimsBody: true as const }),
    kind,
    owner,
    plainDelivery,
    replyTo,
    // The mentions the issue page's line wrote for its reply, kept with the send so a line that
    // mounts again over it takes those out and no others (`replySeeds`); never sent (`attempt`).
    ...(seeds.length === 0 ? {} : { seeds }),
    // Only the issue page's line names a statement; no other send carries the field.
    ...(statement === undefined ? {} : { statement }),
  };
}

/** What a save of `edit` sends beside `draft`, held to `snapshot`, the read of the comment's body
 *  the save is held to: that read's ETag as `If-Match`, and the block ids the field followed
 *  from that same read (`editBlocks`). The editor holds Save until a read is in
 *  (`useEditBlocks`), so an edit with none is a page bug, refused here rather than sent with no
 *  precondition. */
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
    // The body the field started from, which an editor checks before it puts this edit back
    // should it be refused (`changed`).
    base: edit.body,
    // Worked out from the body the send carries, never from another copy of the text: the
    // field holds LF where a comment stored with CR LF had CR LF, and so do the followed spans.
    blocks: editBlocks(snapshot.etag, followed, draft.body),
    id: edit.id,
    ifMatch: snapshot.etag,
    save: saveEdit ?? saveCommentEdit,
  };
}

/** The send as it stands, for `sendRequest`: `composed` from the fields' own text, read once,
 *  since a keystroke in Send's task may not have rendered yet and the field holds its own line
 *  endings, and every prop and setting that addresses or shapes it - or, for a Retry, what
 *  `requestFor` makes of the refused send it replaces. A host that keeps the draft itself
 *  (`hosted`) composes every send from the field as it stands. */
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
