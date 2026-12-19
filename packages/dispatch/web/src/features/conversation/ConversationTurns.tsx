import type { MutationKey } from "@tanstack/react-query";
import { memo, type ReactNode, useEffect, useMemo } from "react";

import type { Artifact } from "../../api/types";
import { AskCard } from "../inbox/AskCard";
import type { CommentAction, CommentActionFailure } from "../margin/useCommentActionQueue";
import type { DwellRef } from "../shell/useDwell";
import {
  CommentTurn,
  MessageTurn,
  type QuoteReply,
  TargetedMessageTurn,
  TurnPin,
  UnreadMark,
} from "./ConversationCards";
import type { ReplyTarget } from "./composer-model";
import { askTurnThread, type Conversation, sameConversation } from "./conversation-model";
import { HandoffTurn } from "./HandoffTurn";
import { FIRST_CARDS, HeldUntilNear, type NearCards } from "./near-cards";
import { useDrawnCount } from "./use-drawn-count";

/** What a card's controls do, each the tab's own move as its latest render defines it. The tab
 *  hands every card one object that never changes (`ConversationTurn`), so a render of the tab
 *  draws no card again for a control's sake. */
export interface ConversationActions {
  readonly commentAction: (id: string, kind: CommentAction) => void;
  readonly openPhoneThread: (rootId: string) => void;
  /** A comment's Reply on a phone, which answers in its thread (`usePhoneThread`'s `beginReply`). */
  readonly phoneReply: (target: ReplyTarget) => boolean;
  readonly pin: (id: string) => void;
  /** A Quote reply on a message's words, which answers in the docked composer. */
  readonly quote: QuoteReply;
  /** A Reply that answers in the docked composer. */
  readonly reply: (target: ReplyTarget) => boolean;
  readonly retryCommentAction: () => void;
  readonly setEditing: (rootId: string, id: string | undefined) => void;
  readonly setThreadOpen: (rootId: string, open: boolean) => void;
}

/** What every card of the tab draws from alike, memoized on its own values. Where a card's
 *  composer's draft lives - the issue, the tab's send name, the phone layout that moves a
 *  comment's reply into its thread - is handed each card on its own (`ConversationTurnProps`), so
 *  none of this decides it. Each value changes only by the reader's own act or the issue's: a
 *  send, the issue closing, its artifacts changing, another person signing in (which mounts the
 *  shell afresh). The rows of the parties the tab's deliveries are aimed at, whose read settles
 *  after the tab mounts, are no value here but the tab's store's (`tab-values.ts`), with the
 *  reader's unread boundary, so a change of either draws again only the parts that read it
 *  (`useTabAgents`, `useUnread`), not every card. */
export interface TurnShared {
  readonly actions: ConversationActions;
  /** The docked composer, or one beneath its send name, has a send out: every Reply holds. */
  readonly composerSending: boolean;
  readonly isClosed: boolean;
  readonly issueArtifacts: ReadonlyMap<string, Artifact>;
  readonly viewerLogin: string;
}

export interface ConversationTurnProps {
  readonly item: Conversation;
  readonly current: boolean;
  readonly currentReplyId: string | undefined;
  readonly isPhoneViewport: boolean;
  readonly issueKey: string;
  readonly pinned: boolean;
  /** The read mark's ref, which only the newest card carries. */
  readonly register: DwellRef | undefined;
  /** The tab's send name, beneath which a comment's card names its own reply's send. */
  readonly sendKey: MutationKey;
  readonly shared: TurnShared;
  /** A comment's own: its decision's refusal, whether the docked composer answers it, the comment
   *  whose editor is open in its thread, whether its thread is open inline and whether a decision
   *  on it is out. Every other card is handed none, so their changes draw only the comment's. */
  readonly actionFailure: CommentActionFailure | undefined;
  readonly editingCommentId: string | undefined;
  readonly expanded: boolean;
  readonly hideReplyComposer: boolean;
  readonly pendingAction: boolean;
  /** An ask's own: when the asks read last answered, which seeds its card's thread. */
  readonly asksUpdatedAt: number;
}

/** Whether a card drawn from `next` draws what one drawn from `previous` did: every prop the same
 *  value, and the conversation the same records (`sameConversation`). */
