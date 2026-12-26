import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { expect, test } from "bun:test";
import type { ReactNode } from "react";

import { DispatchQueryClient } from "../../api/query-client";
import { IssueCoverageOwner, useCoverageTrees, useIssueCoverageRead } from "./coverage-owner";

// What a page sends is read from the requests themselves: the address, how many of them there are,
// and the `Dispatch-Trees` header, which is the only thing that tells the two shapes apart.
// The answer says which shape was asked for, so a reader drawing it proves which request reached
// it: an empty answer for both shapes would let a plain answer stand for a read with the trees.
function coverageAnswer(trees: boolean, round: number) {
  return {
    blocks: [],
    checks: [],
    requirements: [
      {
        id: `req-${round}`,
        text: trees ? `with trees ${round}` : `plain ${round}`,
        ...(trees ? { text_tree: { children: [], kind: "text" } } : {}),
      },
    ],
  };
}

function watchFetch() {
  const sent: { headers: Record<string, string>; url: string }[] = [];
  const original = globalThis.fetch;
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    const headers: Record<string, string> = {};
    new Headers(init?.headers).forEach((value, name) => {
      headers[name.toLowerCase()] = value;
    });
    sent.push({ headers, url });
    const coverage = sent.filter((one) => one.url.includes("/coverage"));
    return new Response(
      JSON.stringify(coverageAnswer(headers["dispatch-trees"] === "1", coverage.length)),
      { headers: { "content-type": "application/json" }, status: 200 }
    );
  }) as typeof fetch;
  return {
    coverage: () => sent.filter((one) => one.url.includes("/coverage")),
    restore: () => {
      globalThis.fetch = original;
    },
  };
}

function drawnText(data: unknown): string {
  const [first] = (data as { requirements?: { text?: string }[] }).requirements ?? [];
  return first?.text ?? "none";
}

function TreesReader(): ReactNode {
  useCoverageTrees("CORE-1");
  const read = useIssueCoverageRead("CORE-1");
  const coverage = useQuery(read);
  return (
    <output aria-label="trees reader">
      {coverage.data === undefined ? "waiting" : drawnText(coverage.data)}
    </output>
  );
}

function PlainReader(): ReactNode {
  const coverage = useQuery(useIssueCoverageRead("CORE-1"));
  return (
    <output aria-label="plain reader">
      {coverage.data === undefined ? "waiting" : drawnText(coverage.data)}
    </output>
  );
}

function page(children: ReactNode, client: DispatchQueryClient): ReactNode {
  return (
    <QueryClientProvider client={client}>
      <IssueCoverageOwner issueKey="CORE-1">{children}</IssueCoverageOwner>
    </QueryClientProvider>
  );
}

function drawnPlain(): string {
  return screen.getByLabelText("plain reader").textContent ?? "";
}

async function drawn(label: string): Promise<string> {
  await waitFor(() => expect(screen.getByLabelText(label).textContent).not.toBe("waiting"));
  return screen.getByLabelText(label).textContent ?? "";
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
      // Both readers draw the SAME answer, and it is the one with the trees.
      expect([screen.getByLabelText("trees reader").textContent, drawnPlain()]).toEqual([
        "with trees 1",
        "with trees 1",
      ]);

      // A live update refreshes the page's one read, in the page's shape, and both readers draw
      // the new answer: the rounds differ, so a kept answer cannot pass for a fresh one.
      await act(async () => {
        await client.refetchQueries({ queryKey: ["issue", "CORE-1", "coverage"] });
      });
      const after = watch.coverage();
      expect(after).toHaveLength(2);
      expect(after[1]?.headers["dispatch-trees"]).toBe("1");
      expect(after[1]?.url.replace(/^https?:\/\/[^/]+/, "")).toBe("/api/v1/issues/CORE-1/coverage");
      await waitFor(() =>
        expect([screen.getByLabelText("trees reader").textContent, drawnPlain()]).toEqual([
          "with trees 2",
          "with trees 2",
        ])
      );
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
    expect(
      Object.hasOwn(sent[0]?.headers ?? {}, "dispatch-trees"),
      "a Dashboard-only visit asked for trees"
    ).toBe(false);
    expect(drawnPlain(), "the Dashboard drew an answer it never asked for").toBe("plain 1");
  } finally {
    view.unmount();
    watch.restore();
  }
});
