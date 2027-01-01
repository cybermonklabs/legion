import type {
  ReferenceDirectionV2,
  ReferenceSummaryRowV2,
  ReferenceSummaryV2,
} from "@legion/contracts/dispatch-api-v2";

interface HeldRows {
  readonly deliberate?: ReferenceSummaryRowV2[];
  readonly limit?: number;
  readonly mentions?: ReferenceSummaryRowV2[];
  readonly total?: number;
}

function heldDirection({
  deliberate = [],
  limit = 50,
  mentions = [],
  total = mentions.length,
}: HeldRows): ReferenceDirectionV2 {
  return { deliberate, mentions: { items: mentions, limit, offset: 0, total } };
}

export function referenceSummary({
  linkedFrom = {},
  links = {},
}: {
  readonly linkedFrom?: HeldRows;
  readonly links?: HeldRows;
} = {}): ReferenceSummaryV2 {
  return { linked_from: heldDirection(linkedFrom), links: heldDirection(links) };
}
