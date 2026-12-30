import type { IssueTreeNode, IssueTreeRead } from "@legion/contracts/dispatch-api-v2";

import { api, type WriteBounds, type WriteRequest } from "../../api/client";
import type { Actor, DisplayTree } from "../../api/types";

export type NodeAnswer = Omit<
  NonNullable<IssueTreeNode["answer"]>,
  "at" | "by" | "first_at" | "selected" | "text_tree"
> & {
  readonly at?: string;
  readonly by?: Actor;
  readonly first_at?: string;
  readonly selected: readonly string[];
  readonly text_tree?: DisplayTree;
};

export type ResolutionKind = "resolved" | "retracted" | "declined";

export type NodeResolution = Omit<NonNullable<IssueTreeNode["resolution"]>, "at" | "by"> & {
  readonly at?: string;
  readonly by?: Actor;
};

export type ConversationNode = Omit<
  IssueTreeNode,
  "text_tree" | "answer" | "resolution" | "serves"
> & {
  readonly text_tree?: DisplayTree;
  readonly answer?: NodeAnswer;
  readonly resolution?: NodeResolution;
  readonly serves?: readonly string[];
};

export type NodePlace = NonNullable<ConversationNode["on"]>;

export type ConversationPage = Omit<IssueTreeRead, "nodes"> & {
  readonly nodes: readonly ConversationNode[];
};

export type NodeState = ConversationNode["state"];

export type StateOperation = "settle" | "delete" | "restore" | "unsettle";

export type NodeOperation =
  | { readonly op: StateOperation; readonly node: string; readonly revision?: string }
  | {
      readonly op: "text";
      readonly node: string;
      readonly text: string;
      readonly revision?: string;
    }
  | {
      readonly op: "move";
      readonly node: string;
      readonly under: string;
      readonly after?: string;
      readonly revision?: string;
    }
  | {
      readonly op: "set";
      readonly node: string;
      readonly serves?: readonly string[];
      readonly fields?: Readonly<Record<string, string>>;
      readonly revision?: string;
    };

export interface CreateOperation {
  readonly op: "create";
  readonly kind: "requirement" | "check";
  readonly text: string;
  readonly under: string;
  readonly after?: string;
  readonly serves?: readonly string[];
  readonly fields?: Readonly<Record<string, string>>;
}
export interface NodeOperationResult {
  readonly address: string;
  readonly state: NodeState;
  readonly revision: string;
}

export interface NodeOperationsAnswer {
  readonly nodes: readonly NodeOperationResult[];
}

export const NODE_CHANGED = "NODE_CHANGED";

export function conversationTreeKey(issueKey: string): readonly unknown[] {
  return ["conversation-tree", issueKey];
}

export function nodeAddress(node: Pick<ConversationNode, "kind" | "id">): string {
  return `dispatch://${node.kind}/${node.id}`;
}

export function readConversationPage(
  issueKey: string,
  cursor: string | null,
  signal: AbortSignal
): Promise<ConversationPage> {
  const query = { view: "conversation" as const, ...(cursor === null ? {} : { cursor }) };
  return api.get("/api/v2/issues/{key}/tree", { key: issueKey }, query, {
    signal,
  }) as Promise<ConversationPage>;
}

export function nodeOperationsRequest(
  issueKey: string,
  ops: readonly (NodeOperation | CreateOperation)[]
): WriteRequest<NodeOperationsAnswer> {
  return {
    body: { ops },
    method: "POST",
    path: `/api/v2/issues/${encodeURIComponent(issueKey)}/node-operations`,
  };
}

export function sendNodeOperations(
  issueKey: string,
  ops: readonly NodeOperation[],
  bounds: WriteBounds
): Promise<NodeOperationsAnswer> {
  return api.send(nodeOperationsRequest(issueKey, ops), bounds);
}
