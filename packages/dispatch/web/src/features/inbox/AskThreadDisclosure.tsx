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
  | "embedded"
  | "uploadOwner"
  | "markNewest"
  | "currentReplyId"
  | "owner"
  | "order"
  | "quote"
  | "replyBody"
  | "replyIds"
  | "unread"
>;

export function AskThreadDisclosure({
  ask,
  thread,
  embedded = false,
  uploadOwner,
  markNewest,
  currentReplyId,
  owner,
  order,
  quote,
  replyBody,
  replyIds,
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
  const canReply = takesReply(ask);
  // The Retry and reply controls both occupy 56 px. Keep that space during recovery so
  // WebKit cannot shorten the page and clamp the scroll offset while replacing them.
  const replyPlace = canReply ? "flow-root min-h-14" : "contents";
  if (thread.isError) {
    const message =
      thread.error instanceof Error ? thread.error.message : "Unable to load replies.";
    return (
      <QuoteRecoveryPlace pending={false} quiet={quietQuote} ref={recoveryPlace} region={region}>
        <div className={replyPlace}>
          <button
            aria-expanded="false"
            className={`mt-3 min-h-11 text-sm font-medium ${linkText} ${linkHoverText}`}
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
        </div>
      </QuoteRecoveryPlace>
    );
  }

  const replyCount = (thread.data?.replies ?? []).length;
  if (replyCount === 0 && !canReply && unsentReply === "") return null;

  // The composer follows the control that reveals it, so the next Tab from the control lands in
  // the field and a screen reader meets the expanded panel right after its button. The control is
  // "Write a reply" so a screen reader can tell it from the form's own "Reply" submit button.
  // The pair sits where the order puts a reply box: next to the newest message.
  // A change of order swaps the thread with the composer, so the thread is keyed: React moves the
  // same `AskThread` rather than drawing a new one in its slot, and the replies the reader
  // unfolded (`showAllReplies`) stay unfolded.
  const threadNode =
    replyCount === 0 ? null : (
      <AskThread
        ask={ask}
        currentReplyId={currentReplyId}
        embedded={embedded}
        key="thread"
        markNewest={markNewest}
        order={order}
        owner={owner}
        quote={quote}
        replyBody={replyBody}
        replyIds={replyIds}
        showComposer={false}
        thread={thread}
        unread={unread}
      />
    );
  // An open ask takes no reply composer: a reply the reader typed while it was settled, before it
  // opened again, stands in the composer's place, read-only (`useUnsentReply`). One typed while it
  // was open, in the host that replies while it is open, is that host's and draws nothing here.
  const composer = !canReply ? (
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
      pending={composerOpen && canReply && quoteWaiting(quoteName)}
      quiet={quietQuote}
      ref={recoveryPlace}
      region={region}
    >
      <div className={replyPlace}>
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
      </div>
    </QuoteRecoveryPlace>
  );
}
