import type { IssueSummary } from "@legion/contracts";

import { inIssueListOrder } from "../lib/issue-order";
import { compareTimestamps } from "../lib/timestamps";

const bytes = (left: string, right: string): number => (left === right ? 0 : left < right ? -1 : 1);

const created = (left: IssueSummary, right: IssueSummary): number =>
  compareTimestamps(left.created_at, right.created_at) || bytes(left.key, right.key);

const SORTS: Record<string, (left: IssueSummary, right: IssueSummary) => number> = {
  closed_at: (left, right) =>
    left.closed_at === null || right.closed_at === null
      ? Number(left.closed_at === null) - Number(right.closed_at === null) ||
        bytes(left.key, right.key)
      : compareTimestamps(left.closed_at, right.closed_at) || bytes(left.key, right.key),
  created,
  rank: (left, right) => bytes(left.rank, right.rank) || created(left, right),
  status: inIssueListOrder,
};

const within = (at: string | null, from: string | null, to: string | null) =>
  (from === null || (at !== null && compareTimestamps(at, from) >= 0)) &&
  (to === null || (at !== null && compareTimestamps(at, to) < 0));

function isBelow(
  issue: IssueSummary,
  root: string,
  parents: ReadonlyMap<string, string | null>
): boolean {
  let above = parents.has(root) ? issue.parent : null;
  for (let links = 0; above !== null && links < 32; links += 1) {
    if (above === root) return issue.key !== root;
    above = parents.get(above) ?? null;
  }
  return false;
}

function matches(
  issue: IssueSummary,
  params: URLSearchParams,
  parents: ReadonlyMap<string, string | null>
): boolean {
  const among = (name: string, value: string) =>
    !params.has(name) || params.getAll(name).includes(value);
  const text = params.get("q")?.toLowerCase();
  const ancestor = params.get("ancestor");
  const advances = params.getAll("advances");
  const advanced = (issue.advances ?? [])
    .filter((entry) => params.get("own") !== "true" || !entry.inherited)
    .map(({ id }) => id);
  return (
    among("project", issue.key.slice(0, issue.key.lastIndexOf("-"))) &&
    among("key", issue.key) &&
    (ancestor === null || isBelow(issue, ancestor, parents)) &&
    among("status", issue.status) &&
    among("priority", String(issue.resolved_priority ?? "none")) &&
    params.getAll("label").every((label) => issue.labels?.includes(label)) &&
    (params.get("open") !== "true" || issue.status !== "done") &&
    (params.get("roots") !== "true" || issue.parent === null) &&
    (params.get("open_asks") !== "true" || issue.open_asks > 0) &&
    (params.get("claim") !== "unclaimed" || issue.claim === null) &&
    within(issue.updated_at, params.get("updated_from"), params.get("updated_to")) &&
    (advances.length === 0 ||
      advances.some((id) =>
        id === "none"
          ? advanced.length === 0
          : id === "any"
            ? advanced.length > 0
            : advanced.includes(id)
      )) &&
    within(issue.closed_at, params.get("closed_from"), params.get("closed_to")) &&
    (text === undefined ||
      issue.key.toLowerCase().includes(text) ||
      issue.title.toLowerCase().includes(text))
  );
}

export function issueListAnswer(rows: readonly IssueSummary[], address: string | URL) {
  const url = new URL(address, "http://dispatch.test");
  const params = url.searchParams;
  const sort = params.get("sort") ?? "status";
  const compare = SORTS[sort.replace("-", "")];
  if (compare === undefined) throw new Error(`no sort ${sort}`);
  const order = sort.startsWith("-")
    ? (left: IssueSummary, right: IssueSummary) => compare(right, left)
    : compare;
  const limit = Number(params.get("limit") ?? 50);
  if (limit > 250) throw new Error(`no page of ${limit}`);
  const offset = Number(params.get("offset") ?? 0);
  const parents = new Map(rows.map(({ key, parent }) => [key, parent]));
  const matching = rows.filter((issue) => matches(issue, params, parents)).sort(order);
  const token = params.get("page_token");
  const place = token === null ? undefined : (JSON.parse(token) as IssueSummary);
  const left = place === undefined ? matching : matching.filter((issue) => order(issue, place) > 0);
  const items = left.slice(offset, offset + limit);
  const last = items.at(-1);
  let next: string | null = null;
  if (last !== undefined && left.length > offset + limit) {
    const { closed_at, created_at, key, rank, status } = last;
    const after = new URLSearchParams(params);
    after.delete("offset");
    after.set("page_token", JSON.stringify({ closed_at, created_at, key, rank, status }));
    next = `${url.pathname}?${after}`;
  }
  return { items, limit, next, offset, total: matching.length };
}
