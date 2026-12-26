import type { DeliveryColorFacet, DeliveryPR } from "../../../api/types";
import { NO_COMPONENT, NO_ISSUE, NO_PRIORITY, NO_SESSION, PLACEHOLDER_LABELS } from "./facets";

export type ColorFacet = "repo" | "author" | "priority" | "component" | "parentAgent";

export const COLOR_FACET_OPTIONS: { value: ColorFacet; label: string }[] = [
  { value: "repo", label: "Repository" },
  { value: "author", label: "Author" },
  { value: "priority", label: "Priority" },
  { value: "component", label: "Component" },
  { value: "parentAgent", label: "Parent agent" },
];

export const COLOR_COUNT_KEYS: Record<ColorFacet, DeliveryColorFacet> = {
  repo: "repo",
  author: "author",
  priority: "priority",
  component: "component",
  parentAgent: "parent_agent",
};

export const COLOR_PALETTE = [
  "--color-series-1",
  "--color-series-2",
  "--color-series-3",
  "--color-series-4",
  "--color-series-5",
  "--color-series-6",
  "--color-series-7",
  "--color-series-8",
  "--color-series-9",
  "--color-series-10",
] as const;

export const PLACEHOLDER_COLOR = "--color-series-placeholder" as const;

export const OTHER_COLOR = "--color-series-other" as const;

export type SeriesToken =
  | (typeof COLOR_PALETTE)[number]
  | typeof PLACEHOLDER_COLOR
  | typeof OTHER_COLOR;

export function colorKeyFor(pr: DeliveryPR, colorBy: ColorFacet): string {
  switch (colorBy) {
    case "repo":
      return pr.repo;
    case "author":
      return pr.author;
    case "parentAgent":
      return pr.parent_agent ?? NO_SESSION;
    case "priority":
      if (pr.issue === null) return NO_ISSUE;
      return pr.priority ?? NO_PRIORITY;
    case "component":
      if (pr.issue === null) return NO_ISSUE;
      return (pr.components ?? [])[0] ?? NO_COMPONENT;
  }
}

export function buildColorScale(
  counts: Readonly<Record<string, number>>,
  chosen: readonly string[] = []
): Map<string, SeriesToken> {
  const scale = new Map<string, SeriesToken>();
  const ranked = Object.keys(counts).sort((a, b) => (counts[b] ?? 0) - (counts[a] ?? 0));
  const order = chosen.length === 0 ? ranked : [...new Set(chosen)];
  let next = 0;
  for (const key of order) {
    if (key in PLACEHOLDER_LABELS) continue;
    scale.set(key, COLOR_PALETTE[next % COLOR_PALETTE.length] ?? COLOR_PALETTE[0]);
    next += 1;
  }
  for (const key of ranked) {
    if (key in PLACEHOLDER_LABELS) scale.set(key, PLACEHOLDER_COLOR);
    else if (!scale.has(key)) scale.set(key, OTHER_COLOR);
  }
  return scale;
}
