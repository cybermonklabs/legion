import { beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { NoTooltips } from "./NoTooltips";
import { Publisher, publishedNames } from "./projection-fixture";
import { RowText } from "./RowText";
import { wordsScrollSheet } from "./words-scroll-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function outOfTabOrder(control: Element | null): boolean {
  return control?.getAttribute("tabindex") === "-1";
}

function draw(children: ReactNode) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const page = (inside: ReactNode) => (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <NoTooltips>{inside}</NoTooltips>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(page(children));
  return { ...view, redraw: (inside: ReactNode) => view.rerender(page(inside)) };
}

test("RowText keeps its links in the tab order, a late link included", async () => {
  const text = "Read [the notes](https://example.com/notes) before CORE-2.";
  const names = publishedNames(new Map([["dispatch://CORE-2", "Draw the children"]]));
  const view = draw(
    <ReferenceNamesProvider>
      <Publisher published={names} />
      <RowText markdown={text} tree={displayTree(text)} />
    </ReferenceNamesProvider>
  );
  try {
    await waitFor(() => {
      const drawn = view.container.querySelector('a[href="https://example.com/notes"]');
      const late = view.container.querySelector('a[data-row-reference="dispatch://CORE-2"]');
      expect(drawn).not.toBeNull();
      expect(late).not.toBeNull();
      expect(outOfTabOrder(drawn)).toBe(false);
      expect(outOfTabOrder(late)).toBe(false);
    });
  } finally {
    view.unmount();
  }
});

const WIDE_BLOCKS = [
  "Run it so:",
  "",
  "```sh",
  `bun run e2e ${Array.from({ length: 40 }, (_unused, at) => `--flag${at + 1}`).join(" ")}`,
  "```",
  "",
  `| ${Array.from({ length: 16 }, (_unused, at) => `column${at + 1}`).join(" | ")} |`,
  `| ${Array.from({ length: 16 }, () => "---").join(" | ")} |`,
  `| ${Array.from({ length: 16 }, (_unused, at) => `value${at + 1}`).join(" | ")} |`,
].join("\n");

async function drawWideBlocks() {
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const view = draw(
    <ReferenceNamesProvider>
      <div data-node-words="">
        <RowText markdown={WIDE_BLOCKS} tree={displayTree(WIDE_BLOCKS)} />
      </div>
    </ReferenceNamesProvider>
  );
  const close = () => {
    view.unmount();
    sheet.remove();
  };
  try {
    const blocks = () => {
      const pre = view.container.querySelector<HTMLElement>("[data-node-words] pre");
      const table = view.container.querySelector<HTMLElement>("[data-node-words] table");
      if (pre === null || table === null) throw new Error("the words draw no code block or table");
      return [pre, table];
    };
    await waitFor(() => {
      expect(blocks().map((block) => getComputedStyle(block).overflowX)).toEqual(["auto", "auto"]);
    });
    return { blocks, close };
  } catch (error) {
    close();
    throw error;
  }
}

test("RowText leaves its wide code block and table in the tab order, for the keyboard's scroll", async () => {
  const { blocks, close } = await drawWideBlocks();
  try {
    await waitFor(() => {
      expect(blocks().map((block) => block.hasAttribute("tabindex"))).toEqual([false, false]);
    });
  } finally {
    close();
  }
});
