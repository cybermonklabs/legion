import { expect, spyOn, test } from "bun:test";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent, IssueCoverage } from "../../api/types";
import DashboardTab from "../dashboard/DashboardTab";
import { decisionsRead, issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { coverageRead } from "../issue-page/spec-filter/spec-fixtures";

const coverageKey = ["issue", "CORE-1", "coverage"];
const plainKey = [...coverageKey, "plain"];
const path = "/api/v1/issues/CORE-1/coverage";

function newVersion(): DispatchEvent {
  const now = new Date().toISOString();
  return {
    actor: { id: "alice", kind: "user" },
    artifact_id: "artifact-spec",
    created_at: now,
    id: 12,
    issue_key: "CORE-1",
    notify: true,
    payload: {
      artifact_id: "artifact-spec",
      name: "spec.md",
      version: { authors: [], created_at: now, named: false, number: 2, summary: null },
    },
    project: "CORE",
    seq: 4,
    type: "artifact.version",
  };
}

function coverageAnswer(trees: boolean, round: number) {
  const answer = coverageRead(Array.from({ length: round }, (_, i) => `r${i + 1}`));
  return {
    ...answer,
    requirements: (answer.requirements ?? []).map((requirement, index) => ({
      ...requirement,
      text: `${trees ? "with trees" : "plain"} ${round}`,
      ...(trees
        ? { text_tree: { text: `Rule ${index + 1}, version ${round}`, type: "text" } }
        : {}),
    })),
  };
}

function visit(holdPlain?: Promise<void>) {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["legion-issue", "CORE-1"], { configured: false, state: null });
  const reads = [
    spyOn(api, "getIssue").mockResolvedValue(issueDetails()),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 0,
      offset: 0,
      rows: [],
      total: 0,
    }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([])),
    spyOn(api, "getIssueResults").mockResolvedValue({
      checks: [],
      issue: "CORE-1",
      verification_artifact_id: "",
    }),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    spyOn(api, "getArtifactBlocks").mockResolvedValue([]),
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] }),
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
  ];
  const original = globalThis.fetch;
  let asked = 0;
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = input instanceof Request ? input : undefined;
    const url = new URL(request?.url ?? String(input), "https://dispatch.test");
    if (url.pathname !== path) return Response.json([]);
    const trees = new Headers(init?.headers ?? request?.headers).get("dispatch-trees");
    const method = init?.method ?? request?.method ?? "GET";
    const round = ++asked;
    if (method !== "GET") return new Response(null, { status: 405 });
    if (trees === null) await holdPlain;
    return Response.json(coverageAnswer(trees === "1", round));
  }) as typeof fetch;

  function page(children: ReactNode) {
    return (
      <MemoryRouter initialEntries={["/issues/CORE-1"]}>
        <AppProviders client={client}>{children}</AppProviders>
      </MemoryRouter>
    );
  }
  const view = render(page(null));
  return {
    client,
    draw: (children: ReactNode) => view.rerender(page(children)),
    requests: (count: number) => expect(asked).toBe(count),
    refresh: () =>
      act(async () => {
        refreshQueries(client, eventRefreshTargets(newVersion(), "alice"));
      }),
    close: () => {
      view.unmount();
      globalThis.fetch = original;
      for (const read of reads) read.mockRestore();
      client.clear();
    },
  };
}

function dashboardShows(count: number) {
  expect(screen.getByRole("meter", { name: "Statements met" })).toHaveAttribute(
    "aria-valuemax",
    String(count)
  );
}

function treeAnswer(client: DispatchQueryClient, round: number) {
  const rows = client.getQueryData<IssueCoverage>(coverageKey)?.requirements;
  expect(rows).toHaveLength(round);
  expect(rows?.[0]).toMatchObject({
    text: `with trees ${round}`,
    text_tree: { text: `Rule 1, version ${round}`, type: "text" },
  });
}

function plainAnswer(client: DispatchQueryClient, round: number) {
  const rows = client.getQueryData<IssueCoverage>(plainKey)?.requirements;
  expect(rows).toHaveLength(round);
  expect(rows?.[0]?.text).toBe(`plain ${round}`);
  expect(rows?.[0]?.text_tree).toBeUndefined();
}

test("the new page's Dashboard draws the tree answer on load and refresh, in one read each", async () => {
  const page = visit();
  try {
    page.draw(<DashboardTab issueKey="CORE-1" page="new" />);
    for (const round of [1, 2]) {
      if (round === 2) await page.refresh();
      await waitFor(() => dashboardShows(round));
      treeAnswer(page.client, round);
      page.requests(round);
    }
    expect(page.client.getQueryData(plainKey)).toBeUndefined();
  } finally {
    page.close();
  }
});

test("Today draws only plain Coverage on load and refresh", async () => {
  const page = visit();
  try {
    page.draw(<DashboardTab issueKey="CORE-1" page="today" />);
    await waitFor(() => dashboardShows(1));
    page.requests(1);
    plainAnswer(page.client, 1);
    await page.refresh();
    await waitFor(() => dashboardShows(2));
    page.requests(2);
    plainAnswer(page.client, 2);
    expect(page.client.getQueryData(coverageKey)).toBeUndefined();
  } finally {
    page.close();
  }
});

for (const plain of ["fresh", "in flight"]) {
  test(`the new page's Dashboard draws trees when Today's plain Coverage is ${plain} on the same client`, async () => {
    const hold = Promise.withResolvers<void>();
    const page = visit(hold.promise);
    try {
      page.draw(<DashboardTab issueKey="CORE-1" key="today" page="today" />);
      await waitFor(() => page.requests(1));
      if (plain === "fresh") {
        hold.resolve();
        await waitFor(() => dashboardShows(1));
      }
      page.draw(<DashboardTab issueKey="CORE-1" key="new" page="new" />);
      await waitFor(() => dashboardShows(2));
      page.requests(2);
      treeAnswer(page.client, 2);
      hold.resolve();
      await waitFor(() => plainAnswer(page.client, 1));
      dashboardShows(2);
      treeAnswer(page.client, 2);
      await page.refresh();
      await waitFor(() => dashboardShows(3));
      treeAnswer(page.client, 3);
      expect(page.client.getQueryState(plainKey)?.isInvalidated).toBe(true);
      page.requests(3);
    } finally {
      hold.resolve();
      page.close();
    }
  });
}
