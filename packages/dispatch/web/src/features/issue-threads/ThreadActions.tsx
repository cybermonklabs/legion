import { Button } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useLayoutEffect, useMemo, useRef } from "react";

import { issueQuery, myRepliesKey } from "../../api/queries";
import type { MyReplyRow } from "../../api/types";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { MentionComposer } from "../conversation/MentionComposer";
import { PaneFrame } from "../inbox/PaneDocument";
import type { ThreadTurn, TurnActions } from "../inbox/ThreadBody";
import { type CommentAction, useCommentActionQueue } from "../margin/useCommentActionQueue";
import { commentQuery } from "../refs/reference-target";

export function useThreadActions(
  issueKey: string,
  thread: MyReplyRow | undefined
): TurnActions | undefined {
  const queryClient = useQueryClient();
  const id = thread?.kind === "comment" ? thread.thread_id : undefined;
  const read = useQuery({ ...commentQuery(id), enabled: false });
  const issue = useQuery({ ...issueQuery(issueKey), enabled: false });
  const closed = issue.data !== undefined && issue.data.closed_at !== null;
  const queue = useCommentActionQueue({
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
  const root = read.data?.comment;
  const pending = root !== undefined && queue.pendingActionIds.has(root.id);
  const failure =
    root !== undefined && queue.actionFailure?.id === root.id ? queue.actionFailure : undefined;
  const actions = useCallback(
    (turn: ThreadTurn): ReactNode => {
      if (root === undefined || closed || turn.id !== root.id) return null;
      const act = (kind: CommentAction) => latest.current.mutateItem({ id: root.id, kind });
      const suggestion = root.suggestion;
      const decided = suggestion !== null && suggestion.accepted !== null;
      const actionable =
        suggestion !== null &&
        suggestion.accepted === null &&
        !root.resolved &&
        root.anchor?.orphaned !== true;
      return (
        <>
          {actionable ? (
            <>
              {root.anchor === null ? null : (
                <Button
                  aria-label="Accept suggestion"
                  onClick={() => act("accept")}
                  pending={pending}
                  variant="link"
                >
                  Accept
                </Button>
              )}
              <Button
                aria-label="Reject suggestion"
                onClick={() => act("reject")}
                pending={pending}
                variant="link"
              >
                Reject
              </Button>
            </>
          ) : root.resolved ? (
            decided ? null : (
              <Button key="reopen" onClick={() => act("reopen")} pending={pending} variant="link">
                Reopen
              </Button>
            )
          ) : (
            <Button key="resolve" onClick={() => act("resolve")} pending={pending} variant="link">
              Resolve
            </Button>
          )}
          {failure === undefined ? null : (
            <span className={`text-xs ${dangerText}`} role="alert">
              {failure.message}
            </span>
          )}
          {failure?.retryable === true ? (
            <Button onClick={() => latest.current.retryItem()} variant="link">
              Retry
            </Button>
          ) : null}
        </>
      );
    },
    [closed, failure, pending, root]
  );
  return id === undefined ? undefined : actions;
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
