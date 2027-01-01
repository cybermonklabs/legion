import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import {
  Button,
  Checkbox,
  Chip,
  CLEARANCE_FOR_32,
  CopyWordsButton,
  TextButton,
} from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Component,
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
import { agentCommentsQuery, userAgentStateQuery } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import type {
  Agent,
  AgentComment,
  AgentCommentRow,
  AgentPodRow,
  MessageDeliveryMode,
} from "../../api/types";
import { CappedGroup, useOpenedGroups } from "../../components/CappedGroup";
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
import { armHeldClick, heldPress } from "../../components/held-press";
import { KeptSelection } from "../../components/KeptSelection";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { ControlRow } from "../../components/list/ControlRow";
import { MultiSelect } from "../../components/MultiSelect";
import { PageHeader } from "../../components/PageHeader";
import { LabelPill } from "../../components/Pill";
import { PinButton } from "../../components/PinButton";
import { AgentListRefilling } from "../../components/QueryError";
import { TruncatedText } from "../../components/TruncatedText";
import { useNestedPanels } from "../../components/useNestedPanels";
import { useSending } from "../../hooks/useSending";
import { commaListText } from "../../lib/page-address";
import { compareTimestamps } from "../../lib/timestamps";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  disclosureButtonText,
  focusVisibleRing,
  linkHoverText,
  linkText,
  pressClearanceAroundMore,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { replyParentOf } from "../conversation/composer-model";
import { listedReplies } from "../conversation/conversation-model";
import {
  attemptsToSession,
  capabilitiesForTarget,
  deliveryModesOf,
  MODE_LABELS,
} from "../conversation/delivery";
import { useHeldSends } from "../conversation/held-sends";
import { ReplyTurn, ThreadReplies } from "../conversation/ReplyTurn";
import {
  RoleTarget,
  TargetedMessage,
  TargetedMessageCard,
} from "../conversation/TargetedMessageCard";
import { type MeasuredHeights, rowWindow, withMeasuredHeights } from "../delivery/lib/rowWindow";
import { moveTheBox, placeInView } from "../doc/readers-place";
import { buildInboxPath } from "../inbox/inbox-route";
import { useSessionAskCounts } from "../inbox/useInboxCount";
import { AgentName, type AgentPart, AgentUnresponsiveNote, useAgentText } from "../refs/AgentName";
import { useAgentRows } from "../refs/agent-registry";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { buildMachinePath, documentItemPath } from "../refs/routes";
import { sessionMachine, sessionMachineAndHost } from "../refs/session-machine";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { closestMatching, focusOnDocument } from "../shell/roving";
import { MD_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { quoteInto } from "../threads/quote-reply";
import { QuotableText } from "../threads/SelectedWordsBar";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { AgentMessageComposer, type AgentReply, agentSendKey } from "./AgentMessageComposer";
import { AgentPodLine } from "./AgentPodLine";
import {
  AGENT_GROUP_LABELS,
  AGENT_GROUPS,
  type AgentGroup,
  GROUP_FILTER_LABELS,
  groupAgents,
} from "./agent-groups";
import {
  AGENT_GROUPING_LABELS,
  AGENT_GROUPINGS,
  type AgentFilters,
  filterOptions,
  isNarrowed,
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
import {
  agentReplyTo,
  answeredId,
  type PostDocument,
  retryTargetOf,
  rowPosts,
} from "./exchange-delivery";
import {
  AGENT_FOLD_SELECTOR,
  AGENT_LIST_ITEM_SELECTOR,
  AGENT_LIST_SELECTOR,
  AGENT_ROW_SELECTOR,
  foldToggleOf,
  leaveAgentComposer,
  listItemKey,
  listItemNode,
  useAgentsKeymap,
} from "./keyboard";
import { type ListSection, machineSections, stateSections } from "./logic/agent-sections";
import { useAgentPinWrite, usePinnedAgents } from "./pins";
import { matchingSelection, selectionSummary, toggleMatching } from "./selection";
import { BroadcastFoot } from "./ui/BroadcastFoot";
import { GroupHeading } from "./ui/GroupHeading";
import { MachineHeading } from "./ui/MachineHeading";
import { storeAgentState, unreadRepliesLabel, useMarkRepliesRead, useUnreadAtOpen } from "./unread";
import { useAgentPods } from "./useAgentPods";

/** Who a row's messages go to, as the delivery lines draw it: the row's own session, through
 *  `AgentName`, which names it by its current registry title. */
function rowTarget(agent: Agent): AgentPart {
  return { sessionId: agent.session_id, storedTitle: agent.title };
}

/** Quote reply on a post of a row's conversation (`threads/quote-reply.ts`): the row's composer
 *  answers that post, and the selected words' Markdown goes at the end of what it holds.
 *  Absent while the row takes no message: its session advertises no mode, or a send is out. */
type AgentQuoteReply = (reply: AgentReply, blocks: readonly string[]) => void;

/** The shared reply, retry and quote inputs for a post and its exchange replies. */
interface AgentExchangeProps {
  agent: Agent;
  /** The document the conversation's root is on, where it is a document's comment and the row
   *  has read the document: what a reply is posted under, and the link and name its card names. */
  document:
    | (PostDocument & { readonly link: (id: string) => string; readonly name: string })
    | undefined;
  /** Holds through the conversation's re-read (`useReadBound`), of the press the retry began
   *  under. */
  holdThroughRead: (press: WritePress) => Promise<void>;
  liveAgents: readonly Agent[] | undefined;
  onQuoteReply: AgentQuoteReply | undefined;
  onReply: (reply: AgentReply) => void;
  read: AgentCommentRow;
  replyDisabled: boolean;
}

/** The link a post of the conversation names: its place on its issue, or on its document once
 *  the row has read it; a post of the direct conversation names none. */
function postLink(
  post: Pick<AgentComment, "artifact_id" | "id" | "issue_key">,
  document: AgentExchangeProps["document"]
): string | undefined {
  if (post.issue_key !== null) {
    return buildIssuePath({ id: post.id, key: post.issue_key, kind: "comment" });
  }
  return post.artifact_id === null ? undefined : document?.link(post.id);
}

/** A delivery retry stays held until the conversation read draws its new attempt, or the read
 *  deadline releases it (`useReadBound`). Root posts and replies keep the same press. A retry
 *  sends the post again to the target of its latest attempt to this row's session - a role
 *  mention's `role:<name>` among them - in the mode picked. */
function useAgentDeliveryRetry(
  agent: Agent,
  post: Pick<AgentComment, "deliveries" | "id">,
  holdThroughRead: AgentExchangeProps["holdThroughRead"]
) {
  const text = useAgentText(agent.session_id);
  const label = text.sessionText(agent.session_id, agent.title);
  const target = retryTargetOf(post.deliveries, agent.session_id);
  return useKeyedWrite({
    label: (delivery: MessageDeliveryMode) =>
      `Delivery to ${label} again, as ${MODE_LABELS[delivery]}`,
    onMutate: pressOfWrite,
    onSuccess: (_attempt, _delivery, press: WritePress) => holdThroughRead(press),
    method: "POST",
    write: (delivery, bounds) => api.createCommentDelivery(post.id, target, delivery, bounds),
  });
}

function AgentExchangeReply({
  agent,
  document,
  holdThroughRead,
  liveAgents,
  onQuoteReply,
  onReply,
  read,
  reply,
  replyDisabled,
}: AgentExchangeProps & { reply: AgentComment }): ReactNode {
  const retry = useAgentDeliveryRetry(agent, reply, holdThroughRead);
  const posts = rowPosts(read);
  const parent = posts.find((item) => item.id === answeredId(reply));
  const answer = (read.replies ?? []).find(
    (candidate) =>
      answeredId(candidate) === reply.id &&
      candidate.author.kind === "session" &&
      candidate.author.id === agent.session_id
  );
  const attempts = attemptsToSession(reply.deliveries, agent.session_id);
  const capabilities = capabilitiesForTarget(
    retryTargetOf(reply.deliveries, agent.session_id),
    liveAgents
  );
  const replyTo = agentReplyTo(agent, read, reply, document);
  return (
    <ReplyTurn
      at={reply.created_at}
      author={reply.author}
      delivery={
        attempts.length === 0
          ? undefined
          : {
              answeredBy: answer?.author,
              attempts: deliveryAttempts(attempts, rowTarget(agent)),
              retry: replyRetry({ judged: capabilities }, retry),
              targetName: rowTarget(agent),
            }
      }
      deleted={postDeletion(reply)}
      edited={reply.edited_at}
      onReply={replyTo === undefined ? undefined : () => onReply(replyTo)}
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
              source: textSourceOf(
                "comment",
                parent.id,
                parent.issue_key,
                parent.question_document,
                parent.author.kind
              ),
              to: postLink(parent, document),
            }
      }
      replyDisabled={replyDisabled}
      turnID={`comment:${reply.id}`}
    >
      <QuotableText
        onQuote={
          onQuoteReply === undefined || postDeletion(reply) !== null || replyTo === undefined
            ? undefined
            : (blocks) => onQuoteReply(replyTo, blocks)
        }
      >
        <div className={textPrimaryOnCanvas}>
          <PostBody
            taskComments={WHOLE_TEXT}
            deleted={postDeletion(reply)}
            markdown={reply.body}
            source={textSourceOf(
              "comment",
              reply.id,
              reply.issue_key,
              reply.question_document,
              reply.author.kind
            )}
            surface="agents-row-reply"
            tree={reply.body_tree}
            wholeText
          />
        </div>
      </QuotableText>
    </ReplyTurn>
  );
}