function sameTurn(previous: ConversationTurnProps, next: ConversationTurnProps): boolean {
  return (Object.keys(next) as (keyof ConversationTurnProps)[]).every((key) =>
    key === "item"
      ? sameConversation(previous.item, next.item)
      : Object.is(previous[key], next[key])
  );
}

/**
 * One card of the list, drawn again only when what it draws changes (`sameTurn`): its
 * conversation's records, its own place in the tab's state, or what every card shares. The tab
 * renders on every keystroke of the docked composer and every read that answers, the list on
 * every step of its draw (`DrawnTurns`), and the largest issue holds a thousand cards: a card
 * drawn on each of those renders would cost the page the square of the list.
 */
const ConversationTurn = memo(function ConversationTurn({
  actionFailure,
  asksUpdatedAt,
  current,
  currentReplyId,
  editingCommentId,
  expanded,
  hideReplyComposer,
  isPhoneViewport,
  issueKey,
  item,
  pendingAction,
  pinned,
  register,
  sendKey,
  shared,
}: ConversationTurnProps): ReactNode {
  const { actions, composerSending, isClosed } = shared;
  if (item.kind === "targeted-message") {
    return (
      <TargetedMessageTurn
        current={current}
        currentReplyId={currentReplyId}
        issueKey={issueKey}
        item={item}
        onQuoteReply={composerSending ? undefined : actions.quote}
        onReply={actions.reply}
        register={register}
        replyDisabled={composerSending}
      />
    );
  }
  if (item.kind === "message") {
    return (
      <MessageTurn
        issueKey={issueKey}
        current={current}
        currentReplyId={currentReplyId}
        item={item}
        onPin={() => actions.pin(item.id)}
        onQuoteReply={composerSending ? undefined : actions.quote}
        onReply={actions.reply}
        pinned={pinned}
        register={register}
        replyDisabled={composerSending}
      />
    );
  }
  if (item.kind === "handoff") {
    return (
      <HandoffTurn
        current={current}
        item={item}
        onPin={() => actions.pin(item.id)}
        pinned={pinned}
        register={register}
      />
    );
  }
  if (item.kind === "comment") {
    return (
      <CommentTurn
        actionFailure={actionFailure}
        hideReplyComposer={hideReplyComposer}
        issueArtifacts={shared.issueArtifacts}
        isPhone={isPhoneViewport}
        onPhoneThreadToggle={() => actions.openPhoneThread(item.root.id)}
        onAction={actions.commentAction}
        current={current}
        currentReplyId={currentReplyId}
        editingCommentId={editingCommentId}
        expanded={expanded}
        onEditingChange={(id) => actions.setEditing(item.root.id, id)}
        onRetryAction={actions.retryCommentAction}
        pendingAction={pendingAction}
        isClosed={isClosed}
        issueKey={issueKey}
        item={item}
        onPin={() => actions.pin(item.id)}
        onReply={isPhoneViewport ? actions.phoneReply : actions.reply}
        pinned={pinned}
        register={register}
        replyDisabled={composerSending}
        sendKey={sendKey}
        setExpanded={(open) => actions.setThreadOpen(item.root.id, open)}
        viewerLogin={shared.viewerLogin}
      />
    );
  }
  return (
    <li
      aria-current={current ? "true" : undefined}
      className="my-2 flex gap-3"
      data-turn={item.id}
      ref={register}
    >
      <div className="min-w-0 flex-1">
        {/* The wrapper takes the card's own top margin, which an urgent ask carries for its
            notch, so the corner mark sits on the card's edge either way. */}
        <div className="relative">
          <UnreadMark at={item.at} corner />
          {/* The margin shows this same open ask beside the document, so a full two-row
              composer here is the question, its options and its answer controls twice on one
              screen. The list is the record: it carries the compact density, whose options
              answer in one click and whose note field stays behind its own disclosure. The
              row's own thread seeds the card, so a page of asks makes no per-ask thread
              request. */}
          <AskCard
            ask={item.ask}
            currentReplyId={currentReplyId}
            initialThread={askTurnThread(item.ask)}
            initialThreadUpdatedAt={asksUpdatedAt}
            markRead
            thread="collapsed"
            variant="compact"
          />
        </div>
      </div>
      <TurnPin onPin={() => actions.pin(item.id)} pinned={pinned} />
    </li>
  );
}, sameTurn);

