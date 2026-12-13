import "./standards-mode-fixture";
import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";

import { fixture, type PmdocFixture } from "../../__tests__/pmdoc-fixtures";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { warmMarkdownRenderer } from "./markdown-engine";

const environment = fixture("math-display-environment");
const staged = (
  JSON.parse(
    readFileSync(
      new URL(
        "../../../../../envoy/internal/dispatch/pmdoc/testdata/math-fixtures.json",
        import.meta.url
      ),
      "utf8"
    )
  ) as Pick<PmdocFixture, "name" | "pm_json">[]
).find((entry) => entry.name === environment.name);
if (staged === undefined) throw new Error("The display environment has no generated math tree.");
const tree = staged.pm_json;
const source = tree.content?.find((node) => node.type === "math_block")?.content?.[0]?.text;
if (source === undefined) throw new Error("The display environment has no display formula.");

beforeAll(warmMarkdownRenderer);

for (const host of ["MarkdownPreview", "inline MarkdownBody"] as const) {
  test(`${host} draws a display-only environment in compact content without an error`, async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={client}>
        {host === "MarkdownPreview" ? (
          <MarkdownPreview lines={1} markdown={environment.markdown} tree={tree} />
        ) : (
          <MarkdownBody markdown={environment.markdown} tree={tree} variant="inline" />
        )}
      </QueryClientProvider>
    );
    try {
      await waitFor(() => {
        expect(view.container.querySelector("[data-math-state]")).not.toBeNull();
      });
      const shells = view.container.querySelectorAll<HTMLElement>("[data-math]");
      expect(shells).toHaveLength(1);
      expect({
        error: view.container.querySelector("[data-math-error]")?.textContent ?? null,
        state: shells[0]?.dataset.mathState,
      }).toEqual({ error: null, state: "ready" });
      expect(view.container.querySelectorAll(".katex")).toHaveLength(1);
      expect(view.container.querySelectorAll(".katex-display")).toHaveLength(1);
      expect(view.container.querySelector("annotation")?.textContent).toBe(source);
      expect(view.container.querySelector<HTMLElement>("[data-math-source]")?.hidden).toBe(true);
      expect(view.container.querySelector<HTMLElement>("[data-math-preview]")?.title).toBe(source);
      expect(view.container.querySelector('[data-math="block"]')).toBeNull();
    } finally {
      view.unmount();
      client.clear();
    }
  });
}
