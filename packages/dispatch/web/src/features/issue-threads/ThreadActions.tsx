import { Button } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type MouseEvent,
  type ReactNode,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
} from "react";

import { issueQuery, myRepliesKey, userStateQuery } from "../../api/queries";
import { useFailedRead } from "../../api/query-client";
import type { Comment, MyReplyRow } from "../../api/types";
import { armHeldClick } from "../../components/held-press";
import { stopUnlessPressed, useFocusHandOff } from "../../hooks/useFocusHandOff";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { TurnPin } from "../conversation/ConversationCards";
import { MentionComposer } from "../conversation/MentionComposer";
import { PaneFrame } from "../inbox/PaneDocument";
import type { ThreadTurn, TurnActions } from "../inbox/ThreadBody";
import { writePin } from "../issue/pin-write";
import {
  type ConversationPinKind,
  conversationItemId,
  isPinnedConversation,
  stateForIssue,
} from "../issue/pins";
import {
  type CommentAction,
  offeredActions,
  useCommentActionQueue,
} from "../margin/useCommentActionQueue";
import { commentQuery } from "../refs/reference-target";

const ACTION_BUTTONS: Record<
  CommentAction,
  { readonly "aria-label"?: string; readonly children: string }
> = {
  accept: { "aria-label": "Accept suggestion", children: "Accept" },
  reject: { "aria-label": "Reject suggestion", children: "Reject" },
  reopen: { children: "Reopen" },
  resolve: { children: "Resolve" },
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

export function ConversationPin({
  id,
  issueKey,
  kind,
}: {
  readonly id: string;
  readonly issueKey: string;
  readonly kind: ConversationPinKind;
}): ReactNode {
  const [pinned, toggle] = usePin(issueKey, conversationItemId(kind, id));
  return <TurnPin onPin={toggle} pinned={pinned} />;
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
  const pending = root !== undefined && queue.pendingActionIds.has(root.id);
  const failure = root === undefined ? undefined : queue.actionFailures.get(root.id);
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
      return (
        <>
          {(unread ? [] : offeredActions(root, failure)).map((kind) => (
            <Button
              {...ACTION_BUTTONS[kind]}
              key={kind}
              onClick={act(kind)}
              pending={pending}
              ref={controlLeft}
              variant="link"
            />
          ))}
          {failure === undefined ? null : (
            <span className="contents" ref={controlLeft}>
              <span className={`text-xs ${dangerText}`} role="alert">
                {failure.message}
              </span>
              {failure.retryable ? (
                <Button
                  aria-label={RETRY_NAMES[failure.kind]}
                  onClick={(event) => {
                    armHeldClick(event);
                    latest.current.retryItem();
                  }}
                  variant="link"
                >
                  Retry
                </Button>
              ) : null}
            </span>
          )}
        </>
      );
    },
    [controlLeft, failure, pending, unread]
  );
  const actions = useCallback(
    (turn: ThreadTurn): ReactNode => {
      if (pinId === undefined || turn.id !== thread?.thread_id) return null;
      const pin = <TurnPin onPin={togglePin} pinned={pinned} />;
      return (
        <span className="contents" ref={box}>
          {pin}
          {root === undefined || closed || turn.id !== root.id ? null : threadActs(root)}
        </span>
      );
    },
    [closed, pinId, pinned, root, thread?.thread_id, threadActs, togglePin]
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
      <div className="flex min-w-0 flex-col gap-3" data-issue-threads-new="">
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
    </PaneFrame>
  );
}

function sentId(answer: unknown): string | undefined {
  if (typeof answer !== "object" || answer === null || !("id" in answer)) return undefined;
  return typeof answer.id === "string" ? answer.id : undefined;
}