/**
 * The cards of the list drawn so far: the first of `shown`, more in each task after
 * (`useDrawnCount`), from the first again on another `resetKey` (another issue or filter), each
 * held until it comes near the screen (`HeldUntilNear`). A card drawn stays drawn while `shown`
 * holds it and the `resetKey` stands, whatever is listed above it. The steps are this component's
 * own state, so a step draws this list alone and not the tab around it: the tab's commit measures
 * the reader's place (`ViewportAnchor`, whose `enabled` reads the page's style to find what
 * scrolls) and draws the docked composer again, which on the largest issue would cost each step
 * tens of milliseconds at 390 px. A step only adds cards below the ones drawn, so it moves nothing
 * above the reader, which is all a commit of the tab measures for. `turnProps` gives each card's
 * props as the tab's latest render defines them. The tab waits for the card a link names to be on
 * the page, so this tells it whether that card (`focusId`) is drawn (`onFocusDrawn`) each time
 * that changes, and the tab renders for it then alone.
 *
 * The steps past the list's first cards (`FIRST_CARDS`) wait to draw until `namesAnswered`: the
 * first answer of the states of the names the tab's early reads name for the shown cards - each
 * byline's, those the far cards' texts draw and those the deliveries are aimed at - and of the
 * issue's stored roles where a far card's text names a role (`conversationScope`,
 * `useScopeAnswered`); a read that fails ends the wait as an answer does. Those cards hold their
 * reads as they are drawn, and a held card reads the names it draws once, as it is drawn, and
 * follows no answer after (`useAgentRegistry`): drawn before the answer, a far card would show its
 * sessions `unknown` until the reader scrolled to it. The cards waiting are off the screen, and
 * the wait is for the answer of reads the page sends with its first draw, so it adds no read and
 * no wave. The wait is here rather than in each held card, which would have to follow the answer
 * until its own names came: every held reader of a thousand cards would then watch the registry,
 * and the answer would draw each card drawn before it again, all in the one task it lands in. A
 * browser that reports no intersections holds no card (`NearCards.watches`), so its list waits
 * for nothing.
 */
export function DrawnTurns({
  cards,
  focusId,
  namesAnswered,
  onFocusDrawn,
  resetKey,
  shown,
  turnProps,
}: {
  cards: NearCards;
  focusId: string | undefined;
  /** Whether the names the shown cards draw have had their first answer (`useScopeAnswered`). */
  namesAnswered: boolean;
  onFocusDrawn: (id: string | undefined) => void;
  resetKey: string;
  shown: readonly Conversation[];
  turnProps: (item: Conversation) => ConversationTurnProps;
}): ReactNode {
  const drawnCount = useDrawnCount(
    shown,
    resetKey,
    cards.watches && !namesAnswered ? FIRST_CARDS : shown.length
  );
  const focusAt = focusId === undefined ? -1 : shown.findIndex((item) => item.id === focusId);
  const focusDrawn = focusAt >= 0 && focusAt < drawnCount;
  useEffect(() => {
    onFocusDrawn(focusDrawn ? focusId : undefined);
  }, [focusDrawn, focusId, onFocusDrawn]);
  // Each card's element, kept for as long as the tab's render that defined `turnProps` and
  // `shown` stands: a step draws the elements of the cards it adds and hands React the very
  // element it drew every other card with, which React goes past without drawing its wrapper or
  // comparing its props, so a step allocates for its own cards alone. A render of the tab hands
  // a new `turnProps`, and every card's element is drawn anew from it.
  const elements = useMemo(() => new Map<string, ReactNode>(), [cards, shown, turnProps]);
  return shown.slice(0, drawnCount).map((item, index) => {
    const kept = elements.get(item.id);
    if (kept !== undefined) return kept;
    const element = (
      <HeldUntilNear cards={cards} first={index < FIRST_CARDS} id={item.id} key={item.id}>
        <ConversationTurn {...turnProps(item)} />
      </HeldUntilNear>
    );
    elements.set(item.id, element);
    return element;
  });
}
