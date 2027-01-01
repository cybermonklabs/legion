import type { Comment, CommentWithTrees, MyReplyRow } from "@legion/contracts";
import { Button, SegmentedControl } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  type Ref,
  type RefCallback,
  type RefObject,
  useCallback,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { issueQuery, myRepliesKey, userStateQuery } from "../../api/queries";
import { useFailedRead } from "../../api/query-client";
import { focusOwnStop, useFocusLossOwner } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { PANE_SCROLLER_SELECTOR } from "../../components/list-pane/ReadingView";
import { PinButton } from "../../components/PinButton";
import { stopUnlessPressed, useFocusHandOff } from "../../hooks/useFocusHandOff";
import { pageHairBorder, pagePaperBg } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { ComposerHeader } from "../conversation/ComposerHeader";
import { MentionComposer } from "../conversation/MentionComposer";
import { PaneFrame } from "../inbox/PaneDocument";
import type { ThreadTurn, TurnActions } from "../inbox/ThreadBody";
import { PaneCard } from "../inbox/ThreadPane";
import { writePin } from "../issue/pin-write";
import {
  type ConversationPinKind,
  conversationItemId,
  isPinnedConversation,
  stateForIssue,
} from "../issue/pins";
import { TurnSuggestion } from "../margin/SuggestionDiff";
import { SuggestionDocumentLink, SuggestionSentence } from "../margin/SuggestionSentence";
import {
  type CommentAction,
  type CommentActionFailure,
  type PendingAction,
  useCommentActionQueue,
  useOfferedActions,
} from "../margin/useCommentActionQueue";
import { commentQuery } from "../refs/reference-target";
import { useCardReadHold } from "../writes/read-hold";
import { DISCARD_LABEL } from "../writes/write-words";
import { MESSAGE_WORDS } from "./message-words";
import { NewMessageThread } from "./NewMessageThread";

const ACTION_BUTTONS: Record<
  CommentAction,
  { readonly "aria-label"?: string; readonly children: string }
> = {
  accept: { "aria-label": "Accept suggestion", children: "Accept" },
  reject: { "aria-label": "Reject suggestion", children: "Reject" },
  reopen: { children: "Reopen" },
  resolve: { children: "Resolve" },
};

const NO_ACTIONS: readonly CommentAction[] = [];

const RETRY_NAMES: Record<CommentAction, string> = {
  accept: "Retry accepting the suggestion",
  reject: "Retry rejecting the suggestion",
  reopen: "Retry reopening the thread",
  resolve: "Retry resolving the thread",
};

function usePin(issueKey: string, pinId: string | undefined): readonly [boolean, () => void] {
  const queryClient = useQueryClient();
  const dismissed = stateForIssue(useQuery(userStateQuery()).data, issueKey).dismissed;
  const pinned = pinId !== undefined && isPinnedConversation(dismissed ?? [], pinId);
  const toggle = useCallback(() => {
    if (pinId === undefined) return;
    writePin(queryClient, issueKey, (now) => ({
      id: pinId,
      op: isPinnedConversation(now, pinId) ? "unpin" : "pin",
    }));
  }, [issueKey, pinId, queryClient]);
  return [pinned, toggle];
}

function CardPin({
  onPin,
  pinned,
}: {
  readonly onPin: () => void;
  readonly pinned: boolean;
}): ReactNode {
  return <PinButton inCard label={pinned ? "Unpin" : "Pin"} onClick={onPin} pinned={pinned} />;
}

