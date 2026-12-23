import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import { agentMessagesQuery, userAgentStateQuery } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import type { Agent, MessageDeliveryMode, MessageRead, MessageWithTrees } from "../../api/types";
import { CappedGroup, useOpenedGroups } from "../../components/CappedGroup";
import { ControlRow } from "../../components/ControlRow";
import { CopyButton } from "../../components/CopyButton";
import { ChevronIcon, DisclosureToggle } from "../../components/DisclosureToggle";
import { EmptyState } from "../../components/EmptyState";
import type { FilterChip } from "../../components/filter-chips";
import {
  ARM_ON_PRESS,
  controlsLikeRow,
  focusNoScroll,
  inSightWhole,
  pressOfWrite,
  useFocusPlace,
  type WritePress,
} from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { MultiSelect } from "../../components/MultiSelect";
import { LabelPill } from "../../components/Pill";
import { PinButton } from "../../components/PinButton";
import { AgentListRefilling } from "../../components/QueryError";
import { TruncatedText } from "../../components/TruncatedText";
import { useNestedPanels } from "../../components/useNestedPanels";
import { useSending } from "../../hooks/useSending";
import { commaListText } from "../../lib/page-address";
import { compareTimestamps } from "../../lib/timestamps";
import { checkboxAccent, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  disclosureButtonText,
  focusVisibleRing,
  linkHoverText,
  linkText,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedHoverToSecondary,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { replyParentOf } from "../conversation/composer-model";
import { listedReplies } from "../conversation/conversation-model";
import { deliveryModesOf, MODE_LABELS } from "../conversation/delivery";
import { useHeldSends } from "../conversation/held-sends";
import { ReplyTurn, ThreadReplies } from "../conversation/ReplyTurn";
import { capabilitiesForTarget, TargetedMessageCard } from "../conversation/TargetedMessageCard";
import { type MeasuredHeights, rowWindow, withMeasuredHeights } from "../delivery/lib/rowWindow";
import { placeInView } from "../doc/readers-place";
import { buildInboxPath } from "../inbox/inbox-route";
import { useSessionAskCounts } from "../inbox/useInboxCount";
import { AgentName, type AgentPart, AgentUnresponsiveNote, useAgentText } from "../refs/AgentName";
import { useAgentRows } from "../refs/agent-registry";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { buildMachinePath } from "../refs/routes";
import { sessionMachine, sessionMachineAndHost } from "../refs/session-machine";
import { Timestamp } from "../refs/Timestamp";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { closestMatching, focusOnDocument } from "../shell/roving";
import { MD_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { quoteInto } from "../threads/quote-reply";
import { QuotableText } from "../threads/SelectedWordsBar";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { AgentMessageComposer, type AgentReply, agentSendKey } from "./AgentMessageComposer";
import {
  AGENT_GROUP_LABELS,
  AGENT_GROUPS,
  type AgentGroup,
  everyGroupOpen,
  GROUP_FILTER_LABELS,
  groupAgents,
} from "./agent-groups";
import {
  type AgentFilters,
  filterOptions,
  matchesFilters,
  searchWords,
  useAgentFilters,
} from "./agent-search";
import { type NeedsYouBySession, sessionTallies } from "./ask-tally";
import { deliveryAttempts, replyRetry } from "./attempts";
import { BroadcastComposer } from "./BroadcastComposer";
import { BroadcastSends, useBroadcastQueue } from "./BroadcastSends";
import { compositionDelivery, useBroadcastComposition } from "./broadcast-composition";
import { composedBroadcast } from "./broadcast-plan";
import { EndedAgentsWithReplies } from "./EndedAgentsWithReplies";
import { agentReplyTo } from "./exchange-delivery";
import { AGENT_ROW_SELECTOR, foldToggleOf, leaveAgentComposer, useAgentsKeymap } from "./keyboard";
import { useAgentPinWrite, usePinnedAgents } from "./pins";
import { matchingSelection, selectionSummary, toggleMatching } from "./selection";
import { BroadcastFoot } from "./ui/BroadcastFoot";
import { GroupHeading } from "./ui/GroupHeading";
import { storeAgentState, unreadRepliesLabel, useMarkRepliesRead, useUnreadAtOpen } from "./unread";

function rowTarget(agent: Agent): AgentPart {
  return { sessionId: agent.session_id, storedTitle: agent.title };
}

type AgentQuoteReply = (reply: AgentReply, blocks: readonly string[]) => void;

interface AgentExchangeProps {
  agent: Agent;
  holdThroughRead: (press: WritePress) => Promise<void>;
  liveAgents: readonly Agent[] | undefined;
  onQuoteReply: AgentQuoteReply | undefined;
  onReply: (reply: AgentReply) => void;
  read: MessageRead;
  replyDisabled: boolean;
}

function useAgentDeliveryRetry(
  agent: Agent,
  messageId: string,
  holdThroughRead: AgentExchangeProps["holdThroughRead"]
) {
  const text = useAgentText(agent.session_id);
  const label = text.sessionText(agent.session_id, agent.title);
  return useKeyedWrite({
    label: (delivery: MessageDeliveryMode) =>
      `Delivery to ${label} again, as ${MODE_LABELS[delivery]}`,
    onMutate: pressOfWrite,
    onSuccess: (_attempt, _delivery, press: WritePress) => holdThroughRead(press),
    method: "POST",
    write: (delivery, bounds) => api.createMessageDelivery(messageId, delivery, bounds),
  });
}

function AgentExchangeReply({
  agent,
  holdThroughRead,
  liveAgents,
  onQuoteReply,
  onReply,
  read,
  reply,
  replyDisabled,
}: AgentExchangeProps & { reply: MessageWithTrees }): ReactNode {
  const retry = useAgentDeliveryRetry(agent, reply.id, holdThroughRead);
  const replies = read.replies ?? [];
  const parent = [read.message, ...replies].find((item) => item.id === reply.in_reply_to);
  const answer = replies.find(
    (candidate) => candidate.in_reply_to === reply.id && candidate.author.kind === "session"
  );
  const capabilities = capabilitiesForTarget(read.message.target, liveAgents);
  return (
    <ReplyTurn
      at={reply.created_at}
      author={reply.author}
      body={
        <QuotableText
          onQuote={
            onQuoteReply === undefined || postDeletion(reply) !== null
              ? undefined
              : (blocks) => onQuoteReply(agentReplyTo(agent, read, reply), blocks)
          }
        >
          <div className={textPrimaryOnCanvas}>
            <PostBody
              taskComments={WHOLE_TEXT}
              deleted={postDeletion(reply)}
              markdown={reply.body}
              source={textSourceOf("message", reply.id, reply.issue_key)}
              surface="agents-row-reply"
              tree={reply.body_tree}
              wholeText
            />
          </div>
        </QuotableText>
      }
      delivery={
        (reply.deliveries ?? []).length === 0
          ? undefined
          : {
              answeredBy: answer?.author,
              attempts: deliveryAttempts(reply.deliveries ?? [], rowTarget(agent), reply.target),
              retry: replyRetry({ judged: capabilities }, retry),
              targetName: rowTarget(agent),
            }
      }
      deleted={postDeletion(reply)}
      edited={reply.edited_at}
      onReply={() => onReply(agentReplyTo(agent, read, reply))}
      quote={
        parent === undefined
          ? undefined
          : {
              author: parent.author,
              block: reply.reply_block,
              deleted: postDeletion(parent),
              edited: parent.edited_at,
              excerpt: parent.body,
              excerptTree: parent.body_tree,
              source: textSourceOf("message", parent.id, parent.issue_key),
              ...(parent.issue_key === null
                ? {}
                : {
                    to: buildIssuePath({ id: parent.id, key: parent.issue_key, kind: "message" }),
                  }),
            }
      }
      replyDisabled={replyDisabled}
      turnID={`message:${reply.id}`}
    />
  );
}

function AgentTargetedMessage({
  agent,
  holdThroughRead,
  liveAgents,
  onQuoteReply,
  onReply,
  read,
  replyDisabled,
}: AgentExchangeProps): ReactNode {
  const retry = useAgentDeliveryRetry(agent, read.message.id, holdThroughRead);
  const replies = read.replies ?? [];
  const answer = replies.find((reply) => reply.author.kind === "session");
  return (
    <TargetedMessageCard
      answeredBy={answer?.author}
      body={
        <>
          <p className={`flex items-baseline gap-2 text-sm ${textSecondaryOnCanvas}`}>
            <AgentName actor={read.message.author} className="font-semibold" inline />
            <span>
              <Timestamp at={read.message.created_at} />
              <EditedMark at={read.message.edited_at} deleted={postDeletion(read.message)} />
            </span>
          </p>
          <QuotableText
            onQuote={
              onQuoteReply === undefined || postDeletion(read.message) !== null
                ? undefined
                : (blocks) => onQuoteReply(agentReplyTo(agent, read, read.message), blocks)
            }
          >
            <div className={textPrimaryOnCanvas}>
              <PostBody
                taskComments={WHOLE_TEXT}
                deleted={postDeletion(read.message)}
                markdown={read.message.body}
                source={textSourceOf("message", read.message.id, read.message.issue_key)}
                surface="agents-row-message"
                tree={read.message.body_tree}
                wholeText
              />
            </div>
          </QuotableText>
        </>
      }
      capabilities={{ judged: capabilitiesForTarget(read.message.target, liveAgents) }}
      deleted={postDeletion(read.message)}
      deliveries={deliveryAttempts(
        read.message.deliveries ?? [],
        rowTarget(agent),
        read.message.target
      )}
      header={null}
      onReply={() => onReply(agentReplyTo(agent, read, read.message))}
      onRetry={retry.mutate}
      replyDisabled={replyDisabled}
      retrying={retry.isPending}
      targetName={rowTarget(agent)}
      thread={
        replies.length === 0 ? null : (
          <ThreadReplies>
            {replies.map((reply) => (
              <AgentExchangeReply
                agent={agent}
                holdThroughRead={holdThroughRead}
                key={reply.id}
                liveAgents={liveAgents}
                onQuoteReply={onQuoteReply}
                onReply={onReply}
                read={read}
                reply={reply}
                replyDisabled={replyDisabled}
              />
            ))}
          </ThreadReplies>
        )
      }
      turnID={`message:${read.message.id}`}
    />
  );
}

function exchangeActivityAt(read: MessageRead): string {
  return ((read.replies ?? []).at(-1) ?? read.message).created_at;
}

function exchangesAfter(
  exchanges: readonly MessageRead[],
  clearedBefore: string | undefined
): readonly MessageRead[] {
  if (clearedBefore === undefined) return exchanges;
  return exchanges.filter((read) => compareTimestamps(exchangeActivityAt(read), clearedBefore) > 0);
}

const CONVERSATION_NOT_LOADED = "Could not load this conversation.";

function AgentMessageList({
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
  open: boolean;
  replyDisabled: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
  const messages = useQuery(agentMessagesQuery(agent.session_id));
  const agentState = useQuery(userAgentStateQuery());
  const [showOlder, setShowOlder] = useState(false);
  const [showCleared, setShowCleared] = useState(false);
  const messagesKey = agentMessagesQuery(agent.session_id).queryKey;
  const [unsettled, holdThrough] = useReadBound(messagesKey);
  const holdThroughRead = (press: WritePress) =>
    holdThrough(invalidateWaitingForPaused(queryClient, messagesKey), press);
  const clearedBefore = agentState.data?.[agent.session_id]?.cleared_before;
  const all = messages.data ?? [];
  const unread = exchangesAfter(all, clearedBefore);
  const visible = showCleared ? all : unread;
  const [newest, ...older] = visible;
  const unreadAtOpen = useUnreadAtOpen(messages.data, open);
  const olderShown = older.filter((read) => unreadAtOpen?.has(read.message.id) === true);
  const olderFolded = older.filter((read) => !olderShown.includes(read));
  const rendered =
    newest === undefined ? [] : [newest, ...olderShown, ...(showOlder ? olderFolded : [])];
  useMarkRepliesRead(
    agent.session_id,
    !open || messages.isPending || agentState.isPending ? undefined : rendered
  );
  const text = useAgentText(agent.session_id);
  const label = text.sessionText(agent.session_id, agent.title);
  const clear = useKeyedWrite({
    method: "PUT",
    write: (cutoff: string, bounds) =>
      api.putAgentState(agent.session_id, { cleared_before: cutoff }, bounds),
    label: () => `Conversation with ${label} cleared`,
    onSuccess: (next) => {
      setShowCleared(false);
      if (next !== null) storeAgentState(queryClient, agent.session_id, next);
    },
  });
  if (messages.isPending || agentState.isPending) return null;
  if (messages.isError || agentState.isError) {
    return <p className={`mt-3 text-sm ${dangerText}`}>{CONVERSATION_NOT_LOADED}</p>;
  }
  if (all.length === 0) return null;
  const row = (read: MessageRead) => (
    <AgentTargetedMessage
      agent={agent}
      holdThroughRead={holdThroughRead}
      key={read.message.id}
      liveAgents={liveAgents}
      onQuoteReply={onQuoteReply}
      onReply={onReply}
      read={read}
      replyDisabled={replyDisabled}
    />
  );
  return (
    <div className={`mt-3 border-t pt-3 ${borderDefault}`}>
      {}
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
              <DisclosureToggle
                expanded={showOlder}
                label={`Show ${olderFolded.length} older`}
                onToggle={() => setShowOlder((open) => !open)}
              />
            </li>
          )}
          {showOlder ? olderFolded.map(row) : null}
        </ol>
      )}
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        {clearedBefore === undefined || unread.length === all.length ? null : (
          <p className={`flex flex-wrap items-center gap-x-1 text-sm ${textMutedOnCanvas}`}>
            <span>
              Cleared <Timestamp at={clearedBefore} />
            </span>
            <span aria-hidden>·</span>
            <button
              aria-pressed={showCleared}
              className={`inline-flex min-h-11 items-center underline-offset-2 hover:underline md:min-h-8 ${textMutedHoverToSecondary}`}
              onClick={() => setShowCleared((open) => !open)}
              type="button"
            >
              {showCleared ? "Hide again" : "Show anyway"}
            </button>
          </p>
        )}
        {}
        {visible.length === 0 ? null : (
          <button
            className={`ml-auto inline-flex min-h-11 items-center text-sm md:min-h-8 ${textMutedHoverToSecondary}`}
            {...heldPress(clear.isPending, () =>
              clear.mutate(
                visible
                  .map(exchangeActivityAt)
                  .reduce((latest, at) => (compareTimestamps(at, latest) > 0 ? at : latest))
              )
            )}
            type="button"
          >
            Clear conversation
          </button>
        )}
      </div>
    </div>
  );
}

