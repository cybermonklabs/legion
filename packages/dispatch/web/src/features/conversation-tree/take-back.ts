import type { InfiniteData, QueryClient } from "@tanstack/react-query";

import { api, deleteCommentRequest, type WriteRequest } from "../../api/client";
import { type AssembledTree, assembleTree } from "./assemble";
import { conversationTreeKey } from "./conversation-tree-key";
import { type ConversationPage, nodeAddress, nodeOperationsRequest } from "./conversation-wire";
import { type StoredNode, storedRowId } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

export type MadeRow = StoredNode & { readonly line: string };

interface PlacedStep {
  readonly created?: MadeRow;
  readonly group?: string;
  readonly leaves?: string;
  readonly open?: true;
  readonly rows: readonly string[];
}

export function withStep<Step extends PlacedStep>(steps: readonly Step[], step: Step): Step[] {
  const open = steps.findIndex((each) => each.open === true && each.group === step.group);
  if (open >= 0) return [...steps.slice(0, open + 1), step, ...steps.slice(open + 1)];
  const at = steps.findIndex(
    ({ leaves }) =>
      leaves !== undefined && (leaves === step.created?.line || step.rows.includes(leaves))
  );
  const paste = steps[at];
  if (paste === undefined) return [step, ...steps];
  return [...steps.slice(0, at), { ...paste, leaves: undefined }, step, ...steps.slice(at + 1)];
}

export function takeBackRequest(
  issueKey: string,
  stored: StoredNode,
  revision?: string
): WriteRequest {
  const { id, kind } = stored;
  if (kind === "comment") return deleteCommentRequest(id);
  if (kind === "ask") {
    return {
      body: { kind: "retracted", reason: TREE_WORDS.takenBack },
      method: "POST",
      path: `/api/v1/asks/${encodeURIComponent(id)}/resolve`,
    };
  }
  return nodeOperationsRequest(issueKey, [
    { node: nodeAddress(stored), op: "delete", ...(revision === undefined ? {} : { revision }) },
  ]);
}

export async function takeBackRows(
  made: readonly MadeRow[],
  {
    client,
    gone,
    issueKey,
    login,
    onKept,
    onRefused,
    onSend,
    onTaken,
  }: {
    readonly client: QueryClient;
    readonly gone: Set<string>;
    readonly issueKey: string;
    readonly login: string | undefined;
    readonly onKept: (row: string) => void;
    readonly onRefused: (row: string, error: unknown) => void;
    readonly onSend: (row: string) => void;
    readonly onTaken: (line: string, row: string) => void;
  }
): Promise<void> {
  const key = conversationTreeKey(issueKey);
  let read: InfiniteData<ConversationPage> | undefined;
  let tree: AssembledTree | undefined;
  for (const stored of [...made].reverse()) {
    const id = storedRowId(stored);
    if (gone.has(id)) continue;
    const now = client.getQueryData<InfiniteData<ConversationPage>>(key);
    if (tree === undefined || now !== read) {
      read = now;
      tree = assembleTree(now?.pages.flatMap(({ nodes }) => nodes) ?? []);
    }
    const row = tree.rows.get(id);
    if (row?.children.some((child) => !gone.has(child)) === true) {
      onKept(id);
      continue;
    }
    onSend(id);
    try {
      await api.send(takeBackRequest(issueKey, stored, row?.node.revision), {
        key: crypto.randomUUID(),
        login,
      });
      gone.add(id);
      onTaken(stored.line, id);
    } catch (error) {
      onRefused(id, error);
    }
  }
}
