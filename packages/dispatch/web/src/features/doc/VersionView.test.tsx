import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { countEngineParses, displayTree } from "../../__tests__/display-trees";
import { drawnDocument } from "../../__tests__/drawn-document";
import { answerRequests } from "../../__tests__/network";
import { fixture } from "../../__tests__/pmdoc-fixtures";
import { createQueryClient } from "../../__tests__/proof-document";
import { api } from "../../api/client";
import type { ArtifactVersionText, Definition, DisplayTree } from "../../api/types";
import type { DefinitionPlace } from "../inbox/ask-rewrite";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { FORMS, formTree } from "../refs/task-form-drawing-fixture";
import { appKeymap } from "../shell/keymap";
import { useSelectionBarKeys } from "../threads/quote-reply";
import { SelectedWordsBar } from "../threads/SelectedWordsBar";
import { CHANGED_BLOCK_CLASS, type ChangeBaseline, REMOVED_BLOCK_CLASS } from "./change-marks";
import { CHANGED_TEXT_SENTENCE } from "./changed-text";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "./DocumentView";
import { readDocumentCounts } from "./document-counters";
import { loadEditorStyles } from "./editor-styles";
import type { Highlight } from "./highlight";
import * as readersPlace from "./readers-place";
import { VersionView } from "./VersionView";

beforeAll(async () => {
  await Promise.all([warmMarkdownRenderer(), loadEditorStyles()]);
});

function DocumentSelectionActions() {
  useSelectionBarKeys("document");
  return <SelectedWordsBar />;
}