function AskCountPill({
  agent,
  assignees,
  count,
  selected = false,
  title,
  wording,
}: {
  agent: Agent;
  assignees?: readonly string[];
  count: number;
  selected?: boolean;
  title: string;
  wording: string;
}): ReactNode {
  return (
    <Link
      className="inline-flex min-h-11 items-center rounded-full md:min-h-8"
      title={title}
      to={buildInboxPath({ agent: agent.session_id, assignees })}
    >
      <LabelPill selected={selected}>
        {wording} {count}
      </LabelPill>
    </Link>
  );
}

function lastPathSegment(dir: string): string {
  const segments = dir.split("/").filter((segment) => segment !== "");
  return segments.at(-1) ?? dir;
}

const machineLink = `dispatch-inline-link rounded underline outline-none focus-visible:ring-2 ${focusVisibleRing} ${linkText} ${linkHoverText}`;

function AgentRow({
  agent,
  expanded,
  hidden,
  liveAgents,
  mdViewport,
  needsYou,
  onExpand,
  onPin,
  onSelect,
  opened,
  onRolesOpen,
  pinned,
  rolesOpen,
  section,
  selected,
  unreadReplies,
  waitingOnAgent,
}: {
  agent: Agent;
  expanded: boolean;
  hidden: boolean;
  liveAgents: readonly Agent[] | undefined;
  mdViewport: boolean;
  needsYou: number;
  onExpand: (expanded: boolean) => void;
  onPin: () => void;
  onSelect: (selected: boolean) => void;
  opened: boolean;
  pinned: boolean;
  rolesOpen: boolean;
  onRolesOpen: (open: boolean) => void;
  section: AgentGroup;
  selected: boolean;
  unreadReplies: number;
  waitingOnAgent: number;
}): ReactNode {
  const text = useAgentText(agent.session_id);
  const label = text.sessionText(agent.session_id, agent.title);
  const machine = sessionMachine(agent);
  const machineAndDir = `${sessionMachineAndHost(agent)} · ${agent.dir}`;
  const shownDir = mdViewport ? lastPathSegment(agent.dir) : agent.dir;
  const heldSends = useHeldSends();
  const [replyTo, setReplyTo] = useState<AgentReply | null>(() => {
    const held = heldSends.get(agentSendKey(agent.session_id))?.request;
    return held === undefined || held.replyTo === null
      ? null
      : {
          issueKey: held.owner.kind === "issue" ? held.owner.issueKey : null,
          target: held.replyTo,
        };
  });
  const detailsId = useId();

  return (
    <article
      className={`rounded-xl border outline-none focus-visible:ring-2 ${card} ${borderDefault} ${focusVisibleRing}`}
      data-agent-row={agent.session_id}
      data-agent-section={section}
      data-agent-can-pick-issue={replyTo === null ? "" : undefined}
      hidden={hidden}
      tabIndex={-1}
    >
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 px-3 py-1.5">
        <span className="flex min-w-0 max-w-full flex-wrap items-center gap-x-2">
          <input
            aria-label={`Select ${label} for broadcast`}
            checked={selected}
            className={`size-4 shrink-0 ${checkboxAccent}`}
            data-agent-select=""
            onChange={(event) => onSelect(event.target.checked)}
            type="checkbox"
          />
          {}
          <AgentName
            className="contents"
            control={(name) => (
              <h2
                className={`min-w-0 max-w-64 shrink text-sm font-semibold ${textPrimaryOnCanvas}`}
              >
                <button
                  aria-controls={detailsId}
                  aria-expanded={expanded}
                  className={`flex min-h-11 w-full items-center gap-1 text-left md:min-h-8 ${textPrimaryOnCanvas}`}
                  data-agent-toggle=""
                  onClick={() => onExpand(!expanded)}
                  title={label}
                  type="button"
                >
                  <TruncatedText>{name}</TruncatedText>
                  <span className={`shrink-0 ${disclosureButtonText}`}>
                    <ChevronIcon expanded={expanded} />
                  </span>
                </button>
              </h2>
            )}
            kind="control"
            sessionId={agent.session_id}
            storedTitle={agent.title}
          />
          <span className="flex items-center gap-x-2">
            <CopyButton value={agent.session_id} what="session ID">
              ID
            </CopyButton>
            {agent.title.trim() === "" ? null : (
              <CopyButton value={agent.title} what="session title">
                title
              </CopyButton>
            )}
          </span>
        </span>
        {}
        <span
          className={`order-last basis-full text-xs [overflow-wrap:anywhere] md:order-none md:min-w-0 md:flex-1 md:basis-40 md:truncate ${textMutedOnCanvas}`}
          data-agent-dir=""
          title={machineAndDir}
        >
          <Link className={machineLink} data-agent-machine={machine} to={buildMachinePath(machine)}>
            {machine}
          </Link>
          {` · ${shownDir}`}
        </span>
        {(agent.roles ?? []).length === 0 ? null : (
          <CappedGroup
            className="flex min-w-0 max-w-full flex-wrap items-center gap-1 [&>span]:min-w-0 [&>span]:max-w-full"
            label="roles"
            name="roles"
            onOpenChange={onRolesOpen}
            open={rolesOpen}
          >
            {(agent.roles ?? []).map((role) => (
              <LabelPill key={role}>
                <TruncatedText className="min-w-0" title={role}>
                  {role}
                </TruncatedText>
              </LabelPill>
            ))}
          </CappedGroup>
        )}
        {}
        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
          <AgentUnresponsiveNote
            lastSeen={agent.last_seen}
            state={agent.state === "unresponsive" ? "unresponsive" : "running"}
          />
          <span className={`whitespace-nowrap text-xs ${textMutedOnCanvas}`}>
            {agent.last_activity === null ? (
              "No Dispatch activity"
            ) : (
              <Timestamp at={agent.last_activity} />
            )}
          </span>
          {unreadReplies === 0 ? null : (
            <button
              aria-label={`${unreadRepliesLabel(unreadReplies)} from ${label}`}
              className="inline-flex min-h-11 items-center rounded-full md:min-h-8"
              {...heldPress(expanded, () => onExpand(true))}
              title={`Replies from ${label} you have not read`}
              type="button"
            >
              <LabelPill selected>{unreadRepliesLabel(unreadReplies)}</LabelPill>
            </button>
          )}
          {needsYou === 0 ? null : (
            <AskCountPill
              agent={agent}
              count={needsYou}
              selected
              title={`Open asks from ${label} waiting on your answer`}
              wording="Needs you"
            />
          )}
          {waitingOnAgent === 0 ? null : (
            <AskCountPill
              agent={agent}
              assignees={[]}
              count={waitingOnAgent}
              title={`Open asks from ${label} whose next move is ${label}'s`}
              wording="Waiting on agent"
            />
          )}
          {}
          <span className="contents" data-agent-pin="">
            <PinButton
              label={pinned ? `Unpin ${label}` : `Pin ${label}`}
              onClick={onPin}
              pinned={pinned}
              title={pinned ? "Unpin agent" : "Pin agent"}
            />
          </span>
        </div>
      </div>
      {opened ? (
        <AgentRowDetails
          agent={agent}
          expanded={expanded}
          hidden={hidden}
          id={detailsId}
          liveAgents={liveAgents}
          replyTo={replyTo}
          setReplyTo={setReplyTo}
        />
      ) : null}
    </article>
  );
}

