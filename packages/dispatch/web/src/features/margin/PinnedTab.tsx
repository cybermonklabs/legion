import { CardHeader } from "@legion/design/components/CardHeader";
import { borderDefault, textMutedOnSurface } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import type { DispatchEvent } from "../../api/types";
import { PinButton } from "../../components/PinButton";
import { usePageWords } from "../../components/tooltips";
import { EventBody, EventEditedMark, isAskEvent } from "../activity/EventBody";
import { AgentName, useAgentPerson } from "../refs/AgentName";
import { PostBody } from "../refs/PostBody";
import { POST_MARK_WORDS } from "../refs/post-marks";
import { relativeTimeLabel } from "../refs/relative-time";
import { useRelativeTimeTick } from "../refs/Timestamp";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import type { PinnedConversationCard } from "./useMarginItems";

interface PinnedTabProps {
  /** Conversations pinned from the Conversation tab, each under its own `<kind>:<id>`. */
  conversations: PinnedConversationCard[];
  /** Events pinned from the Activity tab, and conversations pinned before a card carried its
   *  own id, which stay their event's line here until the reader pins the card again. */
  events: DispatchEvent[];
  onUnpin(eventId: number): void;
  onUnpinConversation(id: string): void;
  pinnedIds: string[];
}

/** A pinned record keeps its author and time in the shared card header, above the record's text. */
function PinnedConversation({
  conversation,
  onUnpin,
}: {
  conversation: PinnedConversationCard;
  onUnpin: (id: string) => void;
}): ReactNode {
  const author = useAgentPerson(conversation.author);
  const page = usePageWords();
  useRelativeTimeTick();
  const at = new Date(conversation.at);
  const valid = !Number.isNaN(at.getTime());
  return (
    <article className={`rounded-card border p-3 type-body ${borderDefault}`}>
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0 flex-1">
          <CardHeader
            who={{ author, afterAuthor: " · " }}
            time={{
              relative: relativeTimeLabel(at, Date.now()) ?? conversation.at,
              full: valid ? at.toLocaleString() : conversation.at,
              dateTime: valid ? conversation.at : undefined,
              dataAttributes: page?.authorText,
            }}
            status={{
              wording:
                conversation.deleted === null && conversation.edited !== null
                  ? { word: `· ${POST_MARK_WORDS.edited}` }
                  : undefined,
            }}
          />
          {/* A handoff names no reference source; the other kinds draw the record they are. */}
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
          />
        </div>
        <PinButton label="Unpin" onClick={() => onUnpin(conversation.id)} pinned quiet />
      </div>
    </article>
  );
}

export function PinnedTab({
  conversations,
  events,
  onUnpin,
  onUnpinConversation,
  pinnedIds,
}: PinnedTabProps): ReactNode {
  return (
    <div className="pt-3">
      {conversations.map((conversation) => (
        <PinnedConversation
          conversation={conversation}
          key={conversation.id}
          onUnpin={onUnpinConversation}
        />
      ))}
      {events.map((event) => (
        <article className={`rounded-card border p-3 type-body ${borderDefault}`} key={event.id}>
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0 flex-1">
              <EventBody event={event} />
              {isAskEvent(event) ? null : (
                <p className={`mt-1 type-meta ${textMutedOnSurface}`}>
                  <AgentName actor={event.actor} inline />
                  <EventEditedMark event={event} />
                </p>
              )}
            </div>
            <PinButton label="Unpin" onClick={() => onUnpin(event.id)} pinned quiet />
          </div>
        </article>
      ))}
      {pinnedIds.length === 0 && conversations.length === 0 ? (
        <p className={`type-body ${textMutedOnSurface}`}>No pinned items.</p>
      ) : null}
    </div>
  );
}
