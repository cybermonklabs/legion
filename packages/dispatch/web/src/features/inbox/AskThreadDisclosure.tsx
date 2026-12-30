import { Button } from "@legion/design/ui";
import { hashKey } from "@tanstack/react-query";
import { type ReactNode, useCallback, useId, useRef, useState } from "react";

import { useTooltips } from "../../components/tooltips";
import { dangerText } from "../../theme/shell-classes";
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

const LINE =
  "mt-3 flex items-center any-pointer-coarse:min-h-11 [&>button]:max-w-full [&>button]:whitespace-normal";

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
  const tooltips = useTooltips();
  const messageId = useId();
  if (thread.isError) {
    const message =
      thread.error instanceof Error ? thread.error.message : "Unable to load replies.";
    return (
      <QuoteRecoveryPlace pending={false} quiet={quietQuote} ref={recoveryPlace} region={region}>
        <div className={LINE}>
          <Button
            aria-describedby={tooltips ? undefined : messageId}
            aria-expanded="false"
            onClick={() => {
              retried();
              void thread.refetch();
            }}
            ref={retry}
            title={message}
            variant="link"
          >
            Replies unavailable — retry
          </Button>
        </div>
        {tooltips ? null : (
          <p className={`mt-1 text-sm break-words ${dangerText}`} id={messageId}>
            {message}
          </p>
        )}
      </QuoteRecoveryPlace>
    );
  }

  const replyCount = (thread.data?.replies ?? []).length;
  if (replyCount === 0 && !takesReply(ask) && unsentReply === "") return null;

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
      <div className={LINE}>
        <Button
          aria-controls={composerId}
          aria-expanded={composerOpen}
          onClick={() => setComposerOpen((open) => !open)}
          ref={toggle}
          variant="link"
        >
          Write a reply
        </Button>
      </div>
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
