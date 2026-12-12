import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { countEngineParses, displayTree, type EngineParses } from "../../__tests__/display-trees";
import { stepPageTasks } from "../../__tests__/page-tasks";
import { api } from "../../api/client";
import * as engineState from "../refs/engine-state";
import * as markdownEngine from "../refs/markdown-engine";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { NOTHING_PUBLISHED, ReferenceNamesProvider } from "../refs/reference-names";
import { useKeymapScope } from "../shell/keymap";
import { issueTree, node } from "./decisions-filter/decisions-fixtures";
import { IssueTree } from "./IssueTree";
import { RowText, withoutDirectiveLines } from "./RowText";
import { AppProviders } from "./slots/stage-fixtures";

/**
 * A row's words as the page draws them from the server's reading (`RowText`), read through the
 * keys a reader reaches them by: the outline is one tab stop, and `f` steps through the focused
 * row's links and controls (`useTreeKeymap.ts`'s `rowStops`).
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test("directive removal keeps colon lines inside fenced code", () => {
  const code = "```text\n:::requirement{#example}\n:::\n```\n";
  expect(withoutDirectiveLines(code)).toBe(code);
});

test("directive removal drops a block's opening and closing lines and leaves no blank line", () => {
  expect(withoutDirectiveLines("Before.\n\n:::note\nInside.\n:::\n")).toBe("Before.\n\nInside.\n");
});

test("a row draws a refused block's words without its source lines", async () => {
  const text = "Before.\n\n:::note\nInside.\n:::\n";
  for (const tree of [undefined, displayTree(text)]) {
    const { unmount, view } = renderRowText(<RowText markdown={text} tree={tree} />);
    try {
      await waitFor(() => expect(view.container.textContent).toContain("Inside."));
      expect(view.container.textContent).not.toContain(":::");
    } finally {
      unmount();
    }
  }
});

test("a literal opener before a drawn block's identical opener keeps its own paragraph", async () => {
  const text = "\\:::note\n\n:::note\nInside.\n:::\n";
  const { unmount, view } = renderRowText(<RowText markdown={text} />);
  try {
    await waitFor(() => expect(view.container.textContent).toContain("Inside."));
    const paragraphs = [...view.container.querySelectorAll("p")];
    expect(paragraphs[0]?.textContent).toBe(":::note");
    expect(paragraphs[0]?.hidden).toBe(false);
    expect(paragraphs[1]?.hidden).toBe(true);
    expect(paragraphs[2]?.textContent).toBe("Inside.");
    expect(paragraphs[3]?.hidden).toBe(true);
  } finally {
    unmount();
  }
});

test("a row whose reading paints a colon line waits for the engine, then leaves its source lines out", async () => {
  const text = "Before.\n\n:::note\nInside.\n:::\n";
  const tree = displayTree(text);
  const engine = engineState.loadedEngine();
  if (tree === undefined || engine === undefined) throw new Error("the test's engine did not load");
  const load = Promise.withResolvers<void>();
  const cold = spyOn(engineState, "loadedEngine").mockReturnValue(undefined);
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer").mockReturnValue(load.promise);
  const { unmount, view } = renderRowText(<RowText markdown={text} tree={tree} />);
  try {
    expect(view.container.textContent).toBe("");
    await act(async () => {
      cold.mockRestore();
      engineState.engineLoaded(engine);
    });
    await waitFor(() => expect(view.container.textContent).toContain("Inside."));
    expect(view.container.textContent).not.toContain(":::");
  } finally {
    unmount();
    cold.mockRestore();
    warm.mockRestore();
  }
});

test("a row keeps a literal colon line that no directive opens", async () => {
  const { unmount, view } = renderRowText(<RowText markdown={"Before.\n\n\\:::\n"} />);
  try {
    await waitFor(() => expect(view.container.textContent).toContain("Before."));
    expect(view.container.textContent).toContain(":::");
  } finally {
    unmount();
  }
});

/** The page's own `issue` scope, which every one of the outline's keys is registered in. */
function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

/** A comment whose one link carries a mark on some of its words. */
const MARKED_LINK = "[the **HTTP** rule](https://example.com/x)";

/** A comment whose one link, to a Dispatch reference, carries a mark on some of its words. */
const MARKED_REFERENCE = "[the **spec** rule](dispatch://CORE-1/spec)";

/** The page's outline of one comment of alice's whose words are `text`, under the page's own
 *  providers and its `issue` scope. */
function drawComment(text: string): RenderResult {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const root = issueTree([
    node({
      author: { id: "alice", kind: "user" },
      id: "comment-1",
      text,
      tree: displayTree(text),
      type: "comment",
    }),
  ]);
  return render(
    <MemoryRouter>
      <AppProviders client={client}>
        <IssueScope />
        <IssueTree
          artifacts={new Map()}
          context={new Set()}
          filtering={false}
          focusReveal={false}
          holdsEscape={false}
          isClosed={false}
          onEditing={() => {}}
          published={NOTHING_PUBLISHED}
          reveal={undefined}
          root={root}
          rootRow
        />
      </AppProviders>
    </MemoryRouter>
  );
}

