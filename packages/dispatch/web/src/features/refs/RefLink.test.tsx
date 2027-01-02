import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { IssueReferenceSummary } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import { displayTree } from "../../__tests__/display-trees";
import { graphNode } from "../../__tests__/graph-fixture";
import { ApiError, api } from "../../api/client";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { WHOLE_TEXT } from "./task-comments";

const summary: IssueReferenceSummary = {
  documents: [
    {
      id: "core-spec",
      kind: "doc",
      latest_version: 5,
      name: "core-1.md",
      primary: true,
      slug: "core-1-md",
    },
    {
      id: "core-design",
      kind: "doc",
      latest_version: 4,
      name: "design.md",
      primary: false,
      slug: "design",
    },
    {
      id: "core-shot",
      kind: "image",
      latest_version: 2,
      name: "shot.png",
      primary: false,
      slug: "shot-png",
    },
  ],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Ship the release",
};

const spies: { mockRestore(): void }[] = [];

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  spies.push(
    spyOn(api, "getIssueSummary").mockResolvedValue(summary),
    spyOn(api, "getReferenceNode").mockResolvedValue({
      node: graphNode({
        block_id: "p1",
        id: "core-spec",
        kind: "block",
        text: "A paragraph of the target document.",
        text_tree: displayTree("A paragraph of the target document."),
      }),
    }),
    spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
      targets: refs.map((ref) => ({ gone: true, kind: "artifact" as const, name: "", ref })),
    }))
  );
});

afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

function body(markdown: string, preservePaintedNodes = false) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const draw = (text: string) => (
    <QueryClientProvider client={client}>
      <MarkdownBody
        markdown={text}
        preservePaintedNodes={preservePaintedNodes}
        taskComments={WHOLE_TEXT}
        tree={displayTree(text)}
      />
    </QueryClientProvider>
  );
  const view = render(draw(markdown));
  return { ...view, client, repaint: (text: string) => view.rerender(draw(text)) };
}

const TARGETS = [
  ["an issue", "dispatch://CORE-1", "/issues/CORE-1"],
  ["the current spec", "dispatch://CORE-1/spec", "/issues/CORE-1/spec"],
  ["a spec block", "dispatch://CORE-1/spec#b-p1", "/issues/CORE-1/spec#b-p1"],
  [
    "a pinned spec block",
    "dispatch://CORE-1/spec#b-p1@v3",
    "/issues/CORE-1/artifacts/core-1-md?v=3#b-p1",
  ],
  ["an artifact", "dispatch://CORE-1/artifact/design", "/issues/CORE-1/artifacts/design"],
  [
    "a versioned artifact",
    "dispatch://CORE-1/artifact/design@v3",
    "/issues/CORE-1/artifacts/design?v=3",
  ],
  [
    "an artifact block",
    "dispatch://CORE-1/artifact/design#b-p1",
    "/issues/CORE-1/artifacts/design#b-p1",
  ],
  [
    "a pinned artifact block",
    "dispatch://CORE-1/artifact/design#b-p1@v3",
    "/issues/CORE-1/artifacts/design?v=3#b-p1",
  ],
  [
    "an image artifact",
    "dispatch://CORE-1/artifact/shot-png@v2",
    "/issues/CORE-1/artifacts/shot-png?v=2",
  ],
] as const;

for (const picture of [
  "![badge](https://example.com/badge.png)",
  "![badge](dispatch://CORE-1/artifact/shot-png@v1)",
]) {
  test.each(TARGETS)(
    `${picture} linked to %s opens the same destination as its text reference`,
    async (_name, reference, href) => {
      const view = body(
        `See [${picture}](${reference} "Open target") and [the target](${reference}).`
      );
      try {
        const image = await within(view.container).findByRole("img", { name: "badge" });
        const anchor = image.closest("a");
        await waitFor(() => expect(anchor).toHaveAttribute("href", href));
        const words = within(view.container).getByText("the target").closest("a");
        await waitFor(() => expect(words).toHaveAttribute("href", href));
        expect(anchor).toHaveAccessibleName("badge");
        expect(anchor).toHaveAttribute("title", "Open target");
        expect(anchor?.childNodes).toHaveLength(1);
        expect(anchor?.querySelectorAll("img")).toHaveLength(1);
        expect(anchor?.textContent).toBe("");
        expect(anchor?.parentElement?.closest("a")).toBeNull();
      } finally {
        view.unmount();
      }
    }
  );
}