function AgentRowDetails({
  agent,
  expanded,
  hidden,
  id,
  liveAgents,
  replyTo,
  setReplyTo,
}: {
  agent: Agent;
  expanded: boolean;
  hidden: boolean;
  id: string;
  liveAgents: readonly Agent[] | undefined;
  replyTo: AgentReply | null;
  setReplyTo: (reply: AgentReply | null) => void;
}): ReactNode {
  const sendKey = useMemo(() => agentSendKey(agent.session_id), [agent.session_id]);
  const hold = useSending(sendKey);
  const modes = deliveryModesOf(agent.capabilities ?? []);
  const messages = useQuery(agentMessagesQuery(agent.session_id));
  const listed = useMemo(
    () => (messages.data === undefined ? undefined : listedReplies(messages.data)),
    [messages.data]
  );
  return (
    <div
      className={`border-t px-4 pb-4 [overflow-anchor:none] ${borderDefault}`}
      hidden={!expanded}
      id={id}
    >
      <div
        className={`mt-3 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs ${textMutedOnCanvas}`}
      >
        {modes.length === 0 ? (
          <span>Takes no messages</span>
        ) : (
          modes.map((mode) => <span key={mode}>{MODE_LABELS[mode]}</span>)
        )}
        <span>
          Seen <Timestamp at={new Date(agent.last_seen).toISOString()} />
        </span>
      </div>
      <AgentMessageList
        agent={agent}
        liveAgents={liveAgents}
        onQuoteReply={
          modes.length === 0 || hold.sending
            ? undefined
            : (next, blocks) => {
                if (hold.sendingNow()) return;
                setReplyTo(next);
                quoteInto(sendKey, blocks);
              }
        }
        onReply={(next) => {
          if (!hold.sendingNow()) setReplyTo(next);
        }}
        open={expanded && !hidden}
        replyDisabled={hold.sending}
      />
      <div data-agent-composer="">
        <AgentMessageComposer
          agent={agent}
          hold={hold}
          listed={listed}
          onCancelReply={() => setReplyTo(null)}
          onClose={leaveAgentComposer}
          replyParent={replyParentOf(replyTo?.target ?? null, [], messages.data ?? [])}
          replyTo={replyTo}
          sendKey={sendKey}
        />
      </div>
    </div>
  );
}

