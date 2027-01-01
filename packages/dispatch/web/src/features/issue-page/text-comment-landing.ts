import type { IssueDetails } from "@legion/contracts";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { type FetchStatus, useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import type { ItemRoute } from "../issue/useItemLanding";
import { commentThreads, type Thread } from "../margin/useMarginItems";
import { EVENT_FRESH } from "../refs/reference-queries";
import { commentQuery, standsFailed } from "../refs/reference-target";
import { pathToTarget } from "./issue-address";
import type { IssueTreeReads, TreeNode } from "./issue-tree";

export interface AddressedTextThread {
  readonly artifactSlug: string;
  readonly issueKey: string;
  readonly named: string;
  readonly reveal: readonly TreeNode[];
  readonly thread: Thread;
}

interface TextPositionFailure {
  readonly error: unknown;
  readonly failure: number;
  readonly fetchStatus: FetchStatus;
  readonly retry: () => void;
}

function pathInConversation(
  root: TreeNode,
  document: string,
  block: string,
  memo: string | undefined
): readonly TreeNode[] | undefined {
  const path = pathToTarget(root, { document, id: block, kind: "block" }, true);
  return path?.some((node) => node.id === memo) === true ? undefined : path;
}

export function useAddressedTextThread(
  item: ItemRoute | undefined,
  issue: IssueDetails,
  comments: IssueTreeReads["comments"],
  readsSettled: boolean,
  root: TreeNode,
  memo: string | undefined,
  kept?: AddressedTextThread
): {
  readonly pending: boolean;
  readonly landing?: AddressedTextThread;
  readonly unavailable?: TextPositionFailure;
} {
  const id = item?.kind === "comment" && !isIdPrefix(item.id) ? item.id : undefined;
  const thread = useMemo(() => {
    if (id === undefined || comments === undefined) return undefined;
    return commentThreads(comments).find(
      (thread) => thread.key === id || thread.replies.some((reply) => reply.id === id)
    );
  }, [comments, id]);
  const anchor = thread?.root.comment.issue_key === issue.key ? thread.anchor : undefined;
  const artifact = issue.artifacts?.find((document) => document.id === anchor?.artifact_id);
  const block = anchor?.block_id ?? undefined;
  const document = artifact?.kind === "doc" ? artifact.slug : undefined;
  const direct = useMemo(
    () =>
      block === undefined || document === undefined
        ? undefined
        : pathInConversation(root, document, block, memo),
    [block, document, memo, root]
  );
  const needsPosition = direct === undefined && block !== undefined && document !== undefined;
  const comment = commentQuery(thread?.key);
  const position = useQuery({
    ...comment,
    queryKey: [...comment.queryKey, "position"],
    meta: { ...comment.meta, positionArtifactId: artifact?.id },
    ...EVENT_FRESH,
    enabled: needsPosition && readsSettled,
  });
  const stored = position.data?.comment;
  const latestPath =
    stored?.anchor?.artifact_id === anchor?.artifact_id && stored?.anchor?.block_id === block
      ? stored?.anchor_block?.path
      : undefined;
  const positionKey = JSON.stringify([thread?.key, anchor?.artifact_id, block]);
  const [held, setHeld] = useState<{ key: string; path: typeof latestPath }>();
  const answered = position.isSuccess && stored?.anchor_block_error === undefined;
  if (needsPosition && answered && (held?.key !== positionKey || held.path !== latestPath)) {
    setHeld({ key: positionKey, path: latestPath });
  }
  const parents = !answered && held?.key === positionKey ? (latestPath ?? held.path) : latestPath;
  const pending =
    id !== undefined &&
    ((comments === undefined && !readsSettled) ||
      (needsPosition && (!readsSettled || position.isPending)));
  const reveal = useMemo(() => {
    if (direct !== undefined || parents == null || document === undefined) return direct;
    for (const parent of [...parents].reverse()) {
      const path = pathInConversation(root, document, parent.id, memo);
      if (path !== undefined) return path;
    }
    return undefined;
  }, [direct, document, memo, parents, root]);
  const landing = useMemo(() => {
    if (thread === undefined || id === undefined) return undefined;
    if (kept?.issueKey === issue.key && kept.thread.key === thread.key) {
      return kept.thread === thread && kept.named === id ? kept : { ...kept, named: id, thread };
    }
    return document === undefined || reveal === undefined
      ? undefined
      : { artifactSlug: document, issueKey: issue.key, named: id, reveal, thread };
  }, [document, id, issue.key, kept, reveal, thread]);
  if (landing !== undefined) return { landing, pending: false };
  if (thread === undefined || id === undefined || document === undefined) return { pending };
  const failed = standsFailed(position) || stored?.anchor_block_error !== undefined;
  if (needsPosition && readsSettled && parents === undefined && failed) {
    return {
      pending,
      unavailable: {
        error: position.error,
        failure: Math.max(position.errorUpdatedAt, position.dataUpdatedAt),
        fetchStatus: position.fetchStatus,
        retry: () => void position.refetch(),
      },
    };
  }
  return { pending };
}