/** The comment's row in `view`, once it draws its words' link. */
function commentRow(view: RenderResult): Promise<HTMLElement> {
  return waitFor(() => {
    const drawn = view.container.querySelector<HTMLElement>(
      '[data-node-row][data-node-id="comment-1"]'
    );
    expect(drawn?.querySelector("a[href]"), "the comment's row drew no link").not.toBeNull();
    return drawn as HTMLElement;
  });
}

// A link whose words hold a mark is one link, one stop of `f` and one link read aloud: Proof's
// schema ranks `link` first, so the painter draws one anchor holding the mark rather
// than an anchor for each run of the words.
test("a row's marked link is one stop of the f key", async () => {
  const user = userEvent.setup();
  const view = drawComment(MARKED_LINK);
  try {
    const row = await commentRow(view);
    act(() => row.focus());
    // Each `f` moves to the row's next stop, and the last comes back round to the first.
    const stops: Element[] = [];
    for (let press = 0; press < 10; press += 1) {
      await user.keyboard("f");
      const on = document.activeElement;
      if (on === null || stops.includes(on)) break;
      stops.push(on);
    }
    expect(
      stops
        .filter((stop) => stop.getAttribute("href") === "https://example.com/x")
        .map((stop) => stop.textContent),
      `\`f\` stopped on ${stops.map((stop) => stop.outerHTML).join(", ")}`
    ).toEqual(["the HTTP rule"]);
  } finally {
    view.unmount();
  }
});

