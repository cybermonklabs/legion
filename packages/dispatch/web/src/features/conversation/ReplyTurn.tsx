import type { MessageDeliveryMode } from "@legion/contracts";
import { CardHeader } from "@legion/design";
import type { ReactNode } from "react";
import type { Actor, DisplayTree, ReplyBlockWithTrees } from "../../api/types";
import { type AgentPart, useAgentPerson } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { POST_MARK_WORDS, type PostDeletion } from "../refs/post-marks";
import { relativeTimeLabel } from "../refs/relative-time";
import type { DispatchReferenceRoute } from "../refs/routes";
import { useRelativeTimeTick } from "../refs/Timestamp";
import type { TextSource } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import { Avatar } from "./Avatar";
import { resendable } from "./delivery";
import { ReplyButton } from "./ReplyButton";
import { ReplyQuote } from "./ReplyQuote";
import {
  DeliveryRetry,
  DeliveryStatus,
  type TargetedMessageAttempt,
  takenAsUserTurn,
} from "./TargetedMessageDelivery";

/** A turn's action icons - copy-reference, Reply, Pin - beside its body: a row on desktop, a
 *  column on the phone so three 44 px targets do not squeeze the text to a sliver. The column
 *  is reversed so the last icon (Pin) keeps the turn's top-right corner on both layouts. */
export function TurnActions({ children }: { children: ReactNode }): ReactNode {
  return (
    <div className="flex shrink-0 flex-col-reverse items-center self-start sm:flex-row">
      {children}
    </div>
  );
}

/** The replies beneath a thread's root, in the reader's own thread order
 *  (`features/threads/thread-layout.ts`), indented under a rule so the exchange reads as one
 *  thread. */
export function ThreadReplies({ children }: { children: ReactNode }): ReactNode {
  return (
    <ol
      aria-label="Replies"
      className="mt-2 ml-4 flex flex-col gap-1 border-l-2 border-border-strong pl-3 sm:ml-8"
    >
      {children}
    </ol>
  );
}

export interface ReplyDelivery {
  readonly answeredBy?: Actor;
  readonly attempts: readonly TargetedMessageAttempt[];
  readonly retry?: {
    readonly canAside: boolean;
    readonly canBtw: boolean;
    readonly canSteer: boolean;
    readonly onRetry: (delivery: MessageDeliveryMode) => void;
    readonly retrying: boolean;
  };
  readonly targetName: AgentPart;
}

/** One reply in a thread: author, time, the quoted parent, the body, and - when the reply was
 *  itself delivered to a session - what became of that delivery. A copy `reference` sits before
 *  the Reply button. `edited` marks the byline where the reply's author replaced its body, and
 *  `deleted` keeps that mark off a reply whose author then deleted it; the deleted line itself
 *  is in `children`, which its host draws through `PostBody`. */
export function ReplyTurn({
  at,
  author,
  children,
  current = false,
  deleted,
  delivery,
  edited,
  markRef,
  onReply,
  quote,
  reference,
  replyDisabled = false,
  turnID,
}: {
  at: string;
  author: Actor;
  children: ReactNode;
  current?: boolean;
  /** The reply's deletion, where its author deleted it: it keeps ` · edited` off the byline,
   *  since the deleted line in `children` already says what became of the text, the retry row off a
   *  delivered reply, which is sent again in no mode (`resendable`), and its Reply: a post its
   *  author deleted takes no reply (`409 POST_DELETED`), as the margin's card offers no reply
   *  composer under a deleted root. */
  deleted?: PostDeletion | null;
  delivery?: ReplyDelivery;
  /** When the reply's author last replaced its body; null or absent on one nobody edited. */
  edited?: string | null;
  /** The shared thread read mark (`useMarkThreadRead`), on the newest reply of a thread: the
   *  element it watches. */
  markRef?: DwellRef;
  onReply?: () => void;
  /** The parent the reply quotes: its author, its body, the block of it the reply answers (its
   *  `reply_block`), the record that text is (`TextSource`), its deletion and its edit, and its
   *  turn's path. */
  quote?: {
    readonly author: Actor | undefined;
    readonly block?: ReplyBlockWithTrees | null;
    readonly deleted?: PostDeletion | null;
    readonly edited?: string | null;
    readonly excerpt: string;
    readonly excerptTree?: DisplayTree;
    readonly source?: TextSource;
    readonly to?: string;
  };
  reference?: DispatchReferenceRoute;
  /** Holds the Reply button while the composer it would address is busy with a send. */
  replyDisabled?: boolean;
  turnID: string;
}): ReactNode {
  const person = useAgentPerson(author);
  useRelativeTimeTick();
  const createdAt = new Date(at);
  // The retry row a delivered reply keeps until the session answers it or took it as its turn,
  // and while its author has not deleted it.
  const retry =
    delivery !== undefined &&
    delivery.answeredBy === undefined &&
    !takenAsUserTurn(delivery.attempts) &&
    resendable(deleted)
      ? delivery.retry
      : undefined;
  return (
    <li
      aria-current={current ? "true" : undefined}
      className="flex gap-3 rounded-card py-1"
      data-reply=""
      data-turn={turnID}
      ref={markRef}
    >
      <Avatar actor={author} />
      <div className="min-w-0 flex-1">
        <CardHeader
          who={{ author: person, avatar: false }}
          time={{
            relative: relativeTimeLabel(createdAt, Date.now()) ?? at,
            full: createdAt.toLocaleString(),
            dateTime: at,
          }}
          status={
            (deleted ?? null) === null && edited != null
              ? { wording: { word: `· ${POST_MARK_WORDS.edited}` } }
              : undefined
          }
        />
        {quote === undefined ? null : (
          <ReplyQuote
            author={quote.author}
            block={quote.block}
            className="mb-1"
            deleted={quote.deleted}
            edited={quote.edited}
            excerpt={quote.excerpt}
            excerptTree={quote.excerptTree}
            source={quote.source}
            to={quote.to}
          />
        )}
        {children}
        {delivery === undefined ? null : (
          <>
            <DeliveryStatus
              answeredBy={delivery.answeredBy}
              deliveries={delivery.attempts}
              retryRow={retry !== undefined}
              targetName={delivery.targetName}
            />
            {retry === undefined ? null : (
              <DeliveryRetry
                canAside={retry.canAside}
                canBtw={retry.canBtw}
                canSteer={retry.canSteer}
                latest={delivery.attempts.at(-1)}
                onRetry={retry.onRetry}
                retrying={retry.retrying}
                targetName={delivery.targetName}
              />
            )}
          </>
        )}
      </div>
      <TurnActions>
        {reference === undefined ? null : <CopyRefButton route={reference} />}
        {onReply === undefined || (deleted ?? null) !== null ? null : (
          <ReplyButton disabled={replyDisabled} onClick={onReply} />
        )}
      </TurnActions>
    </li>
  );
}
