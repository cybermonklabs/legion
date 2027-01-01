import type { Comment, MyReplyRow } from "@legion/contracts";
import { Button, SegmentedControl } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type MouseEvent,
  type ReactNode,
  type Ref,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useReadState } from "../../api/page-error";
import { issueQuery, myRepliesKey, userStateQuery } from "../../api/queries";
import { actNotReadBack, noteAct } from "../../api/query-client";
import { armHeldClick } from "../../components/held-press";
import { PANE_SCROLLER_SELECTOR } from "../../components/list-pane/ReadingView";
import { PinButton } from "../../components/PinButton";
import { stopUnlessPressed, useFocusHandOff } from "../../hooks/useFocusHandOff";
import { pageHairBorder, pagePaperBg } from "../../theme/classes";
import { dangerText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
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
import {
  ACTING_WORDS,
  alreadyDecided,
  type CommentAction,
  type CommentActionFailure,
  offeredActions,
  useCommentActionQueue,
} from "../margin/useCommentActionQueue";
import { commentQuery } from "../refs/reference-target";
import { endedWithoutVerdict } from "../writes/keyed-write";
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

const ACTING_BUTTONS: typeof ACTION_BUTTONS = {
  accept: { "aria-label": "Accepting suggestion…", children: ACTING_WORDS.accept },
  reject: { "aria-label": "Rejecting suggestion…", children: ACTING_WORDS.reject },
  reopen: { children: ACTING_WORDS.reopen },
  resolve: { children: ACTING_WORDS.resolve },
};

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
          data-acts-at-once=""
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
  const readKey = commentQuery(id).queryKey;
  useReadState(readKey);
  const acted = actNotReadBack(queryClient, readKey);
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
    onError: (error, { id: refused }) => {
      if (alreadyDecided(error) || endedWithoutVerdict(error)) {
        noteAct(queryClient, commentQuery(refused).queryKey);
      }
      void reread(refused);
    },
    onSuccess: ({ id: done }) => {
      noteAct(queryClient, commentQuery(done).queryKey);
      return reread(done);
    },
  });
  const latest = useRef(queue);
  useLayoutEffect(() => {
    latest.current = queue;
  });
  const pending = root === undefined ? undefined : queue.pendingActions.get(root.id);
  const failure = root === undefined ? undefined : queue.actionFailures.get(root.id);
  const [discarded, setDiscarded] = useState<CommentActionFailure>();
  const box = useRef<HTMLSpanElement>(null);
  const controlLeft = useFocusHandOff((left) =>
    stopUnlessPressed(left, box.current?.closest<HTMLElement>("[data-inbox-thread-turn]"))
  );
  const threadActs = useCallback(
    (root: Comment): ReactNode => {
      const act = (kind: CommentAction) => (event: MouseEvent<HTMLElement>) => {
        armHeldClick(event);
        latest.current.mutateItem({ id: root.id, kind });
      };
      const buttons = (acted ? [] : offeredActions(root, failure)).map((kind) => (
        <Button
          {...(kind === pending ? ACTING_BUTTONS : ACTION_BUTTONS)[kind]}
          data-thread-act={kind}
          key={kind}
          onClick={act(kind)}
          pending={pending !== undefined}
          ref={controlLeft}
          variant="link"
        />
      ));
      return (
        <>
          {buttons.length > 1 ? (
            <span className="flex items-center gap-3">{buttons}</span>
          ) : (
            buttons
          )}
          {failure === undefined || failure === discarded ? null : (
            <RefusedAct
              failure={failure}
              noteRef={controlLeft}
              onDiscard={(discard) => {
                const acts = box.current;
                const present =
                  acts?.querySelector<HTMLElement>(`[data-thread-act="${failure.kind}"]`) ??
                  acts?.querySelector<HTMLElement>("[data-thread-act]") ??
                  discard.closest<HTMLElement>(PANE_SCROLLER_SELECTOR);
                present?.focus();
                setDiscarded(failure);
              }}
              onRetry={() => latest.current.retryItem()}
            />
          )}
        </>
      );
    },
    [acted, controlLeft, discarded, failure, pending]
  );
  const actions = useCallback(
    (turn: ThreadTurn): ReactNode => {
      if (pinId === undefined || turn.id !== thread?.thread_id) return null;
      const acts = root !== undefined && !closed && turn.id === root.id;
      return (
        <span className="contents" ref={box}>
          {acts && pending ? (
            <span className={`text-xs ${textMutedOnSurfaceMuted}`} role="status">
              Saving…
            </span>
          ) : null}
          <CardPin onPin={togglePin} pinned={pinned} />
          {acts ? threadActs(root) : null}
        </span>
      );
    },
    [closed, pending, pinId, pinned, root, thread?.thread_id, threadActs, togglePin]
  );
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
