import { hashKey } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useId, useRef, useState } from "react";

import { causedByReader, focusLost } from "../../components/focus-place";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { useFocusGrant } from "../issue-page/reader-acts";
import { onQuote, quoteWaiting } from "../threads/quote-reply";
import { composerFirst } from "../threads/thread-layout";
import {
  AskReplyComposer,
  AskThread,
  type AskThreadProps,
  takesReply,
  UnsentReply,
  useUnsentReply,
} from "./AskThread";
import { QuoteRecoveryPlace } from "./quote-recovery-place";

/** The collapsed thread takes the thread's inputs, but owns when its composer is shown.
 *  The host's order places its disclosure and composer (`composerFirst`). */
type AskThreadDisclosureProps = Pick<
  AskThreadProps,
  | "ask"
  | "thread"
  | "createReply"
  | "embedded"
  | "uploadOwner"
  | "markNewest"
  | "currentReplyId"
  | "owner"
  | "order"
  | "quote"
  | "unread"
>;

interface PendingQuote {
  readonly quiet: () => boolean;
  readonly region: HTMLElement | null;
  readonly retried: () => void;
  readonly take: () => boolean;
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
  quote,
  unread,
}: AskThreadDisclosureProps): ReactNode {
  const [composerOpen, setComposerOpen] = useState(false);
  const composerId = useId();
  const retry = useRef<HTMLButtonElement>(null);
  const toggle = useRef<HTMLButtonElement>(null);
  const quoteFocus = useFocusGrant();
  const pendingQuote = useRef<PendingQuote | undefined>(undefined);
  const recoveryPlace = useRef<QuoteRecoveryPlace>(null);
  const quietQuote = useCallback(() => pendingQuote.current?.quiet() ?? false, []);
  const takeQuoteFocus = useCallback(() => {
    const allowed = pendingQuote.current?.take() ?? false;
    recoveryPlace.current?.quoteTaken();
    return allowed;
  }, []);
  // A quote's words wait independently of its landing. See components/focus-place.ts's module doc.
  const quoteName = quote === undefined ? undefined : hashKey(quote.key);
  useEffect(() => {
    if (quoteName === undefined) return undefined;
    let stopTouch: (() => void) | undefined;
    const unsubscribe = onQuote(quoteName, () => {
      stopTouch?.();
      const opening = retry.current ?? toggle.current;
      const turn = opening?.closest("[data-turn], [data-ask-card]") ?? opening?.parentElement;
      let source = document.activeElement;
      let retried: Element | undefined;
      let touch: { readonly watch: AbortController; ended: boolean } | undefined;
      const endTouch = () => {
        touch?.watch.abort();
        touch = undefined;
      };
      stopTouch = endTouch;
      // A removal, disable or hide can leave no focus event for the watch.
      const lost = () =>
        source !== null &&
        source !== document.body &&
        source !== retried &&
        !causedByReader(source) &&
        (focusLost() ||
          !source.isConnected ||
          source.matches(":disabled") ||
          source.closest("[hidden]") !== null);
      const landing: AbortSignal = quoteFocus.grant(
        (into) => {
          if (lost() || turn?.contains(into) !== true) return false;
          if (into instanceof Element) source = into;
          return true;
        },
        (event) => {
          if (lost() || touch !== undefined || !continuesQuoteRetry(event, retry.current)) {
            endTouch();
            return false;
          }
          if (typeof TouchEvent !== "undefined" && event instanceof TouchEvent) {
            const identifier = event.changedTouches[0]?.identifier;
            if (identifier === undefined) return false;
            const watch = new AbortController();
            touch = { watch, ended: false };
            landing.addEventListener("abort", () => watch.abort(), {
              once: true,
              signal: watch.signal,
            });
            const options = { capture: true, passive: true, signal: watch.signal };
            // The browser decides activation at click; movement alone can still end in a tap.
            for (const type of ["touchcancel", "pointercancel", "scroll", "contextmenu"]) {
              window.addEventListener(type, quoteFocus.take, options);
            }
            window.addEventListener(
              "touchend",
              (ended) => {
                if (
                  ended.touches.length !== 0 ||
                  ended.changedTouches.length !== 1 ||
                  ended.changedTouches[0]?.identifier !== identifier
                ) {
                  quoteFocus.take();
                } else if (touch !== undefined) {
                  touch.ended = true;
                }
              },
              options
            );
          }
          return true;
        }
      );
      const quiet = () =>
        landing.aborted ||
        touch !== undefined ||
        lost() ||
        (!focusLost() && turn?.contains(document.activeElement) !== true);
      pendingQuote.current = {
        quiet,
        region: turn?.parentElement ?? null,
        retried: () => {
          if (lost() || (touch !== undefined && !touch.ended)) quoteFocus.take();
          endTouch();
          // Retry's own removal belongs to this read, even when Safari focuses no button.
          source = retry.current;
          retried = source ?? undefined;
        },
        take: () => {
          // A touch only continues the landing once its native click activates this Retry.
          // See the module doc of components/focus-place.ts.
          const blocked = quiet();
          endTouch();
          return quoteFocus.take() && !blocked;
        },
      };
      setComposerOpen(true);
    });
    return () => {
      unsubscribe();
      stopTouch?.();
    };
  }, [quoteFocus, quoteName]);
  const unsentReply = useUnsentReply(ask);
  if (thread.isError) {
    const message =
      thread.error instanceof Error ? thread.error.message : "Unable to load replies.";
    return (
      <QuoteRecoveryPlace
        pending={false}
        quiet={quietQuote}
        ref={recoveryPlace}
        region={pendingQuote.current?.region ?? null}
      >
        <button
          aria-expanded="false"
          className={`mt-3 min-h-11 text-sm font-medium ${linkText} ${linkHoverText}`}
          onClick={() => {
            pendingQuote.current?.retried();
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
            createReply={createReply}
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
      region={pendingQuote.current?.region ?? null}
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

/** Retry's activation keys and primary press, or a single touch awaiting its native activation. */
function continuesQuoteRetry(event: Event, retry: HTMLButtonElement | null): boolean {
  if (retry === null || !(event.target instanceof Node) || !retry.contains(event.target)) {
    return false;
  }
  if (event instanceof PointerEvent) return event.button === 0;
  if (typeof TouchEvent !== "undefined" && event instanceof TouchEvent) {
    return (
      event.type === "touchstart" && event.touches.length === 1 && event.changedTouches.length === 1
    );
  }
  return (
    event instanceof KeyboardEvent &&
    !event.altKey &&
    !event.ctrlKey &&
    !event.metaKey &&
    (event.key === "Enter" || event.key === " ")
  );
}
