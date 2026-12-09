import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { countEngineParses, displayTree, type EngineParses } from "../../__tests__/display-trees";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  NOTHING_PUBLISHED,
  PublishedReferenceNames,
  ReferenceNamesProvider,
} from "../refs/reference-names";
import { useKeymapScope } from "../shell/keymap";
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

// A text whose read sent no reading is drawn from the page's parse, and the server's reading of
// it can come after, in a later read of the same row. Both render through one `DrawnText`
// component, so the component and its outer `.dispatch-markdown` container stay mounted across
// the transition instead of unmounting `ParsedText` and mounting `DrawnText` anew.
test("a row drawn from the page's parse keeps its body when the server's reading comes", async () => {
  const markdown = "Read [the plan](https://example.com/plan) and keep **every word**.";
  const tree = displayTree(markdown);
  expect(tree, "the engine refused the row's words").toBeDefined();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const draw = (row: ReactNode) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>
          <PublishedReferenceNames published={NOTHING_PUBLISHED}>{row}</PublishedReferenceNames>
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(draw(<RowText markdown={markdown} tabStops />));
  let parses: EngineParses | undefined;
  try {
    const body = await waitFor(() => {
      const drawn = view.container.querySelector<HTMLElement>(".dispatch-markdown");
      expect(
        drawn?.querySelector("strong")?.textContent,
        "the page's parse drew no bold words"
      ).toBe("every word");
      return drawn as HTMLElement;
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
      view.rerender(draw(<RowText markdown={markdown} tabStops tree={tree} />));
    });
    expect(
      view.container.querySelector(".dispatch-markdown"),
      "the server's reading drew the row's body anew"
    ).toBe(body);
    expect(parses.count(), "the row parsed the words its reading came with").toBe(0);
    expect(body.querySelector("strong")?.textContent).toBe("every word");
    expect(body.textContent).toBe("Read the plan and keep every word.");
    expect(links()).toEqual([["the plan", "https://example.com/plan"]]);
  } finally {
    parses?.restore();
    view.unmount();
    client.clear();
  }
});

// A row may first parse an excerpt (`node.text`) and later receive the richer stored server tree
// (`node.tree`) while `markdown` stays unchanged. Keeping one `DrawnText` component keeps the
// outer `.dispatch-markdown` container mounted and renders the server's richer tree authoritatively.
test("unchanged excerpt markdown receiving a richer server tree draws the server tree in place", async () => {
  const excerpt = "Read the plan";
  const serverMarkdown = "Read [the plan](https://example.com/plan) and keep **every word**.";
  const serverTree = displayTree(serverMarkdown);
  expect(serverTree, "the engine refused the server words").toBeDefined();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const draw = (row: ReactNode) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>
          <PublishedReferenceNames published={NOTHING_PUBLISHED}>{row}</PublishedReferenceNames>
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(draw(<RowText markdown={excerpt} tabStops />));
  let parses: EngineParses | undefined;
  try {
    const body = await waitFor(() => {
      const drawn = view.container.querySelector<HTMLElement>(".dispatch-markdown");
      expect(drawn?.textContent).toBe("Read the plan");
      return drawn as HTMLElement;
    });
    expect(body.querySelector("a[href]")).toBeNull();

    parses = countEngineParses();
    await act(async () => {
      view.rerender(draw(<RowText markdown={excerpt} tabStops tree={serverTree} />));
    });
    expect(view.container.querySelector(".dispatch-markdown")).toBe(body);
    expect(parses.count(), "the row parsed when given a server tree").toBe(0);
    expect(body.querySelector("strong")?.textContent).toBe("every word");
    expect(body.querySelector("a[href]")?.getAttribute("href")).toBe("https://example.com/plan");
  } finally {
    parses?.restore();
    view.unmount();
    client.clear();
  }
});

// A large row (>500 nodes) transitioning from a client parse to a supplied server tree with the
// same `markdown` still uses the bounded sliced paint path rather than blocking one task with a
// synchronous full-body replace.
test("a large row transitioning from client parse to server tree on unchanged markdown paints in slices", async () => {
  const markdown = Array.from({ length: 520 }, (_, index) => `Paragraph ${index + 1}.`).join(
    "\n\n"
  );
  const serverTree = displayTree(markdown);
  expect(serverTree, "the engine refused the large row's words").toBeDefined();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const draw = (row: ReactNode) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>
          <PublishedReferenceNames published={NOTHING_PUBLISHED}>{row}</PublishedReferenceNames>
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(draw(<RowText markdown={markdown} tabStops />));
  try {
    const body = await waitFor(() => {
      const drawn = view.container.querySelector<HTMLElement>(".dispatch-markdown");
      expect(drawn?.querySelectorAll("p").length).toBe(520);
      return drawn as HTMLElement;
    });

    // Count macrotask yields scheduled by `paintAcrossTasks` during the tree transition.
    const realSetTimeout = globalThis.setTimeout;
    let yields = 0;
    const setTimeoutSpy = spyOn(globalThis, "setTimeout").mockImplementation(((
      fn: (...args: unknown[]) => void,
      ms?: number,
      ...args: unknown[]
    ) => {
      if (ms === 0) yields += 1;
      return realSetTimeout(fn, ms, ...args);
    }) as typeof setTimeout);
    try {
      await act(async () => {
        view.rerender(draw(<RowText markdown={markdown} tabStops tree={serverTree} />));
      });
      await waitFor(() => expect(body.querySelectorAll("p").length).toBe(520));
      expect(view.container.querySelector(".dispatch-markdown")).toBe(body);
      expect(
        yields,
        "a large row transitioning to a server tree bypassed sliced painting"
      ).toBeGreaterThan(0);
    } finally {
      setTimeoutSpy.mockRestore();
    }
  } finally {
    view.unmount();
    client.clear();
  }
});
