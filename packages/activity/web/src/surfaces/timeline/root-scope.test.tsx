import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createHandler } from "../../../../server/http";
import { openModel } from "../../../../server/model";
import { createSources } from "../../../../server/sources";
import type { Sources } from "../../../../server/sources/types";
import { migrations, routes } from "../../../../server/surfaces/timeline";
import type { Scope, Selection } from "../../../../shared/contract";
import { type Timeline, type TimelinePage, timelineSchema } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";

const { act, fireEvent, render, within } = await registerDom("http://activity.test/timeline");
const { default: timeline } = await import("./index");

const firstScope: Scope = { kind: "roots", roots: ["SAMPLE-1"] };
const nextScope: Scope = { kind: "roots", roots: ["SAMPLE-2"] };
const window = { from: "2025-04-06T00:00:00.000Z", to: "2025-04-06T00:00:30.000Z" };
const generation = "fixture-generation";
const emptyRoot = "SAMPLE-4";
const emptyScope: Scope = { kind: "roots", roots: [emptyRoot] };
const recordedIssue = "SAMPLE-5";
const measures = {
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: window.to,
};
const row = (key: string) => ({
  key,
  title: null,
  status: null,
  sessions: 0,
  buckets: [0],
  marks: [],
  ...measures,
});

function page(scope: Scope, key: string, next: string | null = null): Timeline {
  return {
    receipt: {
      scope,
      window,
      label: key,
      generation,
      publishedAt: window.to,
      refreshError: null,
      coverage: [
        { source: "read model", host: null, through: window.to, state: "complete", detail: null },
      ],
    },
    totals: { issues: next ? 2 : 1, sessions: 0, ...measures },
    density: [0],
    bucketMs: 60_000,
    issues: { rows: [row(key)], next },
  };
}

function view(client: QueryClient, scope: Scope, requested: Selection["window"] = window) {
  const selection: Selection = { scope, window: requested };
  return (
    <QueryClientProvider client={client}>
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
}

function timelineQuery(root: string, pagination: Record<string, string> = {}) {
  const params = new URLSearchParams({ root, ...window, compactions: "1", ...pagination });
  params.sort();
  return params.toString();
}

function mockTimelineFetch(
  replies: Record<string, (signal: AbortSignal | null | undefined) => Response | Promise<Response>>
) {
  return spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(input instanceof Request ? input.url : String(input), location.href);
        url.searchParams.sort();
        const reply =
          url.pathname === "/api/timeline" ? replies[url.searchParams.toString()] : undefined;
        return reply
          ? reply(init?.signal)
          : Response.json(
              { error: { code: "not_found", message: `Unexpected URL: ${url}` } },
              { status: 404 }
            );
      },
      { preconnect: fetch.preconnect }
    )
  );
}

async function scopePage(
  query: string,
  {
    missingParent = false,
    linksComplete = false,
    membershipsComplete = false,
  }: { missingParent?: boolean; linksComplete?: boolean; membershipsComplete?: boolean } = {}
) {
  const source = createSources({}, async function* () {});
  const sources: Sources = {
    async *issues() {
      yield {
        key: recordedIssue,
        project: "SAMPLE",
        title: "Test issue",
        status: null,
        ancestors: missingParent ? null : [],
      };
    },
    async *memberships() {},
    experimentHosts: { modern: "fixture-host", legacy: null },
    async *experiments() {},
    async *markers() {},
    async *activity() {},
    async *intervals() {},
    async transcript() {
      return [];
    },
    async coverage(cut, signal, links) {
      return (await source.coverage(cut, signal, links)).map((item) =>
        (linksComplete && item.source === "issue links") ||
        (membershipsComplete && item.source === "memberships")
          ? { ...item, state: "complete", through: cut.to, detail: null }
          : item
      );
    },
  };
  const from = Date.parse(window.from);
  const to = Date.parse(window.to);
  const model = openModel(":memory:", migrations);
  try {
    await model.refresh(sources, { from, to, observedAt: to }, new AbortController().signal);
    const handle = createHandler(routes({ model, sources }));
    const response = await handle(
      new Request(`http://activity.test/api/timeline?${query}`, {
        headers: { "Tailscale-User-Login": "operator@example.test" },
      })
    );
    expect(response.status).toBe(200);
    return timelineSchema.parse(await response.json());
  } finally {
    model.close();
  }
}

