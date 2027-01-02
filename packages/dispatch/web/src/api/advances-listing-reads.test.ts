import { expect, test } from "bun:test";
import type { IssueSummary } from "@legion/contracts";
import { QueryClient, type QueryKey } from "@tanstack/react-query";
import { http } from "msw";
import { issueListAnswer } from "../__tests__/issue-list-answers";
import { issueSummary } from "../__tests__/issue-picks";
import { answerRequests } from "../__tests__/network";
import { advancesIssuesQuery, issueListingQuery, projectIssuesQuery } from "./queries";

const PAGE_AND_ONE = 251;
const shipIt = { id: "ship-it", inherited: false };

let numbered = 0;

const issues = (count: number, change: Partial<IssueSummary>, project = "CORE"): IssueSummary[] =>
  Array.from({ length: count }, () => {
    numbered += 1;
    return {
      ...issueSummary,
      created_at: new Date(Date.UTC(2026, 8, 9) - numbered * 60_000).toISOString(),
      key: `${project}-${numbered}`,
      rank: String(numbered).padStart(4, "0"),
      title: `Work ${numbered}`,
      ...change,
    };
  });

const parked = issues(PAGE_AND_ONE, {
  advances: [shipIt],
  labels: ["urgent"],
  status: "backlog",
});
const queued = issues(PAGE_AND_ONE, { advances: [shipIt], labels: ["urgent"], status: "todo" });
const inheriting = issues(2, { advances: [{ ...shipIt, inherited: true }], status: "todo" });
const unplanned = issues(PAGE_AND_ONE, { advances: [], status: "in_progress" });
const elsewhere = issues(
  2,
  { advances: [{ id: "cut-costs", inherited: false }], status: "retro" },
  "OTHER"
);
const closed = issues(PAGE_AND_ONE, {
  advances: [shipIt],
  closed_at: "2026-09-10T00:00:00Z",
  labels: ["urgent"],
  status: "done",
});
const rows = [...parked, ...queued, ...inheriting, ...unplanned, ...elsewhere, ...closed];
const shipping = [...parked, ...queued, ...inheriting, ...closed];

const withMove = (issue: IssueSummary): IssueSummary =>
  issue.status === "backlog"
    ? {
        ...issue,
        moved_at: "2026-09-10T00:00:00Z",
        moved_by: { id: "alice", kind: "user" },
      }
    : issue;

function answerIssues() {
  const offered = new Set<string>();
  const sent: { readonly address: string; readonly query: URLSearchParams }[] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const { pathname, search, searchParams: query } = new URL(request.url);
      sent.push({ address: `${pathname}${search}`, query });
      const page = issueListAnswer(rows, request.url);
      if (page.next !== null) offered.add(page.next);
      return Response.json(
        query.get("moved") === "true" ? { ...page, items: page.items.map(withMove) } : page
      );
    })
  );
  return { offered, sent };
}

const WALK_PARAMETERS: ReadonlySet<string> = new Set([
  "closed_from",
  "closed_to",
  "limit",
  "page_token",
  "sort",
  "status",
]);

interface Listing {
  readonly name: string;
  readonly options: ReturnType<typeof issueListingQuery>;
  readonly key: QueryKey;
  readonly filters: Readonly<Record<string, string[]>>;
  readonly wanted: IssueSummary[];
}

const listings: Listing[] = [
  {
    name: "a named priority",
    options: advancesIssuesQuery({ advances: "ship-it" }),
    key: ["issues", "advances", "ship-it"],
    filters: { advances: ["ship-it"] },
    wanted: shipping,
  },
  {
    name: "a named priority with an empty list of statuses",
    options: advancesIssuesQuery({ advances: "ship-it", statuses: [] }),
    key: ["issues", "advances", "ship-it", "status"],
    filters: { advances: ["ship-it"] },
    wanted: shipping,
  },
  {
    name: "no priority",
    options: advancesIssuesQuery({ advances: "none" }),
    key: ["issues", "advances", "none"],
    filters: { advances: ["none"] },
    wanted: unplanned,
  },
  {
    name: "any priority",
    options: advancesIssuesQuery({ advances: "any" }),
    key: ["issues", "advances", "any"],
    filters: { advances: ["any"] },
    wanted: [...parked, ...queued, ...inheriting, ...elsewhere, ...closed],
  },
  {
    name: "own issues",
    options: advancesIssuesQuery({ advances: "ship-it", own: true }),
    key: ["issues", "advances", "ship-it", "own"],
    filters: { advances: ["ship-it"], own: ["true"] },
    wanted: [...parked, ...queued, ...closed],
  },
  {
    name: "named statuses",
    options: advancesIssuesQuery({ advances: "ship-it", statuses: ["todo"] }),
    key: ["issues", "advances", "ship-it", "status", "todo"],
    filters: { advances: ["ship-it"], status: ["todo"] },
    wanted: [...queued, ...inheriting],
  },
  {
    name: "moved issues",
    options: advancesIssuesQuery({ advances: "ship-it", moved: true }),
    key: ["issues", "advances", "ship-it", "moved"],
    filters: { advances: ["ship-it"], moved: ["true"] },
    wanted: shipping.map(withMove),
  },
  {
    name: "a priority's open issues",
    options: advancesIssuesQuery({ advances: "ship-it", own: false, moved: false }, true),
    key: ["issues", "advances", "ship-it", "open"],
    filters: { advances: ["ship-it"], open: ["true"] },
    wanted: [...parked, ...queued, ...inheriting],
  },
  {
    name: "a project",
    options: issueListingQuery({ project: "CORE" }),
    key: ["issues", "project", "CORE"],
    filters: { project: ["CORE"] },
    wanted: [...parked, ...queued, ...inheriting, ...unplanned, ...closed],
  },
  {
    name: "a project's open issues with a label",
    options: projectIssuesQuery("CORE", ["urgent"], true),
    key: ["issues", "project", "CORE", "labels", ["urgent"], "open"],
    filters: { project: ["CORE"], label: ["urgent"], open: ["true"] },
    wanted: [...parked, ...queued],
  },
];

test.each(listings)(
  "the list of $name comes back whole under its cache key, with its filters on every request",
  async ({ filters, key, options, wanted }) => {
    const { offered, sent } = answerIssues();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      expect(wanted.length).toBeGreaterThan(250);
      expect(await client.fetchQuery(options)).toEqual(wanted);
      expect(client.getQueryData<IssueSummary[]>(key)).toEqual(wanted);

      for (const { query } of sent) {
        for (const [name, values] of Object.entries(filters)) {
          expect(query.getAll(name)).toEqual(values);
        }
        expect(
          [...query.keys()].filter((name) => !(name in filters) && !WALK_PARAMETERS.has(name))
        ).toEqual([]);
      }
      const continued = sent.filter(({ query }) => query.has("page_token"));
      expect(continued.length).toBeGreaterThan(0);
      expect(continued.filter(({ address }) => !offered.has(address))).toEqual([]);
      const limits = sent.map(({ query }) => query.get("limit"));
      const pages = limits.slice("status" in filters ? 0 : 1, -1);
      expect(limits.at(0)).toBe("status" in filters ? "250" : "0");
      expect(pages.every((limit) => limit === "250")).toBe(true);
      expect(limits.at(-1)).toBe("0");
    } finally {
      client.clear();
    }
  }
);
