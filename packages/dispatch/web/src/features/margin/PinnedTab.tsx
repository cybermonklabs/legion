import type { ReactNode } from "react";

import { apiErrorMessage } from "../../api/client";
import type { DispatchEvent } from "../../api/types";
import { PinButton } from "../../components/PinButton";
import { QueryError } from "../../components/QueryError";
import { borderDefault, textMutedOnSurface } from "../../theme/shell-classes";
import { EventBody, EventEditedMark, isAskEvent } from "../activity/EventBody";
import { AgentName } from "../refs/AgentName";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { Timestamp } from "../refs/Timestamp";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import type { PinnedCommentRead, PinnedConversationCard } from "./useMarginItems";

interface PinnedTabProps {
  commentRead?: PinnedCommentRead;
  /** Conversations pinned from the Conversation tab, each under its own `<kind>:<id>`. */
  conversations: PinnedConversationCard[];
  /** Events pinned from the Activity tab, and conversations pinned before a card carried its
   *  own id, which stay their event's line here until the reader pins the card again. */
  events: DispatchEvent[];
  onUnpin(eventId: number): void;
  onUnpinConversation(id: string): void;
  pinnedIds: string[];
}

export function PinnedTab({
  commentRead,
  conversations,
  events,
  onUnpin,
  onUnpinConversation,
  pinnedIds,
}: PinnedTabProps): ReactNode {
  return (
    <div className="pt-3">
      {commentRead?.pending ? (
        <p className={`text-sm ${textMutedOnSurface}`} role="status">
          Loading pinned comments…
        </p>
      ) : null}
      {commentRead?.error ? (
        <QueryError
          error={commentRead.error}
          message={apiErrorMessage(commentRead.error, "Could not load pinned comments.")}
          onRetry={commentRead.retry}
          retrying={commentRead.retrying}
        />
      ) : null}
      {conversations.map((conversation) => (
        <article className={`rounded-lg border p-3 text-sm ${borderDefault}`} key={conversation.id}>
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0 flex-1">
              {/* A handoff names no reference source (`textSourceKind`), so its card's text is
                  drawn as no record's and its `#id`s name nothing; an ask, a comment and a
                  message are each drawn as the record they are. */}
              <PostBody
                deleted={conversation.deleted}
                markdown={conversation.body}
                source={textSourceOf(
                  textSourceKind(conversation.kind),
                  conversation.recordId,
                  conversation.issue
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
      {events.map((event) => (
        <article className={`rounded-lg border p-3 text-sm ${borderDefault}`} key={event.id}>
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
      {pinnedIds.length === 0 &&
      conversations.length === 0 &&
      !commentRead?.pending &&
      !commentRead?.error ? (
        <p className={`text-sm ${textMutedOnSurface}`}>No pinned items.</p>
      ) : null}
    </div>
  );
}
