import type { Actor, IssueTreeNode, IssueTreeRead } from "@legion/contracts/dispatch-api-v2";

import { api, type WriteBounds, type WriteRequest } from "../../api/client";
import type { DisplayTree } from "../../api/types";

export interface NodeAnswer {
  readonly by: Actor;
  readonly at: string;
  /** When the question was first answered. A change of the answer keeps it, so the rows written
   *  under the answer stay under it. */
  readonly first_at?: string;
  readonly selected: readonly string[];
  readonly text: string;
  readonly text_tree?: DisplayTree;
}

export type ResolutionKind = "resolved" | "retracted" | "declined";

export interface NodeResolution {
  readonly kind: ResolutionKind;
  readonly reason: string;
  readonly by: Actor;
  readonly at: string;
}

export interface NodePlace {
  readonly document: string;
  readonly slug: string;
  readonly quote: string;
}

export type ConversationNode = Omit<
  IssueTreeNode,
  "text_tree" | "answer" | "resolution" | "revision" | "serves"
> & {
  readonly text_tree?: DisplayTree;
  readonly answer?: NodeAnswer;
  readonly resolution?: NodeResolution;
  readonly revision?: string;
  readonly serves?: readonly string[];
  readonly on?: NodePlace;
};

export type ConversationPage = Omit<
  IssueTreeRead,
  "nodes" | "view" | "may_write" | "may_settle"
> & {
  readonly view?: "conversation";
  readonly nodes: readonly ConversationNode[];
  readonly may_write: boolean;
  readonly may_settle: boolean;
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
  /** A check's own attributes: negative_control, how the check could fail, is the one a check run
   *  before a merge must carry. */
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
  const query = { view: "conversation", ...(cursor === null ? {} : { cursor }) };
  return api.get("/api/v2/issues/{key}/tree", { key: issueKey }, query as never, {
    signal,
  }) as Promise<unknown> as Promise<ConversationPage>;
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
