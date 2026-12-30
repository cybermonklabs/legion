import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fixtureQuery, overviewFixture } from "../../../../server/surfaces/overview/claims-fixture";
import { registerDom } from "../../../test/dom";

const { render, within } = await registerDom("http://activity.test/");
const surface = (await import("./index")).default;

test("the selected issue's Overview shows recorded stuck work without waiting on other Overview reads", async () => {
  const fixture = await overviewFixture();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const realFetch = globalThis.fetch;
  const reads: URL[] = [];
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = new URL(
      typeof input === "string" ? input : input.toString(),
      "http://activity.test"
    );
    reads.push(url);
    const result = await fixture.get(url.pathname, Object.fromEntries(url.searchParams));
    return Response.json(result.body, { status: result.status });
  }) as typeof fetch;
  const mounted = render(
    <QueryClientProvider client={client}>
      <surface.Component
        selection={{
          scope: { kind: "roots", roots: ["DEMO-2"] },
          window: { from: fixtureQuery.from, to: fixtureQuery.to },
        }}
        queryParameters={new URLSearchParams()}
        setQueryParameters={() => undefined}
        setSelection={() => undefined}
        onWindowRead={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
  try {
    const screen = within(mounted.container);
    const list = await screen.findByRole("table", { name: /stuck work/i });
    const issue = within(list).getByRole("link", { name: /DEMO-2/ });
    const blocker = within(list).getByRole("link", { name: /DEMO-6/ });
    expect(issue.getAttribute("href")).toBe("dispatch://DEMO-2");
    expect(blocker.getAttribute("href")).toBe("dispatch://DEMO-6");
    const dates = [...list.querySelectorAll("time")].map((time) => time.dateTime);
    expect(dates).toContain("2026-12-16T22:00:00.000Z");
    expect(dates).toContain("2026-12-23T18:30:00.000Z");
    expect(list.textContent).toMatch(/prerequisite records do not identify who acts next/i);
    expect(mounted.container.querySelector("[data-overview-ready]")).not.toBeNull();
    const overviewReads = reads.filter(({ pathname }) => pathname.startsWith("/api/overview"));
    expect(overviewReads.map(({ pathname }) => pathname)).toEqual(["/api/overview/stuck"]);
    expect(overviewReads[0]?.searchParams.get("root")).toBe("DEMO-2");
  } finally {
    mounted.unmount();
    globalThis.fetch = realFetch;
    client.clear();
    fixture.close();
  }
});
