import type { IndexOwed, ReferenceTarget } from "@legion/contracts";
import type {
  Node as ListedNode,
  NodeDecision,
  NodeList as NodePage,
} from "@legion/contracts/dispatch-api-v2";
import { NODE_ADDRESSES_MAX } from "@legion/contracts/dispatch-api-constants";
import { headRefs } from "../features/refs/head-refs";
import { parseNodeReference } from "../features/refs/routes";
import { compareTimestamps } from "../lib/timestamps";

export type { ListedNode, NodePage };

export type DecisionEntry = NodeDecision & {
  readonly document: { readonly artifact_id: string; readonly block_id: string } | null;
  readonly node: { readonly id: string; readonly kind: string };
  readonly ref: string;
  readonly state?: ListedNode["state"];
};

export interface IssueDecisions {
  readonly entries: readonly DecisionEntry[];
  readonly index_owed?: IndexOwed;
}

const NODE_PAGE_MAX = 200;

export const BY_ADDRESS = { include: ["made_by"], limit: NODE_ADDRESSES_MAX } as const;

export const decisionsOf = (issue: string, view: "spec-marks" | undefined) => ({
  issue,
  kind: "decision" as const,
  limit: NODE_PAGE_MAX,
  view,
});

const BLOCK_NAME_CHARACTERS = 480;

function addressedKind(ref: string, kind: string): string {
  const route = parseNodeReference(ref);
  const document = route?.kind === "spec" || route?.kind === "artifact" ? route : undefined;
  return document === undefined || document.block !== undefined ? kind : "artifact";
}

export interface ReferenceTargetsAnswer {
  readonly targets: readonly ReferenceTarget[];
}

export function referenceTargetOf(node: ListedNode): ReferenceTarget {
  const { ask, block, document, finding, issue } = node;
  const isBlock = node.kind === "block" || node.kind === "finding" || block !== undefined;
  const gone = node.state === "gone";
  const ref = node.ref ?? node.address;
  return {
    ambiguous: node.ambiguous,
    ask_part: ask?.part,
    author: node.made_by,
    deleted_at: node.deleted_at,
    deleted_by: node.deleted_by,
    document_name: document?.name,
    edited_at: node.edited_at,
    gone,
    index_owed: block?.index_owed,
    kind: isBlock ? "block" : addressedKind(ref, node.kind),
    name: isBlock
      ? headRefs(
          finding?.text || block?.text || (gone ? "" : block?.pin?.text) || "",
          BLOCK_NAME_CHARACTERS,
          ""
        )
      : node.title,
    name_tree: isBlock ? undefined : node.title_tree,
    pin: block?.pin,
    ref,
    status: issue?.status,
    text_tree: finding?.text_tree ?? block?.text_tree,
  };
}

interface ListedDecision {
  readonly entry: DecisionEntry;
  readonly open: boolean;
  readonly placedAt: string | null;
}

function listedDecision(node: ListedNode): ListedDecision[] {
  const { decision, document } = node;
  if (decision === undefined) return [];
  const open = decision.answer_state === "open";
  const askedAt = node.kind === "ask" ? node.created_at : null;
  return [
    {
      entry: {
        ...decision,
        document:
          document?.block_id === undefined
            ? null
            : { artifact_id: document.artifact_id, block_id: document.block_id },
        node: { id: node.id, kind: node.kind },
        ref: node.address,
        state: node.state,
      },
      open,
      placedAt: open
        ? askedAt
        : (decision.answered_at ?? decision.resolution?.at ?? decision.changed_at ?? askedAt),
    },
  ];
}

function compareText(left: string, right: string): number {
  return left === right ? 0 : left < right ? -1 : 1;
}

function compareDecisions(left: ListedDecision, right: ListedDecision): number {
  if (left.open !== right.open) return left.open ? -1 : 1;
  if (left.placedAt !== right.placedAt) {
    if (left.placedAt === null) return -1;
    if (right.placedAt === null) return 1;
    const inTime = compareTimestamps(left.placedAt, right.placedAt);
    if (inTime !== 0) return inTime;
  }
  return (
    compareText(left.entry.node.kind, right.entry.node.kind) ||
    compareText(left.entry.node.id, right.entry.node.id)
  );
}

export function issueDecisionsOf(pages: readonly NodePage[]): IssueDecisions {
  return {
    entries: pages
      .flatMap((page) => page.items.flatMap(listedDecision))
      .sort(compareDecisions)
      .map(({ entry }) => entry),
    index_owed: pages.find((page) => page.index_owed !== undefined)?.index_owed,
  };
}