test.each([
  {
    name: "unestablished ancestors and unverified issue links and memberships",
    missingParent: true,
    linksComplete: false,
    membershipsComplete: false,
    issueReason: "issue snapshots",
    sessionCountKnown: false,
  },
  {
    name: "complete records",
    missingParent: false,
    linksComplete: true,
    membershipsComplete: true,
    issueReason: null,
    sessionCountKnown: true,
  },
  {
    name: "unverified session memberships",
    missingParent: false,
    linksComplete: true,
    membershipsComplete: false,
    issueReason: "memberships",
    sessionCountKnown: false,
  },
  {
    name: "unverified issue links alone",
    missingParent: false,
    linksComplete: false,
    membershipsComplete: true,
    issueReason: "issue links",
    sessionCountKnown: false,
  },
  {
    name: "partial issue snapshots alone",
    missingParent: true,
    linksComplete: true,
    membershipsComplete: true,
    issueReason: "issue snapshots",
    sessionCountKnown: false,
  },
  {
    name: "partial issue snapshots in an empty project",
    project: "ORCHARD",
    missingParent: true,
    linksComplete: true,
    membershipsComplete: true,
    issueReason: "issue snapshots",
    sessionCountKnown: false,
  },
  {
    name: "unverified issue links and partial issue snapshots in an empty project",
    project: "ORCHARD",
    missingParent: true,
    linksComplete: false,
    membershipsComplete: true,
    issueReason: "issue links",
    sessionCountKnown: false,
  },
])("an empty Timeline with $name", async (fixture) => {
  const {
    missingParent,
    linksComplete,
    membershipsComplete,
    issueReason,
    sessionCountKnown,
    project,
  } = fixture;
  const scope: Scope = project === undefined ? emptyScope : { kind: "project", project };
  const queryParams = new URLSearchParams(
    project === undefined ? timelineQuery(emptyRoot) : { ...window, project, compactions: "1" }
  );
  queryParams.sort();
  const query = queryParams.toString();
  const result = await scopePage(query, { missingParent, linksComplete, membershipsComplete });
  expect(result.receipt.scope).toEqual(scope);
  expect(result.issues.rows).toEqual([]);
  expect(result.totals).toMatchObject({ issues: 0, sessions: 0 });
  const coverage = (source: string) =>
    result.receipt.coverage.find((item) => item.source === source);
  expect(coverage("issue links")?.state).toBe(linksComplete ? "complete" : "unknown");
  expect(coverage("memberships")?.state).toBe(membershipsComplete ? "complete" : "unknown");
  expect(coverage("issue snapshots")?.state).toBe(missingParent ? "partial" : undefined);

  const fetchMock = mockTimelineFetch({ [query]: () => Response.json(result) });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container } = render(view(client, scope));
    const screen = within(container);
    const empty = await screen.findByTestId("timeline-empty");
    const summary = container.querySelector<HTMLElement>(".scope-summary")!;
    const figures = [...summary.children].map((figure) => figure.textContent).join(" ");
    if (issueReason) {
      expect(figures).not.toMatch(/\b0 issues?\b/i);
      expect(empty.textContent).not.toMatch(/\bno issues?\b/i);
      const count = within(summary).getByText(/^issue count\b[^.]*\bunknown\b/i);
      expect(count.closest(".scope-summary > span")?.textContent).toContain(
        String(coverage(issueReason)?.detail)
      );
    } else {
      expect(figures).toMatch(/\b0 issues\b/i);
      expect(within(empty).getByRole("heading", { name: /\bno issues\b/i })).toBeDefined();
    }
    if (sessionCountKnown) {
      expect(figures).toMatch(/\b0 linked sessions\b/i);
    } else {
      expect(figures).not.toMatch(/\b0 linked sessions?\b/i);
      const count = within(summary).getByText(/^(?:linked )?session count\b[^.]*\bunknown\b/i);
      const figure = count.closest(".scope-summary > span");
      if (!membershipsComplete) {
        expect(figure?.textContent).toContain(String(coverage("memberships")?.detail));
        expect(figure?.textContent).toMatch(/\bmemberships\b/i);
      }
      if (!linksComplete) {
        expect(figure?.textContent).toContain(String(coverage("issue links")?.detail));
        expect(figure?.textContent).toMatch(/\bissue links\b/i);
      }
      if (missingParent && linksComplete && membershipsComplete)
        expect(figure?.textContent).toContain(String(coverage("issue snapshots")?.detail));
    }
  } finally {
    client.clear();
    fetchMock.mockRestore();
  }
});

