import type { DispatchEvent } from "@legion/contracts";
import type { ReactNode } from "react";
import type { PageRead } from "../../api/page-error";
import { LoadingLine } from "../../components/LoadingLine";
import { Timestamp } from "../../components/list/age";
import { useErrorControl } from "../../components/PageError";
import { PinButton } from "../../components/PinButton";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { borderDefault, textMutedOnSurface } from "../../theme/shell-classes";
import { EventBody, EventEditedMark, isAskEvent } from "../activity/EventBody";
import { AgentName } from "../refs/AgentName";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import type { PinnedConversationCard } from "./useMarginItems";

interface PinnedTabProps {
  alsoReads?: readonly PageRead[];
  asks: PageRead | undefined;
  conversations: PinnedConversationCard[];
  events: DispatchEvent[];
  reads: readonly PageRead[];
  onUnpin(eventId: number): void;
  onUnpinConversation(id: string): void;
  pinnedIds: string[];
}

export function PinnedTab({
  alsoReads = [],
  asks,
  conversations,
  events,
  reads,
  onUnpin,
  onUnpinConversation,
  pinnedIds,
}: PinnedTabProps): ReactNode {
  const control = useErrorControl(reads, undefined, alsoReads);
  const refused = reads.filter(({ replaced }) => replaced);
  const loading = asks?.kind === "loading" || reads.some((read) => read.kind === "loading");
  return (
    <div className="pt-3">
      {asks === undefined ? null : <RefreshFailed reads={[asks]} what="this issue's asks" />}
      {loading ? <LoadingLine className="text-sm">Loading pinned items…</LoadingLine> : null}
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
      {refused.length > 0 ? (
        <QueryError
          errorControl={control}
          message={
            refused.every(({ hash }) => hash === asks?.hash)
              ? "Could not load this issue's asks."
              : "Could not load the pinned items."
          }
          onRetry={() => {
            for (const read of refused) void read.refetch();
          }}
          reads={refused}
        />
      ) : !loading &&
        (asks === undefined || asks.kind === "current") &&
        pinnedIds.length === 0 &&
        conversations.length === 0 ? (
        <p className={`text-sm ${textMutedOnSurface}`}>No pinned items.</p>
      ) : null}
    </div>
  );
}
