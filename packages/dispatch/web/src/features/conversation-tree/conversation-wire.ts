import type {
  IssueTreeNode,
  IssueTreeRead,
  NodeChangedBody,
  NodeOperationsWritten,
  NodeOperationWritten,
  RequirementHasChecksBody,
  NodeOperation as WireOperation,
} from "@legion/contracts/dispatch-api-v2";

import { ApiError, api, type WriteBounds, type WriteRequest, writeRequest } from "../../api/client";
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

type WireOp = WireOperation["op"];

type Ops<Named extends WireOp> = Named;

type Takes<Named extends keyof WireOperation> = {
  readonly [Member in Named]-?: NonNullable<WireOperation[Member]>;
};

type Can<Named extends keyof WireOperation> = {
  readonly [Member in Named]?: NonNullable<WireOperation[Member]>;
};

export type StateOperation = Ops<"settle" | "delete" | "restore" | "unsettle">;

export type NodeOperation =
  | ({ readonly op: StateOperation } & Takes<"node"> & Can<"revision">)
  | ({ readonly op: Ops<"text"> } & Takes<"node" | "text"> & Can<"revision">)
  | ({ readonly op: Ops<"move"> } & Takes<"node" | "under"> & Can<"after" | "revision">)
  | ({ readonly op: Ops<"set"> } & Takes<"node"> & Can<"serves" | "fields" | "revision">);

export type CreateOperation = { readonly op: Ops<"create"> } & Takes<"kind" | "text" | "under"> &
  Can<"after" | "serves" | "fields">;

export type NodeOperationResult = NodeOperationWritten;

export type NodeOperationsAnswer = NodeOperationsWritten;

const NODE_CHANGED = "NODE_CHANGED";

const REQUIREMENT_HAS_CHECKS = "REQUIREMENT_HAS_CHECKS";

function refusalBody(error: unknown, code: string): Readonly<Record<string, unknown>> | undefined {
  return error instanceof ApiError && error.code === code ? error.body : undefined;
}

function isString(value: unknown): value is string {
  return typeof value === "string";
}

export function nodeChangedOf(
  error: unknown
): Partial<Pick<NodeChangedBody, "node" | "current_revision">> | undefined {
  const body = refusalBody(error, NODE_CHANGED);
  if (body === undefined) return undefined;
  const { current_revision, node } = body;
  return {
    ...(isString(current_revision) ? { current_revision } : {}),
    ...(isString(node) ? { node } : {}),
  };
}

export function hasChecksOf(
  error: unknown
): Partial<Pick<RequirementHasChecksBody, "checks">> | undefined {
  const body = refusalBody(error, REQUIREMENT_HAS_CHECKS);
  if (body === undefined) return undefined;
  const { checks } = body;
  return Array.isArray(checks) && checks.every(isString) ? { checks } : {};
}

export function conversationTreeKey(issueKey: string): readonly unknown[] {
  return ["conversation-tree", issueKey];
}

export function nodeAddress(node: Pick<ConversationNode, "kind" | "id">): string {
  return `dispatch://${node.kind}/${node.id}`;
}

export function withoutChange(node: ConversationNode): ConversationNode {
  const { accepted, ...decided } = node;
  return { ...decided, state: accepted === undefined ? node.state : "settled" };
}

export function acceptedNode(node: ConversationNode): ConversationNode {
  const { accepted } = node;
  if (accepted === undefined) return node;
  const { parent } = accepted;
  return {
    ...withoutChange(node),
    attributes: accepted.attributes,
    parent:
      parent === undefined
        ? null
        : parent.kind === node.parent?.kind && parent.id === node.parent.id
          ? node.parent
          : { first_line: "", supertag: parent.kind, ...parent },
    serves: accepted.serves,
    text: accepted.text,
    text_tree: accepted.text_tree,
  };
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
  return writeRequest(
    "post",
    "/api/v2/issues/{key}/node-operations",
    { key: issueKey },
    { ops: [...ops] }
  );
}

export function sendNodeOperations(
  issueKey: string,
  ops: readonly NodeOperation[],
  bounds: WriteBounds
): Promise<NodeOperationsAnswer> {
  return api.send(nodeOperationsRequest(issueKey, ops), bounds);
}
