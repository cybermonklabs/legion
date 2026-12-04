import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { countEngineParses, displayTree } from "../../__tests__/display-trees";
import type { ArtifactVersionText, DisplayTree } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { CHANGED_BLOCK_CLASS, type ChangeBaseline, REMOVED_BLOCK_CLASS } from "./change-marks";
import { CHANGED_TEXT_SENTENCE } from "./changed-text";
import { readDocumentCounts } from "./document-counters";
import type { Highlight } from "./highlight";
import { VersionView } from "./VersionView";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function renderVersionView({
  changeBaseline,
  highlight,
  markdown,
  markdownTree,
  signedIn = true,
}: {
  changeBaseline?: ChangeBaseline;
  highlight?: Highlight;
  markdown: string;
  /** `null` represents a server that serves only the version's Markdown. */
  markdownTree?: DisplayTree | null;
  signedIn?: boolean;
}) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  if (signedIn)
    queryClient.setQueryData(["whoami"], { event_head: "7", kind: "user", login: "alice" });
  const version: ArtifactVersionText = {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown,
    markdown_tree: markdownTree === null ? undefined : (markdownTree ?? displayTree(markdown)),
    named: false,
    number: 1,
    summary: null,
  };
  const key = ["artifact", "artifact-1", "version", 1];
  queryClient.setQueryData(key, version);
  const tree = (shown: Highlight | undefined) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <VersionView
          artifactId="artifact-1"
          asks={[]}
          changeBaseline={changeBaseline}
          createdAt={version.created_at}
          highlight={shown}
          issueKey="CORE-1"
          owner={undefined}
          version={1}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(highlight));
  return {
    ...view,
    queryClient,
    rerender: (shown: Highlight) => view.rerender(tree(shown)),
  };
}

async function drawnVersion(): Promise<HTMLElement> {
  return waitFor(() => {
    const body = screen.getByRole("article", { name: "Document" });
    expect(body).toHaveAttribute("data-document-drawn", "true");
    return body;
  });
}

test("equal highlights do not repaint the version, but a different quote does", async () => {
  const highlight = { by: "user:alice", id: "comment-1", quote: "current" };
  const { rerender } = renderVersionView({
    highlight,
    markdown: "Read the current specification and the older note",
  });
  const body = await drawnVersion();
  const mark = body.querySelector<HTMLElement>('[data-id="comment-1"]');
  expect(mark).toHaveTextContent("current");
  rerender({ ...highlight });
  rerender({ ...highlight });
  expect(body.querySelector('[data-id="comment-1"]')).toBe(mark);

  rerender({ by: "user:bob", id: "comment-2", quote: "older" });
  expect((await drawnVersion()).querySelector('[data-id="comment-2"]')).toHaveTextContent("older");
  expect(body).not.toContainElement(mark);
});

test("a later sign-in event head does not repaint the version", async () => {
  const { queryClient } = renderVersionView({ markdown: "Read the current specification" });
  const body = await drawnVersion();
  const paragraph = body.querySelector("p");
  expect(paragraph).toHaveTextContent("Read the current specification");
  await act(async () => {
    queryClient.setQueryData(["whoami"], { event_head: "12", kind: "user", login: "alice" });
  });
  expect(body.querySelector("p")).toBe(paragraph);
});

test("the version draws before the signed-in person is read", async () => {
  const { queryClient } = renderVersionView({
    markdown: "Read the past specification",
    signedIn: false,
  });
  expect(await drawnVersion()).toHaveTextContent("Read the past specification");
  expect(queryClient.getQueryData(["whoami"])).toBeUndefined();
  expect(readDocumentCounts()).toEqual({ sockets: 0, ydocs: 0, editors: 0 });
});

test("the version is read-only and scrolls its highlighted quote into view", async () => {
  const scroll = spyOn(HTMLElement.prototype, "scrollIntoView");
  try {
    renderVersionView({
      highlight: { by: "user:alice", id: "comment-1", quote: "current" },
      markdown: "Read the current specification",
    });
    const body = await drawnVersion();
    expect(screen.getByRole("region", { name: "Document version 1" })).toContainElement(body);
    expect(body).toHaveAttribute("data-read-only", "true");
    expect(body).toHaveTextContent("Read the current specification");
    expect(screen.queryByRole("textbox", { name: "Document editor" })).toBeNull();
    const mark = body.querySelector('[data-id="comment-1"]');
    expect(mark).toHaveTextContent("current");
    expect(mark).toHaveClass("dispatch-mark-pulse");
    expect(scroll.mock.contexts).toContain(mark);
    expect(scroll).toHaveBeenCalledWith({ behavior: "auto", block: "center" });
  } finally {
    scroll.mockRestore();
  }
});

test("the version draws its text in the commit its text lands", () => {
  renderVersionView({ markdown: "Read the past specification" });
  const body = screen.getByRole("article", { name: "Document" });
  expect(body).toHaveAttribute("data-document-drawn", "true");
  expect(body).toHaveTextContent("Read the past specification");
});

