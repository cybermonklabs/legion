import { type ReactNode, useId, useState } from "react";

import type { ArtifactOwner } from "../../api/client";
import type { Ask } from "../../api/types";
import { linkHoverText, linkText } from "../../theme/shell-classes";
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
  /** The box an open question is answered in, which the card hands down so that it stands next
   *  to the newest reply (`AskThread`, c-fixes row 12). With no reply to stand next to it stands
   *  where the thread would. */
  answerBox?: ReactNode;
  /** The controls that send what the box holds, which stand under the whole thread (`AskThread`,
   *  c-fixes row 12). */
  answerControls?: ReactNode;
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
  /** Changes the reader's thread order (`AskThread`), which the thread's head draws where it
   *  has replies: a collapsed thread reads in the same order as every other. */
  onOrderChange?: (next: ThreadOrder) => void;
  /** The ids of the replies the reader has not read (`AskThread`). */
  unread?: ReadonlySet<string>;
}

export function AskThreadDisclosure({
  ask,
  thread,
  answerBox,
  answerControls,
  createReply,
  embedded = false,
  uploadOwner,
  markNewest,
  currentReplyId,
  owner,
  order,
  onOrderChange,
  unread,
}: AskThreadDisclosureProps): ReactNode {
  const [composerOpen, setComposerOpen] = useState(false);
  const composerId = useId();
  const unsentReply = useUnsentReply(ask);
  if (thread.isError) {
    const message =
      thread.error instanceof Error ? thread.error.message : "Unable to load replies.";
    return (
      <button
        aria-expanded="false"
        className={`ds-control mt-3 inline-flex h-7 items-center text-sm font-medium max-md:h-9 ${linkText} ${linkHoverText}`}
        onClick={() => {
          void thread.refetch();
        }}
        title={message}
        type="button"
      >
        Replies unavailable — retry
      </button>
    );
  }

  const replyCount = (thread.data?.replies ?? []).length;
  if (replyCount === 0 && !takesReply(ask) && unsentReply === "") {
    return (
      <>
        {answerBox}
        {answerControls === undefined ? null : <div className="mt-3">{answerControls}</div>}
      </>
    );
  }

  // With replies the thread holds the box in the slot the order gives it and its controls under
  // the whole of it; with none both stand here, where the thread would.
  const boxAlone = (
    <>
      {answerBox}
      {answerControls === undefined ? null : <div className="mt-3">{answerControls}</div>}
    </>
  );
  // The composer follows the control that reveals it, so the next Tab from the control lands in
  // the field and a screen reader meets the expanded panel right after its button. The control is
  // "Write a reply" so a screen reader can tell it from the form's own "Reply" submit button.
  // The pair sits where the order puts a reply box: next to the newest message.
  const threadNode =
    replyCount === 0 ? (
      boxAlone
    ) : (
      <AskThread
        answerBox={answerBox}
        answerControls={answerControls}
        onOrderChange={onOrderChange}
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
      {/* 12 px under the thread it follows, and none where it stands first: the card's own
          16 px above the thread is the room there, and the two together stood "Write a reply"
          36 to 44 px under Referenced by (the design's Part 5, 21.2 rule 2; the triage's item
          64). */}
      <button
        aria-controls={composerId}
        aria-expanded={composerOpen}
        className={`ds-control mt-3 inline-flex h-7 items-center text-sm font-medium first:mt-0 max-md:h-9 ${linkText} ${linkHoverText}`}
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
