import { expect, spyOn, test } from "bun:test";
import { useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { issueQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent, IssueCoverage, IssueDetails } from "../../api/types";
import { composerNameOf } from "../conversation/composer-names";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import DashboardTab from "../dashboard/DashboardTab";
import { goneDrafts, KEPT_FOR_STATEMENT, keptLines } from "../issue-page/composer-fixture";
import { decisionsRead, issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { FootSlot } from "../issue-page/slots/foot";
import { ProvidersSlot } from "../issue-page/slots/providers";
import { AppProviders, stubViewRowReads } from "../issue-page/slots/stage-fixtures";
import { ViewRowSlot } from "../issue-page/slots/view-row";
import { coverageRead } from "../issue-page/spec-filter/spec-fixtures";

const coverageKey = ["issue", "CORE-1", "coverage"];
const plainKey = [...coverageKey, "plain"];
const route = { key: "CORE-1", kind: "issue" } as const;
const conversation = { key: "CORE-1", kind: "conversation" } as const;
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

function visit(
  issue = Promise.resolve(issueDetails()),
  holdPlain?: Promise<void>,
  address = "/issues/CORE-1"
) {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["legion-issue", "CORE-1"], { configured: false, state: null });
  const restore = stubViewRowReads([
    spyOn(api, "getIssue").mockReturnValue(issue),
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
  ]);
  const original = globalThis.fetch;
  const reads: { method: string; url: string; trees: string | null }[] = [];
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = input instanceof Request ? input : undefined;
    const url = new URL(request?.url ?? String(input), "https://dispatch.test");
    if (!url.pathname.includes("/coverage")) return Response.json([]);
    const trees = new Headers(init?.headers ?? request?.headers).get("dispatch-trees");
    const method = init?.method ?? request?.method ?? "GET";
    const round = reads.push({ method, trees, url: url.pathname + url.search });
    if (trees === null) await holdPlain;
    return Response.json(coverageAnswer(trees === "1", round));
  }) as typeof fetch;

  function page(children: ReactNode) {
    return (
      <MemoryRouter initialEntries={[address]}>
        <AppProviders client={client}>{children}</AppProviders>
      </MemoryRouter>
    );
  }
  const view = render(page(null));
  return {
    client,
    draw: (children: ReactNode) => view.rerender(page(children)),
    requests: (...headers: (string | null)[]) => {
      expect(reads).toEqual(headers.map((trees) => ({ method: "GET", trees, url: path })));
    },
    refresh: () =>
      act(async () => {
        refreshQueries(client, eventRefreshTargets(newVersion(), "alice"));
      }),
    close: () => {
      view.unmount();
      globalThis.fetch = original;
      restore();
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

function rowShows(count: number) {
  const row = screen.getByTestId("issue-presets");
  expect(row.querySelector('[data-preset-count="spec"]')?.textContent).toBe(String(count));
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

for (const rowFirst of [true, false]) {
  const order = rowFirst ? "outline first" : "Dashboard first";
  test(`new page, ${order}: both readers draw the same tree answer on load and refresh`, async () => {
    const page = visit();
    const props = { issue: issueDetails(), route };
    const row = <ViewRowSlot {...props} />;
    const dashboard = <DashboardTab issueKey="CORE-1" page="new" />;
    try {
      page.draw(
        <ProvidersSlot {...props}>
          {rowFirst ? row : dashboard}
          {rowFirst ? dashboard : row}
        </ProvidersSlot>
      );
      const drawn = (round: number) =>
        waitFor(() => {
          rowShows(round);
          dashboardShows(round);
          treeAnswer(page.client, round);
        });
      await drawn(1);
      page.requests("1");
      await page.refresh();
      await drawn(2);
      page.requests("1", "1");
      expect(page.client.getQueryData(plainKey)).toBeUndefined();
    } finally {
      page.close();
    }
  });
}

test("Today draws only plain Coverage on load and refresh", async () => {
  const page = visit();
  try {
    page.draw(<DashboardTab issueKey="CORE-1" page="today" />);
    await waitFor(() => dashboardShows(1));
    page.requests(null);
    plainAnswer(page.client, 1);
    await page.refresh();
    await waitFor(() => dashboardShows(2));
    page.requests(null, null);
    plainAnswer(page.client, 2);
    expect(page.client.getQueryData(coverageKey)).toBeUndefined();
  } finally {
    page.close();
  }
});

function Outline({ rowFirst }: { rowFirst: boolean }): ReactNode {
  const issue = useQuery(issueQuery("CORE-1", true));
  if (issue.data === undefined) return <output>Loading issue</output>;
  const props = { issue: issue.data, route: conversation };
  const row = <ViewRowSlot {...props} contentsPaned />;
  const foot = <FootSlot {...props} />;
  return (
    <ProvidersSlot {...props}>
      {rowFirst ? row : foot}
      {rowFirst ? foot : row}
    </ProvidersSlot>
  );
}

for (const rowFirst of [true, false]) {
  const order = rowFirst ? "row before foot" : "foot before row";
  test(`cold outline, ${order}: load and refresh each draw one tree answer`, async () => {
    const issue = Promise.withResolvers<IssueDetails>();
    const page = visit(issue.promise, undefined, "/issues/CORE-1/conversation");
    const drafts = unsentDraftsOf(page.client);
    const name = composerNameOf(["issue-composer", "CORE-1"]);
    for (const version of [1, 2]) {
      drafts.keepAway(name, {
        draft: { body: `My note on version ${version}`, replacement: "" },
        owner: { issueKey: "CORE-1", kind: "issue" },
        replyTo: null,
        statement: { artifact: "spec", quote: `Rule 1, version ${version}`, row: "spec#b-r1" },
      });
    }
    const offered = () => goneDrafts().map((offer) => offer.draft);
    try {
      page.draw(<Outline rowFirst={rowFirst} />);
      expect(screen.getByText("Loading issue")).toBeDefined();
      page.requests();
      issue.resolve(issueDetails());
      await waitFor(() => rowShows(1));
      await waitFor(() => expect(offered()).toEqual(["My note on version 2"]));
      expect(keptLines()).toEqual([KEPT_FOR_STATEMENT]);
      treeAnswer(page.client, 1);
      page.requests("1");
      await page.refresh();
      await waitFor(() => rowShows(2));
      await waitFor(() => expect(offered()).toEqual(["My note on version 1"]));
      expect(keptLines()).toEqual([KEPT_FOR_STATEMENT]);
      treeAnswer(page.client, 2);
      page.requests("1", "1");
    } finally {
      page.close();
    }
  });
}

for (const plain of ["fresh", "in flight"]) {
  test(`outline draws trees when Today's plain Coverage is ${plain} on the same client`, async () => {
    const hold = Promise.withResolvers<void>();
    const page = visit(undefined, hold.promise);
    try {
      page.draw(<DashboardTab issueKey="CORE-1" page="today" />);
      await waitFor(() => page.requests(null));
      if (plain === "fresh") {
        hold.resolve();
        await waitFor(() => dashboardShows(1));
      }
      page.draw(<Outline rowFirst />);
      await waitFor(() => rowShows(2));
      page.requests(null, "1");
      treeAnswer(page.client, 2);
      hold.resolve();
      await waitFor(() => plainAnswer(page.client, 1));
      rowShows(2);
      treeAnswer(page.client, 2);
      await page.refresh();
      await waitFor(() => rowShows(3));
      treeAnswer(page.client, 3);
      expect(page.client.getQueryState(plainKey)?.isInvalidated).toBe(true);
      page.requests(null, "1", "1");
    } finally {
      hold.resolve();
      page.close();
    }
  });
}
