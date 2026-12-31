import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { http } from "msw";

import { issue } from "../__tests__/issue-picks";
import { answerRequests } from "../__tests__/network";
import { issuePageOf } from "../features/project/issue-page-fixture";
import type { AdvancesListing } from "../features/project/issues-table-data";
import { advancesIssuesQuery, issueListingQuery, projectIssuesQuery } from "./queries";
import type { IssueSummary } from "./types";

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
      return Response.json(
        issuePageOf(rows, {
          limit: Number(query.get("limit")),
          offset: Number(query.get("offset")),
        })
      );
    })
  );
  return sent;
}

async function readAdvances(listing: AdvancesListing) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    return await client.fetchQuery(advancesIssuesQuery(listing));
  } finally {
    client.clear();
  }
}

test.each([{ advances: "ship-it" }, { advances: "ship-it", statuses: [] }])(
  "reads $advances in bounded pages with statuses=$statuses",
  async (listing) => {
    const sent = answerIssues();
    expect(await readAdvances(listing)).toEqual(rows);
    expect(sent).toEqual([
      { advances: "ship-it", limit: "250", offset: "0" },
      { advances: "ship-it", limit: "250", offset: "249" },
    ]);
  }
);

const bothPages = (query: Record<string, string>) => [
  { ...query, limit: "250", offset: "0" },
  { ...query, limit: "250", offset: "249" },
];

const narrowed: {
  readonly name: string;
  readonly listing: AdvancesListing;
  readonly query: Record<string, string>;
}[] = [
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

test.each(narrowed)("reads every page of $name", async ({ listing, query }) => {
  const sent = answerIssues();
  expect(await readAdvances(listing)).toEqual(rows);
  expect(sent).toEqual(bothPages(query));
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
    expect(sent).toEqual([
      { advances: "ship-it", open: "true", limit: "250", offset: "0" },
      { advances: "ship-it", open: "true", limit: "250", offset: "249" },
    ]);
  } finally {
    client.clear();
  }
});

test("project listings read every page and keep their label and open filters", async () => {
  const sent = answerIssues();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    expect(await client.fetchQuery(issueListingQuery({ project: "CORE" }))).toEqual(rows);
    expect(await client.fetchQuery(projectIssuesQuery("CORE", ["urgent"], true))).toEqual(rows);
    expect(sent).toEqual([
      ...bothPages({ project: "CORE" }),
      ...bothPages({ project: "CORE", label: "urgent", open: "true" }),
    ]);
  } finally {
    client.clear();
  }
});
