import { useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import type { CommentWithTrees } from "../../../api/types";
import { heldPress } from "../../../components/held-press";
import { Timestamp } from "../../../components/list/age";
import { QueryError } from "../../../components/QueryError";
import { pageQuietText } from "../../../theme/shell-classes";
import { useCommentActionQueue } from "../../margin/useCommentActionQueue";
import { AgentName } from "../../refs/AgentName";
import { commentQuery } from "../../refs/reference-target";
import { pageChrome } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";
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
  return (
    <div className="space-y-1 text-xs">
      {closed ? null : (
        <button
          className={ENTRY_CONTROL}
          type="button"
          {...heldPress(pending, () => mutateItem({ id: root.id, kind }))}
          {...pageChrome}
        >
          {root.resolved ? CONTROL_LABELS.reopen_thread : CONTROL_LABELS.resolve}
        </button>
      )}
      {root.resolved && root.resolved_by !== null && root.resolved_at !== null ? (
        <p className={pageQuietText} {...pageChrome}>
          Resolved by <AgentName actor={root.resolved_by} inline /> ·{" "}
          <Timestamp at={root.resolved_at} />
        </p>
      ) : null}
      {actionFailure === undefined ? null : (
        <QueryError
          message={actionFailure.message}
          {...(actionFailure.retryable ? { onRetry: retryItem } : {})}
        />
      )}
    </div>
  );
}
