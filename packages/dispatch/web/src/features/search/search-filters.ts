import type { SearchResultKind } from "../../api/types";

import { statusText } from "../project/board-model";

export interface SearchBarFilters {
  readonly project?: string;
  readonly status?: string;
  readonly author?: string;
  readonly updatedSince?: string;
}

export type SearchFilterName = "project" | "status" | "author" | "updatedSince";

export interface SearchFilterChip {
  readonly name: SearchFilterName;
  readonly label: string;
}

export interface SearchRequest {
  readonly project?: string;
  readonly number_project?: string;
  readonly status?: string;
  readonly author?: string;
  readonly updated_since?: string;
  readonly keywords_only?: boolean;
  readonly kind?: SearchResultKind[];
  readonly limit?: number;
}

function pickedDay(day: string): Date | undefined {
  const [year, month, date] = day.split("-").map(Number);
  if (year === undefined || month === undefined || date === undefined) {
    return undefined;
  }
  const picked = new Date(year, month - 1, date);
  return Number.isNaN(picked.getTime()) ? undefined : picked;
}

export function dayText(day: string, today: Date = new Date()): string {
  const picked = pickedDay(day);
  if (picked === undefined) {
    return day;
  }
  return new Intl.DateTimeFormat(undefined, {
    day: "numeric",
    month: "long",
    ...(picked.getFullYear() === today.getFullYear() ? {} : { year: "numeric" }),
  }).format(picked);
}

export function searchFilterChips(
  filters: SearchBarFilters,
  today: Date = new Date()
): SearchFilterChip[] {
  const chips: SearchFilterChip[] = [];
  if (filters.project !== undefined) {
    chips.push({ label: `Project ${filters.project}`, name: "project" });
  }
  if (filters.status !== undefined) {
    chips.push({ label: `Status ${statusText(filters.status)}`, name: "status" });
  }
  if (filters.author !== undefined) {
    chips.push({ label: `Author ${filters.author}`, name: "author" });
  }
  if (filters.updatedSince !== undefined) {
    chips.push({
      label: `Updated since ${dayText(filters.updatedSince, today)}`,
      name: "updatedSince",
    });
  }
  return chips;
}

export function searchRequest(filters: SearchBarFilters, numberProject?: string): SearchRequest {
  const since = filters.updatedSince === undefined ? undefined : pickedDay(filters.updatedSince);
  return {
    ...(filters.project === undefined ? {} : { project: filters.project }),
    ...(numberProject === undefined ? {} : { number_project: numberProject }),
    ...(filters.status === undefined ? {} : { status: filters.status }),
    ...(filters.author === undefined ? {} : { author: filters.author }),
    ...(since === undefined ? {} : { updated_since: since.toISOString() }),
  };
}
