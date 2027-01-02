import type { Agent } from "@legion/contracts";
import { Button, DisclosureButton } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { api } from "../../api/client";
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
import { readFailed, usePageReads } from "../../api/page-error";
import { agentMessagesQuery, userAgentStateQuery } from "../../api/queries";
=======
import { agentCommentsQuery, userAgentStateQuery } from "../../api/queries";
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import type { AgentCommentRow } from "../../api/read-shapes";
import type { WritePress } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { SectionError } from "../../components/SectionError";
import { compareTimestamps } from "../../lib/timestamps";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, dangerText } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { AgentConversation, type AgentQuoteReply } from "./AgentExchange";
import type { AgentReply } from "./AgentMessageComposer";
import { storeAgentState, useMarkRepliesRead, useUnreadAtOpen } from "./unread";

/** When an exchange last moved: its newest reply, else the root message. */
function exchangeActivityAt(read: AgentCommentRow): string {
  return ((read.replies ?? []).at(-1) ?? read).created_at;
}

/**
 * The exchanges a viewer still sees after a Clear: those whose newest message is after
 * `clearedBefore`. A message asked before the Clear but answered after it stays, because the
 * answer is news.
 */
function exchangesAfter(
  exchanges: readonly AgentCommentRow[],
  clearedBefore: string | undefined
): readonly AgentCommentRow[] {
  if (clearedBefore === undefined) return exchanges;
  return exchanges.filter((read) => compareTimestamps(exchangeActivityAt(read), clearedBefore) > 0);
}

/** What a conversation says when its read failed, and before why its read has not settled. */
const CONVERSATION_NOT_LOADED = "Could not load this conversation.";

export function AgentMessageList({
  agent,
  liveAgents,
  onQuoteReply,
  onReply,
  open,
  replyDisabled,
}: {
  agent: Agent;
  liveAgents: readonly Agent[] | undefined;
  onQuoteReply: AgentQuoteReply | undefined;
  onReply: (reply: AgentReply) => void;
  /** Whether the row is open. Its list stays mounted while it is collapsed, and marks nothing read
   *  there: a reply is read once it is on screen. */
  open: boolean;
  /** Holds every Reply while the row's send is in flight, as the picker is held. */
  replyDisabled: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
  const messages = useQuery(agentCommentsQuery(agent.session_id));
  const agentState = useQuery(userAgentStateQuery());
  const [showOlder, setShowOlder] = useState(false);
  const [showCleared, setShowCleared] = useState(false);
  const reads = usePageReads(
    [agentMessagesQuery(agent.session_id).queryKey, userAgentStateQuery().queryKey],
    [messages, agentState]
  );
  // A retry's hold through this conversation's read, and why that read has not settled once the
  // hold ran out, which every caller of the read shares (`useReadBound`).
  const messagesKey = agentCommentsQuery(agent.session_id).queryKey;
  const [unsettled, holdThrough] = useReadBound(messagesKey);
  const holdThroughRead = (press: WritePress) =>
    holdThrough(invalidateWaitingForPaused(queryClient, messagesKey), press);
  const clearedBefore = agentState.data?.[agent.session_id]?.cleared_before;
  const all = messages.data ?? [];
  const unread = exchangesAfter(all, clearedBefore);
  const visible = showCleared ? all : unread;
  const [newest, ...older] = visible;
  // Each of the viewer's own exchanges with a reply newer than how far they had read when the row
  // opened is shown, not left behind "Show N older". The watermark stays where it was while the
  // row is open, so marking those replies read does not fold them away from the viewer reading
  // them.
  const unreadAtOpen = useUnreadAtOpen(messages.data, open);
  const olderShown = older.filter((read) => unreadAtOpen?.has(read.id) === true);
  const olderFolded = older.filter((read) => !olderShown.includes(read));
  const rendered =
    newest === undefined ? [] : [newest, ...olderShown, ...(showOlder ? olderFolded : [])];
  useMarkRepliesRead(
    agent.session_id,
    !open || messages.isPending || agentState.isPending ? undefined : rendered
  );
  const text = useAgentText(agent.session_id);
  const label = text.sessionText(agent.session_id, agent.title);
  // The cutoff is the newest visible message's own timestamp, not the browser clock: both are
  // compared against `created_at` (the server's clock), so a slow browser clock would otherwise
  // make Clear a silent no-op. This hides exactly what the viewer saw.
  const clear = useKeyedWrite({
    method: "PUT",
    write: (cutoff: string, bounds) =>
      api.putAgentState(agent.session_id, { cleared_before: cutoff }, bounds),
    label: () => `Conversation with ${label} cleared`,
    // A landing with no answer to give has the store read every query again.
    onSuccess: (next) => {
      setShowCleared(false);
      if (next !== null) storeAgentState(queryClient, agent.session_id, next);
    },
  });
  if (readFailed(messages) || readFailed(agentState)) {
    return (
      <div className="mt-3">
        <SectionError message={CONVERSATION_NOT_LOADED} reads={reads} />
      </div>
    );
  }
  if (messages.isPending || agentState.isPending) return null;
  if (all.length === 0) return null;
  const row = (read: AgentCommentRow) => (
    <AgentConversation
      agent={agent}
      holdThroughRead={holdThroughRead}
      key={read.id}
      liveAgents={liveAgents}
      onQuoteReply={onQuoteReply}
      onReply={onReply}
      read={read}
      replyDisabled={replyDisabled}
    />
  );
  return (
    <div className={`mt-3 border-t pt-3 ${borderDefault}`}>
      {/* A read of the conversation that has not settled is said as this list says one that
          failed, in the same line. */}
      {unsettled === undefined ? null : (
        <p className={`mt-3 text-sm ${dangerText}`}>
          {CONVERSATION_NOT_LOADED} {unsettled}.
        </p>
      )}
      {newest === undefined ? null : (
        <ol aria-label={`Conversation with ${label}`} className="space-y-2">
          {row(newest)}
          {olderShown.map(row)}
          {olderFolded.length === 0 ? null : (
            <li>
              <DisclosureButton onClick={() => setShowOlder((open) => !open)} open={showOlder}>
                {`Show ${olderFolded.length} older`}
              </DisclosureButton>
            </li>
          )}
          {showOlder ? olderFolded.map(row) : null}
        </ol>
      )}
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        {clearedBefore === undefined || unread.length === all.length ? null : (
          <p
            className={`flex flex-wrap items-center gap-x-1 text-sm xl:any-pointer-coarse:min-h-11 ${textMutedOnCanvas}`}
          >
            <span>
              Cleared <Timestamp at={clearedBefore} />
            </span>
            <span aria-hidden>·</span>
            <Button
              aria-pressed={showCleared}
              onClick={() => setShowCleared((open) => !open)}
              variant="link"
            >
              {showCleared ? "Hide again" : "Show anyway"}
            </Button>
          </p>
        )}
        {visible.length === 0 ? null : (
          <div className="ml-auto flex items-center xl:any-pointer-coarse:min-h-11">
            <Button
              onClick={(event) => {
                armHeldClick(event);
                clear.mutate(
                  visible
                    .map(exchangeActivityAt)
                    .reduce((latest, at) => (compareTimestamps(at, latest) > 0 ? at : latest))
                );
              }}
              pending={clear.isPending}
              variant="ghost"
            >
              {clear.isPending ? "Clearing conversation…" : "Clear conversation"}
            </Button>
          </div>
        )}
      </div>
    </div>
  );
}