type OpenFilter = "group" | "machine" | "role";

type BoundedFilter = Exclude<OpenFilter, "group">;

function AgentFilterBar({
  agents,
  filters,
  onFilters,
  searchInputRef,
}: {
  agents: readonly Agent[];
  filters: AgentFilters;
  onFilters: (changed: Partial<AgentFilters>) => void;
  searchInputRef: RefObject<HTMLInputElement | null>;
}): ReactNode {
  const { machines, roles } = filterOptions(agents, filters.machines, filters.roles);
  const [filterOpen, setFilterOpen] = useState(false);
  const filterPanel = useNestedPanels<OpenFilter>(filterOpen);
  const [refusal, setRefusal] = useState<{ list: BoundedFilter; words: string } | null>(null);
  const boundedList = (list: BoundedFilter, current: readonly string[]) => {
    const panel = filterPanel(list);
    return {
      error: refusal?.list === list ? refusal.words : null,
      onChange: (next: string[]) => {
        const length = commaListText(next).length;
        if (next.length > current.length && length > SEARCH_QUERY_MAX) {
          const count = (value: number) => value.toLocaleString("en-US");
          setRefusal({
            list,
            words: `Not added: the address keeps at most ${count(SEARCH_QUERY_MAX)} characters of ${list}s, and this pick would make ${count(length)}.`,
          });
          return;
        }
        setRefusal(null);
        onFilters(list === "machine" ? { machines: next } : { roles: next });
      },
      onOpenChange: (open: boolean) => {
        if (open) setRefusal(null);
        panel.onOpenChange(open);
      },
      onQueryChange: () => setRefusal(null),
      open: panel.open,
      selected: current,
    };
  };
  const chosen: FilterChip[] = [
    ...filters.groups.map((value) => ({
      key: `group:${value}`,
      label: `Group: ${AGENT_GROUP_LABELS[value]}`,
      remove: () => onFilters({ groups: filters.groups.filter((one) => one !== value) }),
    })),
    ...filters.machines.map((value) => ({
      key: `machine:${value}`,
      label: `Machine: ${value}`,
      remove: () => onFilters({ machines: filters.machines.filter((one) => one !== value) }),
    })),
    ...filters.roles.map((value) => ({
      key: `role:${value}`,
      label: `Role: ${value}`,
      remove: () => onFilters({ roles: filters.roles.filter((one) => one !== value) }),
    })),
  ];
  return (
    <ControlRow
      chips={chosen}
      className="mb-3"
      search={{
        "data-testid": "agents-filter-search",
        label: "Search agents",
        onChange: (value) => onFilters({ search: value }),
        placeholder: "Search agents",
        ref: searchInputRef,
        value: filters.search,
      }}
      trigger={{
        children: () => (
          <>
            <MultiSelect
              {...filterPanel("group")}
              emptyMessage="No group matches that."
              label="Group"
              onChange={(next) =>
                onFilters({ groups: AGENT_GROUPS.filter((group) => next.includes(group)) })
              }
              optionLabel={(value) => GROUP_FILTER_LABELS.get(value)}
              options={AGENT_GROUPS}
              searchLabel="Search groups"
              selected={filters.groups}
              triggerAriaLabel="Filter by group"
            />
            <MultiSelect
              {...boundedList("machine", filters.machines)}
              emptyMessage="No machine matches that."
              label="Machine"
              options={machines}
              searchLabel="Search machines"
              triggerAriaLabel="Filter by machine"
            />
            <MultiSelect
              {...boundedList("role", filters.roles)}
              emptyMessage="No role matches that."
              label="Role"
              options={roles}
              searchLabel="Search roles"
              triggerAriaLabel="Filter by role"
            />
          </>
        ),
        count: chosen.length,
        onOpenChange: setFilterOpen,
        open: filterOpen,
        stacked: true,
      }}
    />
  );
}

