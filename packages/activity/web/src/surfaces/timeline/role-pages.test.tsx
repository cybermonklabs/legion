import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { Receipt, Selection } from "../../../../shared/contract";
import { apiRoutes } from "../../../../shared/page-markers";
import type { RoleRow, Timeline } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";

const window = { from: "2025-01-01T00:00:00.000Z", to: "2025-01-02T00:00:00.000Z" };
const { fireEvent, render, waitFor, within } = await registerDom(
  `http://activity.test/timeline?experiment=big&from=${window.from}&to=${window.to}`
);
const { default: timeline, minimapChunk } = await import("./index");

const selection: Selection = { scope: { kind: "experiments", ids: ["big"] }, window };
const receipt: Receipt = {
  scope: selection.scope,
  window,
  label: "Experiments: big",
  generation: "role-pages-generation",
  publishedAt: window.to,
  refreshError: null,
  coverage: [
    { source: "read model", host: null, through: window.to, state: "complete", detail: null },
  ],
};
const buckets = Array<number>(24).fill(0);
const measures = (work: number) => ({
  timeByState: { model: work },
  timeByPart: {
    work,
    waiting: 0,
    stalled: 0,
    interrupted: 0,
    outsideClassifier: 0,
    residualGap: 0,
    unknown: 0,
  },
  partialWorkSessions: 0,
  activityThrough: window.to,
});
const roles: RoleRow[] = Array.from({ length: 53 }, (_, i) => ({
  role: `role-${String(i).padStart(2, "0")}`,
  sessions: 1,
  buckets,
  ...measures((53 - i) * 60_000),
}));
const firstPage = roles.slice(0, 50);
const timelinePage: Timeline = {
  receipt,
  totals: { issues: 0, experiments: 1, sessions: roles.length, ...measures(0) },
  bucketMs: 3_600_000,
  density: buckets,
  issues: { rows: [], next: null },
  experiments: {
    rows: [{ id: "big", sessions: roles.length, buckets, ...measures(0), marks: [] }],
    next: null,
  },
};

test("an opened row shows its first page of roles, how many there are, and loads the next page", async () => {
  const roleReads: URLSearchParams[] = [];
  const fetchSpy = spyOn(globalThis, "fetch").mockImplementation((async (
    input: string | URL | Request
  ) => {
    const url = new URL(
      String(input instanceof Request ? input.url : input),
      "http://activity.test"
    );
    if (url.pathname === apiRoutes.timeline) return Response.json(timelinePage);
    if (url.pathname !== apiRoutes.timelineRoles)
      return Response.json(
        { error: { code: "not_found", message: url.pathname } },
        { status: 404 }
      );
    roleReads.push(url.searchParams);
    return Response.json(
      url.searchParams.get("cursor") === "second-page"
        ? { receipt, roles: { rows: roles.slice(50), next: null }, total: roles.length }
        : { receipt, roles: { rows: firstPage, next: "second-page" }, total: roles.length }
    );
  }) as typeof fetch);
  const chart = spyOn(minimapChunk, "load").mockImplementation(() =>
    Promise.reject(new Error("No chart in this test."))
  );
  const viewport = globalThis.innerHeight;
  Object.defineProperty(globalThis, "innerHeight", { value: 6_000, configurable: true });
  try {
    const { container } = render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <timeline.Component
          selection={selection}
          setSelection={() => {}}
          onWindowRead={() => {}}
          queryParameters={new URLSearchParams()}
          setQueryParameters={() => {}}
          ask={() => {}}
        />
      </QueryClientProvider>
    );
    const page = within(container);
    fireEvent.click(await page.findByRole("button", { name: "Expand big" }));
    const shown = await page.findByText(`Showing ${firstPage.length} of ${roles.length} roles`);
    expect(roleReads.map((params) => params.get("cursor"))).toEqual([null]);
    expect(roleReads[0]?.get("experimentId")).toBe("big");
    expect(page.getByText("Role 49")).toBeDefined();
    expect(page.queryByText("Role 50")).toBeNull();

    // A role query over the whole page computes the name and style of every row's buttons, so
    // the button is looked up beside the count it belongs to.
    const message = shown.parentElement;
    if (!message) throw new Error("The role count has no enclosing message.");
    fireEvent.click(within(message).getByRole("button", { name: "Load more roles" }));
    await page.findByText("Role 52");
    expect(roleReads.map((params) => params.get("cursor"))).toEqual([null, "second-page"]);
    await waitFor(() => expect(page.queryByText("Load more roles")).toBeNull());
    expect(page.queryByText(/^Showing /)).toBeNull();
  } finally {
    Object.defineProperty(globalThis, "innerHeight", { value: viewport, configurable: true });
    chart.mockRestore();
    fetchSpy.mockRestore();
  }
});