export function ConversationPin({
  id,
  issueKey,
  kind,
  onMenuPress,
}: {
  readonly id: string;
  readonly issueKey: string;
  readonly kind: ConversationPinKind;
  readonly onMenuPress?: (() => void) | undefined;
}): ReactNode {
  const [pinned, togglePin] = usePin(issueKey, conversationItemId(kind, id));
  const readHeld = useCardReadHold();
  const toggle = () => {
    if (!readHeld()) togglePin();
  };
  if (onMenuPress === undefined) return <CardPin onPin={toggle} pinned={pinned} />;
  return (
    // biome-ignore lint/plugin/native-control: a row of the card head's More menu, drawn as its other rows are; the design MenuItem stands only in the design Menu
    <button
      className="rounded-md px-2 py-1 text-left hover:underline"
      onClick={() => {
        toggle();
        onMenuPress();
      }}
      role="menuitem"
      type="button"
    >
      {pinned ? "Unpin" : "Pin"}
    </button>
  );
}

function RefusedAct({
  failure,
  noteRef,
  onDiscard,
  onRetry,
}: {
  readonly failure: CommentActionFailure;
  readonly noteRef: Ref<HTMLSpanElement>;
  readonly onDiscard: (discard: HTMLElement) => void;
  readonly onRetry: () => void;
}): ReactNode {
  return (
    <span
      // biome-ignore lint/plugin/literal-style: a refused act's note lies over the first words of its turn, never in flow, so nothing moves with it; z-10 keeps it over those words and under the head's notes (z-20) and its More menu (z-30)
      className={`absolute top-full right-0 z-10 flex w-max max-w-64 flex-wrap items-center gap-x-2 rounded-md border px-2 py-1 md:max-w-96 ${pageHairBorder} ${pagePaperBg}`}
      data-inbox-turn-refusal=""
      ref={noteRef}
    >
      <span className={`text-xs wrap-anywhere ${dangerText}`} role="alert">
        {failure.message}
      </span>
      {failure.retryable ? (
        <Button
          aria-label={RETRY_NAMES[failure.kind]}
          onClick={(event) => {
            armHeldClick(event);
            onRetry();
          }}
          variant="link"
        >
          Retry
        </Button>
      ) : null}
      <Button onClick={(event) => onDiscard(event.currentTarget)} variant="link">
        {DISCARD_LABEL}
      </Button>
    </span>
  );
}

interface OpenedThread {
  readonly closed: boolean;
  readonly failure: CommentActionFailure | undefined;
  readonly pending: PendingAction | undefined;
  readonly sentenceId: string;
  readonly unread: boolean;
}

const turnAround = (box: HTMLElement | null) =>
  box?.closest<HTMLElement>("[data-inbox-thread-turn]");

function ThreadActs({
  box,
  controlLeft,
  failure,
  onAct,
  onDiscard,
  onRetry,
  pending,
  refusalShown,
  root,
  sentenceId,
  unread,
}: Omit<OpenedThread, "closed"> & {
  readonly box: RefObject<HTMLElement | null>;
  readonly controlLeft: RefCallback<HTMLElement>;
  readonly onAct: (kind: CommentAction) => void;
  readonly onDiscard: () => void;
  readonly onRetry: () => void;
  readonly refusalShown: boolean;
  readonly root: Comment;
}): ReactNode {
  const offer = useOfferedActions(root, failure, pending);
  const actions = unread ? NO_ACTIONS : offer.actions;
  const decisions = useRef<HTMLSpanElement>(null);
  useFocusLossOwner(decisions, () => {
    const turn = turnAround(box.current);
    if (turn == null) return false;
    focusOwnStop(turn);
    return document.activeElement === turn;
  });
  const button = (kind: CommentAction) => (
    <Button
      {...ACTION_BUTTONS[kind]}
      aria-describedby={kind === "accept" && offer.sentence !== undefined ? sentenceId : undefined}
      data-thread-act={kind}
      key={kind}
      onClick={(event) => {
        armHeldClick(event);
        onAct(kind);
      }}
      pending={pending !== undefined}
      ref={controlLeft}
      variant="link"
    />
  );
  return (
    <>
      {actions.includes("reject") ? (
        <span className="flex items-center gap-3" ref={decisions}>
          {actions.includes("accept") ? (
            button("accept")
          ) : (
            <span aria-hidden="true" data-accept-place="" style={{ visibility: "hidden" }}>
              <Button variant="link">{ACTION_BUTTONS.accept.children}</Button>
            </span>
          )}
          {button("reject")}
        </span>
      ) : (
        actions.map(button)
      )}
      {offer.failure === undefined || !refusalShown ? null : (
        <RefusedAct
          failure={offer.failure}
          noteRef={controlLeft}
          onDiscard={(discard) => {
            const act = (named: string) => box.current?.querySelector<HTMLElement>(named);
            const own = act(`[data-thread-act="${failure?.kind}"]`);
            const turn = failure?.kind === "accept" ? turnAround(box.current) : undefined;
            if (own == null && turn != null) focusOwnStop(turn);
            else {
              (
                own ??
                act("[data-thread-act]") ??
                discard.closest<HTMLElement>(PANE_SCROLLER_SELECTOR)
              )?.focus();
            }
            onDiscard();
          }}
          onRetry={onRetry}
        />
      )}
    </>
  );
}

