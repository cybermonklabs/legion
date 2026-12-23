import type { DeliveryFacet, DeliveryPR } from "../../../api/types";

export type ReworkFacet = "value" | "rework";
export type DeployedFacet = DeliveryPR["deployed_status"];

export const NO_ISSUE = "__no_issue__";
export const NO_PRIORITY = "__no_priority__";
export const NO_COMPONENT = "__no_component__";
export const NO_SESSION = "__no_session__";

export const PLACEHOLDER_LABELS: Record<string, string> = {
  [NO_ISSUE]: "No issue",
  [NO_PRIORITY]: "No priority",
  [NO_COMPONENT]: "No component",
  [NO_SESSION]: "No session",
};

export const DEPLOYED_LABELS: Record<DeployedFacet, string> = {
  deployed: "deployed",
  waiting: "waiting",
  not_tracked: "not tracked",
};

export const REWORK_LABELS: Record<ReworkFacet, string> = { value: "value", rework: "rework" };

export function prCount(count: number): string {
  return `${count} PR${count === 1 ? "" : "s"}`;
}

export function ownEntry<T>(table: Readonly<Record<string, T>>, key: string): T | undefined {
  return Object.hasOwn(table, key) ? table[key] : undefined;
}

const PRIORITY_SELECTION = /^[pP]?([0-3])$/;

export function priorityValues(values: readonly string[]): string[] {
  return [
    ...new Set(
      values.map((value) => {
        const digit = PRIORITY_SELECTION.exec(value)?.[1];
        return digit === undefined ? value : `P${digit}`;
      })
    ),
  ];
}

export function shortRepoLabel(allRepoKeys: readonly string[], repo: string): string {
  const slash = repo.indexOf("/");
  if (slash === -1) return repo;
  const bare = repo.slice(slash + 1);
  const collides = allRepoKeys.some(
    (other) => other !== repo && other.slice(other.indexOf("/") + 1) === bare
  );
  return collides ? repo : bare;
}

export interface Filters {
  repo: string[];
  parentAgent: string[];
  session: string[];
  issue: string[];
  priority: string[];
  component: string[];
  author: string[];
  rework: string[];
  deployed: string[];
  search: string;
}

export type FacetKey = Exclude<keyof Filters, "search">;

export const FACET_PARAMS: Record<FacetKey, DeliveryFacet> = {
  repo: "repo",
  parentAgent: "parent_agent",
  session: "session",
  issue: "issue",
  priority: "priority",
  component: "component",
  author: "author",
  rework: "rework",
  deployed: "deployed",
};

export const FACET_KEYS = Object.keys(FACET_PARAMS) as FacetKey[];