test("a linked picture follows its text reference from a pending spec lookup to the pinned version", async () => {
  const read = Promise.withResolvers<IssueReferenceSummary>();
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(() => read.promise);
  const reference = "dispatch://CORE-1/spec#b-p1@v3";
  const view = body(
    `See [![badge](https://example.com/badge.png)](${reference}) and [the target](${reference}).`
  );
  try {
    const image = await within(view.container).findByRole("img", { name: "badge" });
    const anchor = image.closest("a");
    const words = within(view.container).getByText("the target").closest("a");
    expect(anchor).toHaveAttribute("href", "/issues/CORE-1/spec#b-p1");
    expect(words).toHaveAttribute("href", "/issues/CORE-1/spec#b-p1");
    await act(async () => {
      read.resolve(summary);
    });
    await waitFor(() => {
      expect(anchor).toHaveAttribute("href", "/issues/CORE-1/artifacts/core-1-md?v=3#b-p1");
      expect(words).toHaveAttribute("href", "/issues/CORE-1/artifacts/core-1-md?v=3#b-p1");
    });
    expect(within(view.container).getByRole("img", { name: "badge" })).toBe(image);
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a linked picture stays drawn when its issue lookup changes from pending to missing", async () => {
  const read = Promise.withResolvers<IssueReferenceSummary>();
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(() => read.promise);
  const reference = "dispatch://CORE-404";
  const view = body(
    `See [![badge](https://example.com/badge.png)](${reference}) and [the target](${reference}).`
  );
  try {
    const image = await within(view.container).findByRole("img", { name: "badge" });
    const anchor = image.closest("a");
    expect(anchor).toHaveAttribute("href", "/issues/CORE-404");
    await act(async () => {
      read.reject(new ApiError(404, { code: "NOT_FOUND", error: "No issue CORE-404" }));
    });
    await waitFor(() => {
      expect(anchor).not.toHaveAttribute("href");
      expect(within(view.container).getByText("the target").closest("a")).not.toHaveAttribute(
        "href"
      );
    });
    expect(anchor).not.toHaveAttribute("data-dispatch-ref");
    expect(anchor).not.toHaveAttribute("data-dispatch-href");
    expect(within(view.container).queryAllByRole("link")).toHaveLength(0);
    expect(within(view.container).getByRole("img", { name: "badge" })).toBe(image);
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test.each([
  "dispatch://CORE-1/spec#b-p1@v3",
  "dispatch://CORE-1/artifact/design#b-p1@v3",
  "dispatch://CORE-1/artifact/absent",
])("a linked picture of missing target %s is not a link", async (reference) => {
  const getReferenceNode = spyOn(api, "getReferenceNode").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "No block p1" })
  );
  const view = body(`See [![badge](https://example.com/badge.png)](${reference}) here.`);
  try {
    const image = await within(view.container).findByRole("img", { name: "badge" });
    await waitFor(() => expect(image.closest("a")).not.toHaveAttribute("href"));
    expect(within(view.container).queryAllByRole("link")).toHaveLength(0);
    expect(image).toHaveAttribute("src", "https://example.com/badge.png");
  } finally {
    view.unmount();
    getReferenceNode.mockRestore();
  }
});

test.each([
  ["dispatch://CORE-1/spec#b-p1@v3", "/issues/CORE-1/artifacts/core-1-md?v=3#b-p1"],
  ["dispatch://CORE-1/artifact/design#b-p1@v3", "/issues/CORE-1/artifacts/design?v=3#b-p1"],
  ["dispatch://CORE-1/artifact/design#b-p1", null],
  ["dispatch://CORE-1/artifact/design#b-p1@v9", null],
  ["dispatch://CORE-1/artifact/absent#b-p1@v1", null],
])("words linked to %s, whose block is not found, open %p", async (reference, href) => {
  const getReferenceNode = spyOn(api, "getReferenceNode").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "No block p1" })
  );
  const view = body(
    `> The words that were quoted\n>\n> [Source document](${reference}) and [no document](dispatch://CORE-1/artifact/absent).`
  );
  try {
    const source = within(view.container).getByText("Source document").closest("a");
    const absent = within(view.container).getByText("no document").closest("a");
    await waitFor(() => expect(getReferenceNode).toHaveBeenCalled());
    await waitFor(() => expect(absent).not.toHaveAttribute("href"));
    await waitFor(() => expect(source?.getAttribute("href") ?? null).toBe(href));
    expect(within(view.container).getByText("The words that were quoted")).toBeVisible();
  } finally {
    view.unmount();
    getReferenceNode.mockRestore();
  }
});

test.each([
  ["https://example.com/read?v=3#b-p1", "https://example.com/read?v=3#b-p1"],
  ["javascript:alert(1)", null],
  ["data:text/html,unsafe", null],
])("a linked picture keeps the safe destination of %s", async (reference, href) => {
  const view = body(`See [![badge](https://example.com/badge.png)](${reference}) here.`);
  try {
    const image = await within(view.container).findByRole("img", { name: "badge" });
    expect(image.closest("a")?.getAttribute("href") ?? null).toBe(href);
    expect(image).toHaveAttribute("src", "https://example.com/badge.png");
  } finally {
    view.unmount();
  }
});

test("a preserving repaint changes a linked picture without reverting its resolved version", async () => {
  const reference = "dispatch://CORE-1/spec#b-p1@v3";
  const view = body(`See [![first](https://example.com/first.png)](${reference}) here.`, true);
  try {
    const first = await within(view.container).findByRole("img", { name: "first" });
    await waitFor(() =>
      expect(first.closest("a")).toHaveAttribute(
        "href",
        "/issues/CORE-1/artifacts/core-1-md?v=3#b-p1"
      )
    );
    view.repaint(`See [![second](https://example.com/second.png)](${reference}) here.`);
    const second = await within(view.container).findByRole("img", { name: "second" });
    expect(second).toHaveAttribute("src", "https://example.com/second.png");
    await waitFor(() =>
      expect(second.closest("a")).toHaveAttribute(
        "href",
        "/issues/CORE-1/artifacts/core-1-md?v=3#b-p1"
      )
    );
    expect(within(view.container).queryByRole("img", { name: "first" })).toBeNull();
  } finally {
    view.unmount();
  }
});
