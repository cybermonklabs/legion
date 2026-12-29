import type {
  GraphEdgeWithTrees,
  GraphExcerpt,
  GraphNode,
  IssueReferences,
  ReferenceDisclosureClassPage,
  ReferenceDisclosureSummary,
  ReferenceLink,
  ReferenceSummarySide,
} from "./dispatch-api.generated";

export type GraphEdge = Omit<GraphEdgeWithTrees, "excerpt"> & { readonly excerpt?: GraphExcerpt };

export type GraphEdgeKind =
  | "mentions"
  | "child_of"
  | "blocked_by"
  | "attached_to"
  | "anchored_to"
  | "owned_by"
  | "replies_to"
  | "answers"
  | "followed_by"
  | "part_of"
  | "depends_on"
  | "affects"
  | "changed_by_run"
  | "has_kind"
  | "triggered_by"
  | "constrained_by"
  | "prevented_by"
  | "authored_by"
  | (string & {});

export type IssueReferencesAnswer = Omit<IssueReferences, "links" | "linked_from"> &
  Partial<Pick<IssueReferences, "links" | "linked_from">>;

export type IssueReferenceClassesAnswer = ReferenceSummarySide;

export type IssueReferencesSummaryAnswer = ReferenceDisclosureSummary;

export type ReferenceKindClass = NonNullable<ReferenceDisclosureClassPage["kind_class"]>;

export type IssueReferenceClassPageAnswer = ReferenceDisclosureClassPage;

export function graphNodeKey(node: Pick<GraphNode, "kind" | "id" | "ref">): string {
  return node.ref ?? `${node.kind} ${node.id}`;
}

export interface IssueReferenceSections {
  readonly references: readonly { readonly row: ReferenceLink; readonly alsoReferences: boolean }[];
  readonly referencedBy: readonly ReferenceLink[];
}

export function issueReferenceSections(
  answer: Pick<IssueReferencesAnswer, "links" | "linked_from">
): IssueReferenceSections {
  const links = answer.links ?? [];
  const linkedFrom = answer.linked_from ?? [];
  const linked = new Set(links.map((row) => graphNodeKey(row.node)));
  const linking = new Set(linkedFrom.map((row) => graphNodeKey(row.node)));
  return {
    references: links.map((row) => ({ row, alsoReferences: linking.has(graphNodeKey(row.node)) })),
    referencedBy: linkedFrom.filter((row) => !linked.has(graphNodeKey(row.node))),
  };
}
