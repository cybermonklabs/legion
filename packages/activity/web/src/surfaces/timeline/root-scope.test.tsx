import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { Scope, Selection } from "../../../../shared/contract";
import type { Timeline } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";

const { act, fireEvent, render, within } = await registerDom("http://activity.test/timeline");
const { default: timeline } = await import("./index");

const firstScope: Scope = { kind: "roots", roots: ["SAMPLE-1"] };
const nextScope: Scope = { kind: "roots", roots: ["SAMPLE-2"] };
const window = { from: "2025-04-06T00:00:00.000Z", to: "2025-04-06T00:00:30.000Z" };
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
      generation: "fixture-generation",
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

function view(client: QueryClient, scope: Scope) {
  const selection: Selection = { scope, window };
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

test("the Timeline reports recorded compactions above the lanes and qualifies missing evidence", async () => {
  const fetchMock = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: RequestInfo | URL) => {
        const url = new URL(String(input), "http://activity.test");
        const first = url.searchParams.get("root") === "SAMPLE-1";
        const reply = page(first ? firstScope : nextScope, first ? "SAMPLE-10" : "SAMPLE-20");
        return Response.json({
          ...reply,
          ...(url.searchParams.get("compactions") === "1" && { recordedCompactions: first ? 2 : 0 }),
        });
      },
      { preconnect: fetch.preconnect }
    )
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container, rerender } = render(view(client, firstScope));
    const screen = within(container);
    await screen.findByRole("button", { name: "Inspect SAMPLE-10" });
    expect(screen.getByText("2 recorded compactions")).toBeDefined();
    rerender(view(client, nextScope));
    await screen.findByRole("button", { name: "Inspect SAMPLE-20" });
    expect(screen.getByText("Compaction count unverified")).toBeDefined();
    expect(screen.queryByText("2 recorded compactions")).toBeNull();
  } finally {
    client.clear();
    fetchMock.mockRestore();
  }
});

test("switching Timeline roots discards the previous root's in-flight continuation", async () => {
  const former = page(firstScope, "SAMPLE-10", "former-next");
  const later = page(nextScope, "SAMPLE-20");
  const pending = Promise.withResolvers<Response>();
  const pageRead = Promise.withResolvers<URLSearchParams>();
  const fetchMock = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: RequestInfo | URL) => {
        const params = new URL(String(input), "http://activity.test").searchParams;
        if (params.has("cursor")) {
          pageRead.resolve(params);
          return pending.promise;
        }
        return Response.json(params.get("root") === "SAMPLE-1" ? former : later);
      },
      { preconnect: fetch.preconnect }
    )
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    const { container, rerender } = render(view(client, firstScope));
    const screen = within(container);
    await screen.findByRole("button", { name: "Inspect SAMPLE-10" });
    fireEvent.click(screen.getByRole("button", { name: "Load more issues" }));
    const query = await pageRead.promise;
    expect([query.get("root"), query.get("cursor"), query.get("generation")]).toEqual([
      "SAMPLE-1",
      "former-next",
      "fixture-generation",
    ]);
    rerender(view(client, nextScope));
    await screen.findByRole("button", { name: "Inspect SAMPLE-20" });
    await act(async () => {
      pending.resolve(
        Response.json({ receipt: former.receipt, issues: { rows: [row("SAMPLE-11")], next: null } })
      );
      await pending.promise;
    });
    expect(screen.queryByRole("button", { name: "Inspect SAMPLE-10" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Inspect SAMPLE-11" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Load more issues" })).toBeNull();
  } finally {
    pending.resolve(Response.error());
    client.clear();
    fetchMock.mockRestore();
  }
});