function AgentTargetedMessage({
  agent,
  document,
  holdThroughRead,
  liveAgents,
  onQuoteReply,
  onReply,
  read,
  replyDisabled,
}: AgentExchangeProps): ReactNode {
  const retry = useAgentDeliveryRetry(agent, read, holdThroughRead);
  const replies = read.replies ?? [];
  // A post that mentions this session and another shows here this session's answer alone.
  const answer = replies.find(
    (reply) => reply.author.kind === "session" && reply.author.id === agent.session_id
  );
  const replyTo = agentReplyTo(agent, read, read, document);
  return (
    <TargetedMessageCard turnID={`comment:${read.id}`}>
      <TargetedMessage
        answeredBy={answer?.author}
        capabilities={{
          judged: capabilitiesForTarget(
            retryTargetOf(read.deliveries, agent.session_id),
            liveAgents
          ),
        }}
        deleted={postDeletion(read)}
        deliveries={deliveryAttempts(
          attemptsToSession(read.deliveries, agent.session_id),
          rowTarget(agent)
        )}
        onReply={replyTo === undefined ? undefined : () => onReply(replyTo)}
        onRetry={retry.mutate}
        replyDisabled={replyDisabled}
        retrying={retry.isPending}
        targetName={rowTarget(agent)}
      >
        <p className={`flex flex-wrap items-baseline gap-x-2 text-sm ${textSecondaryOnCanvas}`}>
          <AgentName actor={read.author} className="font-semibold" inline />
          <RoleTarget target={retryTargetOf(read.deliveries, agent.session_id)} />
          <span>
            <Timestamp at={read.created_at} />
            <EditedMark at={read.edited_at} deleted={postDeletion(read)} />
          </span>
          {read.artifact_id === null || document === undefined ? null : (
            <Link className={`text-xs ${linkText} ${linkHoverText}`} to={document.link(read.id)}>
              {document.name}
            </Link>
          )}
        </p>
        <QuotableText
          onQuote={
            onQuoteReply === undefined || postDeletion(read) !== null || replyTo === undefined
              ? undefined
              : (blocks) => onQuoteReply(replyTo, blocks)
          }
        >
          <div className={textPrimaryOnCanvas}>
            <PostBody
              taskComments={WHOLE_TEXT}
              deleted={postDeletion(read)}
              markdown={read.body}
              source={textSourceOf(
                "comment",
                read.id,
                read.issue_key,
                read.question_document,
                read.author.kind
              )}
              surface="agents-row-message"
              tree={read.body_tree}
              wholeText
            />
          </div>
        </QuotableText>
      </TargetedMessage>
      {replies.length === 0 ? null : (
        <ThreadReplies>
          {replies.map((reply) => (
            <AgentExchangeReply
              agent={agent}
              document={document}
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
      )}
    </TargetedMessageCard>
  );
}

/** A conversation of the row whose root is a document's comment: it reads the document, which a
 *  reply is posted under and whose link it names, under the document page's own key. */
function AgentConversation(props: Omit<AgentExchangeProps, "document">): ReactNode {
  const artifactId = props.read.artifact_id;
  const artifact = useQuery({
    enabled: artifactId !== null,
    queryFn: () => api.getArtifact(artifactId ?? ""),
    queryKey: ["artifact", artifactId ?? ""],
  });
  const data = artifact.data;
  const document = useMemo(
    () =>
      data === undefined
        ? undefined
        : {
            id: data.id,
            link: (id: string) => documentItemPath(data, { id, kind: "comment" }),
            name: data.name,
            project: data.project,
          },
    [data]
  );
  return <AgentTargetedMessage {...props} document={document} />;
}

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
  if (messages.isPending || agentState.isPending) return null;
  if (messages.isError || agentState.isError) {
    return <p className={`mt-3 text-sm ${dangerText}`}>{CONVERSATION_NOT_LOADED}</p>;
  }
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
              Clear conversation
            </Button>
          </div>
        )}
      </div>
    </div>
  );
}

/** A whose-turn pill: a non-zero ask count linking to the Inbox narrowed to this agent's asks.
 *  `assignees` is the list's own filter: absent leaves the Inbox's default, the reader's own,
 *  which is what the `Needs you` pill counts and opens, the agent's asks on the reader's work;
 *  an empty array clears it, which is what the `Waiting on agent` pill needs, since the questions
 *  it counts sit on anybody's issue - that list is this session's whole open list, both turns,
 *  rather than the counted part alone. Neither link names the Inbox's `section`: an agent
 *  narrowing is drawn beside no Blocked on you switch, and the Inbox drops `section` from an
 *  address that holds an agent (`inbox-route.ts`). */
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

/** The last segment of a session's directory, which is what the row shows in place of the whole
 *  path. A trailing slash names no segment, and a path of nothing but slashes has none at all,
 *  so both keep the path itself rather than show an empty directory. */
function lastPathSegment(dir: string): string {
  const segments = dir.split("/").filter((segment) => segment !== "");
  return segments.at(-1) ?? dir;
}

/** A row's machine name, the one link in its directory line. It sits inside that line's
 *  sentence, so it keeps its line box (`dispatch-inline-link`, `styles.css`) rather than taking
 *  the 44 px touch floor below 1280 px where a pointer of the device is coarse. The floor would
 *  make every row on a phone a line taller. The link's padding reaches the hit size instead. */
const machineLink = `dispatch-inline-link rounded max-md:any-pointer-coarse:pt-1! underline outline-none focus-visible:ring-2 ${focusVisibleRing} ${linkText} ${linkHoverText}`;

