import { type ReactNode, useRef } from "react";
import type { DispatchEvent } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { PinButton } from "../../components/PinButton";
import { QueryError } from "../../components/QueryError";
import { useReadAgainFocus } from "../../components/read-again-focus";
import { borderDefault, textMutedOnSurface } from "../../theme/shell-classes";
import { EventBody, EventEditedMark, isAskEvent } from "../activity/EventBody";
import { AgentName } from "../refs/AgentName";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import type { PinnedAsksStatus } from "./useAnsweredAsks";
import type { PinnedConversationCard } from "./useMarginItems";

interface PinnedTabProps {
  asksStatus?: PinnedAsksStatus | undefined;
  conversations: PinnedConversationCard[];
  events: DispatchEvent[];
  eventsLoading?: boolean | undefined;
  onUnpin(eventId: number): void;
  onUnpinConversation(id: string): void;
  pinnedIds: string[];
}

export function PinnedTab({
  asksStatus,
  conversations,
  events,
  eventsLoading = false,
  onUnpin,
  onUnpinConversation,
  pinnedIds,
}: PinnedTabProps): ReactNode {
  const retryAsks = asksStatus?.retry;
  const root = useRef<HTMLDivElement>(null);
  const focus = useReadAgainFocus(eventsLoading, root, root, "data-pinned-event");
  return (
    <div className="pt-3 outline-none" {...focus} ref={root} tabIndex={-1}>
      {retryAsks !== undefined ? (
        <QueryError
          message="Could not load this issue's asks."
          onRetry={retryAsks}
          retrying={asksStatus?.retrying === true}
        />
      ) : asksStatus?.pending ? (
        <p className={`text-sm ${textMutedOnSurface}`} role="status">
          Loading pinned asks…
        </p>
      ) : null}
      {conversations.map((conversation) => (
        <article className={`rounded-lg border p-3 text-sm ${borderDefault}`} key={conversation.id}>
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0 flex-1">
              {}
              <PostBody
                taskComments={WHOLE_TEXT}
                deleted={conversation.deleted}
                markdown={conversation.body}
                source={textSourceOf(
                  textSourceKind(conversation.kind),
                  conversation.recordId,
                  conversation.issue,
                  conversation.questionDocument,
                  conversation.author.kind
                )}
                surface="margin-pinned-conversation"
                tree={conversation.tree}
                wholeText
              />
              <p className={`mt-1 text-xs ${textMutedOnSurface}`}>
                <AgentName actor={conversation.author} inline /> ·{" "}
                <Timestamp at={conversation.at} />
                <EditedMark at={conversation.edited} deleted={conversation.deleted} />
              </p>
            </div>
            <PinButton
              label="Unpin"
              onClick={() => onUnpinConversation(conversation.id)}
              pinned
              quiet
            />
          </div>
        </article>
      ))}
      {eventsLoading ? (
        <p className={`text-sm ${textMutedOnSurface}`} role="status">
          Loading pinned events…
        </p>
      ) : null}
      {events.map((event) => (
        <article
          className={`rounded-lg border p-3 text-sm ${borderDefault}`}
          data-pinned-event={event.id}
          key={event.id}
        >
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0 flex-1">
              <EventBody event={event} />
              {isAskEvent(event) ? null : (
                <p className={`mt-1 text-xs ${textMutedOnSurface}`}>
                  <AgentName actor={event.actor} inline />
                  <EventEditedMark event={event} />
                </p>
              )}
            </div>
            <PinButton label="Unpin" onClick={() => onUnpin(event.id)} pinned quiet />
          </div>
        </article>
      ))}
      {retryAsks === undefined &&
      !asksStatus?.pending &&
      pinnedIds.length === 0 &&
      conversations.length === 0 ? (
        <p className={`text-sm ${textMutedOnSurface}`}>No pinned items.</p>
      ) : null}
    </div>
  );
}
