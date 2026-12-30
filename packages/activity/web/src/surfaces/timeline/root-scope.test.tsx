import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { Scope, Selection } from "../../../../shared/contract";
import type { Timeline, TimelinePage } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";

const { act, fireEvent, render, within } = await registerDom("http://activity.test/timeline");
const { default: timeline } = await import("./index");

const firstScope: Scope = { kind: "roots", roots: ["SAMPLE-1"] };
const nextScope: Scope = { kind: "roots", roots: ["SAMPLE-2"] };
const window = { from: "2025-04-06T00:00:00.000Z", to: "2025-04-06T00:00:30.000Z" };
const generation = "fixture-generation";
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

test("links the missing-parent caveat to the issue count only for an issue tree", async () => {
  const projectScope: Scope = { kind: "project", project: "SAMPLE" };
  const projectQuery = new URLSearchParams({ ...window, project: "SAMPLE", compactions: "1" });
  projectQuery.sort();
  const fetchMock = mockTimelineFetch({
    [timelineQuery("SAMPLE-1")]: () => Response.json(page(firstScope, "SAMPLE-10")),
    [projectQuery.toString()]: () => Response.json(page(projectScope, "SAMPLE-20")),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container, rerender } = render(view(client, firstScope));
    const screen = within(container);
    await screen.findByRole("button", { name: "Inspect SAMPLE-10" });
    expect(screen.getByText(/1 issue\b.*parent records/i)).toBeDefined();
    rerender(view(client, projectScope));
    await screen.findByRole("button", { name: "Inspect SAMPLE-20" });
    expect(screen.getByText("1 issue")).toBeDefined();
    expect(screen.queryByText(/parent records/i)).toBeNull();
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
