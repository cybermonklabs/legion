import type { Actor, CommentDelivery, DisplayTree } from "@legion/contracts";
import type {
  IssueTreeNode,
  IssueTreeRead,
  LensRead,
  NodeChangedBody,
  NodeOperationsWritten,
  NodeOperationWritten,
  ReasoningAuthor,
  RequirementHasChecksBody,
  NodeOperation as WireOperation,
} from "@legion/contracts/dispatch-api-v2";
import { ApiError, api, type WriteBounds, type WriteRequest, writeRequest } from "../../api/client";

export { conversationTreeKey } from "./conversation-tree-key";

export type NodeAnswer = Omit<
  NonNullable<IssueTreeNode["answer"]>,
  "at" | "by" | "first_at" | "selected" | "selected_trees" | "text_tree"
> & {
  readonly at?: string;
  readonly by?: Actor;
  readonly first_at?: string;
  readonly selected: readonly string[];
  readonly selected_trees?: readonly DisplayTree[];
  readonly text_tree?: DisplayTree;
};

export type ResolutionKind = "resolved" | "retracted" | "declined";

export type NodeResolution = Omit<
  NonNullable<IssueTreeNode["resolution"]>,
  "at" | "by" | "reason_tree"
> & {
  readonly at?: string;
  readonly by?: Actor;
  readonly reason_tree?: DisplayTree;
};

export interface TreeReading {
  readonly address: string;
  readonly text: string;
  readonly text_tree?: DisplayTree;
  readonly author: ReasoningAuthor | null;
  readonly created_at: string;
  readonly state: LensRead["state"];
}

export interface IssueTreeServingCheck {
  readonly address: string;
  readonly issue: string;
  readonly text: string;
  readonly text_tree?: DisplayTree;
  readonly author: readonly Actor[];
  readonly made_at: string | null;
  readonly state: "proposed" | "settled" | "live";
  readonly revision: string;
  readonly serves: readonly string[];
  readonly attributes: Readonly<Record<string, string>>;
  readonly lenses?: readonly LensRead[];
  readonly parent?: string;
  readonly serves_statements?: readonly ServedStatement[];
  readonly visibility?: "project" | "author";
}

export interface ServedStatement {
  readonly address: string;
  readonly text: string;
  readonly text_tree?: DisplayTree;
}

export type ConversationNode = Omit<
  IssueTreeNode,
  | "text_tree"
  | "answer"
  | "failed_deliveries"
  | "resolution"
  | "serves"
  | "lenses"
  | "readings"
  | "served_by_descendants"
> & {
  readonly failed_deliveries?: readonly CommentDelivery[];
  readonly text_tree?: DisplayTree;
  readonly answer?: NodeAnswer;
  readonly resolution?: NodeResolution;
  readonly serves?: readonly string[];
  readonly lenses?: readonly LensRead[];
  readonly readings?: readonly TreeReading[];
  readonly served_by_descendants?: readonly IssueTreeServingCheck[];
  readonly served_by_descendants_count?: number;
  readonly served_by_descendants_after?: string | null;
};

export type NodePlace = NonNullable<ConversationNode["on"]>;

export type ConversationPage = Omit<IssueTreeRead, "nodes" | "lenses"> & {
  readonly nodes: readonly ConversationNode[];
  readonly lenses?: readonly LensRead[];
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
  const { current_revision, current_words_revision, node } = body;
  const current = isString(current_revision) ? current_revision : current_words_revision;
  return {
    ...(isString(current) ? { current_revision: current } : {}),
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