function SelectionHeader({
  current,
  listed,
  matching,
  onClear,
  onToggle,
  selected,
}: {
  current: boolean;
  listed: readonly Agent[];
  matching: readonly Agent[];
  onClear: () => void;
  onToggle: () => void;
  selected: ReadonlySet<string>;
}): ReactNode {
  const selection = matchingSelection(listed, matching, selected, current);
  const { state } = selection;
  const checkbox = useRef<HTMLInputElement>(null);
  const header = useRef<HTMLDivElement>(null);
  const countId = useId();
  useLayoutEffect(() => {
    if (checkbox.current !== null) checkbox.current.indeterminate = state === "some";
  }, [state]);
  const noteFocus = useFocusPlace(
    () => header.current,
    () => null
  );
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which control of the header took the focus, for the hand-off when a commit takes that control away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside the header (`armOnPress`), so the header needs no role of its own.
    <div
      className="mb-2 flex min-h-11 items-center gap-x-2 px-[13px] md:min-h-8 touch-floor:min-h-11"
      {...ARM_ON_PRESS}
      onFocus={noteFocus}
      ref={header}
    >
      <input
        aria-describedby={countId}
        aria-label="Select all matching agents"
        checked={state === "all"}
        className={`size-4 shrink-0 ${checkboxAccent}`}
        disabled={matching.length === 0}
        onChange={onToggle}
        ref={checkbox}
        type="checkbox"
      />
      <span className={`min-w-0 flex-1 text-xs ${textMutedOnCanvas}`} id={countId}>
        {selectionSummary(selection)}
      </span>
      {selected.size === 0 ? null : (
        <button
          className={`min-h-11 shrink-0 rounded-lg border px-2 text-xs font-medium md:min-h-7 ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`}
          onClick={onClear}
          type="button"
        >
          Clear selection
        </button>
      )}
    </div>
  );
}

type ListItem =
  | { kind: "group"; key: string; group: AgentGroup }
  | { kind: "row"; key: string; group: AgentGroup; agent: Agent };

