import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  NOTHING_PUBLISHED,
  type PublishedReferences,
  ReferenceNamesProvider,
} from "../refs/reference-names";
import { useKeymapScope } from "../shell/keymap";
import { issueTree, node } from "./decisions-filter/decisions-fixtures";
import { IssueTree } from "./IssueTree";
import { Publisher, publishedNames } from "./projection-fixture";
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

// A row's body longer than one paint batch (`ATTACH_BATCH`) paints across tasks: the row's own
// reference pass (`linkRowReferences`) links a `dispatch://` reference in the first slice before
// `MarkdownBody`'s pass finishes (`collectReferenceAnchors`). `collectReferenceAnchors` must not
// claim that `[data-row-reference]` anchor for a `RefLink` portal: a later rename of the row's
// reference replaces the anchor's children, which would throw `NotFoundError: removeChild` when
// `RowText` unmounts (as opening the row's editor does).
test("a row painted across slices keeps its own references out of RefLink portals and unmounts cleanly", async () => {
  const text = [
    "See dispatch://CORE-1 first.",
    ...Array.from({ length: 260 }, (_, index) => `Paragraph ${index}.`),
  ].join("\n\n");
  const tree = displayTree(text);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const draw = (published: PublishedReferences, showRow: boolean) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>
          <Publisher published={published} />
          {showRow ? <RowText markdown={text} tree={tree} /> : null}
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  // Publish `asked` before `RowText` mounts, as the issue page's batched read does, so neither
  // `RowText` nor any stray `RefLink` portal asks the server for `CORE-1`.
  const pending = publishedNames(new Map(), { asked: ["dispatch://CORE-1"] });
  const view = render(draw(pending, false));
  try {
    view.rerender(draw(pending, true));
    await waitFor(() => expect(view.container.querySelectorAll("p")).toHaveLength(261));
    const anchor = view.container.querySelector('a[data-row-reference="dispatch://CORE-1"]');
    expect(anchor, "the row's pass did not link the reference").not.toBeNull();
    expect(
      anchor?.hasAttribute("data-dispatch-ref"),
      "collectReferenceAnchors claimed an anchor owned by linkRowReferences"
    ).toBe(false);
    await act(async () => {
      view.rerender(
        draw(
          {
            ...publishedNames(new Map([["dispatch://CORE-1", "Target issue"]])),
            statuses: new Map([["dispatch://CORE-1", "in_progress"]]),
          },
          true
        )
      );
    });
    expect(anchor?.getAttribute("aria-label")).toBe("CORE-1, In progress, Target issue");
    expect(anchor?.querySelector("svg[data-status-glyph]")).not.toBeNull();
  } finally {
    view.unmount();
  }
});
