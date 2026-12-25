import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type Receipt, selectionFrom } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";

const { act, fireEvent, getConfig, render, within } = await registerDom(
  "http://activity.test/timeline"
);
// The Timeline imports React DOM after the test registers the browser environment.
const { default: timeline } = await import("./index");
const { happyDOM } = globalThis as unknown as {
  happyDOM: { setViewport(size: { width: number; height: number }): void };
};
happyDOM.setViewport({ width: 1200, height: 800 });

function untilRendered<T>(what: string, probe: () => T) {
  return getConfig().asyncWrapper(() => until(what, probe));
}

const window = { from: "2025-01-01T04:00:00.000Z", to: "2025-01-01T04:00:30.000Z" };
const query = new URLSearchParams({
  root: "DEMO-1",
  ...window,
  group: "DEMO-1",
  host: "host-a",
  session: "session-a",
});
const receipt: Receipt = {
  scope: { kind: "roots", roots: ["DEMO-1"] },
  window,
  label: "DEMO-1",
  generation: "gen-a",
  publishedAt: window.to,
  refreshError: null,
  coverage: [
    { source: "read model", host: null, through: window.to, state: "complete", detail: null },
  ],
};
const measures = {
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
};
const group = {
  key: "DEMO-1",
  title: "Demo row",
  status: "open",
  sessions: 2,
  buckets: [0],
  marks: [],
  ...measures,
};
const role = { role: "tester", sessions: 2, buckets: [0], ...measures };
const session = {
  host: "host-a",
  sessionId: "session-a",
  title: "Recorded test session",
  startedAt: window.from,
  endedAt: window.to,
  evidence: ["title"],
  buckets: [0],
  ...measures,
};

