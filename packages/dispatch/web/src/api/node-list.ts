import type {
  Actor,
  DecisionEntry as OldDecisionEntry,
  DisplayTree,
  IndexOwed,
  ReferenceTarget,
} from "@legion/contracts";
import { referenceSpans } from "@legion/contracts/reference-spans";
import { stepCharacters } from "@legion/contracts/text-cut";
import { compareTimestamps } from "../lib/timestamps";

type NodeDecision = Omit<OldDecisionEntry, "document" | "node" | "ref" | "state">;

export interface ListedNode {
  readonly address: string;
  readonly ambiguous?: boolean;
  readonly ask?: { readonly part?: "answer" | "option" | "question" };
  readonly block?: {
    readonly index_owed?: boolean;
    readonly pin?: { readonly text: string; readonly text_tree?: DisplayTree };
    readonly text: string;
    readonly text_tree?: DisplayTree;
  };
  readonly created_at: string | null;
  readonly decision?: NodeDecision;
  readonly deleted_at?: string;
  readonly deleted_by?: Actor;
  readonly document: {
    readonly address: string;
    readonly artifact_id: string;
    readonly block_id?: string;
    readonly name: string;
  } | null;
  readonly edited_at?: string;
  readonly finding?: { readonly text: string; readonly text_tree?: DisplayTree };
  readonly href: string;
  readonly id: string;
  readonly issue?: { readonly status: string };
  readonly kind: string;
  readonly made_by?: Actor;
  readonly question_document?: string | null;
  readonly ref?: string;
  readonly relations?: readonly ("authored_by" | "delivered_to")[];
  readonly state: "gone" | "live" | "overtaken" | "proposed" | "settled";
  readonly title: string;
  readonly title_tree?: DisplayTree;
}

export interface NodePage {
  readonly index_owed?: IndexOwed;
  readonly items: readonly ListedNode[];
  readonly next: string | null;
  readonly total: number;
}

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

export const NODE_ADDRESSES_MAX = 200;

/** What a read of nodes by their addresses sends beside the addresses. */
export const BY_ADDRESS = { include: ["made_by"], limit: NODE_ADDRESSES_MAX } as const;

export const decisionsOf = (issue: string, view: "spec-marks" | undefined) => ({
  issue,
  kind: "decision",
  limit: NODE_PAGE_MAX,
  view,
});

const BLOCK_NAME_CHARACTERS = 480;

function blockName(text: string): string {
  const end = stepCharacters(text, 0, BLOCK_NAME_CHARACTERS);
  if (end === text.length) return text;
  const split = referenceSpans(text).find((span) => span.start < end && end < span.end);
  return text.slice(0, split?.start ?? end).trimEnd();
}

export interface ReferenceTargetsAnswer {
  readonly targets: readonly ReferenceTarget[];
}

export function referenceTargetOf(node: ListedNode): ReferenceTarget {
  const { ask, block, document, finding, issue } = node;
  const isBlock = node.kind === "block" || node.kind === "finding" || block !== undefined;
  return {
    ambiguous: node.ambiguous,
    ask_part: ask?.part,
    author: node.made_by,
    deleted_at: node.deleted_at,
    deleted_by: node.deleted_by,
    document_name: document?.name,
    edited_at: node.edited_at,
    gone: node.state === "gone",
    index_owed: block?.index_owed,
    kind: isBlock ? "block" : node.kind,
    name: isBlock ? blockName(finding?.text || block?.pin?.text || block?.text || "") : node.title,
    name_tree: isBlock ? undefined : node.title_tree,
    pin: block?.pin,
    ref: node.ref ?? node.address,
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

/** The open questions first, then what was decided, each oldest first. */
export function issueDecisionsOf(pages: readonly NodePage[]): IssueDecisions {
  return {
    entries: pages
      .flatMap((page) => page.items.flatMap(listedDecision))
      .sort(compareDecisions)
      .map(({ entry }) => entry),
    index_owed: pages.find((page) => page.index_owed !== undefined)?.index_owed,
  };
}
