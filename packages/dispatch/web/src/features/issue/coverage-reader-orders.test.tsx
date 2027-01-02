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
import { coverageRead, decisionsRead, issueDetails } from "../issue-page/issue-read-fixtures";
import { AppProviders } from "../issue-page/slots/stage-fixtures";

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

function visit() {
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

test("the Dashboard draws the tree answer on load and refresh, in one read each", async () => {
  const page = visit();
  try {
    page.draw(<DashboardTab issueKey="CORE-1" />);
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
