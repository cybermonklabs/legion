import type { GraphEdge } from "@legion/contracts";

const NAMES_BY_SOURCE: Readonly<Record<string, Readonly<Record<string, string>>>> = {
  needs: { component: "depends_on", issue: "blocked_by" },
  part_of: { artifact: "attached_to", issue: "child_of" },
};

export const REPLACED_NAMES: ReadonlySet<string> = new Set([
  "answers",
  ...Object.values(NAMES_BY_SOURCE).flatMap((names) => Object.values(names)),
]);

export function edgeCase(kind: GraphEdge["kind"], source: string): GraphEdge["kind"] {
  if (kind === "answers") return "replies_to";
  return NAMES_BY_SOURCE[kind]?.[source] ?? kind;
}