function renderVersionView({
  changeBaseline,
  definePlace,
  highlight,
  markdown,
  markdownTree,
  signedIn = true,
}: {
  changeBaseline?: ChangeBaseline;
  highlight?: Highlight;
  definePlace?: DefinitionPlace;
  markdown: string;
  /** `null` represents a server that serves only the version's Markdown. */
  markdownTree?: DisplayTree | null;
  signedIn?: boolean;
}) {
  const queryClient = createQueryClient();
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
  // The key the view reads its version under, with the version's anchor marks.
  const key = ["artifact", "artifact-1", "version", 1, "marks"];
  queryClient.setQueryData(key, version);
  const tree = (shown: Highlight | undefined) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <DocumentSelectionActions />
        <VersionView
          artifactId="artifact-1"
          asks={[]}
          changeBaseline={changeBaseline}
          createdAt={version.created_at}
          definePlace={definePlace}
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

test("VersionView's Define names the version it draws without opening an editor", async () => {
  const definition: Definition = {
    agent: { state: "none" },
    artifact_id: "artifact-1",
    ask_id: null,
    calls: null,
    created_at: "2026-10-08T00:00:00Z",
    definitions: [{ links: null, meaning: "What the document says now.", words: "current" }],
    id: "def-1",
    inputs: null,
    person: "alice",
    version: 1,
    words: ["current"],
  };
  const defineWords = spyOn(api, "defineWords").mockResolvedValue(definition);
  const leaveScope = appKeymap.pushScope("document");
  const view = renderVersionView({
    definePlace: { document: "artifact-1" },
    markdown: "Read the current specification",
  });
  try {
    const body = await drawnDocument();
    const text = body.querySelector("p")?.firstChild;
    if (!(text instanceof Text)) throw new Error("the version drew no text");
    const range = document.createRange();
    range.setStart(text, "Read the ".length);
    range.setEnd(text, "Read the current".length);
    window.getSelection()?.removeAllRanges();
    window.getSelection()?.addRange(range);
    act(() => {
      document.dispatchEvent(new Event("selectionchange"));
    });
    await screen.findByRole("toolbar", { name: "Selected words" });
    expect(
      [...document.querySelectorAll("[data-selection-bar] [data-selection-action]")].map((action) =>
        action.getAttribute("data-selection-action")
      )
    ).toEqual(["Define"]);
    expect(appKeymap.conflicts()).toEqual([]);
    await act(async () => {
      const event = new KeyboardEvent("keydown", {
        bubbles: true,
        cancelable: true,
        code: "KeyD",
        key: "d",
      });
      document.body.dispatchEvent(event);
      appKeymap.handleKeyDown(event);
    });
    expect(await screen.findByText("What the document says now.")).toBeTruthy();
    expect(document.querySelector("[data-selection-bar]")).toBeNull();
    expect(defineWords.mock.calls.map(([input]) => input)).toEqual([
      { document: "artifact-1", version: 1, words: ["current"] },
    ]);
    expect(readDocumentCounts()).toEqual({ sockets: 0, ydocs: 0, editors: 0 });
  } finally {
    view.unmount();
    leaveScope();
    window.getSelection()?.removeAllRanges();
    defineWords.mockRestore();
  }
});

test("equal highlights do not repaint the version, but a different quote does", async () => {
  const highlight = { by: "user:alice", id: "comment-1", quote: "current" };
  const { rerender } = renderVersionView({
    highlight,
    markdown: "Read the current specification and the older note",
  });
  const body = await drawnDocument();
  const mark = body.querySelector<HTMLElement>('[data-id="comment-1"]');
  expect(mark).toHaveTextContent("current");
  rerender({ ...highlight });
  rerender({ ...highlight });
  expect(body.querySelector('[data-id="comment-1"]')).toBe(mark);

  rerender({ by: "user:bob", id: "comment-2", quote: "older" });
  expect((await drawnDocument()).querySelector('[data-id="comment-2"]')).toHaveTextContent("older");
  expect(body).not.toContainElement(mark);
});

test("a later sign-in event head does not repaint the version", async () => {
  const { queryClient } = renderVersionView({ markdown: "Read the current specification" });
  const body = await drawnDocument();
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
  expect(await drawnDocument()).toHaveTextContent("Read the past specification");
  expect(queryClient.getQueryState(["whoami"])).toBeUndefined();
  expect(readDocumentCounts()).toEqual({ sockets: 0, ydocs: 0, editors: 0 });
});

test("the version is read-only and scrolls its highlighted quote into view", async () => {
  const scroll = spyOn(readersPlace, "placeInView");
  try {
    renderVersionView({
      highlight: { by: "user:alice", id: "comment-1", quote: "current" },
      markdown: "Read the current specification",
    });
    const body = await drawnDocument();
    expect(screen.getByRole("region", { name: "Document version 1" })).toContainElement(body);
    expect(body).toHaveAttribute("data-read-only", "true");
    expect(body).toHaveTextContent("Read the current specification");
    expect(screen.queryByRole("textbox", { name: "Document editor" })).toBeNull();
    const mark = body.querySelector('[data-id="comment-1"]');
    expect(mark).toHaveTextContent("current");
    expect(mark).toHaveClass("dispatch-mark-pulse");
    expect(scroll).toHaveBeenCalledWith(mark, { block: "center" });
  } finally {
    scroll.mockRestore();
  }
});

test("the version draws its text in the commit its text lands", () => {
  renderVersionView({ markdown: "Read the past specification" });
  const body = screen.getByRole("article", { name: "Document" });
  expect(body).toHaveAttribute(DOCUMENT_DRAWN_ATTRIBUTE, "true");
  expect(body).toHaveTextContent("Read the past specification");
});

test("the version draws a typed callout with its kind, title and content", async () => {
  renderVersionView({
    markdown: ':::callout{#callout-1 kind="warning" title="Read this"}\nBody text.\n:::\n',
  });
  const callout = (await drawnDocument()).querySelector('[data-block-id="callout-1"]');
  expect(callout?.querySelector("[data-proof-block-badge]")).toHaveTextContent("warning");
  expect(callout?.querySelector("[data-proof-block-title]")).toHaveTextContent("Read this");
  expect(callout).toHaveTextContent("Body text.");
});

test("the version reports an ambiguous or missing quote as changed text", async () => {
  const { rerender } = renderVersionView({
    highlight: { by: "user:alice", id: "comment-1", quote: "o" },
    markdown: "o o",
  });
  const body = await drawnDocument();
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
  expect((await drawnDocument()).querySelector("strong")).toHaveTextContent("ships");
  expect(screen.getByRole("heading", { name: /^Version 1 · / })).toBeInTheDocument();
  expect(screen.queryByText("Could not load this document version.")).toBeNull();
});

test("the version still marks and scrolls to the quote when it parses Markdown", async () => {
  const scroll = spyOn(readersPlace, "placeInView");
  try {
    renderVersionView({
      highlight: { by: "user:alice", id: "comment-1", quote: "canary" },
      markdown: "# Plan\n\nThe plan ships behind a canary today.\n",
      markdownTree: null,
    });
    const mark = (await drawnDocument()).querySelector('[data-id="comment-1"]');
    expect(mark).toHaveTextContent("canary");
    expect(scroll).toHaveBeenCalledWith(mark, { block: "center" });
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
  const body = await drawnDocument();
  expect(body.querySelector(`.${CHANGED_BLOCK_CLASS}`)).toHaveTextContent("canary");
  expect(body.querySelector(`.${REMOVED_BLOCK_CLASS}`)).toHaveTextContent("The old note.");
});

test("the version shows no change marks without a baseline", async () => {
  renderVersionView({ markdown: "# Plan\n\nThe plan ships behind a canary today.\n" });
  const body = await drawnDocument();
  expect(body).toHaveTextContent("The plan ships behind a canary today.");
  expect(body.querySelector(`.${CHANGED_BLOCK_CLASS}, .${REMOVED_BLOCK_CLASS}`)).toBeNull();
});

test("the version draws its served tree with quote and change marks without parsing", async () => {
  const markdown = "# Plan\n\nThe plan ships behind a canary today.\n";
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n";
  // Everything the test itself reads is read before the counting starts.
  const markdownTree = displayTree(markdown);
  const changeBaseline = { markdown: baseline, tree: displayTree(baseline) };
  const parses = countEngineParses();
  try {
    const view = renderVersionView({
      changeBaseline,
      highlight: { by: "user:alice", id: "comment-1", quote: "canary" },
      markdown: "Different Markdown that the tree replaces.",
      markdownTree,
    });
    try {
      const body = await drawnDocument();
      expect(body.querySelector('[data-id="comment-1"]')).toHaveTextContent("canary");
      expect(body.querySelector(`.${CHANGED_BLOCK_CLASS}`)).toHaveTextContent("canary");
      expect(body).not.toHaveTextContent("Different Markdown");
      expect(parses.count()).toBe(0);
      expect(readDocumentCounts().editors).toBe(0);
    } finally {
      view.unmount();
    }
  } finally {
    parses.restore();
  }
});

// A past version draws its threads' anchor marks, so the view reads it with them, sending
// `Dispatch-Marks: 1` beside the `Dispatch-Trees: 1` every request carries. The compare, an earlier
// approval's diff and the Inbox's approval baseline read the same version without them, under
// `["artifact", id, "version", n]`. Whichever of the two reads comes first, the other is still
// asked of Dispatch, and each keeps its own answer: the cache never answers one with the other.
test.each([
  ["after", true],
  ["before", false],
] as const)(
  "a past version is read with its anchor marks %s its read without them, and the two are cached apart",
  async (_order, plainFirst) => {
    const reads: { marks: string | null; path: string; trees: string | null }[] = [];
    answerRequests(
      http.get("/api/v1/artifacts/:id/versions/:number", ({ request }) => {
        const marks = request.headers.get("Dispatch-Marks");
        reads.push({
          marks,
          path: new URL(request.url).pathname,
          trees: request.headers.get("Dispatch-Trees"),
        });
        const markdown = marks === "1" ? "Read with its marks" : "Read without marks";
        return Response.json({
          authors: [{ id: "alice", kind: "user" }],
          created_at: "2026-09-09T00:00:00Z",
          markdown,
          markdown_tree: displayTree(markdown),
          named: false,
          number: 1,
          summary: null,
        } satisfies ArtifactVersionText);
      })
    );
    const queryClient = createQueryClient();
    queryClient.setQueryData(["whoami"], { event_head: "7", kind: "user", login: "alice" });
    const plainKey = ["artifact", "artifact-1", "version", 1];
    const readWithoutMarks = () =>
      queryClient.fetchQuery({
        queryKey: plainKey,
        queryFn: () => api.getArtifactVersion("artifact-1", 1),
      });
    if (plainFirst) await readWithoutMarks();
    render(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <VersionView
            artifactId="artifact-1"
            asks={[]}
            createdAt="2026-09-09T00:00:00Z"
            definePlace={undefined}
            highlight={undefined}
            issueKey="CORE-1"
            owner={undefined}
            version={1}
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    expect(await drawnDocument()).toHaveTextContent("Read with its marks");
    if (!plainFirst) await readWithoutMarks();

    const path = "/api/v1/artifacts/artifact-1/versions/1";
    const marked = { marks: "1", path, trees: "1" };
    const plain = { marks: null, path, trees: "1" };
    expect(reads).toEqual(plainFirst ? [plain, marked] : [marked, plain]);
    expect(queryClient.getQueryData<ArtifactVersionText>(plainKey)?.markdown).toBe(
      "Read without marks"
    );
    expect(screen.getByRole("article", { name: "Document" })).toHaveTextContent(
      "Read with its marks"
    );
  }
);

// A past version is drawn from its tree (`DocumentView`), which draws a task form's comment as
// nothing. So the view draws the version's tree whole and leaves it as it was: the task's box keeps
// its state, no comment text shows, and a version with no reading draws its markdown the same way.
for (const { checked, name } of FORMS) {
  test(`VersionView draws the version's tree of ${name} whole, with the ${checked ? "ticked" : "unticked"} box and no comment text`, async () => {
    const tree = formTree(name);
    const before = structuredClone(tree);
    const view = renderVersionView({ markdown: fixture(name).markdown, markdownTree: tree });
    try {
      const body = await drawnDocument();
      expect(body.querySelector<HTMLInputElement>('input[type="checkbox"]')?.checked).toBe(checked);
      expect(body).not.toHaveTextContent("<!--");
      expect(tree, "the version's tree reads as it did before").toEqual(before);
    } finally {
      view.unmount();
    }
  });

  test(`VersionView draws a version of ${name} with no reading from its markdown, box and no comment text`, async () => {
    const view = renderVersionView({ markdown: fixture(name).markdown, markdownTree: null });
    try {
      const body = await drawnDocument();
      expect(body.querySelector<HTMLInputElement>('input[type="checkbox"]')?.checked).toBe(checked);
      expect(body).not.toHaveTextContent("<!--");
    } finally {
      view.unmount();
    }
  });
}
