import type { RefObject } from "react";

import { carriedIdsOf, type FollowedBlocks } from "./block-spans";
import { type AskOptionDraft, type SeededMention, submittedAskOptions } from "./composer-draft";
import type { HeldSend } from "./held-sends";
import type { MentionFieldHandle } from "./MentionField";
import {
  requestFor,
  type SaveCommentEdit,
  type SentDraft,
  type SentRequest,
  type StatementAnchor,
  saveCommentEdit,
} from "./send-request";

interface ComposerRequestInput
  extends Pick<SentRequest, "anchor" | "kind" | "owner" | "plainDelivery" | "replyTo">,
    SentDraft {
  readonly askOptions: readonly AskOptionDraft[];
  readonly multiple: SentRequest["ask"]["multiple"];
  readonly urgency: SentRequest["ask"]["urgency"];
  readonly edit: { readonly body: string; readonly id: string } | undefined;
  readonly field: RefObject<MentionFieldHandle | null>;
  readonly followedBlocks: RefObject<FollowedBlocks | undefined>;
  readonly replacementField: RefObject<MentionFieldHandle | null>;
  readonly replySeeds: RefObject<readonly SeededMention[]>;
  readonly saveEdit: SaveCommentEdit | undefined;
  readonly statement: StatementAnchor | undefined;
}

export function useComposerRequest({
  anchor,
  askOptions,
  body,
  edit,
  field,
  followedBlocks,
  kind,
  multiple,
  owner,
  plainDelivery,
  replacement,
  replacementField,
  replySeeds,
  replyTo,
  saveEdit,
  statement,
  urgency,
}: ComposerRequestInput) {
  /** The send as the composer's own state addresses and shapes it: what Send puts on the wire,
   *  and what a held send is compared with to tell an untouched draft from an edited one. */
  const composedRequest = (
    sentBody = body,
    sentReplacement = replacement
  ): Omit<SentRequest, "sendKey"> => ({
    anchor,
    ask: { multiple, options: submittedAskOptions(askOptions), urgency },
    draft: { body: sentBody, replacement: sentReplacement },
    edit:
      edit === undefined
        ? undefined
        : {
            // The body the field started from, which an editor checks before it puts this edit
            // back should it be refused (`changed`).
            base: edit.body,
            // Worked out from the body the send carries, never from another copy of the text:
            // the field holds LF where a comment stored with CR LF had CR LF, and so do the
            // followed spans.
            carried: carriedIdsOf(followedBlocks.current, sentBody),
            id: edit.id,
            save: saveEdit ?? saveCommentEdit,
          },
    kind,
    owner,
    plainDelivery,
    replyTo,
    // The mentions the issue page's line wrote for its reply, kept with the send so a line that
    // mounts again over it takes those out and no others (`replySeeds`); never sent (`attempt`).
    ...(replySeeds.current.length === 0 ? {} : { seeds: replySeeds.current }),
    // Only the issue page's line names a statement; no other send carries the field.
    ...(statement === undefined ? {} : { statement }),
  });
  /** The send as it stands, for `sendRequest`: the fields' own text, read once, since a keystroke
   *  in Send's task may not have rendered yet and the field holds its own line endings, and every
   *  prop and setting that addresses or shapes it - or, for a Retry, what `requestFor` makes of
   *  the refused send it replaces. */
  const sentRequest = (refused: HeldSend | undefined): SentRequest =>
    requestFor(
      refused?.request,
      refused?.status === "refused" ? refused.refusal : undefined,
      composedRequest(
        field.current?.textarea()?.value ?? body,
        replacementField.current?.textarea()?.value ?? replacement
      )
    );

  return { composedRequest, sentRequest };
}