/**
 * One session's row. Its groups, in this order: Who (the select box, the name that opens the row,
 * its live link, and the copy buttons of its session ID and title, which stay in the name's
 * group, after it), Place (the machine and the directory), Roles (at most ten, then a "+N" that
 * shows the rest) and State (unresponsive, last activity, the unread and ask counts, the pin).
 * Each is one flex item, so a row too narrow for all of them moves the last group that does not
 * fit to the next line whole, and nothing is cut or scrolls sideways; on a phone Who wraps its
 * live link and copy buttons under the name before the name is cut. From `md` the directory
 * stays on the line while 160 px are left there and shortens to an ellipsis, with the whole path
 * one hover away, and the name shortens past 256 px. Below `md` the directory takes a line of its
 * own under the others and shows its whole path, since a phone has no hover.
 */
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
  pod,
  rolesOpen,
  section,
  selected,
  unreadReplies,
  waitingOnAgent,
}: {
  agent: Agent;
  /** Whether the row shows its conversation and its composer. The page holds this, not the row:
   *  the list is windowed, and the rows it keeps drawn wherever they have scrolled to are the
   *  ones a reader has opened (`rowWindow.ts`, D1). */
  expanded: boolean;
  /** A row a closed fold or the filters hide, which the page draws only while the reader has it
   *  open: hidden, so what that row holds survives the fold and the filter, as it survives a
   *  scroll. */
  hidden: boolean;
  /** The roster a reply's delivery capabilities are judged against; `undefined` while the agent
   *  list's read is not current, when every capability is unknown (`capabilitiesForTarget`). */
  liveAgents: readonly Agent[] | undefined;
  /** Which side of `md` the page is on, read once for the whole list (`MD_VIEWPORT_QUERY` in
   *  `AgentsPage`): the directory below it shows the whole path, and from it the last segment
   *  with the path one hover away. One listener for two hundred rows, not two hundred. */
  mdViewport: boolean;
  /** This session's open questions that wait on the reader themselves: whose next move is a
   *  person's, which wait on them, and not snoozed. */
  needsYou: number;
  /** Opens the row, or closes it: the page keeps the reader's answer. */
  onExpand: (expanded: boolean) => void;
  onPin: () => void;
  onSelect: (selected: boolean) => void;
  /** Whether the reader has ever opened this row, which is what mounts its conversation and its
   *  composer. They stay mounted, hidden, while the row is collapsed: an unsent draft, an
   *  upload, the unread set and what the reader unfolded each have one owner, which a collapse
   *  no more discards than a pin does. A send and its refusal are the held-send store's. */
  opened: boolean;
  pinned: boolean;
  rolesOpen: boolean;
  onRolesOpen: (open: boolean) => void;
  /** The section the row is listed under, which `keyboard.ts` reads to find that section's
   *  heading (`data-agent-section`). */
  section: string;
  pod: AgentPodRow | undefined;
  selected: boolean;
  /** Replies to this session the reader has not read, from the viewer's agent state. The page
   *  reads that state once for its grouping and hands each row its own number: a query of the
   *  row's own would be one more subscription to the same key per mounted row. */
  unreadReplies: number;
  /** This session's open questions whose next move is its own, counted in their own right
   *  rather than as what is left of `open_asks`. */
  waitingOnAgent: number;
}): ReactNode {
  const text = useAgentText(agent.session_id);
  // The row's attributes name the session as its `AgentName` does: by its current registry title.
  const label = text.sessionText(agent.session_id, agent.title);
  const machine = sessionMachine(agent);
  const machineAndDir = `${sessionMachineAndHost(agent)} · ${agent.dir}`;
  // From `md` the row is one line, so the directory keeps the segment that names the session's
  // work and the whole path is the hover its `title` is. Below `md` it has a line of its own
  // under the name and a phone has no hover to ask that `title` with, so it shows the path
  // whole. The machine is drawn before it as a link of its own, so it is no part of this.
  const shownDir = mdViewport ? lastPathSegment(agent.dir) : agent.dir;
  // What the row holds itself is the reply the composer is answering; the page holds the rest.
  // A send the row's composer holds - out, or refused - still answers its reply when the row
  // mounts again, so the row restores the reply it was sent as.
  const heldSends = useHeldSends();
  const [replyTo, setReplyTo] = useState<AgentReply | null>(() => {
    const held = heldSends.get(agentSendKey(agent.session_id))?.request;
    return held === undefined || held.replyTo === null
      ? null
      : { owner: held.owner, target: held.replyTo };
  });
  const detailsId = useId();

  return (
    <article
      className={`rounded-xl border outline-none focus-visible:ring-2 ${card} ${borderDefault} ${focusVisibleRing}`}
      data-agent-row={agent.session_id}
      data-agent-section={section}
      // The issue picker renders only while this row is not answering a message, and a collapsed
      // row's picker is not on screen, so the row itself carries whether `i` can act.
      data-agent-can-pick-issue={replyTo === null ? "" : undefined}
      hidden={hidden}
      tabIndex={-1}
    >
      <div
        // biome-ignore lint/plugin/literal-style: the row keeps the 6 px over and under its line that it has with a mouse; the added class only sets its lines apart by touch.
        className={`flex flex-wrap items-center gap-x-2 gap-y-1 px-3 py-1.5 ${CLEARANCE_FOR_32}`}
      >
        <span className="flex min-w-0 max-w-full flex-wrap items-center gap-x-2 max-md:any-pointer-coarse:gap-x-0">
          <span className="flex shrink-0 items-center max-md:any-pointer-coarse:me-2 max-md:any-pointer-coarse:h-[min(44px,2.75rem)]">
            <Checkbox
              checked={selected}
              data-agent-select=""
              label={`Select ${label} for broadcast`}
              labelHidden
              onCheckedChange={(checked) => onSelect(checked)}
              pressSquare
            />
          </span>
          {/* The row's toggle keeps the name; `AgentName` draws the running state before it and
              the live link after it, outside the heading, so the heading's text is the name
              alone. `contents` keeps each of them a flex item of the group, as the heading is.
              The name takes what it needs up to a ceiling, so a long one shortens rather than
              squeezing the directory beside it to nothing. */}
          <AgentName
            className="contents max-md:any-pointer-coarse:*:ml-0"
            kind="control"
            sessionId={agent.session_id}
            storedTitle={agent.title}
          >
            {(name) => (
              <h2
                className={`flex min-w-0 max-w-64 shrink text-sm font-semibold ${textPrimaryOnCanvas}`}
              >
                <TextButton
                  aria-controls={detailsId}
                  aria-expanded={expanded}
                  data-agent-toggle=""
                  onClick={() => onExpand(!expanded)}
                  title={label}
                  tone="inherit"
                  wrap
                >
                  <span className="flex min-h-11 items-center gap-1 md:min-h-8">
                    <TruncatedText>{name}</TruncatedText>
                    <span className={`shrink-0 ${disclosureButtonText}`}>
                      <ChevronIcon expanded={expanded} />
                    </span>
                  </span>
                </TextButton>
              </h2>
            )}
          </AgentName>
          <span className="flex min-w-0 max-w-full flex-wrap items-center gap-x-2 gap-y-1 max-md:any-pointer-coarse:gap-x-0 xl:any-pointer-coarse:gap-y-4 xl:any-pointer-coarse:py-2">
            <CopyWordsButton
              label={`Copy session ID ${agent.session_id}`}
              text={agent.session_id}
              words="ID"
            />
            {agent.title.trim() === "" ? null : (
              <CopyWordsButton
                label={`Copy session title ${agent.title}`}
                text={agent.title}
                words="title"
              />
            )}
          </span>
        </span>
        {/* Place. From `md` it takes the width the rest of the line leaves and keeps the
            segment that names the session's work, with the machine before it and the whole
            path one hover away; it stays on the line while 160 px are left there
            (`md:basis-40`). Below `md` it takes a line of its own under the others
            (`order-last basis-full`) and shows the whole path: a phone has no hover to ask
            with, and on one line a 390 px row squeezed both this and the name button to
            nothing, which left the name untappable - the live link beside it took the press -
            and the directory unpainted. */}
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
            className={`flex min-w-0 max-w-full flex-wrap items-center gap-1 [&>span]:min-w-0 [&>span]:max-w-full ${pressClearanceAroundMore}`}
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
        {/* A session that has missed its heartbeats is still listed and still worth
            messaging, so the row says which it is rather than looking like any other: its
            name's mark alone is a ring a reader would have to hover. */}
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
            // Opening the conversation is what reads it, so the badge opens it. It is held while
            // the row is open, where its press, which only opens the row, does nothing.
            <Chip
              // The chip's own words first, so the name contains the visible text and a voice
              // user can press what they read (WCAG 2.5.3, axe's
              // `label-content-name-mismatch`); the session's name says whose replies they are.
              aria-label={`${unreadRepliesLabel(unreadReplies)} from ${label}`}
              aria-description={
                expanded ? "This conversation is open." : `Replies from ${label} you have not read`
              }
              {...heldPress(expanded, () => onExpand(true))}
              label={unreadRepliesLabel(unreadReplies)}
              size="page"
              title={`Replies from ${label} you have not read`}
            />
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
              // These questions are on anybody's issue, while the Inbox opens on the reader's
              // own, so the link clears the filter: left at the default it would hide the ones
              // on issues the reader does not hold, and show none at all when no question of
              // this session's sits on one of theirs. What it opens is this session's whole
              // open list, both turns, of which this number is the agent-turn part.
              assignees={[]}
              count={waitingOnAgent}
              title={`Open asks from ${label} whose next move is ${label}'s`}
              wording="Waiting on agent"
            />
          )}
          {/* `contents` so the keymap has a handle on the pin without a box in the flex row. */}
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
      {pod === undefined ? null : <AgentPodLine pod={pod} />}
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

