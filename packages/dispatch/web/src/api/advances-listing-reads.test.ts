import { expect, test } from "bun:test";
import type { IssueSummary } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { http } from "msw";
import { issue } from "../__tests__/issue-picks";
import { answerRequests } from "../__tests__/network";
import { issuePageOf } from "../features/project/issue-page-fixture";
import type { AdvancesListing } from "../features/project/issues-table-data";
import { advancesIssuesQuery, issueListingQuery, projectIssuesQuery } from "./queries";

const rows: IssueSummary[] = Array.from({ length: 251 }, (_, index) => ({
  ...issue,
  key: `CORE-${index + 1}`,
  number: index + 1,
  rank: String(index).padStart(4, "0"),
  open_asks: 0,
  progress: { tasks: null, children: null },
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  title: `Work ${index + 1}`,
}));

function answerIssues() {
  const sent: Record<string, string>[] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const query = new URL(request.url).searchParams;
      sent.push(Object.fromEntries(query));
      const { issues: items, ...page } = issuePageOf(rows, {
        limit: Number(query.get("limit")),
        offset: Number(query.get("offset")),
      });
      return Response.json({ ...page, items, next: null });
    })
  );
  return sent;
}

const inPages = (query: Record<string, string>) => [
  { ...query, limit: "250", offset: "0" },
  { ...query, limit: "250", offset: "249" },
];

async function readAdvances(listing: AdvancesListing) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    return await client.fetchQuery(advancesIssuesQuery(listing));
  } finally {
    client.clear();
  }
}

const listings: {
  readonly name: string;
  readonly listing: AdvancesListing;
  readonly query: Record<string, string>;
}[] = [
  { name: "one priority", listing: { advances: "ship-it" }, query: { advances: "ship-it" } },
  {
    name: "no statuses",
    listing: { advances: "ship-it", statuses: [] },
    query: { advances: "ship-it" },
  },
  { name: "no priority", listing: { advances: "none" }, query: { advances: "none" } },
  { name: "any priority", listing: { advances: "any" }, query: { advances: "any" } },
  {
    name: "own issues",
    listing: { advances: "ship-it", own: true },
    query: { advances: "ship-it", own: "true" },
  },
  {
    name: "named statuses",
    listing: { advances: "ship-it", statuses: ["todo"] },
    query: { advances: "ship-it", status: "todo" },
  },
  {
    name: "moved issues",
    listing: { advances: "ship-it", moved: true },
    query: { advances: "ship-it", moved: "true" },
  },
];

test.each(listings)("reads the list of $name in bounded pages", async ({ listing, query }) => {
  const sent = answerIssues();
  expect(await readAdvances(listing)).toEqual(rows);
  expect(sent).toEqual(inPages(query));
});

test("an open priority query walks the open list under its existing cache key", async () => {
  const sent = answerIssues();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const options = advancesIssuesQuery({ advances: "ship-it", own: false, moved: false }, true);
    expect(await client.fetchQuery(options)).toEqual(rows);
    expect(client.getQueryData<IssueSummary[]>(["issues", "advances", "ship-it", "open"])).toEqual(
      rows
    );
    expect(sent).toEqual(inPages({ advances: "ship-it", open: "true" }));
  } finally {
    client.clear();
  }
});

test("project listings are read in bounded pages with their label and open filters", async () => {
  const sent = answerIssues();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    expect(await client.fetchQuery(issueListingQuery({ project: "CORE" }))).toEqual(rows);
    expect(await client.fetchQuery(projectIssuesQuery("CORE", ["urgent"], true))).toEqual(rows);
    expect(sent).toEqual([
      ...inPages({ project: "CORE" }),
      ...inPages({ project: "CORE", label: "urgent", open: "true" }),
    ]);
  } finally {
    client.clear();
  }
});
