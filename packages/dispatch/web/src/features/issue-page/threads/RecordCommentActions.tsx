import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useRef } from "react";

import type { CommentWithTrees } from "../../../api/types";
import { heldPress } from "../../../components/held-press";
import { Timestamp } from "../../../components/list/age";
import { QueryError, RETRYING } from "../../../components/QueryError";
import { pageQuietText } from "../../../theme/shell-classes";
import {
  type CommentActionFailure,
  useCommentActionQueue,
} from "../../margin/useCommentActionQueue";
import { AgentName } from "../../refs/AgentName";
import { commentQuery } from "../../refs/reference-target";
import { pageChrome } from "../page-structure";
import { CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { ENTRY_CONTROL } from "./RecordEntry";

export function RecordCommentActions({
  closed,
  issueKey,
  root,
}: {
  readonly closed: boolean;
  readonly issueKey: string;
  readonly root: CommentWithTrees;
}): ReactNode {
  const client = useQueryClient();
  const { actionFailure, mutateItem, pendingActionIds, retryItem } = useCommentActionQueue({
    issue: issueKey,
    onSuccess: async () => {
      await Promise.all([
        client.invalidateQueries({ queryKey: commentQuery(root.id).queryKey }),
        client.invalidateQueries({ queryKey: ["comments", issueKey] }),
      ]);
    },
  });
  const pending = pendingActionIds.has(root.id);
  const kind = root.resolved ? "reopen" : "resolve";
  const pressed = useRef(kind);
  const retried = useRef<CommentActionFailure | undefined>(undefined);
  const failure = actionFailure ?? (pending ? retried.current : undefined);
  const label = pending
    ? pressed.current === "reopen"
      ? THREADS_WORDS.reopening
      : THREADS_WORDS.resolving
    : root.resolved
      ? CONTROL_LABELS.reopen_thread
      : CONTROL_LABELS.resolve;
  return (
    <div className="space-y-1 text-xs">
      {closed ? null : (
        <button
          className={ENTRY_CONTROL}
          type="button"
          {...heldPress(pending, () => {
            pressed.current = kind;
            retried.current = undefined;
            mutateItem({ id: root.id, kind });
          })}
          {...pageChrome}
        >
          {label}
        </button>
      )}
      {root.resolved && root.resolved_by !== null && root.resolved_at !== null ? (
        <p className={pageQuietText} {...pageChrome}>
          Resolved by <AgentName actor={root.resolved_by} inline /> ·{" "}
          <Timestamp at={root.resolved_at} />
        </p>
      ) : null}
      {failure === undefined ? null : (
        <QueryError
          message={failure.message}
          retryLabel={pending ? RETRYING : CONTROL_LABELS.retry}
          retrying={pending}
          {...(!closed && failure.retryable
            ? {
                onRetry: () => {
                  retried.current = failure;
                  retryItem();
                },
              }
            : {})}
        />
      )}
    </div>
  );
}