function serve(params = query, staleReads = 0, advanceGeneration = true) {
  let generation = receipt.generation;
  const requested: URL[] = [];
  const read: typeof fetch = Object.assign(
    async (input: Parameters<typeof fetch>[0]) => {
      const url = new URL(String(input), "http://activity.test");
      requested.push(url);
      const currentReceipt = { ...receipt, generation };
      switch (url.pathname) {
        case "/api/timeline":
          return Response.json({
            receipt: currentReceipt,
            totals: { issues: 1, sessions: 2, ...measures },
            bucketMs: 30_000,
            density: [0],
            issues: { rows: [group], next: null },
          });
        case "/api/timeline/roles":
          if (staleReads > 0) {
            staleReads--;
            if (advanceGeneration) generation = `${generation}-new`;
            return Response.json(
              { error: { code: "stale_generation", message: "The fixture refreshed." } },
              { status: 409 }
            );
          }
          return Response.json({ receipt: currentReceipt, roles: [role] });
        case "/api/timeline/sessions":
          return Response.json({
            receipt: currentReceipt,
            sessions:
              url.searchParams.get("cursor") === "next"
                ? { rows: [session], next: null }
                : {
                    rows: [{ ...session, sessionId: "session-b", title: "Other session" }],
                    next: "next",
                  },
          });
        case "/api/timeline/transcript":
          return Response.json({
            receipt: currentReceipt,
            entries: {
              rows: [
                { id: "entry", at: window.from, kind: "user", text: "This transcript is open." },
              ],
              next: null,
            },
          });
        default:
          throw new Error(`Unexpected request ${url.pathname}?${url.searchParams}`);
      }
    },
    { preconnect: globalThis.fetch.preconnect }
  );
  spyOn(globalThis, "fetch").mockImplementation(read);
  const { scope, window } = receipt;
  const selection = { scope, window };
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  render(
    <QueryClientProvider client={client}>
      <timeline.Component
        selection={selection}
        queryParameters={params}
        setQueryParameters={() => undefined}
        setSelection={() => undefined}
        onWindowRead={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
  return { page: within(document.body), requested, client };
}
afterEach(() => mock.restore());

// Fails if opening a session URL rejects its selectors before the Timeline can read them.
test("the Timeline page accepts its session address fields", () => {
  expect(() =>
    selectionFrom(new URLSearchParams(`${query}&tab=transcript`), timeline.queryParameters)
  ).not.toThrow();
});

// Fails if a linked session from a later page opens its inspector while its row is missing.
test("a session deep link opens its recorded session and transcript across session pages", async () => {
  const { page, requested } = serve();
  await untilRendered("the linked transcript to render", () =>
    page.queryByText("This transcript is open.")
  );
  expect(page.getByRole("tab", { name: "Transcript", selected: true })).toBeDefined();
  await untilRendered("the selected session row to render", () =>
    page.queryByRole("button", { name: "Inspect Recorded test session" })
  );
  const reads = requested.filter(({ pathname }) => pathname === "/api/timeline/sessions");
  expect(reads.map(({ searchParams }) => searchParams.get("cursor"))).toEqual([null, "next"]);
  for (const { searchParams } of reads)
    expect(Object.fromEntries(searchParams)).toMatchObject({
      root: "DEMO-1",
      issue: "DEMO-1",
      ...window,
      generation: "gen-a",
    });
});

// Fails if a session deep link ignores an explicit Summary tab.
test("a Timeline link opens the requested Summary tab", async () => {
  const params = new URLSearchParams(query);
  params.set("tab", "summary");
  const { page, client } = serve(params);
  const tab = await untilRendered("the linked session's inspector to render", () =>
    page.queryByRole("tab", { name: "Summary" })
  );
  await untilRendered("the inspector's queries to settle", () => client.isFetching() === 0);
  await act(() => Promise.resolve());
  expect(tab.getAttribute("aria-selected")).toBe("true");
});

// Fails if a lookup for the same session ID on another host expands the group or opens the inspector.
test("a session ID on a different host leaves the Timeline unopened after lookup", async () => {
  const params = new URLSearchParams(query);
  params.set("host", "host-b");
  const { page, requested, client } = serve(params);
  await untilRendered("the lookup to request the last session page", () =>
    requested.some(({ searchParams }) => searchParams.get("cursor") === "next")
  );
  await untilRendered("the session lookup's queries to settle", () => client.isFetching() === 0);
  await act(() => Promise.resolve());
  const groupButton = await untilRendered("the group row after the completed lookup", () =>
    page.queryByRole("button", { name: /^(Expand|Collapse) DEMO-1$/ })
  );
  expect(groupButton.getAttribute("aria-expanded")).toBe("false");
  expect(page.queryByRole("tab", { name: "Transcript" })).toBeNull();
  expect(page.queryByRole("alert")).toBeNull();
  expect(requested.some(({ pathname }) => pathname === "/api/timeline/transcript")).toBe(false);
});

// Fails if a stale deep-link lookup does not read the overview again and reopen the requested session.
test.each([
  { variant: "new generation", advanceGeneration: true },
  { variant: "same generation", advanceGeneration: false },
])(
  "a stale session link refreshes once and retries on the $variant",
  async ({ advanceGeneration }) => {
    const { page, requested } = serve(query, 1, advanceGeneration);
    await untilRendered("the transcript after the rejected generation", () =>
      page.queryByText("This transcript is open.")
    );
    expect(requested.filter(({ pathname }) => pathname === "/api/timeline")).toHaveLength(2);
    expect(
      requested
        .filter(({ pathname }) => pathname === "/api/timeline/roles")
        .map(({ searchParams }) => searchParams.get("generation"))
    ).toEqual(["gen-a", advanceGeneration ? "gen-a-new" : "gen-a"]);
  }
);

// Fails if repeated stale generations cause an unbounded refresh or leave no manual retry.
test("a second stale lookup offers a retry that can open the session", async () => {
  const { page, requested, client } = serve(query, 2);
  const overviewReads = () => requested.filter(({ pathname }) => pathname === "/api/timeline");
  await untilRendered("the second lookup to reach the roles endpoint", () =>
    requested.some(
      ({ pathname, searchParams }) =>
        pathname === "/api/timeline/roles" && searchParams.get("generation") === "gen-a-new"
    )
  );
  await untilRendered(
    "the stale link's recovery to settle",
    () =>
      page.queryByRole("button", { name: "Reload timeline" }) ??
      page.queryByText("This transcript is open.")
  );
  await untilRendered("the recovery queries to settle", () => client.isFetching() === 0);
  await act(() => Promise.resolve());
  expect(overviewReads()).toHaveLength(2);
  fireEvent.click(page.getByRole("button", { name: "Reload timeline" }));
  await untilRendered("the transcript after the reader retries", () =>
    page.queryByText("This transcript is open.")
  );
  expect(overviewReads()).toHaveLength(3);
});
