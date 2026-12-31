import { Button } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type MouseEvent,
  type ReactNode,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { issueQuery, myRepliesKey, userStateQuery } from "../../api/queries";
import type { MyReplyRow } from "../../api/types";
import { armHeldClick } from "../../components/held-press";
import { PinButton } from "../../components/PinButton";
import { pageHairBorder, pagePaperBg, textPrimaryOnSurface } from "../../theme/classes";
import { dangerText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { MentionComposer } from "../conversation/MentionComposer";
import { PaneFrame } from "../inbox/PaneDocument";
import { PANE_SCROLLER_SELECTOR } from "../inbox/ReadingView";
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
  type CommentAction,
  type CommentActionFailure,
  useCommentActionQueue,
} from "../margin/useCommentActionQueue";
import { commentQuery } from "../refs/reference-target";
import { DISCARD_LABEL } from "../writes/write-words";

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
  const [pinned, toggle] = usePin(issueKey, conversationItemId(kind, id));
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
  onDiscard,
  onRetry,
}: {
  readonly failure: CommentActionFailure;
  readonly onDiscard: (discard: HTMLElement) => void;
  readonly onRetry: () => void;
}): ReactNode {
  return (
    <span
      // biome-ignore lint/plugin/literal-style: a refused act's note lies over the first words of its turn, never in flow, so nothing moves with it; z-10 keeps it over those words and under the head's notes (z-20) and its More menu (z-30)
      className={`absolute top-full right-0 z-10 flex w-max max-w-64 flex-wrap items-center gap-x-2 rounded-md border px-2 py-1 md:max-w-96 ${pageHairBorder} ${pagePaperBg}`}
      data-inbox-turn-refusal=""
    >
      <span className={`text-xs wrap-anywhere ${dangerText}`} role="alert">
        {failure.message}
      </span>
      {failure.retryable ? (
        <Button
          data-acts-at-once=""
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
  const closed = issue.data !== undefined && issue.data.closed_at !== null;
  const queue = useCommentActionQueue({
    comments: undefined,
    issue: issueKey,
    onSuccess: async ({ id: done }) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["comments", issueKey] }),
        queryClient.invalidateQueries({ queryKey: commentQuery(done).queryKey }),
        queryClient.invalidateQueries({ queryKey: myRepliesKey }),
      ]);
    },
  });
  const latest = useRef(queue);
  useLayoutEffect(() => {
    latest.current = queue;
  });
  const pressed = useRef(new Map<string, CommentAction>());
  const root = read.data?.comment;
  const pending = root !== undefined && queue.pendingActionIds.has(root.id);
  const failure = root === undefined ? undefined : queue.actionFailures.get(root.id);
  const [discarded, setDiscarded] = useState<CommentActionFailure>();
  const actions = useCallback(
    (turn: ThreadTurn): ReactNode => {
      if (pinId === undefined || turn.id !== thread?.thread_id) return null;
      const pin = <CardPin onPin={togglePin} pinned={pinned} />;
      if (root === undefined || closed || turn.id !== root.id) return pin;
      const act = (kind: CommentAction) => (event: MouseEvent<HTMLElement>) => {
        armHeldClick(event);
        pressed.current.set(root.id, kind);
        latest.current.mutateItem({ id: root.id, kind });
      };
      const suggestion = root.suggestion;
      const decided = suggestion !== null && suggestion.accepted !== null;
      const actionable =
        suggestion !== null &&
        suggestion.accepted === null &&
        !root.resolved &&
        root.anchor?.orphaned !== true;
      return (
        <>
          {pending ? (
            <span className={`text-xs ${textMutedOnSurfaceMuted}`} role="status">
              Saving…
            </span>
          ) : null}
          {pin}
          {actionable ? (
            <span className="flex items-center gap-3">
              {root.anchor === null ? null : (
                <Button
                  aria-label="Accept suggestion"
                  data-thread-act="accept"
                  onClick={act("accept")}
                  pending={pending}
                  variant="link"
                >
                  Accept
                </Button>
              )}
              <Button
                aria-label="Reject suggestion"
                data-thread-act="reject"
                onClick={act("reject")}
                pending={pending}
                variant="link"
              >
                Reject
              </Button>
            </span>
          ) : root.resolved ? (
            decided ? null : (
              <Button
                key="reopen"
                data-thread-act="reopen"
                onClick={act("reopen")}
                pending={pending}
                variant="link"
              >
                Reopen
              </Button>
            )
          ) : (
            <Button
              key="resolve"
              data-thread-act="resolve"
              onClick={act("resolve")}
              pending={pending}
              variant="link"
            >
              Resolve
            </Button>
          )}
          {failure === undefined || failure === discarded ? null : (
            <RefusedAct
              failure={failure}
              onDiscard={(discard) => {
                const acts = discard.closest("[data-inbox-turn-refusal]")?.parentElement;
                const present =
                  acts?.querySelector<HTMLElement>(
                    `[data-thread-act="${pressed.current.get(root.id)}"]`
                  ) ??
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
    [closed, discarded, failure, pending, pinId, pinned, root, thread?.thread_id, togglePin]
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
  return (
    <PaneFrame head={null} label="New thread">
      <PaneCard>
        <div className="flex min-w-0 flex-col gap-3 p-4" data-issue-threads-new="">
          <h2 className={`text-sm font-semibold ${textPrimaryOnSurface}`}>New thread</h2>
          <MentionComposer
            autoFocus
            box="conversation-composer"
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
      </PaneCard>
    </PaneFrame>
  );
}

function sentId(answer: unknown): string | undefined {
  if (typeof answer !== "object" || answer === null || !("id" in answer)) return undefined;
  return typeof answer.id === "string" ? answer.id : undefined;
}