function OpenedSuggestion({
  closed,
  comment,
  failure,
  issueKey,
  pending,
  sentenceId,
  unread,
}: OpenedThread & { readonly comment: CommentWithTrees; readonly issueKey: string }): ReactNode {
  const { actions, sentence } = useOfferedActions(comment, failure, pending);
  if (closed || unread || comment.suggestion === null) return <TurnSuggestion comment={comment} />;
  if (sentence !== undefined) {
    return (
      <div className="mt-2" data-inbox-thread-suggestion="">
        <SuggestionSentence id={sentenceId} sentence={sentence} suggestion={comment.suggestion} />
      </div>
    );
  }
  return (
    <>
      <TurnSuggestion comment={comment} />
      {actions.includes("reject") && !actions.includes("accept") ? (
        <div className="mt-2 empty:hidden">
          <SuggestionDocumentLink comment={comment} owner={{ key: issueKey, kind: "issue" }} />
        </div>
      ) : null}
    </>
  );
}

export function useThreadActions(
  issueKey: string,
  thread: MyReplyRow | undefined
): TurnActions | undefined {
  const queryClient = useQueryClient();
  const id = thread?.kind === "comment" ? thread.thread_id : undefined;
  const pinKind =
    thread?.kind === "comment" || thread?.kind === "message" ? thread.kind : undefined;
  const pinId =
    pinKind === undefined || thread === undefined
      ? undefined
      : conversationItemId(pinKind, thread.thread_id);
  const [pinned, togglePin] = usePin(issueKey, pinId);
  const read = useQuery({ ...commentQuery(id), enabled: false });
  const issue = useQuery({ ...issueQuery(issueKey), enabled: false });
  const unread = useFailedRead(commentQuery(id).queryKey) !== undefined;
  const closed = issue.data !== undefined && issue.data.closed_at !== null;
  const root = read.data?.comment;
  const reread = async (acted: string) => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ["comments", issueKey] }),
      queryClient.invalidateQueries({ queryKey: commentQuery(acted).queryKey }),
      queryClient.invalidateQueries({ queryKey: myRepliesKey }),
    ]);
  };
  const queue = useCommentActionQueue({
    comments: root === undefined ? undefined : [root],
    issue: issueKey,
    onError: (_error, { id: refused }) => void reread(refused),
    onSuccess: ({ id: done }) => reread(done),
  });
  const latest = useRef(queue);
  useLayoutEffect(() => {
    latest.current = queue;
  });
  const box = useRef<HTMLSpanElement>(null);
  const controlLeft = useFocusHandOff((left) => stopUnlessPressed(left, turnAround(box.current)));
  const sentenceId = useId();
  const pending = root === undefined ? undefined : queue.pendingActions.get(root.id);
  const failure = root === undefined ? undefined : queue.actionFailures.get(root.id);
  const [discarded, setDiscarded] = useState<CommentActionFailure>();
  const opened = useMemo(
    () => ({ closed, failure, pending, sentenceId, unread }),
    [closed, failure, pending, sentenceId, unread]
  );
  const acts = useCallback(
    (turn: ThreadTurn): ReactNode => {
      if (pinId === undefined || turn.id !== thread?.thread_id) return null;
      return (
        <span className="contents" ref={box}>
          <CardPin onPin={togglePin} pinned={pinned} />
          {root === undefined || opened.closed || turn.id !== root.id ? null : (
            <ThreadActs
              {...opened}
              box={box}
              controlLeft={controlLeft}
              key={root.id}
              onAct={(kind) => latest.current.mutateItem({ id: root.id, kind })}
              onDiscard={() => setDiscarded(opened.failure)}
              onRetry={() => latest.current.retryItem()}
              refusalShown={opened.failure !== discarded}
              root={root}
            />
          )}
        </span>
      );
    },
    [controlLeft, discarded, opened, pinId, pinned, root, thread?.thread_id, togglePin]
  );
  const suggestion = useCallback(
    (comment: CommentWithTrees): ReactNode => (
      <OpenedSuggestion {...opened} comment={comment} issueKey={issueKey} key={comment.id} />
    ),
    [issueKey, opened]
  );
  const actions = useMemo(() => ({ acts, suggestion }), [acts, suggestion]);
  return pinId === undefined ? undefined : actions;
}

