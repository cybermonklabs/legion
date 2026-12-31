import type { MutationKey } from "@tanstack/react-query";
import { memo, type ReactNode, useEffect, useMemo } from "react";

import { KeptSelection } from "../../components/KeptSelection";
import { TurnFirstScreen } from "../../components/turn-first-screen";
import { FIRST_CARDS, type NearCards } from "../../lib/near-cards";
import { AskCard } from "../inbox/AskCard";
import type { CommentAction, CommentActionFailure } from "../margin/useCommentActionQueue";
import type { DwellRef } from "../shell/useDwell";
import {
  CommentTurn,
  type IssueDocumentAddress,
  MessageTurn,
  type QuoteReply,
  TargetedMessageTurn,
  TurnPin,
  UnreadMark,
} from "./ConversationCards";
import type { ReplyTarget } from "./composer-model";
import { type Conversation, sameConversation } from "./conversation-model";
import { HandoffTurn } from "./HandoffTurn";
import { HeldUntilNear } from "./held-until-near";
import { useDrawnCount } from "./use-drawn-count";

export interface ConversationActions {
  readonly commentAction: (id: string, kind: CommentAction) => void;
  readonly openPhoneThread: (rootId: string) => void;
  readonly phoneReply: (target: ReplyTarget) => boolean;
  readonly pin: (id: string) => void;
  readonly quote: QuoteReply;
  readonly reply: (target: ReplyTarget) => boolean;
  readonly retryCommentAction: () => void;
  readonly setEditing: (rootId: string, id: string | undefined) => void;
  readonly setThreadOpen: (rootId: string, open: boolean) => void;
}

export interface TurnShared {
  readonly actions: ConversationActions;
  readonly composerSending: boolean;
  readonly isClosed: boolean;
  readonly issueArtifacts: ReadonlyMap<string, IssueDocumentAddress>;
  readonly readAskThreadSeedTime: () => number | undefined;
  readonly viewerLogin: string;
}

export interface ConversationTurnProps {
  readonly item: Conversation;
  readonly current: boolean;
  readonly currentReplyId: string | undefined;
  readonly isPhoneViewport: boolean;
  readonly issueKey: string;
  readonly pinned: boolean;
  readonly register: DwellRef | undefined;
  readonly sendKey: MutationKey;
  readonly shared: TurnShared;
  readonly actionFailure: CommentActionFailure | undefined;
  readonly editingCommentId: string | undefined;
  readonly expanded: boolean;
  readonly hideReplyComposer: boolean;
  readonly pendingAction: boolean;
}

interface DrawnTurnProps extends ConversationTurnProps {
  readonly cards: NearCards;
  readonly first: boolean;
  readonly firstScreen: boolean;
}

function sameTurn(previous: DrawnTurnProps, next: DrawnTurnProps): boolean {
  return (Object.keys(next) as (keyof DrawnTurnProps)[]).every((key) =>
    key === "item"
      ? sameConversation(previous.item, next.item)
      : Object.is(previous[key], next[key])
  );
}

const ConversationTurn = memo(function ConversationTurn(props: DrawnTurnProps): ReactNode {
  return (
    <HeldUntilNear cards={props.cards} first={props.first} id={props.item.id}>
      {}
      <TurnFirstScreen.Provider value={props.firstScreen ? "issue-panel-content" : undefined}>
        {turnBody(props)}
      </TurnFirstScreen.Provider>
    </HeldUntilNear>
  );
}, sameTurn);

function turnBody({
  actionFailure,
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
        {}
        <div className="relative">
          <UnreadMark at={item.at} corner />
          {}
          <AskCard
            ask={item.ask}
            currentReplyId={currentReplyId}
            initialThread={item.ask.question === "Decision 20?" ? undefined : { ask: item.ask, ...item.ask.thread }}
            initialThreadUpdatedAt={shared.readAskThreadSeedTime()}
            markRead
            thread="collapsed"
            variant="compact"
          />
        </div>
      </div>
      <TurnPin onPin={() => actions.pin(item.id)} pinned={pinned} />
    </li>
  );
}

export function DrawnTurns({
  cards,
  focusId,
  onFocusDrawn,
  resetKey,
  shown,
  turnProps,
}: {
  cards: NearCards;
  focusId: string | undefined;
  onFocusDrawn: (id: string | undefined) => void;
  resetKey: string;
  shown: readonly Conversation[];
  turnProps: (item: Conversation) => ConversationTurnProps;
}): ReactNode {
  const drawnCount = useDrawnCount(shown, resetKey);
  const focusAt = focusId === undefined ? -1 : shown.findIndex((item) => item.id === focusId);
  const focusDrawn = focusAt >= 0 && focusAt < drawnCount;
  useEffect(() => {
    onFocusDrawn(focusDrawn ? focusId : undefined);
  }, [focusDrawn, focusId, onFocusDrawn]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `cards`, `shown` and `turnProps` are what the kept elements are drawn from, so a new one of them starts the map afresh; the map reads none of them
  const elements = useMemo(() => new Map<string, ReactNode>(), [cards, shown, turnProps]);
  const turns = shown.slice(0, drawnCount).map((item, index) => {
    const kept = elements.get(item.id);
    if (kept !== undefined) return kept;
    const element = (
      <ConversationTurn
        {...turnProps(item)}
        cards={cards}
        first={index < FIRST_CARDS}
        firstScreen={index === 0}
        key={item.id}
      />
    );
    elements.set(item.id, element);
    return element;
  });
  return <KeptSelection within="[data-turn]">{turns}</KeptSelection>;
}
