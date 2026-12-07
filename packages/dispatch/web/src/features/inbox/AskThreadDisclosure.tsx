import { type ReactNode, useId, useState } from "react";

import type { ArtifactOwner } from "../../api/client";
import { useReadRetry } from "../../api/read-retry";
import type { Ask } from "../../api/types";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { standsFailed } from "../refs/reference-target";
import type { DocumentOwner } from "../refs/routes";
import type { DwellRef } from "../shell/useDwell";
import { composerFirst } from "../threads/thread-layout";
import type { ThreadOrder } from "../threads/thread-order";
import {
  AskReplyComposer,
  AskThread,
  type AskThreadQuery,
  type CreateReply,
  takesReply,
  UnsentReply,
  useUnsentReply,
} from "./AskThread";

interface AskThreadDisclosureProps {
  ask: Ask;
  thread: AskThreadQuery;
  createReply?: CreateReply;
  embedded?: boolean;
  /** Where a file pasted or dropped into the reply goes (`AskReplyComposer`). */
  uploadOwner?: ArtifactOwner;
  /** The shared thread read mark for the ask (`useMarkThreadRead`), placed on its newest reply
   *  (`AskThread`). */
  markNewest?: DwellRef;
  /** The reply a deep link named (`AskThread`); only the Conversation passes one. */
  currentReplyId?: string;
  /** The project document that owns a document ask, so each reply names its own reference
   *  (`AskThread`). */
  owner?: DocumentOwner;
  /** The order the thread reads in (`AskThread`), which also places this control and the
   *  composer it reveals: under the question in Newest first, at the foot in Oldest first. */
  order: ThreadOrder;
  /** The ids of the replies the reader has not read (`AskThread`). */
  unread?: ReadonlySet<string>;
}

export function AskThreadDisclosure({
  ask,
  thread,
  createReply,
  embedded = false,
  uploadOwner,
  markNewest,
  currentReplyId,
  owner,
  order,
  unread,
}: AskThreadDisclosureProps): ReactNode {
  const [composerOpen, setComposerOpen] = useState(false);
  const composerId = useId();
  const unsentReply = useUnsentReply(ask);
  // A failed thread keeps its failure and Retry while it is read again (`standsFailed`).
  const retry = useReadRetry(thread, ["ask-thread", ask.id]);
  if (thread.isError || standsFailed(thread)) {
    const message = retry.error instanceof Error ? retry.error.message : "Unable to load replies.";
    return (
      <button
        aria-expanded="false"
        className={`mt-3 min-h-11 text-sm font-medium ${linkText} ${linkHoverText}`}
        onClick={() => {
          void retry.retry();
        }}
        title={message}
        type="button"
      >
        Replies unavailable — retry
      </button>
    );
  }

  const replyCount = (thread.data?.replies ?? []).length;
  if (replyCount === 0 && !takesReply(ask) && unsentReply === "") return null;

  // The composer follows the control that reveals it, so the next Tab from the control lands in
  // the field and a screen reader meets the expanded panel right after its button. The control is
  // "Write a reply" so a screen reader can tell it from the form's own "Reply" submit button.
  // The pair sits where the order puts a reply box: next to the newest message.
  const threadNode =
    replyCount === 0 ? null : (
      <AskThread
        ask={ask}
        currentReplyId={currentReplyId}
        embedded={embedded}
        markNewest={markNewest}
        order={order}
        owner={owner}
        showComposer={false}
        thread={thread}
        unread={unread}
      />
    );
  // An open ask takes no reply composer: a reply the reader typed while it was settled, before it
  // opened again, stands in the composer's place, read-only (`useUnsentReply`). One typed while it
  // was open, in the host that replies while it is open, is that host's and draws nothing here.
  const composer = !takesReply(ask) ? (
    unsentReply === "" ? null : (
      <UnsentReply className="mt-3" text={unsentReply} />
    )
  ) : (
    <>
      <button
        aria-controls={composerId}
        aria-expanded={composerOpen}
        className={`mt-3 min-h-11 text-sm font-medium ${linkText} ${linkHoverText}`}
        onClick={() => setComposerOpen((open) => !open)}
        type="button"
      >
        Write a reply
      </button>
      {composerOpen ? (
        <div className="mt-2" id={composerId}>
          <AskReplyComposer ask={ask} createReply={createReply} uploadOwner={uploadOwner} />
        </div>
      ) : null}
    </>
  );

  return composerFirst(order) ? (
    <>
      {composer}
      {threadNode}
    </>
  ) : (
    <>
      {threadNode}
      {composer}
    </>
  );
}