export function NewThreadPane({
  issueKey,
  onClose,
  onSent,
}: {
  readonly issueKey: string;
  readonly onClose: () => void;
  readonly onSent: (threadId: string | undefined) => void;
}): ReactNode {
  const queryClient = useQueryClient();
  const issue = useQuery({ ...issueQuery(issueKey), enabled: false });
  const owner = useMemo(() => ({ issueKey, kind: "issue" as const }), [issueKey]);
  const mutationKey = useMemo(() => ["threads-new", issueKey], [issueKey]);
  const [kind, setKind] = useState<"comment" | "message">("comment");
  const [messageOpened, setMessageOpened] = useState(false);
  const closeComment = useRef<() => void>(null);
  return (
    <PaneFrame label="New thread">
      <PaneCard>
        <div className="flex min-w-0 flex-col gap-3 p-4" data-issue-threads-new="">
          <ComposerHeader
            heading
            onClose={() => (kind === "comment" ? (closeComment.current ?? onClose) : onClose)()}
            title="New thread"
          />
          <SegmentedControl
            label="Kind of thread"
            onChange={(next) => {
              setKind(next);
              if (next === "message") setMessageOpened(true);
            }}
            parts={[
              { label: MESSAGE_WORDS.comment, value: "comment" },
              { label: MESSAGE_WORDS.message, value: "message" },
            ]}
            size="compact"
            value={kind}
          />
          {messageOpened ? (
            <div hidden={kind !== "message"}>
              <NewMessageThread
                issueKey={issueKey}
                onSent={(message) => {
                  void queryClient.invalidateQueries({ queryKey: myRepliesKey });
                  onSent(message.id);
                }}
              />
            </div>
          ) : null}
          <div hidden={kind !== "comment"}>
            <MentionComposer
              autoFocus
              box="conversation-composer"
              closeAsk={closeComment}
              closed={issue.data !== undefined && issue.data.closed_at !== null}
              mutationKey={mutationKey}
              onClose={onClose}
              onSent={(answer) => {
                void queryClient.invalidateQueries({ queryKey: ["comments", issueKey] });
                void queryClient.invalidateQueries({ queryKey: myRepliesKey });
                onSent(sentId(answer));
              }}
              owner={owner}
              replyTo={null}
              standing
            />
          </div>
        </div>
      </PaneCard>
    </PaneFrame>
  );
}

function sentId(answer: unknown): string | undefined {
  if (typeof answer !== "object" || answer === null || !("id" in answer)) return undefined;
  return typeof answer.id === "string" ? answer.id : undefined;
}
