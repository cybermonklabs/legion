import { beforeAll, expect, spyOn, test } from "bun:test";
import { CardHeader } from "@legion/design/components/CardHeader";
import { useKeymapScope } from "@legion/design/shell/keymap";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, StrictMode, useMemo, useState } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { countEngineParses, displayTree, type EngineParses } from "../../__tests__/display-trees";
import { stepPageTasks } from "../../__tests__/page-tasks";
import { api } from "../../api/client";
import type { IssueReferenceSummary } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { NOTHING_PUBLISHED, ReferenceNamesProvider } from "../refs/reference-names";
import { issueTree, node } from "./decisions-filter/decisions-fixtures";
import { IssueTree } from "./IssueTree";
import { RowText } from "./RowText";
import { AppProviders } from "./slots/stage-fixtures";

/**
 * A row's words as the page draws them from the server's reading (`RowText`), read through the
 * keys a reader reaches them by: the outline is one tab stop, and `f` steps through the focused
 * row's links and controls (`useTreeKeymap.ts`'s `rowStops`).
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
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

function AttachedRowTitle({
  generation,
  markdown,
  mode = "rich",
}: {
  generation: number;
  markdown: string;
  mode?: "rich" | "plain" | "link";
}): ReactNode {
  const [root, setRoot] = useState<HTMLDivElement | null>(null);
  const tree = useMemo(() => displayTree(markdown), [markdown]);
  return (
    <>
      <CardHeader
        issue={
          mode === "rich"
            ? {
                kind: "item",
                title: { words: "The decision's title", rootRef: setRoot },
                headingLevel: 3,
                dataAttributes: { "data-title-owner": "foundation" },
              }
            : {
                kind: "item",
                title: mode === "plain" ? "Plain title" : "Linked title",
                href: mode === "link" ? "/issues/CORE-9" : undefined,
                headingLevel: 3,
              }
        }
        key={generation}
      />
      {mode === "rich" ? (
        <RowText attachRoot={root} markdown={markdown} tabStops tree={tree} />
      ) : null}
    </>
  );
}

function RowTitleAddress(): ReactNode {
  const { pathname } = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <output data-testid="row-title-address">{pathname}</output>
      <button onClick={() => navigate(-1)} type="button">
        Previous address
      </button>
    </>
  );
}

function expectRetiredRowTitle(root: HTMLElement): void {
  expect(root.isConnected).toBe(false);
  expect(root).toBeEmptyDOMElement();
  expect(root).not.toHaveClass("dispatch-markdown");
  expect(root).not.toHaveAttribute("data-author-text");
  expect(root).not.toHaveAttribute("data-markdown-pending");
  expect(root).not.toHaveAttribute("data-markdown-fallback");
  expect(root).not.toHaveAttribute("elementtiming");
  expect(root).toHaveAttribute("data-title-owner", "foundation");
  expect(root).toHaveAttribute("role", "heading");
  expect(root).toHaveAttribute("aria-level", "3");
}

test("a StrictMode row title replaces a root during reference reads, keeps current copy and links, and retires old listeners through rich/plain/link transitions", async () => {
  const user = userEvent.setup();
  const oldRead = Promise.withResolvers<IssueReferenceSummary>();
  const currentRead = Promise.withResolvers<IssueReferenceSummary>();
  const retiredRead = Promise.withResolvers<IssueReferenceSummary>();
  const summary = (key: string, title: string): IssueReferenceSummary => ({
    documents: [],
    key,
    project: "CORE",
    status: "in_progress",
    title,
  });
  const getSummary = spyOn(api, "getIssueSummary").mockImplementation((key) => {
    if (key === "CORE-2") return oldRead.promise;
    if (key === "CORE-3") return currentRead.promise;
    if (key === "CORE-4") return retiredRead.promise;
    throw new Error(`Unexpected title reference ${key}`);
  });
  const draw = (markdown: string, generation: number, mode: "rich" | "plain" | "link" = "rich") => (
    <StrictMode>
      <AttachedRowTitle generation={generation} markdown={markdown} mode={mode} />
      <RowTitleAddress />
    </StrictMode>
  );
  const drawn = renderRowText(draw("Before dispatch://CORE-2", 0));
  try {
    const page = within(drawn.view.container);
    const original = page.getByRole("heading", { level: 3 });
    const retiredLink = await within(original).findByRole("link", { name: /CORE-2/ });
    await waitFor(() => expect(getSummary).toHaveBeenCalledWith("CORE-2"));

    drawn.rerender(draw("Latest dispatch://CORE-3", 0));
    expect(page.getByRole("heading", { level: 3 })).toBe(original);
    await waitFor(() => expect(getSummary).toHaveBeenCalledWith("CORE-3"));
    drawn.rerender(draw("Latest dispatch://CORE-3", 1));
    const current = page.getByRole("heading", { level: 3 });
    expect(current).not.toBe(original);
    expectRetiredRowTitle(original);
    await act(async () => {
      oldRead.resolve(summary("CORE-2", "Retired record"));
      currentRead.resolve(summary("CORE-3", "Current record"));
    });
    const currentLink = await within(current).findByRole("link", { name: /Current record/ });
    expect(currentLink).toHaveAttribute("href", "/issues/CORE-3");
    expect(current).not.toHaveTextContent("Retired record");
    expect(current).toHaveAttribute("data-author-text", "");
    expect(current).toHaveAttribute("elementtiming", "issue-page-row");
    expectRetiredRowTitle(original);

    const selection = document.getSelection();
    if (selection === null) throw new Error("The title has no document selection");
    const range = document.createRange();
    range.selectNodeContents(current);
    selection.removeAllRanges();
    selection.addRange(range);
    const clipboardData = new DataTransfer();
    const copy = new ClipboardEvent("copy", { bubbles: true, cancelable: true, clipboardData });
    act(() => current.dispatchEvent(copy));
    expect(copy.defaultPrevented).toBe(true);
    expect(clipboardData.getData("text/plain")).toBe("Latest dispatch://CORE-3");
    const copied = document.createElement("div");
    copied.innerHTML = clipboardData.getData("text/html");
    expect(copied.querySelector("a")).toHaveAttribute(
      "href",
      new URL("/issues/CORE-3", document.baseURI).href
    );
    selection.removeAllRanges();

    await user.click(currentLink);
    expect(page.getByTestId("row-title-address").textContent).toBe("/issues/CORE-3");
    await user.click(page.getByRole("button", { name: "Previous address" }));
    expect(page.getByTestId("row-title-address").textContent).toBe("/");
    original.append(retiredLink);
    const retiredClick = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 });
    act(() => retiredLink.dispatchEvent(retiredClick));
    expect(retiredClick.defaultPrevented).toBe(false);
    expect(page.getByTestId("row-title-address").textContent).toBe("/");
    original.replaceChildren();

    drawn.rerender(draw("Unfinished dispatch://CORE-4", 1));
    expect(page.getByRole("heading", { level: 3 })).toBe(current);
    await waitFor(() => expect(getSummary).toHaveBeenCalledWith("CORE-4"));
    drawn.rerender(draw("Unfinished dispatch://CORE-4", 1, "plain"));
    expect(page.getByRole("heading", { name: "Plain title", level: 3 })).toBeDefined();
    expectRetiredRowTitle(current);
    await act(async () => retiredRead.resolve(summary("CORE-4", "Late retired record")));
    drawn.rerender(draw("Unfinished dispatch://CORE-4", 1, "link"));
    const linked = page.getByRole("heading", { name: "Linked title", level: 3 });
    expect(within(linked).getByRole("link", { name: "Linked title" })).toHaveAttribute(
      "href",
      "/issues/CORE-9"
    );
    expect(page.queryByText(/Late retired record|Retired record/)).toBeNull();
    expectRetiredRowTitle(current);
    expectRetiredRowTitle(original);
  } finally {
    drawn.unmount();
    document.getSelection()?.removeAllRanges();
    oldRead.resolve(summary("CORE-2", "Retired record"));
    currentRead.resolve(summary("CORE-3", "Current record"));
    retiredRead.resolve(summary("CORE-4", "Late retired record"));
    getSummary.mockRestore();
  }
});
