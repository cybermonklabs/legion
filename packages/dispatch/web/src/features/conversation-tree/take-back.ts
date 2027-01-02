import type { InfiniteData, QueryClient } from "@tanstack/react-query";

import { api, deleteCommentRequest, type WriteRequest } from "../../api/client";
import { assembleTree } from "./assemble";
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

export function takeBackRequest({ id, kind }: StoredNode): WriteRequest {
  if (kind === "comment") return deleteCommentRequest(id);
  return {
    body: { kind: "retracted", reason: TREE_WORDS.takenBack },
    method: "POST",
    path: `/api/v1/asks/${encodeURIComponent(id)}/resolve`,
  };
}

export async function takeBackRows(
  made: readonly MadeRow[],
  {
    client,
    issueKey,
    login,
    onRefused,
    onTaken,
  }: {
    readonly client: QueryClient;
    readonly issueKey: string;
    readonly login: string | undefined;
    readonly onRefused: (row: string, error: unknown) => void;
    readonly onTaken: (line: string) => void;
  }
): Promise<void> {
  const read = client.getQueryData<InfiniteData<ConversationPage>>(conversationTreeKey(issueKey));
  const tree = assembleTree(read?.pages.flatMap(({ nodes }) => nodes) ?? []);
  const gone = new Set<string>();
  for (const stored of [...made].reverse()) {
    const id = storedRowId(stored);
    const row = tree.rows.get(id);
    if (row?.children.some((child) => !gone.has(child)) === true) continue;
    const revision = row?.node.revision;
    const request =
      stored.kind === "comment" || stored.kind === "ask"
        ? takeBackRequest(stored)
        : nodeOperationsRequest(issueKey, [
            {
              node: nodeAddress(stored),
              op: "delete",
              ...(revision === undefined ? {} : { revision }),
            },
          ]);
    try {
      await api.send(request, { key: crypto.randomUUID(), login });
      gone.add(id);
      onTaken(stored.line);
    } catch (error) {
      onRefused(id, error);
    }
  }
}
