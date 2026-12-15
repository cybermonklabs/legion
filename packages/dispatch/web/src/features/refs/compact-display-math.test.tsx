import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";

import { fixture, type PmdocFixture } from "../../__tests__/pmdoc-fixtures";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { warmMarkdownRenderer } from "./markdown-engine";
import { WHOLE_TEXT } from "./task-comments";

const environment = fixture("math-display-environment");
const mathFixtures = JSON.parse(
  readFileSync(
    new URL(
      "../../../../../envoy/internal/dispatch/pmdoc/testdata/math-fixtures.json",
      import.meta.url
    ),
    "utf8"
  )
) as Pick<PmdocFixture, "name" | "pm_json">[];
const staged = mathFixtures.find((entry) => entry.name === environment.name);
if (staged === undefined) throw new Error("The display environment has no generated math tree.");
const tree = staged.pm_json;
const compact = fixture("math-compact-tags");
const compactTree = mathFixtures.find((entry) => entry.name === compact.name)?.pm_json;
if (compactTree === undefined) throw new Error("The equation tags have no generated math tree.");
const source = tree.content?.find((node) => node.type === "math_block")?.content?.[0]?.text;
if (source === undefined) throw new Error("The display environment has no display formula.");

beforeAll(warmMarkdownRenderer);

for (const host of ["MarkdownPreview", "inline MarkdownBody"] as const) {
  test(`${host} draws a display-only environment in compact content without an error`, async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={client}>
        {host === "MarkdownPreview" ? (
          <MarkdownPreview
            lines={1}
            markdown={environment.markdown}
            taskComments={WHOLE_TEXT}
            tree={tree}
          />
        ) : (
          <MarkdownBody
            markdown={environment.markdown}
            taskComments={WHOLE_TEXT}
            tree={tree}
            variant="inline"
          />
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

  test(`${host} draws compact equation tags and keeps each whole source in its title`, async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={client}>
        {host === "MarkdownPreview" ? (
          <MarkdownPreview
            lines={2}
            markdown={compact.markdown}
            taskComments={WHOLE_TEXT}
            tree={compactTree}
          />
        ) : (
          <MarkdownBody
            markdown={compact.markdown}
            taskComments={WHOLE_TEXT}
            tree={compactTree}
            variant="inline"
          />
        )}
      </QueryClientProvider>
    );
    try {
      await waitFor(() => {
        expect(view.container.querySelectorAll('[data-math-state="ready"]')).toHaveLength(2);
      });
      expect(view.container.querySelector("[data-math-error]")).toBeNull();
      expect(view.container.querySelectorAll(".katex-display .katex-html > .tag")).toHaveLength(2);
      expect(view.container.querySelector('[data-math="block"]')).toBeNull();
      const sources = [
        String.raw`\begin{equation}x=y\tag{\kern-8em z}\end{equation}`,
        String.raw`\begin{equation}x=y\tag{\rule{20em}{0.5em}\rule{20em}{0.5em}\rule{20em}{0.5em}}\end{equation}`,
      ];
      const shells = view.container.querySelectorAll<HTMLElement>(
        '[data-math="inline"][data-math-display]'
      );
      expect(shells).toHaveLength(2);
      for (const [index, shell] of shells.entries()) {
        expect(shell.querySelector("annotation")?.textContent).toBe(sources[index]);
        expect(shell.querySelector<HTMLElement>("[data-math-source]")?.hidden).toBe(true);
        expect(shell.querySelector<HTMLElement>("[data-math-preview]")?.title).toBe(sources[index]);
      }
    } finally {
      view.unmount();
      client.clear();
    }
  });
}
