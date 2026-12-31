import { hashKey } from "@tanstack/react-query";
import { type ReactNode, useCallback, useId, useRef, useState } from "react";
import { usePageRead } from "../../api/page-error";
import { askThreadQuery } from "../../api/queries";
import { useErrorControl } from "../../components/PageError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { useReadButton } from "../../components/read-button";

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
  const read = usePageRead(askThreadQuery(ask.id).queryKey, thread);
  const control = useErrorControl([read]);
  const again = useReadButton({
    reads: [read],
    ref: useCallback(
      (button: HTMLElement | null) => {
        retry.current = button as HTMLButtonElement | null;
        const left = control(button);
        return () => {
          retry.current = null;
          if (typeof left === "function") left();
        };
      },
      [control]
    ),
    start: () => void thread.refetch(),
    words: { busy: "Replies unavailable — retrying…", idle: "Replies unavailable — retry" },
  });
  if (read.replaced) {
    const message = read.error instanceof Error ? read.error.message : "Unable to load replies.";
    return (
      <QuoteRecoveryPlace pending={false} quiet={quietQuote} ref={recoveryPlace} region={region}>
        <button
          aria-expanded="false"
          className={`mt-3 min-h-11 text-sm font-medium refused:cursor-not-allowed refused:opacity-50 ${linkText} ${linkHoverText}`}
          {...again.props}
          onClickCapture={(event) => {
            retried();
            again.props.onClickCapture(event);
          }}
          title={message}
          type="button"
        >
          {again.label}
        </button>
      </QuoteRecoveryPlace>
    );
  }

  const replyCount = (thread.data?.replies ?? []).length;
  if (replyCount === 0 && !takesReply(ask) && unsentReply === "" && read.kind !== "old") {
    return null;
  }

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
        showComposer={false}
        thread={thread}
        unread={unread}
      />
    );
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
      <RefreshFailed className="mt-3" reads={[read]} what="the replies" />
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