/** What a row shows once opened: its conversation and its composer. It reads the row's send, so
 *  a row never opened watches no send, and holds every Reply while that send is out, from Send's
 *  own task on. */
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
  // The delivery modes the session lists, and only those: a capability that is no mode carries no
  // message, so a list of those alone takes none, as an empty one does.
  const modes = deliveryModesOf(agent.capabilities ?? []);
  // The session's conversation as the row's list reads it (`AgentMessageList`), the same read,
  // whatever a fold or a Clear shows of it: a draft the composer keeps for one of its messages
  // goes back by that message's Reply, and one kept for a message the read no longer holds is
  // drawn itself (`ListedReplies`). Until the read answers, every kept reply is as it was. The
  // message a reply quotes is looked up there too, so a draft open when its author deletes or
  // edits that message quotes what became of it.
  const messages = useQuery(agentCommentsQuery(agent.session_id));
  const posts = useMemo(() => (messages.data ?? []).flatMap(rowPosts), [messages.data]);
  const listed = useMemo(
    () => (messages.data === undefined ? undefined : listedReplies(posts)),
    [messages.data, posts]
  );
  // The conversation grows above the composer inside the same absolutely positioned row.
  // Exclude this box from window anchoring so an anchor below the inserted content cannot move
  // the window when a send lands after a loss the reader did not cause.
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
          // A session that advertises no mode refuses every message: an empty list says its plugin
          // cannot reach its conversation, and a list of unknown capabilities names no mode to use.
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
        // The composer answers the quoted message, with the quote at the end of what it holds.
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
        // Open means on screen: an expanded row a closed fold or a filter hides is as unseen as
        // a collapsed one, so it marks nothing read, and showing it again is an open that
        // freezes its unread set afresh.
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
          replyParent={replyParentOf(replyTo?.target ?? null, posts)}
          replyTo={replyTo}
          sendKey={sendKey}
        />
      </div>
    </div>
  );
}

/** Which of the three narrowings has its popover open, so the panel keeps one at a time rather
 *  than a row of them; each is portalled over the page, and two would cover each other. */
type OpenFilter = "group" | "machine" | "role";

/** The two lists whose picks can take the address past what it keeps: a machine's name and a
 *  role are any length, while the four groups are short words of the page's own. */
type BoundedFilter = Exclude<OpenFilter, "group">;

/**
 * The control bar the page's controls sit in (`ControlRow`), handed each control as its props:
 * the search box, **Filter** over the three narrowings that are no column of a table here -
 * group, machine and role - and the chips of the values that are on, which the trigger's panel
 * lists at its top too - and **View**, which picks what the list is grouped by. Each narrowing is
 * still a multi-select whose panel holds a text box that narrows its own options, because forty
 * machines cannot be read in a list that does not search; all three sit behind one trigger rather
 * than three of their own. The page has no **Clear filters**: each chip takes its own value off.
 * A pick that would take the machine or the role list past what the address keeps is refused, in
 * words under that list (`boundedList`).
 *
 * Use the short placeholder `Search agents` so it stays legible in the phone bar.
 */
