import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { expect, test } from "bun:test";
import type { ReactNode } from "react";

import { DispatchQueryClient } from "../../api/query-client";
import { IssueCoverageOwner, useCoverageTrees, useIssueCoverageRead } from "./coverage-owner";

// What a page sends is read from the requests themselves: the address, how many of them there are,
// and the `Dispatch-Trees` header, which is the only thing that tells the two shapes apart.
function watchFetch() {
  const sent: { headers: Record<string, string>; url: string }[] = [];
  const answer = { blocks: [], checks: [], requirements: [] };
  const original = globalThis.fetch;
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    const headers: Record<string, string> = {};
    new Headers(init?.headers).forEach((value, name) => {
      headers[name.toLowerCase()] = value;
    });
    sent.push({ headers, url });
    return new Response(JSON.stringify(answer), {
      headers: { "content-type": "application/json" },
      status: 200,
    });
  }) as typeof fetch;
  return {
    coverage: () => sent.filter((one) => one.url.includes("/coverage")),
    restore: () => {
      globalThis.fetch = original;
    },
  };
}

function TreesReader(): ReactNode {
  useCoverageTrees("CORE-1");
  const read = useIssueCoverageRead("CORE-1");
  const coverage = useQuery(read);
  return <output aria-label="trees reader">{coverage.isSuccess ? "read" : "waiting"}</output>;
}

function PlainReader(): ReactNode {
  const coverage = useQuery(useIssueCoverageRead("CORE-1"));
  return <output aria-label="plain reader">{coverage.isSuccess ? "read" : "waiting"}</output>;
}

function page(children: ReactNode, client: DispatchQueryClient): ReactNode {
  return (
    <QueryClientProvider client={client}>
      <IssueCoverageOwner issueKey="CORE-1">{children}</IssueCoverageOwner>
    </QueryClientProvider>
  );
}

async function drawn(label: string): Promise<void> {
  await waitFor(() => expect(screen.getByLabelText(label).textContent).toBe("read"));
}

for (const [order, children] of [
  [
    "the trees reader first",
    <>
      <TreesReader />
      <PlainReader />
    </>,
  ],
  [
    "the plain reader first",
    <>
      <PlainReader />
      <TreesReader />
    </>,
  ],
] as const) {
  test(`a page drawing both readers, ${order}, sends one coverage read, with its trees`, async () => {
    const watch = watchFetch();
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(page(children, client));
    try {
      await drawn("plain reader");
      await drawn("trees reader");
      const sent = watch.coverage();
      expect(sent.map((one) => one.url.replace(/^https?:\/\/[^/]+/, ""))).toEqual([
        "/api/v1/issues/CORE-1/coverage",
      ]);
      expect(sent[0]?.headers["dispatch-trees"], "the page's one read dropped its trees").toBe("1");

      // The refresh keeps the page's shape, and stays one read.
      await client.refetchQueries({ queryKey: ["issue", "CORE-1", "coverage"] });
      const after = watch.coverage();
      expect(after).toHaveLength(2);
      expect(after[1]?.headers["dispatch-trees"]).toBe("1");
    } finally {
      view.unmount();
      watch.restore();
    }
  });
}

test("a Dashboard-only visit reads the plain coverage, once, with no trees", async () => {
  const watch = watchFetch();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(page(<PlainReader />, client));
  try {
    await drawn("plain reader");
    const sent = watch.coverage();
    expect(sent.map((one) => one.url.replace(/^https?:\/\/[^/]+/, ""))).toEqual([
      "/api/v1/issues/CORE-1/coverage",
    ]);
    expect(sent[0]?.headers["dispatch-trees"], "a Dashboard-only visit asked for trees").toBe(
      undefined
    );
  } finally {
    view.unmount();
    watch.restore();
  }
});
