import { hashKey } from "@tanstack/react-query";
import { type ReactNode, useCallback, useId, useRef, useState } from "react";

import { linkHoverText, linkText } from "../../theme/shell-classes";
import { quoteWaiting } from "../threads/quote-reply";
import { composerFirst } from "../threads/thread-layout";
import {
  AskReplyComposer,
  AskThread,
  type AskThreadProps,
  takesReply,
  UnsentReply,
  useUnsentReply,
} from "./AskThread";
import { QuoteRecoveryPlace, useQuoteRecovery } from "./quote-recovery-place";

/** The collapsed thread takes the thread's inputs, but owns when its composer is shown.
 *  The host's order places its disclosure and composer (`composerFirst`). */
type AskThreadDisclosureProps = Pick<
  AskThreadProps,
  | "ask"
  | "thread"
  | "answerBox"
  | "answerControls"
  | "onOrderChange"
  | "uploadOwner"
  | "markNewest"
  | "currentReplyId"
  | "owner"
  | "order"
  | "quote"
  | "unread"
>;

export function AskThreadDisclosure({
  ask,
  thread,
  answerBox,
  answerControls,
  uploadOwner,
  markNewest,
  currentReplyId,
  owner,
  order,
  onOrderChange,
  quote,
  unread,
}: AskThreadDisclosureProps): ReactNode {
  const [composerOpen, setComposerOpen] = useState(false);
  const composerId = useId();
  const retry = useRef<HTMLButtonElement>(null);
  const toggle = useRef<HTMLButtonElement>(null);
  const quoteName = quote === undefined ? undefined : hashKey(quote.key);
  const openComposer = useCallback(() => setComposerOpen(true), []);
  const {
    quiet: quietQuote,
    recoveryPlace,
    region,
    retried,
    takeQuoteFocus,
  } = useQuoteRecovery({
    openComposer,
    quoteName,
    retry,
    toggle,
  });
  const unsentReply = useUnsentReply(ask);
  if (thread.isError) {
    const message =
      thread.error instanceof Error ? thread.error.message : "Unable to load replies.";
    return (
      <QuoteRecoveryPlace pending={false} quiet={quietQuote} ref={recoveryPlace} region={region}>
        <button
          aria-expanded="false"
          className={`ds-control mt-3 inline-flex h-7 items-center text-sm font-medium max-md:h-9 ${linkText} ${linkHoverText}`}
          onClick={() => {
            retried();
            void thread.refetch();
          }}
          ref={retry}
          title={message}
          type="button"
        >
          Replies unavailable — retry
        </button>
      </QuoteRecoveryPlace>
    );
  }

  const replyCount = (thread.data?.replies ?? []).length;
  // With replies the thread holds the box in the slot the order gives it and its controls under
  // the whole of it; with none both stand here, where the thread would.
  const boxAlone = (
    <>
      {answerBox}
      {answerControls === undefined ? null : <div className="mt-3">{answerControls}</div>}
    </>
  );
  if (replyCount === 0 && !takesReply(ask) && unsentReply === "") return boxAlone;

  // The composer follows the control that reveals it, so the next Tab from the control lands in
  // the field and a screen reader meets the expanded panel right after its button. The control is
  // "Write a reply" so a screen reader can tell it from the form's own "Reply" submit button.
  // The pair sits where the order puts a reply box: next to the newest message.
  // A change of order swaps the thread with the composer, so the thread is keyed: React moves the
  // same `AskThread` rather than drawing a new one in its slot, and the replies the reader
  // unfolded (`showAllReplies`) stay unfolded.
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
        key="thread"
        markNewest={markNewest}
        order={order}
        owner={owner}
        quote={quote}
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
        ref={toggle}
        type="button"
      >
        Write a reply
      </button>
      {composerOpen ? (
        <div className="mt-2" id={composerId}>
          <AskReplyComposer
            ask={ask}
            quoteKey={quote?.key}
            takeQuoteFocus={takeQuoteFocus}
            uploadOwner={uploadOwner}
          />
        </div>
      ) : null}
    </>
  );

  return (
    <QuoteRecoveryPlace
      pending={composerOpen && takesReply(ask) && quoteWaiting(quoteName)}
      quiet={quietQuote}
      ref={recoveryPlace}
      region={region}
    >
      {composerFirst(order) ? (
        <>
          {composer}
          {threadNode}
        </>
      ) : (
        <>
          {threadNode}
          {composer}
        </>
      )}
    </QuoteRecoveryPlace>
  );
}
