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

export { conversationTreeKey } from "./conversation-tree-key";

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

export type NodeSupersession = NonNullable<IssueTreeNode["supersession"]>;

export type NodeSuperseded = NonNullable<IssueTreeNode["superseded"]>;

export type SupersededAnswer = Omit<
  NonNullable<IssueTreeNode["superseded_answers"]>[number],
  "text_tree"
> & {
  readonly text_tree?: DisplayTree;
};

export type ConversationNode = Omit<
  IssueTreeNode,
  "text_tree" | "answer" | "resolution" | "serves" | "superseded_answers"
> & {
  readonly text_tree?: DisplayTree;
  readonly answer?: NodeAnswer;
  readonly resolution?: NodeResolution;
  readonly serves?: readonly string[];
  readonly superseded_answers?: readonly SupersededAnswer[];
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

export type CreateOperation = {
  readonly op: Ops<"create">;
  readonly kind: Exclude<NonNullable<WireOperation["kind"]>, "supersession">;
} & Takes<"text" | "under"> &
  Can<"after" | "serves" | "fields">;

export type SupersedeOperation = {
  readonly op: Ops<"create">;
  readonly kind: "supersession";
} & Takes<"under"> &
  Can<"of">;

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

export function nodeAddress(node: Pick<ConversationNode, "kind" | "id">): string {
  return `dispatch://${node.kind}/${node.id}`;
}

export function supersessionAddress({ id }: Pick<NodeSupersession, "id">): string {
  return nodeAddress({ id, kind: "supersession" });
}

const DRAWN_MARK = "drawn-";

export function drawnMarkId(): string {
  return `${DRAWN_MARK}${crypto.randomUUID()}`;
}

export function isStoredMark({ id }: Pick<NodeSupersession, "id">): boolean {
  return !id.startsWith(DRAWN_MARK);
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
  ops: readonly (NodeOperation | CreateOperation | SupersedeOperation)[]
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
  ops: readonly (NodeOperation | SupersedeOperation)[],
  bounds: WriteBounds
): Promise<NodeOperationsAnswer> {
  return api.send(nodeOperationsRequest(issueKey, ops), bounds);
}
