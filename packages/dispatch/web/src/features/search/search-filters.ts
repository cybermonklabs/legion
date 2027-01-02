import type { Query } from "../../api/paths";

export interface SearchBarFilters {
  readonly project?: readonly string[];
  readonly status?: string;
  readonly author?: string;
  readonly updatedSince?: string;
}

export type SearchRequest = Omit<Query<"/api/v2/search-results", "get">, "q">;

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

export function searchFilterCount(filters: SearchBarFilters): number {
  return (
    (filters.project?.length ?? 0) +
    Number(filters.status !== undefined) +
    Number(filters.author !== undefined) +
    Number(filters.updatedSince !== undefined)
  );
}

export function searchRequest(filters: SearchBarFilters, numberProject?: string): SearchRequest {
  const since = filters.updatedSince === undefined ? undefined : pickedDay(filters.updatedSince);
  return {
    ...(filters.project === undefined || filters.project.length === 0
      ? {}
      : { project: [...filters.project] }),
    ...(numberProject === undefined ? {} : { number_project: numberProject }),
    ...(filters.status === undefined ? {} : { status: filters.status }),
    ...(filters.author === undefined ? {} : { author: filters.author }),
    ...(since === undefined ? {} : { from: since.toISOString() }),
  };
}