const ROW_ESTIMATE_PX = 44;

const LIST_ITEM_SELECTOR = "[data-row-key]";

function rowNode(list: HTMLElement | null, sessionID: string): HTMLElement | null {
  return (
    [...(list?.querySelectorAll<HTMLElement>(AGENT_ROW_SELECTOR) ?? [])].find(
      (node) => node.dataset.agentRow === sessionID
    ) ?? null
  );
}

function drawnRows(list: HTMLElement | null): HTMLElement[] {
  return [...(list?.querySelectorAll<HTMLElement>(AGENT_ROW_SELECTOR) ?? [])].filter(
    (node) => !node.hidden
  );
}

interface ListWindow {
  containerRef: RefObject<HTMLUListElement | null>;
  drawn: readonly number[];
  tops: readonly number[];
  height: number;
}

function useListWindow(keys: readonly string[], kept: ReadonlySet<string>): ListWindow {
  const containerRef = useRef<HTMLUListElement>(null);
  const [view, setView] = useState(() => ({ scrollTop: 0, viewportHeight: window.innerHeight }));
  const [measured, setMeasured] = useState<MeasuredHeights>(() => new Map());
  const drawnItems = useCallback(
    (): readonly HTMLElement[] => [
      ...(containerRef.current?.querySelectorAll<HTMLElement>(LIST_ITEM_SELECTOR) ?? []),
    ],
    []
  );
  const measure = useCallback((items: readonly HTMLElement[]) => {
    const heights = items.flatMap((item) => {
      const key = item.dataset.rowKey;
      return key === undefined ? [] : [[key, item.getBoundingClientRect().height] as const];
    });
    setMeasured((held) => withMeasuredHeights(held, heights));
  }, []);
  const [observer] = useState(() =>
    typeof ResizeObserver === "undefined" ? null : new ResizeObserver(() => measure(drawnItems()))
  );
  const readView = useCallback(() => {
    const top = containerRef.current?.getBoundingClientRect().top ?? 0;
    setView((held) => {
      const next = { scrollTop: Math.max(0, -top), viewportHeight: window.innerHeight };
      return held.scrollTop === next.scrollTop && held.viewportHeight === next.viewportHeight
        ? held
        : next;
    });
  }, []);
  useEffect(() => {
    readView();
    window.addEventListener("scroll", readView, { capture: true, passive: true });
    window.addEventListener("resize", readView);
    return () => {
      window.removeEventListener("scroll", readView, { capture: true });
      window.removeEventListener("resize", readView);
    };
  }, [readView]);
  const observed = useRef<readonly HTMLElement[]>([]);
  useLayoutEffect(() => {
    const items = drawnItems();
    measure(items);
    if (observer === null) return;
    const drawn = new Set(items);
    for (const item of observed.current) {
      if (!drawn.has(item)) observer.unobserve(item);
    }
    const held = new Set(observed.current);
    for (const item of items) {
      if (!held.has(item)) observer.observe(item);
    }
    observed.current = items;
  });
  useEffect(() => () => observer?.disconnect(), [observer]);
  const list = rowWindow({
    estimate: ROW_ESTIMATE_PX,
    kept,
    keys,
    measured,
    scrollTop: view.scrollTop,
    viewportHeight: view.viewportHeight,
  });
  return { containerRef, drawn: list.drawn, height: list.height, tops: list.tops };
}

function WindowedList({
  items,
  kept,
  keptAside,
  renderItem,
}: {
  items: readonly ListItem[];
  kept: ReadonlySet<string>;
  keptAside: readonly ReactNode[];
  renderItem: (item: ListItem) => ReactNode;
}): ReactNode {
  const list = useListWindow(
    items.map((item) => item.key),
    kept
  );
  return (
    <ul
      className="relative"
      data-agents-list=""
      ref={list.containerRef}
      style={{ height: `${list.height}px` }}
    >
      {[
        ...list.drawn.flatMap((index) => {
          const item = items[index];
          if (item === undefined) return [];
          return [
            <li
              aria-posinset={index + 1}
              aria-setsize={items.length}
              className="absolute inset-x-0 pb-3"
              data-row-key={item.key}
              key={item.key}
              style={{ top: `${list.tops[index] ?? 0}px` }}
            >
              {renderItem(item)}
            </li>,
          ];
        }),
        ...keptAside,
      ]}
    </ul>
  );
}

export const GROUPING_HOLD_MS = 2_000;

const NO_NEEDS_YOU: NeedsYouBySession = new Map();

function firstFetchOut(read: {
  readonly isFetchedAfterMount: boolean;
  readonly isFetching: boolean;
}): boolean {
  return read.isFetching && !read.isFetchedAfterMount;
}

const GROUPING_PROPS_IN_HOLD: ("data" | "isFetchedAfterMount" | "isFetching")[] = [
  "data",
  "isFetchedAfterMount",
  "isFetching",
];

const GROUPING_PROPS_AFTER_HOLD: "data"[] = ["data"];

function useGroupingHold(out: boolean): boolean {
  const [ended, setEnded] = useState(!out);
  if (!ended && !out) setEnded(true);
  useEffect(() => {
    if (ended) return;
    const timer = window.setTimeout(() => setEnded(true), GROUPING_HOLD_MS);
    return () => window.clearTimeout(timer);
  }, [ended]);
  return !ended && out;
}