test("Timeline explains an empty experiment when its membership cannot establish a total", async () => {
  const experiment = "orchard-run";
  const scope: Scope = { kind: "experiments", ids: [experiment] };
  const query = new URLSearchParams({ experiment, ...window });
  query.sort();
  const result = await scopePage(query.toString(), { missingParent: true });
  const membership = result.receipt.coverage.find(
    ({ source }) => source === "experiment membership"
  );
  expect(result.receipt.scope).toEqual(scope);
  expect(result.experiments?.rows).toEqual([]);
  expect(result.totals).toMatchObject({ experiments: 0, sessions: 0 });
  expect(membership?.state).toBe("unknown");
  expect(result.receipt.coverage.some(({ source }) => source === "issue links")).toBe(false);
  const fetchMock = mockTimelineFetch({ [query.toString()]: () => Response.json(result) });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container } = render(view(client, scope));
    const screen = within(container);
    const empty = await screen.findByTestId("timeline-empty");
    const summary = container.querySelector<HTMLElement>(".scope-summary")!;
    expect(empty.textContent).not.toMatch(/\bno experiments\b/i);
    const experiments = within(summary).getByText(/^experiment count\b[^.]*\bunknown\b/i);
    const sessions = within(summary).getByText(/^(?:linked )?session count\b[^.]*\bunknown\b/i);
    for (const count of [experiments, sessions])
      expect(count.closest(".scope-summary > span")?.textContent).toContain(
        String(membership?.detail)
      );
  } finally {
    client.clear();
    fetchMock.mockRestore();
  }
});

test("the Timeline reports the count and shows a coverage action when transcript evidence is partial", async () => {
  const partialScope: Scope = { kind: "roots", roots: ["SAMPLE-3"] };
  const partial = page(partialScope, "SAMPLE-30");
  partial.receipt.coverage.push({
    source: "transcripts",
    host: "sample-host",
    state: "partial",
    through: window.from,
    detail: "Transcript import is behind.",
  });
  const fetchMock = mockTimelineFetch({
    [timelineQuery("SAMPLE-1")]: () =>
      Response.json({ ...page(firstScope, "SAMPLE-10"), recordedCompactions: 2 }),
    [timelineQuery("SAMPLE-2")]: () =>
      Response.json({ ...page(nextScope, "SAMPLE-20"), recordedCompactions: 0 }),
    [timelineQuery("SAMPLE-3")]: () => Response.json({ ...partial, recordedCompactions: 17 }),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container, rerender } = render(view(client, firstScope));
    const screen = within(container);
    const count = () =>
      Number.parseInt(container.querySelector(".scope-summary output")?.textContent ?? "", 10);
    await screen.findByRole("button", { name: "Inspect SAMPLE-10" });
    expect(count()).toBe(2);
    rerender(view(client, nextScope));
    await screen.findByRole("button", { name: "Inspect SAMPLE-20" });
    expect(count()).toBe(0);
    expect(screen.queryByRole("button", { name: /compaction.*coverage/i })).toBeNull();
    rerender(view(client, partialScope));
    await screen.findByRole("button", { name: "Inspect SAMPLE-30" });
    expect(count()).toBe(17);
    fireEvent.click(screen.getByRole("button", { name: /compaction.*coverage/i }));
    expect(container.querySelector<HTMLDetailsElement>("#timeline-coverage")?.open).toBe(true);
    expect(fetchMock).toHaveBeenCalledTimes(3);
  } finally {
    client.clear();
    fetchMock.mockRestore();
  }
});

test("explains unknown parents beside the issue tree count only", async () => {
  const rootScope: Scope = { kind: "roots", roots: [recordedIssue] };
  const projectScope: Scope = { kind: "project", project: "SAMPLE" };
  const rootQuery = timelineQuery(recordedIssue);
  const projectQuery = new URLSearchParams({ ...window, project: "SAMPLE", compactions: "1" });
  projectQuery.sort();
  const coverage = { linksComplete: true, membershipsComplete: true };
  const root = await scopePage(rootQuery, coverage);
  const project = await scopePage(projectQuery.toString(), coverage);
  expect(project.receipt.scope).toEqual(projectScope);
  expect(root.totals.issues).toBe(1);
  expect(project.totals.issues).toBe(1);
  const fetchMock = mockTimelineFetch({
    [rootQuery]: () => Response.json(root),
    [projectQuery.toString()]: () => Response.json(project),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container, rerender } = render(view(client, rootScope));
    const screen = within(container);
    await screen.findByRole("button", { name: `Inspect ${recordedIssue}` });
    const issueFigure = container.querySelector(".scope-summary > span:first-child");
    expect(issueFigure?.textContent).toMatch(/\b1 issue\b/i);
    const reason = issueFigure?.querySelector(".work-coverage-note");
    expect(reason?.textContent).toMatch(/\bparents?\b/i);
    expect(reason?.textContent).not.toMatch(/\breach the store\b/i);
    rerender(view(client, projectScope));
    await screen.findByText("1 issue");
    expect(
      container.querySelector(".scope-summary > span:first-child .work-coverage-note")
    ).toBeNull();
  } finally {
    client.clear();
    fetchMock.mockRestore();
  }
});

