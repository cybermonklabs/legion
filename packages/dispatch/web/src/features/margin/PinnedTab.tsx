import type { DispatchEvent } from "@legion/contracts";
import { type ReactNode, useRef } from "react";
import { LoadingLine } from "../../components/LoadingLine";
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
  const loading =
    eventsLoading ||
    (retryAsks === undefined && asksStatus?.pending === true) ||
    conversations.some(({ reading }) => reading);
  const root = useRef<HTMLDivElement>(null);
  const focus = useReadAgainFocus({
    attribute: "data-pinned-event",
    holder: root,
    readingAgain: eventsLoading,
    rows: root,
  });
  return (
    <div className="pt-3 outline-none" {...focus} ref={root} tabIndex={-1}>
      {retryAsks !== undefined ? (
        <QueryError
          error={asksStatus?.error}
          message="Could not load this issue's asks."
          onRetry={retryAsks}
          retrying={asksStatus?.retrying === true}
        />
      ) : null}
      {loading ? <LoadingLine className="text-sm">Loading pinned items…</LoadingLine> : null}
      {conversations.map((conversation) => (
        <article className={`rounded-lg border p-3 text-sm ${borderDefault}`} key={conversation.id}>
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0 flex-1">
              {}
              {conversation.words === undefined ? null : (
                <>
                  <PostBody
                    taskComments={WHOLE_TEXT}
                    deleted={conversation.words.deleted}
                    markdown={conversation.words.body}
                    source={textSourceOf(
                      textSourceKind(conversation.kind),
                      conversation.recordId,
                      conversation.words.issue,
                      conversation.words.questionDocument,
                      conversation.words.author.kind
                    )}
                    surface="margin-pinned-conversation"
                    tree={conversation.words.tree}
                    wholeText
                  />
                  <p className={`mt-1 text-xs ${textMutedOnSurface}`}>
                    <AgentName actor={conversation.words.author} inline /> ·{" "}
                    <Timestamp at={conversation.words.at} />
                    <EditedMark
                      at={conversation.words.edited}
                      deleted={conversation.words.deleted}
                    />
                  </p>
                </>
              )}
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
