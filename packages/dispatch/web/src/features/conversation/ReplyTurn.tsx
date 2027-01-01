import type { MessageDeliveryMode } from "@legion/contracts";
import type { ReactNode } from "react";

import type { Actor, DisplayTree, ReplyBlockWithTrees } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { secondaryButtonBorder, textSecondaryOnSurface } from "../../theme/shell-classes";
import { AgentName, type AgentPart, Avatar } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { EditedMark } from "../refs/PostMarks";
import type { PostDeletion } from "../refs/post-marks";
import type { DispatchReferenceRoute } from "../refs/routes";
import type { TextSource } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import { resendable } from "./delivery";
import type { TargetedMessageAttempt } from "./delivery-headline";
import { ReplyButton } from "./ReplyButton";
import { ReplyQuote } from "./ReplyQuote";
import {
  DeliveryRetry,
  DeliveryStatus,
  type RetryCapabilities,
  takenAsUserTurn,
} from "./TargetedMessageCard";

export function TurnActions({ children }: { children: ReactNode }): ReactNode {
  return (
    <div className="flex shrink-0 flex-col-reverse items-center self-start sm:flex-row xl:any-pointer-coarse:gap-x-2">
      {children}
    </div>
  );
}

export function ThreadReplies({ children }: { children: ReactNode }): ReactNode {
  return (
    <ol
      aria-label="Replies"
      className={`mt-2 ml-4 flex flex-col gap-1 border-l-2 pl-3 sm:ml-8 ${secondaryButtonBorder}`}
    >
      {children}
    </ol>
  );
}

export interface ReplyDelivery {
  readonly answeredBy?: Actor;
  readonly attempts: readonly TargetedMessageAttempt[];
  readonly retry?: {
    readonly capabilities: RetryCapabilities;
    readonly onRetry: (delivery: MessageDeliveryMode) => void;
    readonly retrying: boolean;
  };
  readonly targetName: AgentPart;
}

export function ReplyTurn({
  at,
  author,
  children,
  copyRoute,
  current = false,
  deleted,
  delivery,
  edited,
  markRef,
  onReply,
  quote,
  replyDisabled = false,
  turnID,
}: {
  at: string;
  author: Actor;
  children: ReactNode;
  copyRoute?: DispatchReferenceRoute;
  current?: boolean;
  deleted?: PostDeletion | null;
  delivery?: ReplyDelivery;
  edited?: string | null;
  markRef?: DwellRef;
  onReply?: () => void;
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
  replyDisabled?: boolean;
  turnID: string;
}): ReactNode {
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
      className="flex gap-3 rounded-lg py-1"
      data-reply=""
      data-turn={turnID}
      ref={markRef}
    >
      <Avatar actor={author} />
      <div className="min-w-0 flex-1">
        <p className={`flex items-baseline gap-2 text-sm ${textSecondaryOnSurface}`}>
          <AgentName actor={author} className="font-semibold" inline />
          <span>
            <Timestamp at={at} />
            <EditedMark at={edited} deleted={deleted} />
          </span>
        </p>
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
                capabilities={retry.capabilities}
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
        {copyRoute === undefined ? null : <CopyRefButton route={copyRoute} />}
        {onReply === undefined || (deleted ?? null) !== null ? null : (
          <ReplyButton disabled={replyDisabled} onClick={onReply} />
        )}
      </TurnActions>
    </li>
  );
}