function AgentFilterBar({
  agents,
  filters,
  onFilters,
  searchInputRef,
}: {
  agents: readonly Agent[];
  filters: AgentFilters;
  /** Writes the fields it is handed and no other (`useAgentFilters`). */
  onFilters: (changed: Partial<AgentFilters>) => void;
  searchInputRef: RefObject<HTMLInputElement | null>;
}): ReactNode {
  // The options carry every machine and every role the filter names even when no live session
  // reports them, so the control shows the filter in force and its row can be unticked
  // (`filterOptions`).
  const { machines, roles } = filterOptions(agents, filters.machines, filters.roles);
  /** Whether the one **Filter** panel stands open. */
  const [filterOpen, setFilterOpen] = useState(false);
  const [viewOpen, setViewOpen] = useState(false);
  /** Which of its three controls has its popover open: one at a time, and none once it shuts. */
  const filterPanel = useNestedPanels<OpenFilter>(filterOpen);
  /** The page's refusal of the reader's last pick in the machine or the role list, in words, and
   *  the list it was in; null while it refused none. */
  const [refusal, setRefusal] = useState<{ list: BoundedFilter; words: string } | null>(null);
  /** The machine or the role list's props beyond its own words: the panel it opens in and its
   *  pick. The address writes a list whole (`commaListParam`), so a pick that would take the
   *  list's text there (`commaListText`) past `SEARCH_QUERY_MAX` characters is refused, in words
   *  under the list, and the address keeps the list it had; any other change is written, an
   *  untick or a Clear of a longer list a link carried among them. The refusal goes with the
   *  next change written, a search typed in the list, or the list opened again. */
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
  // One chip per value the reader has ticked, in the order the panel lists the three controls;
  // a press takes that one value off and leaves the rest of the narrowing alone.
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
      display={{
        label: "View",
        onOpenChange: setViewOpen,
        open: viewOpen,
        sections: [
          {
            id: "group",
            label: "Group by",
            onChange: (next) =>
              onFilters({ grouping: AGENT_GROUPINGS.find((grouping) => grouping === next) }),
            options: AGENT_GROUPINGS.map((grouping) => ({
              label: AGENT_GROUPING_LABELS[grouping],
              value: grouping,
            })),
            value: filters.grouping,
          },
        ],
      }}
      keyScope="agents"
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
              // The control picks strings; these are the four group keys, read back in the one
              // order the page draws them in, whatever order they were ticked in.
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

/**
 * The list's select-all checkbox. Its 13 px inset lines it up with the rows' checkboxes (their
 * 1 px border plus 12 px padding). Matching means every row the filters match, folded sections
 * included, and `Clear selection` also empties the selected rows the filters hide. A selected
 * session missing from a list that is not `current` is counted as of unknown state, not as gone,
 * as the composer's chip names it. Clear selection goes with the selection it empties, and the
 * focus it held goes to the select-all checkbox before it while the reader can see it
 * (`useFocusPlace`). While no row matches, that checkbox is disabled and the header holds no
 * other control, so the header's own hand-off walks back over the main content to the nearest
 * control before the header that the reader can see and that takes no typed text: the View
 * button. The header arms its own hand-off at a press inside it (`armOnPress`).
 */
function SelectionHeader({
  current,
  listed,
  matching,
  onClear,
  onToggle,
  selected,
}: {
  /** Whether the latest read of `listed` succeeded, so that it says who is absent (`useAgentRows`). */
  current: boolean;
  listed: readonly Agent[];
  matching: readonly Agent[];
  onClear: () => void;
  onToggle: () => void;
  selected: ReadonlySet<string>;
}): ReactNode {
  const selection = matchingSelection(listed, matching, selected, current);
  const { state } = selection;
  const header = useRef<HTMLDivElement>(null);
  const countId = useId();
  const noteFocus = useFocusPlace(
    () => header.current,
    () => null
  );
  return (
    // Reserve 44 px on touch: Clear selection does not move the list when a row is selected, and
    // the press square of the box stays clear of the search field. With a mouse alone, the header
    // stays 32 px from 768 px.
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which control of the header took the focus, for the hand-off when a commit takes that control away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside the header (`armOnPress`), so the header needs no role of its own.
    <div
      // biome-ignore lint/plugin/literal-style: 13 px is a row's edge of 1 px and its padding of 12 px, so this box stands right above the boxes of the rows
      className="mb-2 flex min-h-11 items-center gap-x-2 px-[13px] md:min-h-8 any-pointer-coarse:min-h-11"
      {...ARM_ON_PRESS}
      onFocus={noteFocus}
      ref={header}
    >
      <Checkbox
        aria-describedby={countId}
        checked={state === "all"}
        disabled={matching.length === 0}
        indeterminate={state === "some"}
        label="Select all matching agents"
        labelHidden
        onCheckedChange={() => onToggle()}
        pressSquare
      />
      <span className={`min-w-0 flex-1 text-xs ${textMutedOnCanvas}`} id={countId}>
        {selectionSummary(selection)}
      </span>
      {selected.size === 0 ? null : (
        <Button onClick={onClear} variant="secondary-compact">
          Clear selection
        </Button>
      )}
    </div>
  );
}

/** One item of the page's list: a section's heading, or a session's row under it. */
type ListItem =
  | { kind: "heading"; key: string; section: ListSection }
  | { kind: "row"; key: string; section: ListSection; agent: Agent };

type SectionFolds = Readonly<Record<string, boolean>>;

/** How tall a row nothing has measured is taken to be: a collapsed row at `md`. It gives the
 *  list a scrollbar before a row is drawn and decides how many rows the first paint draws;
 *  every drawn row then replaces it with what it measured. */
const ROW_ESTIMATE_PX = 44;

/** The row `sessionID` draws, drawn or kept hidden, inside `list`. */
function rowNode(list: HTMLElement | null, sessionID: string): HTMLElement | null {
  return (
    [...(list?.querySelectorAll<HTMLElement>(AGENT_ROW_SELECTOR) ?? [])].find(
      (node) => node.dataset.agentRow === sessionID
    ) ?? null
  );
}

/** The rows `list` draws now, in the order the page shows them: a row kept mounted but hidden in
 *  a collapsed section is none of them. */
function drawnRows(list: HTMLElement | null): HTMLElement[] {
  return [...(list?.querySelectorAll<HTMLElement>(AGENT_ROW_SELECTOR) ?? [])].filter(
    (node) => !node.hidden
  );
}

/** What the page draws its list from: which items, where each sits, and how tall the list is. */
interface ListWindow {
  containerRef: RefObject<HTMLUListElement | null>;
  /** Every item the list draws, as indices into the keys it was given, ascending. */
  drawn: readonly number[];
  /** Where each item starts, in pixels from the list's own top. */
  tops: readonly number[];
  /** The whole list's height, drawn items and undrawn alike. */
  height: number;
}

/**
 * The window over `keys` (`features/delivery/lib/rowWindow.ts`), measured as it is drawn, with
 * `kept` the items drawn wherever they have scrolled to.
 *
 * The page scrolls in the document rather than in a box of its own, so what the window reads is
 * the list's own top edge against the viewport: everything above the list has scrolled past when
 * that edge is negative. The scroll listener is a capturing one, which hears an ancestor box
 * scroll as well as the document. Every drawn item is measured after each render, and a
 * `ResizeObserver` catches a height that changes with no render of the page's - a conversation
 * arriving inside an open row - with a height that has not changed costing no render.
 */
function useListWindow(keys: readonly string[], kept: ReadonlySet<string>): ListWindow {
  const containerRef = useRef<HTMLUListElement>(null);
  const [view, setView] = useState(() => ({ scrollTop: 0, viewportHeight: window.innerHeight }));
  const [measured, setMeasured] = useState<MeasuredHeights>(() => new Map());
  /** Every item the list has drawn, each carrying the key its height is cached under. Queried
   *  once per render and handed to both the measuring and the observer, rather than twice. */
  const drawnItems = useCallback(
    (): readonly HTMLElement[] => [
      ...(containerRef.current?.querySelectorAll<HTMLElement>(AGENT_LIST_ITEM_SELECTOR) ?? []),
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
  // An arrow rather than `measure` itself: `ResizeObserver` hands its callback the entries that
  // changed as its first argument, and the list measures every drawn item rather than those.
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
  /** The items the observer is watching. Each render moves it to the items drawn now - what
   *  left is unobserved, what arrived is observed - rather than disconnecting it and arming it
   *  again over every one: `observe` delivers an entry for each newly observed element, so
   *  re-observing them all would measure the whole list a second time after every render. */
  const observed = useRef<readonly HTMLElement[]>([]);
  // After every render, because every render can change what is drawn and how tall it is.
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
  // The observer belongs to the list rather than to a render, and goes once, with the list.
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

class RecipientPressAnchor extends Component<{ children: ReactNode }, object, number | null> {
  private press: { checkbox: Element; row: Element; listeners: AbortController } | null = null;

  private readonly clearPress = (): void => {
    this.press?.listeners.abort();
    this.press = null;
  };

  private pointerDown(root: HTMLDivElement, event: PointerEvent): void {
    if (!event.isPrimary || event.button !== 0) return;
    this.clearPress();
    if (!(event.target instanceof Element)) return;
    const checkbox = event.target.closest("[data-agent-select]");
    const row = checkbox?.closest(AGENT_ROW_SELECTOR);
    if (!checkbox || !row || !root.contains(row)) return;

    const listeners = new AbortController();
    this.press = { checkbox, row, listeners };
    const { pointerId } = event;
    const options = { capture: true, signal: listeners.signal };
    const pointerEnded = (release: PointerEvent): void => {
      if (release.pointerId === pointerId) this.clearPress();
    };
    window.addEventListener("pointerup", pointerEnded, options);
    window.addEventListener("pointercancel", pointerEnded, options);
    window.addEventListener("blur", this.clearPress, { signal: listeners.signal });
    if (event.pointerType === "mouse") {
      // Pointerup waits for the last mouse button to lift.
      window.addEventListener(
        "mouseup",
        (release) => {
          if (release.button === 0) this.clearPress();
        },
        options
      );
    }
  }

  private pressedRow(): Element | null {
    if (this.press === null) return null;
    const { checkbox, row } = this.press;
    if (row.contains(checkbox) && checkbox.getClientRects().length > 0) return row;
    this.clearPress();
    return null;
  }

  getSnapshotBeforeUpdate(): number | null {
    return this.pressedRow()?.getBoundingClientRect().top ?? null;
  }

  componentDidUpdate(
    _props: Readonly<{ children: ReactNode }>,
    _state: Readonly<object>,
    top: number | null
  ): void {
    if (top === null) return;
    const row = this.pressedRow();
    if (row !== null) moveTheBox(null, row.getBoundingClientRect().top - top);
  }

  private readonly setRoot = (node: HTMLDivElement | null): (() => void) | undefined => {
    if (node === null) return;
    const pointerDown = (event: PointerEvent): void => this.pointerDown(node, event);
    node.addEventListener("pointerdown", pointerDown, true);
    return () => {
      node.removeEventListener("pointerdown", pointerDown, true);
      this.clearPress();
    };
  };

  render(): ReactNode {
    return <div ref={this.setRoot}>{this.props.children}</div>;
  }
}

/**
 * The list's own box: as tall as every item, drawn or not, so the scrollbar measures the list
 * rather than the part of it on screen, and each drawn item sits at the place the window
 * measured for it.
 *
 * The box owns the window, which is why it is a component of its own rather than part of the
 * page. The window's state moves with every scroll event the page hears, and the page groups,
 * sorts and filters every listed session on each of its own renders; here a scroll re-renders
 * this box alone, and what the page worked out - `items`, `kept`, `keptAside` and `renderItem` -
 * is untouched by it.
 *
 * The box is a list, and each drawn item - a section's heading or a session's card - is one of its
 * items that says how many the whole list holds (`aria-setsize`) and its own place among them
 * (`aria-posinset`), so a screen reader hears the whole list and where it is in it rather than
 * the drawn items alone. A kept row it no longer holds is a hidden item, which it does not count.
 */
function WindowedList({
  items,
  kept,
  keptAside,
  renderItem,
}: {
  /** The page's list in the order it draws it, each item under the key it is drawn with. */
  items: readonly ListItem[];
  /** The items drawn wherever they have scrolled to (D1). */
  kept: ReadonlySet<string>;
  /** The kept rows the list no longer holds, which the page draws hidden. They ride after the
   *  drawn items in the one array: two arrays would be two slots, and a row moving between
   *  them would remount. */
  keptAside: readonly ReactNode[];
  /** A heading or a row, as the page draws it. */
  renderItem: (item: ListItem) => ReactNode;
}): ReactNode {
  const list = useListWindow(
    items.map((item) => item.key),
    kept
  );
  return (
    <RecipientPressAnchor>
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
    </RecipientPressAnchor>
  );
}

/** How long after the Agents page mounts the reads that place a row in its group may hold its
 *  list: a first screen has 2.5 s, and this leaves the rows' own draw the rest. A read that fails
 *  and is tried again twice, 500 ms apart, usually ends inside it, so on that path too each row is
 *  first drawn in the group the answer gives it. */
export const GROUPING_HOLD_MS = 2_000;

/** What puts a session in Needs you while either read that places a row in its group has not
 *  answered: nothing. */
const NO_NEEDS_YOU: NeedsYouBySession = new Map();

/** Whether `read`, one of the reads that place a row in its group, has its first fetch since the
 *  page mounted out, retries included: a fetch is running (`isFetching`), and the read has neither
 *  answered nor failed for good on this mount (`isFetchedAfterMount`). That fetch is the read's
 *  first load, or the refetch of an answer the cache kept from an earlier visit that an event or
 *  its age has made stale: the new answer can move a row out of the group the kept one gives it.
 *  A later fetch of a read that failed is also out, but TanStack keeps the count of that failure,
 *  so it is not a first fetch. A read the page does not ask, one whose kept answer is fresh, so
 *  that the mount fetches nothing, and one whose fetch the network has paused are not fetching,
 *  so they are not out either. */
function firstFetchOut(read: {
  readonly isFetchedAfterMount: boolean;
  readonly isFetching: boolean;
}): boolean {
  return read.isFetching && !read.isFetchedAfterMount;
}

/** What the page draws of each read that places a row in its group while its hold may still be
 *  on: the answer, and the fetch state the hold reads (`firstFetchOut`). */
const GROUPING_PROPS_IN_HOLD: ("data" | "isFetchedAfterMount" | "isFetching")[] = [
  "data",
  "isFetchedAfterMount",
  "isFetching",
];

/** What the page draws of each such read once its hold has ended: the answer alone. */
const GROUPING_PROPS_AFTER_HOLD: "data"[] = ["data"];

/**
 * Whether the list's first draw waits for the reads that place a row in its group, given whether
 * either of them has its first fetch since the mount out (`firstFetchOut`). A row drawn before
 * their answers is drawn in a group an answer can move it out of, and a press on it as it moves
 * reaches no row. A return to the page is no different: the refetch of an answer the cache kept
 * can move a row as far as a first answer can. So the list waits from the page's mount until no
 * such fetch is out - each read has answered, failed for good, had its fetch paused by the
 * network, or fetched nothing because its kept answer is fresh - or until `GROUPING_HOLD_MS` has
 * passed, whichever comes first. After that time the rows are drawn from what the cache holds - a
 * kept answer, or with none, as after a read that failed - and the answer can still move them
 * when it comes. Once the hold ends, it does not start again while the page stays mounted: a
 * later fetch, or a paused fetch that goes on, would put the loading state in place of rows that
 * hold the reader's draft, selection or focus. The timer starts at the mount, and is cleared when
 * the hold ends, so a grouping that answered in time causes no render when the time runs out.
 */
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

/**
 * The Agents page. Its groups, top to bottom, each on a line of its own: Header (the heading,
 * then one line of the description and Broadcasts, which wraps one item at a time), the
 * list's state (refilling, or a refresh that failed), Filter (`AgentFilterBar`), Selection
 * (`SelectionHeader`), the list (one `AgentRow` per session, in its sections, drawn in a window),
 * Foot (the sends, then the composer, `BroadcastComposer`) and the ended agents with replies.
 * Each lays out its own entries; the Foot sticks to the bottom of the screen. Which rows the
 * reader opened, and whose roles they opened past "+N", are the page's, since a row the window
 * stops drawing loses its own state.
 */
export function AgentsPage(): ReactNode {
  useDocumentTitle("Agents · Dispatch");
  const { agents, current, error, isError, isPending, refilling } = useAgentRows();
  // Which side of Tailwind's `md` the page is on, read once for the list rather than once per
  // row: it decides what each row's directory shows, and a list of two hundred rows is two
  // hundred listeners otherwise.
  const mdViewport = useMediaQuery(MD_VIEWPORT_QUERY);
  const sessions = useMemo(() => agents.map((agent) => agent.session_id), [agents]);
  const pods = useAgentPods(sessions);
  // The page reads the fetch state of the two reads that place a row in its group for its hold
  // alone (`firstFetchOut`), and TanStack draws a caller again whenever a property it has read
  // changes, for as long as it stays mounted. So once the hold has ended (`holdEnded`) the page
  // hears only of each read's answer, and a read asked again that answers what it holds draws it
  // no more.
  const holdEnded = useRef(false);
  const groupingProps = useCallback(
    () => (holdEnded.current ? GROUPING_PROPS_AFTER_HOLD : GROUPING_PROPS_IN_HOLD),
    []
  );
  // Each session's counts of the asks it wrote that the Inbox lists, and their issue keys
  // (`useSessionAskCounts`). The page reads the read's state as well as its data (`firstFetchOut`).
  const sessionCountsRead = useSessionAskCounts(groupingProps);
  const sessionCounts = sessionCountsRead.data;
  // The pins are the person's, not this browser's (INFRA-812): the Agents page reads them from
  // the viewer's agent state and writes them to Dispatch, so a pin made here is in the rail and
  // in the person's other browsers at once.
  const pinned = usePinnedAgents();
  const writePin = useAgentPinWrite();
  // The viewer's own state for each session, which the rows already read for their unread
  // badges: one query, one answer, and the replies they have not read are what put a session in
  // Needs you beside the asks that wait on them.
  const agentStateRead = useQuery({ ...userAgentStateQuery(), notifyOnChangeProps: groupingProps });
  const agentStates = agentStateRead.data ?? {};
  // Whether the grouping is the answered one. Until the session counts and the agent state have
  // each answered, no session is put in Needs you (`grouped`), and each group heading is drawn
  // without its count rather than with one taken from a read that has not come in (or whose first
  // read failed). Until then a machine's heading leaves out how many of its agents match, too. Every
  // pill of a row or of a machine is absent at zero, so none of them draws a number from such a read
  // either. The rows themselves wait for both reads while `useGroupingHold` holds them
  // (`groupingHeld`), so a row is first drawn in the group their answers put it in. A row drawn
  // before the grouping is answered is placed in Active, Idle or Quiet by its own activity.
  const groupingAnswered = sessionCounts !== undefined && agentStateRead.data !== undefined;
  const groupingHeld = useGroupingHold(
    firstFetchOut(sessionCountsRead) || firstFetchOut(agentStateRead)
  );
  // The hold ends once on a mount (`useGroupingHold`), so from the commit it ends in, the reads
  // tell the page of their answers alone (`groupingProps`).
  useEffect(() => {
    if (!groupingHeld) holdEnded.current = true;
  }, [groupingHeld]);
  // Count agent-turn asks independently: subtracting from open_asks would charge the reader's
  // questions to the agent. Snoozing defers the reader's work, not whose turn it is.
  const tallies = useMemo(() => sessionTallies(sessionCounts ?? []), [sessionCounts]);
  const needsYouBySession = tallies.waitingOnYou;
  const waitingOnAgentBySession = tallies.waitingOnAgent;
  const issueKeysBySession = tallies.issueKeys;
  // The grouping and the whole narrowing are the page's address, owned by `agent-search.ts`: the
  // grouping (`?by=`), the free-text query (`?q=`), the groups (`?group=`), the machines
  // (`?machine=`) and the roles (`?role=`), each absent until the reader picks something. A
  // machine's page links here with its own name in `?machine=`, which is this filter with that one
  // host ticked, and `/agents?role=<token>` is the page a `dispatch://role/<token>` reference
  // opens, which is that filter with one role ticked.
  const [filters, setFilters] = useAgentFilters();
  // The picked roles no live session carries, which the empty state names rather than letting
  // the reader read this list as every role there is: a role is here only while a session
  // holds it.
  const unheldRoles = filters.roles.filter(
    (role) => !agents.some((agent) => (agent.roles ?? []).includes(role))
  );
  const searchInputRef = useRef<HTMLInputElement>(null);
  // Selection is what the human ticked, not what the filters currently show: narrowing the
  // list after ticking a row must not quietly drop that row from the send. Every selected
  // session is named in the composer, so nothing is hidden either way.
  // The draft (message and mode), the selection and a restored request are page state, in one
  // owner (`useBroadcastComposition`). Restore draft, on a send the server refused, puts them
  // back; any message or selection here was started after Send cleared both, so Restore draft
  // refuses rather than replace it - the same test the queue uses to hold off opening a broadcast
  // while another is begun.
  const composition = useBroadcastComposition();
  const { draft, selected, setSelected } = composition;
  const delivery = compositionDelivery(composition, agents);
  const composing = draft.trim() !== "" || selected.size > 0;
  const queue = useBroadcastQueue(composing);
  const restoreRefusal = composing
    ? "Restore draft would replace the broadcast you have started. Send it, or clear its message and selection, first."
    : null;
  const showComposer = selected.size > 0 && agents.length > 0;
  // Whether the reader opened the composer's recipients past their "+N". The page holds it, not
  // the composer, which an empty agent list unmounts while the selection stands; a selection the
  // reader empties (a Send, Clear, the last chip's ✕) starts the next one closed.
  const [chosenOpen, setChosenOpen] = useState(false);
  if (selected.size === 0 && chosenOpen) setChosenOpen(false);
  // Not memoised: the grouping is a function of the clock, and is recomputed on every render of
  // this page. Every listed session is grouped, the ones the filters exclude included: their
  // rows stay mounted, hidden, like a collapsed section's. Needs you takes both reads: while either
  // has not answered, neither puts a session there, so no row is drawn there from half of what
  // places it.
  const grouped = groupingAnswered
    ? groupAgents(agents, pinned, needsYouBySession, agentStates, Date.now())
    : groupAgents(agents, pinned, NO_NEEDS_YOU, {}, Date.now());
  const words = searchWords(filters.search);
  const matches = (agent: Agent, group: AgentGroup) =>
    matchesFilters(agent, group, filters, words, issueKeysBySession.get(agent.session_id) ?? []);
  const byMachine = filters.grouping === "machine";
  const narrowed = isNarrowed(filters);
  const sections = byMachine ? machineSections(grouped, matches) : stateSections(grouped, matches);
  // The rows the filters match, in the order the page shows them - section by section. Select-all
  // ticks this set in order and the composer names the selection in tick order, so a set ordered
  // any other way (the registry's own, say) would name the recipients in an order the reader
  // never sees, and send them in it.
  const matching = sections.flatMap((section) => section.matching);
  /** The row a pin was made from while it held focus, and where that row stood among the rows the
   *  list drew, until the render that moves it. A pin no longer moves a row out of its group
   *  (D3), but it does move it within one - pinned rows come first - and React moves its node,
   *  which can drop focus to the document. Focus follows the row to where it lands, or to its
   *  section's heading when the row is hidden there, as `IssueBoard`'s `moveFocus` lands on a
   *  collapsed rail, so the next `j`/`k` go on from the reader's place rather than from the top
   *  (`useAgentsKeymap` steps from a heading too). The place is the one the row after it moves
   *  into, which takes the focus where the moved row's own control ends out of the reader's
   *  sight. Null while no pin is waiting. */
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
    // The write never rejects and answers only for the shell's migration (`useAgentPinWrite`).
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
  // On every load each state is open and each machine is closed, so that the list of machines
  // starts short; a fold the reader makes lasts while this page stays mounted. A search opens every
  // section, and by machine a filter does too, since that is how a reader finds a session they
  // cannot see: meanwhile the sections read `searchFolds`, reset to open each time a search
  // starts, and clearing the query hands them back to the reader's own state, untouched by the
  // search.
  const [folds, setFolds] = useState<SectionFolds>({});
  const searching = byMachine ? narrowed : words.length > 0;
  const [searchFolds, setSearchFolds] = useState<SectionFolds>({});
  const [wasSearching, setWasSearching] = useState(searching);
  if (searching !== wasSearching) {
    setWasSearching(searching);
    if (searching) setSearchFolds({});
  }
  const shown = searching ? searchFolds : folds;
  const isOpen = (section: ListSection) => shown[section.id] ?? (!byMachine || searching);
  const toggleSection = (section: ListSection) => {
    const open = !isOpen(section);
    const set = searching ? setSearchFolds : setFolds;
    set((current) => ({ ...current, [section.id]: open }));
  };
  const listRef = useRef<HTMLElement>(null);
  // Which rows are open, and which the reader has ever opened. The page holds both rather than
  // each row: the window draws every opened row wherever it has scrolled to (D1), and a row
  // that kept its own answer would have nothing to tell the window.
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
  /** The list item that holds keyboard focus, which the window draws however far it has scrolled:
   *  an item unmounted under the reader drops focus to the document body, which silently turns off
   *  every binding that acts on the row in hand (`keyboard.ts`). `focusedRow` is the last row that
   *  held it: it stays mounted when the focus goes to a heading, so closing its section hides it. */
  const [focusedItem, setFocusedItem] = useState<string | null>(null);
  const [focusedRow, setFocusedRow] = useState<string | null>(null);
  /** The item `j` or `k` last asked for, until the render that draws it puts focus there: a fresh
   *  object each ask, so the ask renders and the focus lands even when the item it names is the
   *  one `focusedItem` already holds - a focus inside that item named it, and a focus outside the
   *  list since left the name standing. */
  const [focusAsked, setFocusAsked] = useState<{ readonly key: string } | null>(null);
  // One list, keyed by session, with each section's heading as an item between the rows - the
  // Inbox's pattern (`Inbox.tsx`) - of which the window draws a part. A row that moves from one
  // section to another moves within the one parent, so React moves its node instead of remounting
  // it: nothing a row holds is ever handed from one instance to another. One flat array, not one
  // per section: each array in the children is a slot of its own, and a row changing slots would
  // remount.
  const drawnSections =
    byMachine && narrowed ? sections.filter(({ matching }) => matching.length > 0) : sections;
  const items: ListItem[] = drawnSections.flatMap((section) => [
    { key: `group:${section.id}`, kind: "heading" as const, section },
    ...(isOpen(section) ? section.matching : []).map((agent) => ({
      agent,
      key: agent.session_id,
      kind: "row" as const,
      section,
    })),
  ]);
  const kept = new Set(openedRows);
  for (const key of [focusedItem, focusedRow]) if (key !== null) kept.add(key);
  useAgentsKeymap(
    {
      focusItem: (key) => {
        setFocusedItem(key);
        setFocusAsked({ key });
      },
      items: items.map((item) => ({
        key: item.key,
        stop: item.kind === "row" || (byMachine && !isOpen(item.section)),
      })),
    },
    searchInputRef
  );
  // A layout effect, so the frame that paints the item the keys moved to already has focus on it.
  // The item is drawn because `kept` holds it, and it stays drawn because `focusedItem` does.
  useLayoutEffect(() => {
    if (focusAsked === null) return;
    const node = listItemNode(listRef.current, focusAsked.key);
    if (node !== null) {
      placeInView(closestMatching(node, AGENT_FOLD_SELECTOR) ?? node, { block: "nearest" });
    }
    node?.focus();
  }, [focusAsked]);
  // A layout effect, so the frame the move paints already has focus where the row went.
  // biome-ignore lint/correctness/useExhaustiveDependencies: `pinned` is the trigger, not a read
  useLayoutEffect(() => {
    const pin = focusAfterPin.current;
    if (pin === null) return;
    focusAfterPin.current = null;
    const { place, sessionID } = pin;
    const row = rowNode(listRef.current, sessionID);
    if (row === null) return;
    // A row the pin leaves hidden is in a collapsed section: it held focus, so the filters match
    // it, and a pin changes neither what they read nor which section the row is in.
    const target = row.hidden ? foldToggleOf(row) : row;
    // Only the focus the move took is the page's to give back: still on the row, now hidden, or
    // dropped to the document.
    const focused = document.activeElement;
    // The move can leave the focus on a control of the row itself, which the browser puts back
    // where the row now stands: measured in WebKit at 390x664, Unpin on the first of three
    // pinned agents left the focus on that row's Pin at 816 px in a 664 px window. A landing is
    // one the reader can see, and nothing scrolls to reach it, so the focus goes with no scroll
    // to the control standing where this one does in the row now at the moved row's place
    // (`controlsLikeRow`), else that row's first control. A control the reader can see whole
    // keeps the focus, so the page still follows the row wherever it stays in sight.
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
  const agentRow = (agent: Agent, section: ListSection, hidden: boolean) => (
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
      section={section.id}
      selected={selected.has(agent.session_id)}
      pod={pods.rows.get(agent.session_id)}
      unreadReplies={agentStates[agent.session_id]?.unread_replies ?? 0}
      waitingOnAgent={waitingOnAgentBySession.get(agent.session_id) ?? 0}
    />
  );
  // A row the reader has opened that the list no longer holds - its section is closed, or the
  // filters exclude it - stays mounted and hidden among the drawn items, in the same parent and
  // under the same key, so a fold and a filter discard no draft, as a scroll discards none. Its
  // item is the same element a drawn one is, so a row moving between the two is moved rather
  // than remounted, and hidden with its row, so it is no item a screen reader counts.
  const listed = new Set(items.map((item) => item.key));
  const keptAside = sections.flatMap((section) =>
    section.agents
      .filter((agent) => kept.has(agent.session_id) && !listed.has(agent.session_id))
      .map((agent) => (
        <li className="absolute inset-x-0" hidden key={agent.session_id}>
          {agentRow(agent, section, true)}
        </li>
      ))
  );
  // A heading or a row, which the windowed box draws at the place it measured for it.
  const renderItem = (item: ListItem) => {
    if (item.kind === "row") return agentRow(item.agent, item.section, false);
    const { heading, id, matching } = item.section;
    const fold = { expanded: isOpen(item.section), onToggle: () => toggleSection(item.section) };
    return heading.kind === "machine" ? (
      <MachineHeading
        {...fold}
        machine={heading.machine}
        matching={narrowed && groupingAnswered ? matching.length : undefined}
        needsYou={heading.needsYou}
        section={id}
      />
    ) : (
      <GroupHeading
        {...fold}
        agents={matching}
        counted={groupingAnswered}
        group={heading.group}
        selected={selected}
      />
    );
  };

  // The skeleton holds until a first read of the list settles (`useAgentRows`) and while the
  // reads that group its rows hold it (`groupingHeld`, from `useGroupingHold`): a poll that is out
  // keeps the page the last read settled, its header, its rows and its note of a failure.
  if (isPending || groupingHeld) return <LoadingSkeleton label="Loading agents" />;
  // A refresh that fails keeps the list it has: unmounting every row would throw away what each
  // holds - a draft, a send's refusal, an upload. With no rows there is nothing to keep. A list
  // that is refilling is no failure to report, and the page says so in its place.
  if (isError && agents.length === 0 && !refilling) {
    return <p className={dangerText}>Could not load agents: {error}</p>;
  }

  return (
    <section
      aria-label="Agents"
      onFocus={(event) => {
        setFocusedItem(listItemKey(event.target) ?? focusedItem);
        setFocusedRow(
          closestMatching(event.target, AGENT_ROW_SELECTOR)?.dataset.agentRow ?? focusedRow
        );
      }}
      ref={listRef}
    >
      <PageHeader title="Agents">
        <p className={`mt-1 flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
          <span>Live Envoy sessions and their Dispatch activity.</span>
          <Link className={`${linkText} ${linkHoverText}`} to="/agents/broadcasts">
            Broadcasts
          </Link>
        </p>
      </PageHeader>
      {refilling ? (
        <AgentListRefilling className={`mb-3 text-sm ${textSecondaryOnCanvas}`} />
      ) : isError ? (
        <p className={`mb-3 text-sm ${dangerText}`} role="alert">
          Could not refresh agents: {error}
        </p>
      ) : null}
      {pods.error === undefined ? null : (
        <p className={`mb-3 text-sm ${dangerText}`} data-testid="agent-pods-error" role="alert">
          Could not read the pods' state, use, spend and logs: {pods.error}
          {pods.rows.size === 0 ? "" : " The pod lines below are from an earlier read."}
        </p>
      )}
      {/* Only a current list says nobody is connected: one that failed or is refilling keeps
          the rows it had, and an empty one it had says nothing about now. */}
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
              // A role nothing live holds is not a role Dispatch can show as stopped: the
              // registry lists sessions, and a role is here only while a session carries it.
              // The words say so, rather than letting the reader read the list as every role
              // there is.
              message={
                unheldRoles.length > 0 && unheldRoles.length === filters.roles.length
                  ? `No live session holds ${unheldRoles.join(", ")}. Outside an issue, this list holds only the roles a live session carries; Dispatch keeps no list of every role.`
                  : "No agent matches these filters."
              }
            />
          ) : null}
          <KeptSelection within={AGENT_LIST_SELECTOR}>
            <WindowedList items={items} kept={kept} keptAside={keptAside} renderItem={renderItem} />
          </KeptSelection>
        </>
      )}
      {/* The sends sit outside the composer and outside the list, so a send's row outlives both:
          the composer goes at every press, and the list empties when no agent is connected. On a
          narrow or short screen only the composer sticks (the wrapper is `contents`), and the
          strip stays at the end of the list: the composer alone fills the screen's budget. */}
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
      {/* A session the list does not hold has ended only when the list is current. */}
      {current ? <EndedAgentsWithReplies live={agents} /> : null}
    </section>
  );
}
