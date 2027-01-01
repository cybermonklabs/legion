import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { issueCommentsKey, whoAmIQuery } from "../../api/queries";
import { useMarginHeldReplyIds } from "../margin/margin-context";
import { ThreadCard } from "../margin/ThreadCard";
import {
  type MarginOwner,
  type Thread,
  useMarginCommentActions,
  useMarginCommentEdit,
} from "../margin/useMarginItems";
import { useMarginReply } from "../margin/useMarginReply";
import { EVENT_FRESH } from "../refs/reference-queries";

export function DecisionChangeThread({
  artifactSlug,
  isClosed,
  issueKey,
  thread,
}: {
  readonly artifactSlug: string | undefined;
  readonly isClosed: boolean;
  readonly issueKey: string;
  readonly thread: Thread;
}): ReactNode {
  const owner: MarginOwner = { key: issueKey, kind: "issue" };
  const actions = useMarginCommentActions(owner, issueCommentsKey(issueKey), [
    thread.root.comment,
    ...thread.replies,
  ]);
  const viewerLogin = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login ?? "";
  const [editing, setEditing] = useState<string>();
  const { onEdit, savingCommentEditId } = useMarginCommentEdit(actions.editComment);
  const held = useMarginHeldReplyIds();
  const reply = useMarginReply(thread, { expanded: true, held, named: thread.key });
  return (
    <ThreadCard
      actionFailure={actions.actionFailures.get(thread.key)}
      artifactSlug={artifactSlug}
      editingCommentId={editing}
      expanded
      hovered={false}
      isClosed={isClosed}
      onAction={(id, kind) => actions.mutateItem({ id, kind })}
      onEdit={onEdit}
      onEditingChange={setEditing}
      onOpenReply={() => reply.open(thread.key, { mentionAgent: true })}
      onRetryAction={actions.retryItem}
      onToggle={reply.close}
      owner={owner}
      pendingAction={actions.pendingActionIds.has(thread.key)}
      pulseOrphanBlock={false}
      reply={reply}
      savingCommentEditId={savingCommentEditId}
      thread={thread}
      viewerLogin={viewerLogin}
    />
  );
}