export function AgentsPage(): ReactNode {
  useDocumentTitle("Agents · Dispatch");
  const { agents, current, error, isError, isPending, refilling } = useAgentRows();
  const mdViewport = useMediaQuery(MD_VIEWPORT_QUERY);
  const holdEnded = useRef(false);
  const groupingProps = useCallback(
    () => (holdEnded.current ? GROUPING_PROPS_AFTER_HOLD : GROUPING_PROPS_IN_HOLD),
    []
  );
  const sessionCountsRead = useSessionAskCounts(groupingProps);
  const sessionCounts = sessionCountsRead.data;
  const pinned = usePinnedAgents();
  const writePin = useAgentPinWrite();
  const agentStateRead = useQuery({ ...userAgentStateQuery(), notifyOnChangeProps: groupingProps });
  const agentStates = agentStateRead.data ?? {};
  const groupingAnswered = sessionCounts !== undefined && agentStateRead.data !== undefined;
  const groupingHeld = useGroupingHold(
    firstFetchOut(sessionCountsRead) || firstFetchOut(agentStateRead)
  );
  useEffect(() => {
    if (!groupingHeld) holdEnded.current = true;
  }, [groupingHeld]);
  const tallies = useMemo(() => sessionTallies(sessionCounts ?? []), [sessionCounts]);
  const needsYouBySession = tallies.waitingOnYou;
  const waitingOnAgentBySession = tallies.waitingOnAgent;
  const issueKeysBySession = tallies.issueKeys;
  const [filters, setFilters] = useAgentFilters();
  const search = filters.search;
  const unheldRoles = filters.roles.filter(
    (role) => !agents.some((agent) => (agent.roles ?? []).includes(role))
  );
  const searchInputRef = useRef<HTMLInputElement>(null);
  const composition = useBroadcastComposition();
  const { draft, selected, setSelected } = composition;
  const delivery = compositionDelivery(composition, agents);
  const composing = draft.trim() !== "" || selected.size > 0;
  const queue = useBroadcastQueue(composing);
  const restoreRefusal = composing
    ? "Restore draft would replace the broadcast you have started. Send it, or clear its message and selection, first."
    : null;
  const showComposer = selected.size > 0 && agents.length > 0;
  const [chosenOpen, setChosenOpen] = useState(false);
  if (selected.size === 0 && chosenOpen) setChosenOpen(false);
  const grouped = groupingAnswered
    ? groupAgents(agents, pinned, needsYouBySession, agentStates, Date.now())
    : groupAgents(agents, pinned, NO_NEEDS_YOU, {}, Date.now());
  const words = searchWords(filters.search);
  const matches = (agent: Agent, group: AgentGroup) =>
    matchesFilters(agent, group, filters, words, issueKeysBySession.get(agent.session_id) ?? []);
  const matchingIn: Record<AgentGroup, Agent[]> = {
    active: grouped.active.filter((agent) => matches(agent, "active")),
    idle: grouped.idle.filter((agent) => matches(agent, "idle")),
    "needs-you": grouped["needs-you"].filter((agent) => matches(agent, "needs-you")),
    quiet: grouped.quiet.filter((agent) => matches(agent, "quiet")),
  };
  const matching = AGENT_GROUPS.flatMap((group) => matchingIn[group]);
  const focusAfterPin = useRef<{ readonly place: number; readonly sessionID: string } | null>(null);
  const togglePin = (sessionID: string) => {
    if (
      closestMatching(document.activeElement, AGENT_ROW_SELECTOR)?.dataset.agentRow === sessionID
    ) {
      focusAfterPin.current = {
        place: drawnRows(listRef.current).findIndex((node) => node.dataset.agentRow === sessionID),
        sessionID,
      };
    }
    void writePin(sessionID, !pinned.includes(sessionID));
  };
  const select = (sessionID: string, next: boolean) => {
    setSelected((current) => {
      const updated = new Set(current);
      if (next) updated.add(sessionID);
      else updated.delete(sessionID);
      return updated;
    });
  };
  const [openGroups, setOpenGroups] = useState(everyGroupOpen);
  const searching = search.trim() !== "";
  const [searchGroups, setSearchGroups] = useState(everyGroupOpen);
  const [wasSearching, setWasSearching] = useState(searching);
  if (searching !== wasSearching) {
    setWasSearching(searching);
    if (searching) setSearchGroups(everyGroupOpen);
  }
  const shown = searching ? searchGroups : openGroups;
  const toggleGroup = (group: AgentGroup) => {
    const set = searching ? setSearchGroups : setOpenGroups;
    set((open) => ({ ...open, [group]: !open[group] }));
  };
  const listRef = useRef<HTMLElement>(null);
  const [expandedRows, setExpandedRows] = useState<ReadonlySet<string>>(() => new Set());
  const [openedRows, setOpenedRows] = useState<ReadonlySet<string>>(() => new Set());
  const openedRoles = useOpenedGroups();
  const expandRow = (sessionID: string, open: boolean) => {
    setExpandedRows((current) => {
      const next = new Set(current);
      if (open) next.add(sessionID);
      else next.delete(sessionID);
      return next;
    });
    if (open) {
      setOpenedRows((current) =>
        current.has(sessionID) ? current : new Set(current).add(sessionID)
      );
    }
  };
  const [focusedRow, setFocusedRow] = useState<string | null>(null);
  const [focusAsked, setFocusAsked] = useState<{ readonly sessionID: string } | null>(null);
  const items: ListItem[] = AGENT_GROUPS.flatMap((group) => [
    { group, key: `group:${group}`, kind: "group" as const },
    ...(shown[group] ? matchingIn[group] : []).map((agent) => ({
      agent,
      group,
      key: agent.session_id,
      kind: "row" as const,
    })),
  ]);
  const kept = new Set(openedRows);
  if (focusedRow !== null) kept.add(focusedRow);
  useAgentsKeymap(
    {
      focusRow: (sessionID) => {
        setFocusedRow(sessionID);
        setFocusAsked({ sessionID });
      },
      items: items.map((item) =>
        item.kind === "group"
          ? { group: item.group, kind: "fold" as const }
          : { id: item.key, kind: "row" as const }
      ),
    },
    searchInputRef
  );
  useLayoutEffect(() => {
    if (focusAsked === null) return;
    const row = rowNode(listRef.current, focusAsked.sessionID);
    if (row !== null) placeInView(row, { block: "nearest" });
    row?.focus();
  }, [focusAsked]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `pinned` is the trigger, not a read
  useLayoutEffect(() => {
    const pin = focusAfterPin.current;
    if (pin === null) return;
    focusAfterPin.current = null;
    const { place, sessionID } = pin;
    const row = rowNode(listRef.current, sessionID);
    if (row === null) return;
    const target = row.hidden ? foldToggleOf(row) : row;
    const focused = document.activeElement;
    if (focused instanceof HTMLElement && focused !== row && row.contains(focused)) {
      if (inSightWhole(focused, new Map())) return;
      const at = drawnRows(listRef.current)[place];
      if (at === undefined || at === row) return;
      for (const control of controlsLikeRow(at, focused, row)) {
        if (focusNoScroll(control)) return;
      }
      return;
    }
    if (focused !== row && !focusOnDocument()) return;
    if (focused !== target) target?.focus();
  }, [pinned]);
  const agentRow = (agent: Agent, group: AgentGroup, hidden: boolean) => (
    <AgentRow
      agent={agent}
      expanded={expandedRows.has(agent.session_id)}
      hidden={hidden}
      key={agent.session_id}
      liveAgents={current ? agents : undefined}
      mdViewport={mdViewport}
      needsYou={needsYouBySession.get(agent.session_id) ?? 0}
      onExpand={(open) => expandRow(agent.session_id, open)}
      onPin={() => togglePin(agent.session_id)}
      onSelect={(next) => select(agent.session_id, next)}
      opened={openedRows.has(agent.session_id)}
      onRolesOpen={openedRoles.stateFor(agent.session_id).onOpenChange}
      pinned={pinned.includes(agent.session_id)}
      rolesOpen={openedRoles.stateFor(agent.session_id).open}
      section={group}
      selected={selected.has(agent.session_id)}
      unreadReplies={agentStates[agent.session_id]?.unread_replies ?? 0}
      waitingOnAgent={waitingOnAgentBySession.get(agent.session_id) ?? 0}
    />
  );
  const keptAside = AGENT_GROUPS.flatMap((group) =>
    grouped[group]
      .filter((agent) => kept.has(agent.session_id) && !(shown[group] && matches(agent, group)))
      .map((agent) => (
        <li className="absolute inset-x-0" hidden key={agent.session_id}>
          {agentRow(agent, group, true)}
        </li>
      ))
  );
  const renderItem = (item: ListItem) =>
    item.kind === "group" ? (
      <GroupHeading
        agents={matchingIn[item.group]}
        counted={groupingAnswered}
        expanded={shown[item.group]}
        group={item.group}
        onToggle={() => toggleGroup(item.group)}
        selected={selected}
      />
    ) : (
      agentRow(item.agent, item.group, false)
    );

  if (isPending || groupingHeld) return <LoadingSkeleton label="Loading agents" />;
  if (isError && agents.length === 0 && !refilling) {
    return <p className={dangerText}>Could not load agents: {error}</p>;
  }

  return (
    <section
      aria-label="Agents"
      onFocus={(event) =>
        setFocusedRow(
          closestMatching(event.target, AGENT_ROW_SELECTOR)?.dataset.agentRow ?? focusedRow
        )
      }
      ref={listRef}
    >
      <header className={`mb-5 border-b pb-4 ${borderDefault}`}>
        <h1 className={`text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
          Agents
        </h1>
        <p className={`mt-1 flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
          <span>Live Envoy sessions and their Dispatch activity.</span>
          <Link className={`${linkText} ${linkHoverText}`} to="/agents/broadcasts">
            Broadcasts
          </Link>
          <Link className={`${linkText} ${linkHoverText}`} to="/machines">
            Machines
          </Link>
        </p>
      </header>
      {refilling ? (
        <AgentListRefilling className={`mb-3 text-sm ${textSecondaryOnCanvas}`} />
      ) : isError ? (
        <p className={`mb-3 text-sm ${dangerText}`} role="alert">
          Could not refresh agents: {error}
        </p>
      ) : null}
      {}
      {agents.length === 0 ? (
        current ? (
          <EmptyState label="Agents empty state" message="No agents are connected." />
        ) : null
      ) : (
        <>
          <AgentFilterBar
            agents={agents}
            filters={filters}
            onFilters={setFilters}
            searchInputRef={searchInputRef}
          />
          <SelectionHeader
            current={current}
            listed={agents}
            matching={matching}
            onClear={() => setSelected(() => new Set())}
            onToggle={() => setSelected((current) => toggleMatching(matching, current))}
            selected={selected}
          />
          {matching.length === 0 && current ? (
            <EmptyState
              label="Agents filtered empty state"
              message={
                unheldRoles.length > 0 && unheldRoles.length === filters.roles.length
                  ? `No live session holds ${unheldRoles.join(", ")}. Outside an issue, this list holds only the roles a live session carries; Dispatch keeps no list of every role.`
                  : "No agent matches these filters."
              }
            />
          ) : null}
          <WindowedList items={items} kept={kept} keptAside={keptAside} renderItem={renderItem} />
        </>
      )}
      {}
      {queue.rows.length === 0 && !showComposer ? null : (
        <BroadcastFoot>
          {queue.rows.length === 0 ? null : (
            <BroadcastSends
              className="narrow-or-short:mt-3"
              onDiscard={queue.dismiss}
              onRestore={(row) => {
                queue.dismiss(row);
                if (row.status === "failed") composition.restore(row.send, row.error);
              }}
              onRetry={queue.retry}
              onStop={queue.stop}
              restoreRefusal={restoreRefusal}
              rows={queue.rows}
            />
          )}
          {showComposer ? (
            <BroadcastComposer
              agents={agents}
              body={draft}
              chosenOpen={chosenOpen}
              delivery={delivery}
              fieldRef={composition.field}
              mode={{
                composed: composedBroadcast(
                  { ...composition, delivery },
                  { agents, current, refilling }
                ),
                defaulted: composition.delivery === null,
                kind: "broadcast",
                onSend: (send) => {
                  queue.enqueue(send);
                  composition.sent();
                },
              }}
              onBody={composition.setDraft}
              onDelivery={composition.setDelivery}
              onChosenOpen={setChosenOpen}
              onDeselect={(sessionID) => select(sessionID, false)}
              pageFoot
              selected={selected}
            />
          ) : null}
        </BroadcastFoot>
      )}
      {}
      {current ? <EndedAgentsWithReplies live={agents} /> : null}
    </section>
  );
}
