import { surfaceMutedHoverBg } from "@legion/design/theme/classes";
import { secondaryButtonBorder } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import type { Actor, MessageDeliveryMode } from "../../api/types";
import type { AgentPart } from "../refs/AgentName";
import type { PostDeletion } from "../refs/post-marks";
import type { DwellRef } from "../shell/useDwell";
import { Avatar } from "./Avatar";
import {
  AgentExchangeThread,
  ConversationThread,
  type TargetedThreadData,
} from "./ConversationThreads";
import { resendable } from "./delivery";
import { ReplyButton } from "./ReplyButton";
import {
  DeliveryRetry,
  DeliveryStatus,
  type TargetedMessageAttempt,
  takenAsUserTurn,
} from "./TargetedMessageDelivery";

interface TargetedMessageCardProps {
  /** The session that answered the message, once one did; the card then reads "Answered by". */
  readonly answeredBy?: Actor;
  readonly children: ReactNode;
  readonly canAside: boolean;
  readonly canBtw: boolean;
  readonly canSteer: boolean;
  readonly current?: boolean;
  /** The message's deletion, where its author deleted it (`postDeletion`): a deleted message is
   *  sent again in no mode (`resendable`), so the card keeps no retry row, and it takes no reply
   *  (`409 POST_DELETED`), so the card offers no Reply. */
  readonly deleted: PostDeletion | null;
  readonly deliveries: readonly TargetedMessageAttempt[];
  readonly avatar?: Actor;
  readonly onReply?: () => void;
  readonly onRetry?: (delivery: MessageDeliveryMode) => void;
  /** Holds the Reply button while the composer it would address is busy with a send. */
  readonly replyDisabled?: boolean;
  readonly register?: DwellRef;
  readonly retrying?: boolean;
  /** Who the message went to (`DeliveryStatus`). */
  readonly targetName: AgentPart;
  /** The replies beneath the message - the answer and every follow-up - as a nested list. */
  readonly thread?: TargetedThreadData;
  readonly turnID: string;
}

/** Shared targeted-message presentation for issue turns and agent-card conversations. */
export function TargetedMessageCard({
  answeredBy,
  avatar,
  children,
  canAside,
  canBtw,
  canSteer,
  current = false,
  deleted,
  deliveries,
  onReply,
  onRetry,
  register,
  replyDisabled = false,
  retrying = false,
  targetName,
  thread,
  turnID,
}: TargetedMessageCardProps): ReactNode {
  // Narrowed once, so the render below needs no second test of the same condition.
  const retry =
    answeredBy === undefined && !takenAsUserTurn(deliveries) && resendable(deleted)
      ? onRetry
      : undefined;
  return (
    <li
      aria-current={current ? "true" : undefined}
      className={`my-2 rounded-lg border p-3 ${surfaceMutedHoverBg} ${secondaryButtonBorder}`}
      data-turn={turnID}
      ref={register}
    >
      <div className="flex gap-3">
        {avatar === undefined ? null : <Avatar actor={avatar} />}
        <div className="min-w-0 flex-1">{children}</div>
        {onReply === undefined || deleted !== null ? null : (
          <ReplyButton className="self-start" disabled={replyDisabled} onClick={onReply} />
        )}
      </div>
      <DeliveryStatus
        answeredBy={answeredBy}
        deliveries={deliveries}
        retryRow={retry !== undefined}
        targetName={targetName}
      />
      {retry === undefined ? null : (
        <DeliveryRetry
          canAside={canAside}
          canBtw={canBtw}
          canSteer={canSteer}
          latest={deliveries.at(-1)}
          onRetry={retry}
          retrying={retrying}
          targetName={targetName}
        />
      )}
      {thread === undefined ? null : thread.kind === "conversation" ? (
        <ConversationThread {...thread} />
      ) : (
        <AgentExchangeThread {...thread} />
      )}
    </li>
  );
}