test.each([
  { requested: { hours: 168 }, query: "compactions=1&hours=168&root=SAMPLE-1" },
  {
    requested: { from: "2025-04-05T12:00:00.000Z", to: "2025-04-06T12:00:00.000Z" },
    query:
      "compactions=1&from=2025-04-05T12%3A00%3A00.000Z&root=SAMPLE-1&to=2025-04-06T12%3A00%3A00.000Z",
  },
])(
  "shows the served UTC dates when the requested window is clipped",
  async ({ requested, query }) => {
    const fetchMock = mockTimelineFetch({
      [query]: () => Response.json(page(firstScope, "SAMPLE-10")),
      [timelineQuery("SAMPLE-1")]: () => Response.json(page(firstScope, "SAMPLE-10")),
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      const { container, rerender } = render(view(client, firstScope, requested));
      const screen = within(container);
      await screen.findByRole("button", { name: "Inspect SAMPLE-10" });
      const caption = container.querySelector(".window-caption");
      expect(caption?.textContent).toMatch(/\bUTC\b/);
      expect([...(caption?.querySelectorAll("time") ?? [])].map((part) => part.dateTime)).toEqual([
        window.from,
        window.to,
      ]);
      expect(screen.getByText(/shorter than requested/i)).toBeDefined();
      rerender(view(client, firstScope));
      await screen.findByRole("button", { name: "Inspect SAMPLE-10" });
      expect(screen.queryByText(/shorter than requested/i)).toBeNull();
    } finally {
      client.clear();
      fetchMock.mockRestore();
    }
  }
);

test.each([
  { outcome: "appends a held continuation under its original root", switchRoots: false },
  { outcome: "discards a held continuation after switching roots", switchRoots: true },
])("Timeline $outcome", async ({ switchRoots }) => {
  const cursor = "opaque-continuation-from-server";
  const former = page(firstScope, "SAMPLE-10", cursor);
  const later = page(nextScope, "SAMPLE-20");
  const continuation: TimelinePage = {
    receipt: former.receipt,
    issues: { rows: [row("SAMPLE-11")], next: null },
  };
  const pending = Promise.withResolvers<Response>();
  const pageRead = Promise.withResolvers<AbortSignal | null | undefined>();
  const fetchMock = mockTimelineFetch({
    [timelineQuery("SAMPLE-1")]: () => Response.json(former),
    [timelineQuery("SAMPLE-1", { cursor, generation })]: (signal) => {
      pageRead.resolve(signal);
      return pending.promise;
    },
    [timelineQuery("SAMPLE-2")]: () => Response.json(later),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container, rerender } = render(view(client, firstScope));
    const screen = within(container);
    await screen.findByRole("button", { name: "Inspect SAMPLE-10" });
    fireEvent.click(screen.getByRole("button", { name: /load more issues/i }));
    const signal = await pageRead.promise;
    expect(signal?.aborted).toBe(false);
    expect(screen.queryByRole("button", { name: "Inspect SAMPLE-11" })).toBeNull();
    if (switchRoots) {
      rerender(view(client, nextScope));
      await screen.findByRole("button", { name: "Inspect SAMPLE-20" });
      expect(signal?.aborted).toBe(true);
    }
    await act(async () => {
      pending.resolve(Response.json(continuation));
    });
    if (switchRoots) {
      expect(screen.getByRole("button", { name: "Inspect SAMPLE-20" })).toBeDefined();
      expect(screen.queryByRole("button", { name: "Inspect SAMPLE-10" })).toBeNull();
      expect(screen.queryByRole("button", { name: "Inspect SAMPLE-11" })).toBeNull();
    } else {
      await screen.findByRole("button", { name: "Inspect SAMPLE-11" });
      expect(screen.getByRole("button", { name: "Inspect SAMPLE-10" })).toBeDefined();
    }
    expect(screen.queryByRole("button", { name: /load more issues/i })).toBeNull();
    expect(fetchMock).toHaveBeenCalledTimes(switchRoots ? 3 : 2);
  } finally {
    pending.resolve(Response.error());
    client.clear();
    fetchMock.mockRestore();
  }
});