// Each anchor of a Dispatch reference is a portal's host (`collectReferenceAnchors`). The painter
// draws a marked link as one anchor holding every word, and `joinSplitLinks` skips a reference's
// anchor, so no portal, and none of the words, is taken off the page.
test("a row's reference link whose words carry a mark keeps all its words", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [
      { id: "spec", kind: "doc", latest_version: 1, name: "Spec.md", primary: true, slug: "spec" },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  const view = drawComment(MARKED_REFERENCE);
  try {
    const row = await commentRow(view);
    await waitFor(() =>
      expect(
        row.querySelector("[data-node-words]")?.textContent,
        `the row drew its words as ${row.querySelector("[data-node-words]")?.innerHTML}`
      ).toBe("the spec rule")
    );
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

// The reference link the painter draws as one anchor is one stop of `f`, and its words keep
// their mark, so the stop reads as all of them.
test("a row's marked reference link is one stop of the f key", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [
      { id: "spec", kind: "doc", latest_version: 1, name: "Spec.md", primary: true, slug: "spec" },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  const user = userEvent.setup();
  const view = drawComment(MARKED_REFERENCE);
  try {
    const row = await commentRow(view);
    await waitFor(() =>
      expect(row.querySelector("[data-dispatch-ref]")?.getAttribute("href")).toBe(
        "/issues/CORE-1/spec"
      )
    );
    act(() => row.focus());
    // Each `f` moves to the row's next stop, and the last comes back round to the first.
    const stops: Element[] = [];
    for (let press = 0; press < 10; press += 1) {
      await user.keyboard("f");
      const on = document.activeElement;
      if (on === null || stops.includes(on)) break;
      stops.push(on);
    }
    expect(
      stops
        .filter((stop) => stop.getAttribute("href") === "/issues/CORE-1/spec")
        .map((stop) => stop.textContent),
      `\`f\` stopped on ${stops.map((stop) => stop.outerHTML).join(", ")}`
    ).toEqual(["the spec rule"]);
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

function renderRowText(row: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const wrap = (children: ReactNode) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(wrap(row));
  return {
    rerender: (next: ReactNode) => view.rerender(wrap(next)),
    unmount: () => {
      view.unmount();
      client.clear();
    },
    view,
  };
}

test("a row drawn from the page's parse keeps its body container when a server tree arrives", async () => {
  const markdown = "Read [the plan](https://example.com/plan) and keep **every word**.";
  const tree = displayTree(markdown);
  expect(tree, "the engine refused the row's words").toBeDefined();
  const drawn = renderRowText(<RowText markdown={markdown} tabStops />);
  let parses: EngineParses | undefined;
  try {
    const body = await waitFor(() => {
      const element = drawn.view.container.querySelector<HTMLElement>(".dispatch-markdown");
      expect(element?.querySelector("strong")?.textContent).toBe("every word");
      return element as HTMLElement;
    });
    const links = () =>
      [...body.querySelectorAll("a[href]")].map((link) => [
        link.textContent,
        link.getAttribute("href"),
      ]);
    expect(body.textContent).toBe("Read the plan and keep every word.");
    expect(links()).toEqual([["the plan", "https://example.com/plan"]]);

    parses = countEngineParses();
    await act(async () => {
      drawn.rerender(<RowText markdown={markdown} tabStops tree={tree} />);
    });
    expect(drawn.view.container.querySelector(".dispatch-markdown")).toBe(body);
    expect(parses.count(), "the row parsed when given a server tree").toBe(0);
    expect(body.querySelector("strong")?.textContent).toBe("every word");
    expect(body.textContent).toBe("Read the plan and keep every word.");
    expect(links()).toEqual([["the plan", "https://example.com/plan"]]);
  } finally {
    parses?.restore();
    drawn.unmount();
  }
});

test("unchanged excerpt markdown receiving a richer server tree draws the server tree in place", async () => {
  const excerpt = "Read the plan";
  const serverMarkdown = "Read [the plan](https://example.com/plan) and keep **every word**.";
  const serverTree = displayTree(serverMarkdown);
  expect(serverTree, "the engine refused the server words").toBeDefined();
  const drawn = renderRowText(<RowText markdown={excerpt} tabStops />);
  let parses: EngineParses | undefined;
  try {
    const body = await waitFor(() => {
      const element = drawn.view.container.querySelector<HTMLElement>(".dispatch-markdown");
      expect(element?.textContent).toBe("Read the plan");
      return element as HTMLElement;
    });
    expect(body.querySelector("a[href]")).toBeNull();

    parses = countEngineParses();
    await act(async () => {
      drawn.rerender(<RowText markdown={excerpt} tabStops tree={serverTree} />);
    });
    expect(drawn.view.container.querySelector(".dispatch-markdown")).toBe(body);
    expect(parses.count(), "the row parsed when given a server tree").toBe(0);
    expect(body.querySelector("strong")?.textContent).toBe("every word");
    expect(body.querySelector("a[href]")?.getAttribute("href")).toBe("https://example.com/plan");
  } finally {
    parses?.restore();
    drawn.unmount();
  }
});

test("a large row refreshed with a new equal-content tree stays complete without pending slices", async () => {
  const paragraphs = Array.from({ length: 520 }, (_, index) => `Paragraph ${index + 1}.`);
  const markdown = paragraphs.join("\n\n");
  const tree = displayTree(markdown);
  expect(tree, "the engine refused the large row's words").toBeDefined();
  const drawn = renderRowText(<RowText markdown={markdown} tabStops tree={tree} />);
  let restoreTasks: (() => void) | undefined;
  try {
    await waitFor(() => {
      expect(
        [...drawn.view.container.querySelectorAll(".dispatch-markdown p")].map(
          (paragraph) => paragraph.textContent
        )
      ).toEqual(paragraphs);
      expect(drawn.view.container.querySelector(".dispatch-markdown")).not.toHaveAttribute(
        "data-markdown-pending"
      );
    });

    const clock = stepPageTasks();
    restoreTasks = clock.restore;
    act(() => {
      drawn.rerender(<RowText markdown={markdown} tabStops tree={tree && { ...tree }} />);
    });
    expect(
      [...drawn.view.container.querySelectorAll(".dispatch-markdown p")].map(
        (paragraph) => paragraph.textContent
      )
    ).toEqual(paragraphs);
    expect(drawn.view.container.querySelector(".dispatch-markdown")).not.toHaveAttribute(
      "data-markdown-pending"
    );
    expect(clock.pending(), "an equal-content refresh scheduled sliced continuation tasks").toBe(0);
  } finally {
    drawn.unmount();
    restoreTasks?.();
  }
});

test("a large row transitioning from client parse to server tree on unchanged markdown paints in slices", async () => {
  const markdown = Array.from({ length: 520 }, (_, index) => `Paragraph ${index + 1}.`).join(
    "\n\n"
  );
  const serverMarkdown = Array.from(
    { length: 520 },
    (_, index) => `Server paragraph ${index + 1}.`
  ).join("\n\n");
  const serverTree = displayTree(serverMarkdown);
  expect(serverTree, "the engine refused the large row's words").toBeDefined();
  const drawn = renderRowText(<RowText markdown={markdown} tabStops />);
  let restoreTasks: (() => void) | undefined;
  try {
    const body = await waitFor(() => {
      const element = drawn.view.container.querySelector<HTMLElement>(".dispatch-markdown");
      expect(element?.querySelectorAll("p").length).toBe(520);
      return element as HTMLElement;
    });

    const clock = stepPageTasks();
    restoreTasks = clock.restore;
    act(() => {
      drawn.rerender(<RowText markdown={markdown} tabStops tree={serverTree} />);
    });
    expect(drawn.view.container.querySelector(".dispatch-markdown")).toBe(body);
    expect(
      clock.pending(),
      "large tree transition scheduled no sliced continuation task"
    ).toBeGreaterThan(0);
    expect(
      body.textContent,
      "large tree transition replaced all 520 paragraphs synchronously"
    ).not.toContain("Server paragraph 520.");

    clock.stepUntil(() => {
      const count = body.querySelectorAll("p").length;
      return count > 0 && count < 520;
    });
    clock.stepUntil(() => clock.pending() === 0);
    expect(body.querySelectorAll("p").length).toBe(520);
    expect(body.textContent).toContain("Server paragraph 520.");
  } finally {
    drawn.unmount();
    restoreTasks?.();
  }
});
