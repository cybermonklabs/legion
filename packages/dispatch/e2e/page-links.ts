import type { GraphEdge } from "@legion/contracts";

import { edgeCase, REPLACED_NAMES } from "../web/src/features/refs/edge-names";

export function asTheWholeReadNames(page: readonly GraphEdge[]): GraphEdge[] {
  return page.map((edge) => {
    if (REPLACED_NAMES.has(edge.kind)) {
      throw new Error(`the page names a link ${edge.kind}, and it was asked for by the newer name`);
    }
    return { ...edge, kind: edgeCase(edge.kind, edge.node.kind) };
  });
}
