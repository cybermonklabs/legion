import { useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import type { CommentWithTrees } from "../../../api/types";
import { heldPress } from "../../../components/held-press";
import { SuggestionDiff } from "../../margin/ThreadCard";
import { type CommentAction, useCommentActionQueue } from "../../margin/useCommentActionQueue";
import { postDeletion } from "../../refs/post-marks";
import { pageChrome } from "../page-structure";
import { THREADS_WORDS } from "../page-words";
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
        client.invalidateQueries({ queryKey: ["comment", root.id] }),
        client.invalidateQueries({ queryKey: ["comments", issueKey] }),
      ]);
    },
  });
  if (postDeletion(root) !== null) return null;
  const suggestion = root.suggestion;
  const pending = pendingActionIds.has(root.id);
  const controls: [CommentAction, string][] = [];
  if (!closed && (suggestion === null || suggestion.accepted === null)) {
    if (suggestion !== null && !root.resolved && root.anchor?.orphaned !== true) {
      if (root.anchor !== null) controls.push(["accept", THREADS_WORDS.accept_suggestion]);
      controls.push(["reject", THREADS_WORDS.reject_suggestion]);
    } else if (root.resolved) {
      controls.push(["reopen", THREADS_WORDS.reopen_comment]);
    } else {
      controls.push(["resolve", THREADS_WORDS.resolve_comment]);
    }
  }
  return (
    <div className="flex flex-wrap gap-2">
      {suggestion === null ? null : (
        <div className="basis-full">
          <SuggestionDiff clamp={false} quote={root.anchor?.quote} suggestion={suggestion} />
        </div>
      )}
      {controls.map(([kind, label]) => (
        <button
          className={ENTRY_CONTROL}
          key={kind}
          type="button"
          {...heldPress(pending, () => mutateItem({ id: root.id, kind }))}
          {...pageChrome}
        >
          {label}
        </button>
      ))}
      {actionFailure === undefined ? null : (
        <p role="alert">
          {actionFailure.message}{" "}
          {actionFailure.retryable ? (
            <button className={ENTRY_CONTROL} onClick={retryItem} type="button">
              {THREADS_WORDS.retry_action}
            </button>
          ) : null}
        </p>
      )}
    </div>
  );
}
