import type { GraphEdge } from "@legion/contracts";

const NAMES_BY_SOURCE: Readonly<Record<string, Readonly<Record<string, string>>>> = {
  needs: { component: "depends_on", issue: "blocked_by" },
  part_of: { artifact: "attached_to", issue: "child_of" },
};

export function edgeCase(kind: GraphEdge["kind"], source: string): GraphEdge["kind"] {
  return NAMES_BY_SOURCE[kind]?.[source] ?? kind;
}