test("the version draws a typed callout with its kind, title and content", async () => {
  renderVersionView({
    markdown: ':::callout{#callout-1 kind="warning" title="Read this"}\nBody text.\n:::\n',
  });
  const callout = (await drawnVersion()).querySelector('[data-block-id="callout-1"]');
  expect(callout?.querySelector("[data-proof-block-badge]")).toHaveTextContent("warning");
  expect(callout?.querySelector("[data-proof-block-title]")).toHaveTextContent("Read this");
  expect(callout).toHaveTextContent("Body text.");
});

test("the version reports an ambiguous or missing quote as changed text", async () => {
  const { rerender } = renderVersionView({
    highlight: { by: "user:alice", id: "comment-1", quote: "o" },
    markdown: "o o",
  });
  const body = await drawnVersion();
  for (const quote of ["o", "absent"]) {
    rerender({ by: "user:alice", id: "comment-1", quote });
    expect(await screen.findByRole("status")).toHaveTextContent(CHANGED_TEXT_SENTENCE);
    expect(body.querySelector("[data-id], .dispatch-mark-pulse")).toBeNull();
  }
});

test("a refused tree leaves the version heading and the refusal, but no document", async () => {
  renderVersionView({
    markdown: "Some version text.",
    markdownTree: { type: "doc", content: [{ type: "future_version_block" }] },
  });
  expect(await screen.findByRole("alert")).toHaveTextContent(
    'This version could not be rendered: this editor has no node type "future_version_block"'
  );
  expect(screen.getByRole("heading", { name: /^Version 1 · / })).toBeInTheDocument();
  expect(screen.queryByRole("article", { name: "Document" })).toBeNull();
});

test("the version parses its Markdown when the server sends no tree", async () => {
  renderVersionView({ markdown: "The plan **ships** behind a canary.", markdownTree: null });
  expect((await drawnVersion()).querySelector("strong")).toHaveTextContent("ships");
  expect(screen.getByRole("heading", { name: /^Version 1 · / })).toBeInTheDocument();
  expect(screen.queryByText("Could not load this document version.")).toBeNull();
});

test("the version still marks and scrolls to the quote when it parses Markdown", async () => {
  const scroll = spyOn(HTMLElement.prototype, "scrollIntoView");
  try {
    renderVersionView({
      highlight: { by: "user:alice", id: "comment-1", quote: "canary" },
      markdown: "# Plan\n\nThe plan ships behind a canary today.\n",
      markdownTree: null,
    });
    const mark = (await drawnVersion()).querySelector('[data-id="comment-1"]');
    expect(mark).toHaveTextContent("canary");
    expect(scroll.mock.contexts).toContain(mark);
    expect(screen.queryByText(CHANGED_TEXT_SENTENCE)).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    scroll.mockRestore();
  }
});

test("the version shows changed words and removed blocks against its baseline", async () => {
  const markdown = "# Plan\n\nThe plan ships behind a canary today.\n\nThe end.\n";
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n\nThe old note.\n\nThe end.\n";
  renderVersionView({
    changeBaseline: { markdown: baseline, tree: displayTree(baseline) },
    markdown,
  });
  const body = await drawnVersion();
  expect(body.querySelector(`.${CHANGED_BLOCK_CLASS}`)).toHaveTextContent("canary");
  expect(body.querySelector(`.${REMOVED_BLOCK_CLASS}`)).toHaveTextContent("The old note.");
});

test("the version shows no change marks without a baseline", async () => {
  renderVersionView({ markdown: "# Plan\n\nThe plan ships behind a canary today.\n" });
  const body = await drawnVersion();
  expect(body).toHaveTextContent("The plan ships behind a canary today.");
  expect(body.querySelector(`.${CHANGED_BLOCK_CLASS}, .${REMOVED_BLOCK_CLASS}`)).toBeNull();
});

test("the version draws its served tree with quote and change marks without parsing", async () => {
  const markdown = "# Plan\n\nThe plan ships behind a canary today.\n";
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n";
  const markdownTree = displayTree(markdown);
  const changeBaseline = { markdown: baseline, tree: displayTree(baseline) };
  const parses = countEngineParses();
  try {
    renderVersionView({
      changeBaseline,
      highlight: { by: "user:alice", id: "comment-1", quote: "canary" },
      markdown: "Different Markdown that the tree replaces.",
      markdownTree,
    });
    const body = await drawnVersion();
    expect(body.querySelector('[data-id="comment-1"]')).toHaveTextContent("canary");
    expect(body.querySelector(`.${CHANGED_BLOCK_CLASS}`)).toHaveTextContent("canary");
    expect(body).not.toHaveTextContent("Different Markdown");
    expect(parses.count()).toBe(0);
    expect(readDocumentCounts().editors).toBe(0);
  } finally {
    parses.restore();
  }
});
