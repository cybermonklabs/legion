import { beforeAll, beforeEach, expect, jest, mock, spyOn, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor/display";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { useState } from "react";
import { installCssHighlights } from "../../__tests__/css-highlights";
import { displayTree } from "../../__tests__/display-trees";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import {
  askMarkdown,
  block,
  comment,
  markedText,
  none,
  openAsk,
  paragraph,
  renderDisplay,
  serveAsks,
  suggestion,
  tree,
} from "../../__tests__/document-view";
import { drawnDocument } from "../../__tests__/drawn-document";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { details } from "../../__tests__/issue-picks";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { api } from "../../api/client";
import type { ArtifactBlock, Ask } from "../../api/types";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { resetMermaidDiagrams } from "../refs/mermaid-diagrams";
import { installFakeMermaidWorker } from "../refs/mermaid-worker-fixture";
import { installFakeParseWorker, restoreParseWorker } from "../refs/parse-worker-fixture";
import { ATTACH_BATCH } from "../refs/useRenderedMarkdown";
import { appKeymap } from "../shell/keymap";
import { CHANGED_BLOCK_CLASS, REMOVED_BLOCK_CLASS } from "./change-marks";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "./DocumentView";
import { readDocumentCounts } from "./document-counters";
import * as editorStyles from "./editor-styles";
import * as readersPlace from "./readers-place";
import type { TypedBlockNames } from "./typed-block-drawing";

beforeAll(async () => {
  await Promise.all([warmMarkdownRenderer(), editorStyles.loadEditorStyles()]);
});
answerTextReadsWithTheSeededText();
beforeEach(() => answerRequests(...documentSurfaceHandlers()));

test("V1: a served document draws on constructors that throw if called", async () => {
  const fake = fakeDocumentRuntime();
  const unexpected = () => {
    throw new Error("a display document opened the live runtime");
  };
  const transport = mock(unexpected);
  const create = mock(unexpected);
  fake.runtime.loadTransport = transport;
  fake.runtime.createEditor = create;
  renderDisplay({}, { fake });
  expect(await drawnDocument()).toHaveTextContent("Display words");
  expect(transport).not.toHaveBeenCalled();
  expect(create).not.toHaveBeenCalled();
  expect(readDocumentCounts()).toEqual(none);
});

// The first draw starts the comment pulse, whose CSS is the editor's stylesheet, so a warm engine
// alone does not draw: a pulse that ran out before that CSS arrived would never show.
test("a warm engine draws nothing while the editor's stylesheet is held, and draws once it loads", async () => {
  const held = Promise.withResolvers<void>();
  const load = spyOn(editorStyles, "loadEditorStyles").mockReturnValue(held.promise);
  const loaded = spyOn(editorStyles, "editorStylesLoaded").mockReturnValue(false);
  const onDrawn = mock(() => {});
  try {
    expect(loadedEngine()).toBeDefined();
    renderDisplay({ onDrawn });
    await act(settle);
    expect(load).toHaveBeenCalled();
    expect(onDrawn).not.toHaveBeenCalled();
    expect(
      screen
        .queryAllByRole("article")
        .filter((article) => article.getAttribute(DOCUMENT_DRAWN_ATTRIBUTE) === "true")
    ).toEqual([]);
    await act(async () => {
      held.resolve();
      await settle();
    });
    expect(await drawnDocument()).toHaveTextContent("Display words");
    expect(onDrawn).toHaveBeenCalledTimes(1);
  } finally {
    load.mockRestore();
    loaded.mockRestore();
  }
});

test("live control: the same runtime counts a socket, a Y.Doc and an editor", async () => {
  const { sync } = renderProofDocument({ fake: fakeDocumentRuntime() });
  await sync();
  await screen.findByRole("textbox", { name: "Document editor" });
  expect(readDocumentCounts()).toEqual({ sockets: 1, ydocs: 1, editors: 1 });
});

test.each([
  ["short", ""],
  ["long", `${"Earlier text. ".repeat(170)}\n\n`],
])("V22: %s past Markdown keeps the recorded answer", async (_length, prefix) => {
  const parseWorker = installFakeParseWorker();
  try {
    const served: Ask = {
      ...openAsk,
      answer: {
        at: "2026-11-16T09:00:00Z",
        selected: ["Ship"],
        text: "Ship on Friday.",
        user: "bob",
      },
      state: "answered",
    };
    const markdown =
      `${prefix}:::ask{#q1 urgency="high" state="answered" answered_by="bob" ` +
      'answered_at="2026-11-15T09:00:00Z" selected="[&#x22;Hold&#x22;]" answer="Hold for the review."}\n' +
      "Should we ship?\n\n- Ship: Release it\n- Hold\n:::\n";
    renderDisplay({
      blockAsks: [served],
      keepServerAttributes: true,
      readOnly: true,
      servedAsk: () => ({ ask: served }),
      text: { markdown },
    });
    const card = within(await drawnDocument());
    expect(await card.findByText("Hold for the review.")).toBeVisible();
    const selected = await card.findByText("Hold", { selector: '[data-selected="true"] *' });
    expect(selected).toBeVisible();
    expect(card.queryByText("Ship on Friday.")).not.toBeInTheDocument();
    expect(parseWorker.requests).toHaveLength(0);
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    restoreParseWorker();
  }
});

test("V2: the tree wins, otherwise main-thread Markdown keeps only typed block ids", async () => {
  const parseWorker = installFakeParseWorker();
  try {
    const props = {
      thread: { markId: "gone", children: <p>Thread words</p> },
      threadAnchor: { blockId: "intro" },
      threadPlacement: { kind: "placed" as const, id: "intro" },
    };
    const view = renderDisplay({
      ...props,
      text: { markdown: "Not served", tree: tree(paragraph("intro", markedText("From the tree"))) },
    });
    expect(await drawnDocument()).toHaveTextContent("From the tree");
    expect(screen.queryByText("Not served")).toBeNull();
    expect(screen.getByText("Thread words")).toBeInTheDocument();
    view.rerender({
      text: { markdown: `Main thread ${"words ".repeat(500)}\n\n${askMarkdown("kept")}` },
    });
    const article = await drawnDocument();
    expect(article.querySelector("p")).toHaveTextContent("Main thread words");
    expect(article.querySelector("p")).not.toHaveAttribute("data-block-id");
    expect(block(article, "kept")).toHaveAttribute("data-dispatch-ask-block", "kept");
    expect(screen.queryByText("Thread words")).toBeNull();
    expect(parseWorker.requests).toHaveLength(0);
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    restoreParseWorker();
  }
});

test("V3: a served id stays with its block; a missing served id is not filled in", async () => {
  renderDisplay({
    text: {
      markdown: "First\n\nSecond",
      tree: tree(
        paragraph("given", markedText("First")),
        paragraph(undefined, markedText("Second"))
      ),
    },
  });
  const article = await drawnDocument();
  expect(within(article).getByText("First")).toHaveAttribute("data-block-id", "given");
  expect(within(article).getByText("Second")).not.toHaveAttribute("data-block-id");
  expect(readDocumentCounts()).toEqual(none);
});

test("V4: a decision sends an answer through the API and informs the document's host", async () => {
  serveAsks(openAsk);
  const requests: unknown[] = [];
  answerRequests(
    http.post("/api/v1/asks/:id/answer", async ({ params, request }) => {
      requests.push({ id: params.id, body: await request.json() });
      return Response.json({
        ...openAsk,
        state: "answered",
        answer: { at: "2026-09-01T01:00:00Z", selected: ["Ship"], text: "My note", user: "alice" },
      });
    })
  );
  const onAskAnswered = mock((_id: string) => {});
  const client = createQueryClient();
  const cacheKey = ["artifact", artifact.id, "display-text"];
  client.setQueryData(cacheKey, { markdown: askMarkdown("q1") });
  const view = renderDisplay(
    { blockAsks: [openAsk], onAskAnswered, text: { markdown: askMarkdown("q1") } },
    { client }
  );
  const scope = within(block(await drawnDocument(), "q1"));
  const user = userEvent.setup();
  await user.click(await scope.findByRole("radio", { name: "Ship Release it" }));
  const note = await scope.findByRole<HTMLTextAreaElement>("textbox");
  await user.type(note, "My note");
  note.setSelectionRange(1, 4);
  const markdown = `New introduction\n\n${askMarkdown("q1")}`;
  view.rerender({ text: { markdown, tree: displayTree(markdown) } });
  const repainted = within(block(await drawnDocument(), "q1"));
  expect(repainted.getByRole("textbox")).toBe(note);
  expect(note).toHaveValue("My note");
  expect(note).toHaveFocus();
  expect([note.selectionStart, note.selectionEnd]).toEqual([1, 4]);
  expect(repainted.getByRole("radio", { name: "Ship Release it" })).toBeChecked();
  await user.click(repainted.getByRole("button", { name: "Answer" }));
  await waitFor(() => expect(onAskAnswered).toHaveBeenCalledWith("ask-1"));
  expect(requests).toEqual([
    { id: "ask-1", body: expect.objectContaining({ selected: ["Ship"], text: "My note" }) },
  ]);
  expect(client.getQueryState(cacheKey)?.isInvalidated).toBe(true);
  expect(readDocumentCounts()).toEqual(none);
});

test("V5: two open decisions each host their own card", async () => {
  const second: Ask = { ...openAsk, block_id: "q2", id: "ask-2", question: "Also deploy?" };
  serveAsks(openAsk, second);
  const markdown = `${askMarkdown("q1")}\n${askMarkdown("q2", second.question)}`;
  const client = createQueryClient();
  renderDisplay(
    { blockAsks: [openAsk, second], text: { markdown, tree: displayTree(markdown) } },
    { client }
  );
  const article = await drawnDocument();
  expect(block(article, "q1").querySelector('[data-ask-card="ask-1"]')).toBeInTheDocument();
  expect(block(article, "q2").querySelector('[data-ask-card="ask-2"]')).toBeInTheDocument();
  // The cards' reads go with the document's once its links are drawn (`ReadTogether`), so they
  // land after the draw; the row waits for them.
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(readDocumentCounts()).toEqual(none);
});

test("a host's typed-block words replace the schema's labels and nothing else a block draws", async () => {
  const words = (id: string, text: string) => paragraph(id, markedText(text));
  const view = renderDisplay({
    text: {
      markdown: "",
      tree: tree(
        {
          attrs: { blockId: "r1" },
          content: [words("r1-words", "Every requirement is drawn once.")],
          type: "requirement",
        },
        {
          attrs: { blockId: "c1", run: "bun test" },
          content: [words("c1-words", "The tab lists every check.")],
          type: "check",
        },
        {
          attrs: { blockId: "d1", uncertainty: "low" },
          content: [
            words("d1-words", "The tab groups its checks by requirement."),
            {
              attrs: { blockId: "g1" },
              content: [words("g1-words", "A flat list hides what a check serves.")],
              type: "reading",
            },
          ],
          type: "decision",
        }
      ),
    },
  });
  const article = await drawnDocument();
  const section = (type: string) => {
    const found = article.querySelector<HTMLElement>(`[data-proof-block-type="${type}"]`);
    if (found === null) throw new Error(`No ${type} block`);
    return found;
  };
  const outer = (element: HTMLElement) =>
    Object.fromEntries(
      element.getAttributeNames().map((name) => [name, element.getAttribute(name)])
    );
  const types = ["check", "decision", "reading", "requirement"];
  const tokens = Object.fromEntries(types.map((type) => [type, outer(section(type))]));
  // The reading is drawn inside its decision's content, a typed block under another's header.
  const held = section("decision").querySelector(":scope > [data-proof-block-content]");
  expect(held).toContainElement(section("reading"));
  expect(section("check").querySelector("[data-proof-block-name]")).toHaveTextContent("check");
  expect(section("check").querySelector("dt")).toHaveTextContent("run");

  const names: TypedBlockNames = {
    attribute: (name) => (name === "run" ? "Command" : name),
    type: (name) => `Block ${name}`,
  };
  view.rerender({ typedBlockNames: names });
  await waitFor(() =>
    expect(section("check").querySelector("[data-proof-block-name]")).toHaveTextContent(
      "Block check"
    )
  );
  // Each block's eyebrow is the first in it, its own: a block's header stands before its content.
  for (const type of types) {
    expect(section(type).querySelector("[data-proof-block-name]")).toHaveTextContent(
      `Block ${type}`
    );
    expect(outer(section(type))).toEqual(tokens[type]);
  }
  expect(section("check").querySelector("dt")).toHaveTextContent("Command");
  expect(section("check").querySelector('[data-proof-block-attribute="run"]')).toHaveTextContent(
    "bun test"
  );
  expect(
    section("decision").querySelector('[data-proof-block-attribute="uncertainty"]')
  ).toHaveTextContent("low");
  expect(article).toHaveTextContent("The tab lists every check.");
  expect(article).toHaveTextContent("A flat list hides what a check serves.");
  expect(readDocumentCounts()).toEqual(none);
});

test("V6: a thread stays after the block, keeps its draft and only highlights its own mark", async () => {
  const thread = {
    blockId: "quoted",
    markId: "second",
    children: <textarea aria-label="Reply" defaultValue="My draft" />,
  };
  const document = (end: string) => ({
    markdown: `same same ${end}`,
    tree: tree(
      paragraph(
        "quoted",
        markedText("same", comment("first")),
        markedText(" "),
        markedText("same", comment("second")),
        markedText(` ${end}`)
      )
    ),
  });
  const view = renderDisplay({
    text: document("before"),
    thread,
    threadPlacement: { kind: "placed", id: "quoted" },
  });
  const article = await drawnDocument();
  const reply = within(article).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
  const slot = reply.closest("[data-dispatch-thread-slot]");
  expect(slot?.previousElementSibling).toBe(block(article, "quoted"));
  expect(slot?.parentElement).toHaveAttribute("data-dispatch-thread-anchor", "quoted");
  // Named by its anchor's block, which the Inbox's e2e rows read.
  expect(slot).toHaveAttribute("data-dispatch-thread-slot", "quoted");
  expect(article.querySelectorAll(".dispatch-mark-active")).toHaveLength(1);
  expect(article.querySelector(".dispatch-mark-active")).toHaveAttribute("data-id", "second");
  reply.focus();
  reply.setSelectionRange(2, 5);
  view.rerender({ text: document("after") });
  expect(await drawnDocument()).toHaveTextContent("same same after");
  expect(within(article).getByRole("textbox", { name: "Reply" })).toBe(reply);
  expect(reply).toHaveFocus();
  expect([reply.selectionStart, reply.selectionEnd]).toEqual([2, 5]);
  expect(readDocumentCounts()).toEqual(none);
});

test("V7: a reference opens its hover card and follows the dashboard route", async () => {
  const client = createQueryClient();
  const summary = {
    key: "CORE-2",
    project: "CORE",
    title: "Reference target title",
    status: "in_progress",
    documents: [],
  };
  client.setQueryData(["issue-summary", "CORE-2"], summary);
  answerRequests(
    http.get("/api/v1/issues/CORE-2/summary", () => Response.json(summary)),
    http.get("/api/v1/issues/CORE-2", () =>
      Response.json({
        ...details,
        key: summary.key,
        number: 2,
        title: summary.title,
        status: summary.status,
      })
    )
  );
  const markdown = "See [the target](dispatch://CORE-2).";
  renderDisplay({ text: { markdown, tree: displayTree(markdown) } }, { client });
  const link = within(await drawnDocument()).getByRole("link", { name: /the target/ });
  const user = userEvent.setup();
  await user.hover(link);
  expect(
    await within(await screen.findByRole("tooltip")).findByText(summary.title)
  ).toBeInTheDocument();
  await user.click(link);
  expect(screen.getByLabelText("Current location")).toHaveTextContent(/^\/issues\/CORE-2$/);
  expect(readDocumentCounts()).toEqual(none);
});

test("V8: a picture opens the lightbox", async () => {
  const markdown = "![Diagram](dispatch://CORE-1/artifact/shot-png@v1)";
  renderDisplay({ text: { markdown, tree: displayTree(markdown) } });
  const picture = await within(await drawnDocument()).findByRole("img", { name: "Diagram" });
  await userEvent.setup().click(picture);
  expect(screen.getByTestId("picture-lightbox")).toHaveAttribute("open");
  expect(screen.getByTestId("picture-lightbox").querySelector("img")).toHaveAttribute(
    "src",
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1"
  );
  expect(readDocumentCounts()).toEqual(none);
});

test("V9: a Mermaid source starts open and the reader's close survives a fresh tree", async () => {
  const worker = installFakeMermaidWorker();
  const markdown = "```mermaid\nsequenceDiagram\nAlice->>Bob: Hi\n```\n";
  const view = renderDisplay({ text: { markdown, tree: displayTree(markdown) } });
  try {
    const article = await drawnDocument();
    await waitFor(() => expect(article.querySelector("details")).toHaveAttribute("open"));
    expect(
      article.querySelector(".dispatch-mermaid-preview")?.shadowRoot?.querySelector("svg")
    ).not.toBeNull();
    await userEvent.setup().click(within(article).getByText("Mermaid source"));
    const previous = article.querySelector("details");
    expect(previous).not.toHaveAttribute("open");
    view.rerender({ text: { markdown, tree: displayTree(markdown) } });
    expect(article.querySelector("details")).not.toBe(previous);
    expect(article.querySelector("details")).not.toHaveAttribute("open");
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    view.unmount();
    resetMermaidDiagrams();
    worker.restore();
  }
});

test("V10: a typed callout draws its badge, title and content", async () => {
  const markdown = ':::callout{#callout kind="warning" title="Read this"}\nMind the step.\n:::';
  renderDisplay({ text: { markdown, tree: displayTree(markdown) } });
  const callout = block(await drawnDocument(), "callout");
  expect(callout.querySelector("[data-proof-block-badge]")).toHaveTextContent("warning");
  expect(callout.querySelector("[data-proof-block-title]")).toHaveTextContent("Read this");
  expect(callout).toHaveTextContent("Mind the step.");
  expect(readDocumentCounts()).toEqual(none);
});

function blockEntry(
  id: string,
  from: number,
  to: number,
  comments: number,
  type = "paragraph"
): ArtifactBlock {
  return { id, from, to, token: `sha256:${id}`, references: { asks: 0, comments }, type };
}

test("V11: the rail follows the block's top, filters the margin and centres and pulses on press", async () => {
  const observers = installResizeObserver();
  const geometry = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
    function (this: HTMLElement) {
      const top =
        this.dataset.blockId === "second"
          ? screen.queryByText("Earlier reply") === null
            ? 60
            : 110
          : 10;
      return new DOMRect(0, top, 100, 30);
    }
  );
  const scroll = spyOn(readersPlace, "placeInView");
  function Replies() {
    const [expanded, setExpanded] = useState(false);
    return (
      <>
        <button type="button" onClick={() => setExpanded(true)}>
          Show earlier
        </button>
        {expanded ? <p>Earlier reply</p> : null}
      </>
    );
  }
  const view = renderDisplay({
    blockReferences: true,
    text: {
      markdown: "First\n\nSecond",
      tree: tree(
        paragraph("first", markedText("First")),
        paragraph("second", markedText("Second"))
      ),
      blocks: [blockEntry("second", 7, 14, 2)],
    },
    thread: { markId: "gone", children: <Replies /> },
    threadAnchor: { blockId: "first" },
    threadPlacement: { kind: "placed", id: "first" },
  });
  try {
    const article = await drawnDocument();
    const rail = within(article).getByRole<HTMLButtonElement>("button", {
      name: "2 references on block",
    });
    expect(rail.style.top).toBe("50px");
    await userEvent.setup().click(within(article).getByRole("button", { name: "Show earlier" }));
    observers.resize(article);
    expect(rail.style.top).toBe("100px");
    jest.useFakeTimers();
    act(() => rail.click());
    expect(view.margin.current?.blockFilterId).toBe("second");
    const target = block(article, "second");
    expect(scroll).toHaveBeenCalledWith(target, { block: "center" });
    expect(target).toHaveClass("dispatch-mark-pulse");
    await tick(1200);
    expect(target).not.toHaveClass("dispatch-mark-pulse");
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    view.unmount();
    realClock();
    geometry.mockRestore();
    scroll.mockRestore();
    observers.restore();
  }
});

test("V13: a unique quote is centred and pulsed; a missing or ambiguous quote is reported", async () => {
  const scroll = spyOn(readersPlace, "placeInView");
  const highlight = { id: "deep-link", by: "human:alice", quote: "range" };
  const onHighlightMissing = mock((_missing: boolean) => {});
  jest.useFakeTimers();
  const view = renderDisplay({
    highlight,
    onHighlightMissing,
    text: { markdown: "The range is here." },
  });
  try {
    await act(settle);
    const article = screen.getByRole("article", { name: "Document" });
    const mark = article.querySelector('[data-id="deep-link"]');
    expect(mark).toHaveTextContent("range");
    expect(mark).toHaveClass("dispatch-mark-pulse");
    expect(scroll).toHaveBeenCalledWith(mark, { block: "center" });
    await tick(1200);
    expect(mark).not.toHaveClass("dispatch-mark-pulse");
    expect(onHighlightMissing).toHaveBeenLastCalledWith(false);
    scroll.mockClear();
    for (const markdown of ["range then range", "no matching words"]) {
      onHighlightMissing.mockClear();
      view.rerender({ text: { markdown } });
      await act(settle);
      expect(onHighlightMissing).toHaveBeenCalledWith(true);
      expect(
        screen.getByRole("article", { name: "Document" }).querySelector(".dispatch-mark-pulse")
      ).toBeNull();
    }
    expect(scroll).not.toHaveBeenCalled();
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    view.unmount();
    realClock();
    scroll.mockRestore();
  }
});

test("V14: comparison draws a changed block and a removed-block widget", async () => {
  const before = "Stable\n\nShip it soon.\n\nEntirely separate obsolete paragraph.";
  const markdown = "Stable\n\nShip it today.";
  renderDisplay({
    text: { markdown, tree: displayTree(markdown) },
    changeBaseline: { markdown: before, tree: displayTree(before) },
  });
  const article = await drawnDocument();
  expect(article.querySelector(`.${CHANGED_BLOCK_CLASS}`)).toHaveTextContent("today");
  expect(article.querySelector(`.${REMOVED_BLOCK_CLASS}`)).toHaveTextContent(
    "Entirely separate obsolete paragraph."
  );
  expect(readDocumentCounts()).toEqual(none);
});

test("V15: list descendants count once, and a table already includes its cells", async () => {
  const markdown = "- a list item\n\n| Head |\n| --- |\n| Cell |\n\nNo refs";
  const served = displayTree(markdown) as DocumentJSON;
  const content =
    served.content?.map((node, i) => ({
      ...node,
      attrs: { ...node.attrs, blockId: ["list", "table", "other"][i] },
    })) ?? [];
  renderDisplay({
    blockReferences: true,
    text: {
      markdown,
      tree: tree(...content),
      blocks: [
        blockEntry("list", 0, 18, 0, "bullet_list"),
        blockEntry("list-item", 2, 17, 1),
        blockEntry("table", 18, 52, 1, "table"),
        blockEntry("cell", 40, 50, 1),
        blockEntry("other", 52, 61, 0),
      ],
    },
  });
  const rail = within(await drawnDocument()).getByRole("complementary", {
    name: "Block references",
  });
  const buttons = within(rail).getAllByRole("button");
  expect(buttons.map((button) => button.getAttribute("data-block-references"))).toEqual([
    "list",
    "table",
  ]);
  expect(buttons.map((button) => button.getAttribute("aria-label"))).toEqual([
    "1 references on block",
    "1 references on block",
  ]);
  expect(readDocumentCounts()).toEqual(none);
});

test("V16: the selected mark is active and other served marks keep their states", async () => {
  const earlier = "2026-10-01T00:00:00.12Z";
  const later = "2026-10-01T00:00:00.123456Z";
  const runs = [
    markedText("One", comment("chosen")),
    markedText("Two", comment("other")),
    markedText("Resolved", comment("resolved", true)),
    markedText("Insert", suggestion("insert", "insert")),
    markedText("Delete", suggestion("delete", "delete")),
    markedText(
      "Replace",
      suggestion("late", "replace", "Tie loser", later),
      suggestion("later-id", "replace", "Winner", later),
      suggestion("z-earlier", "replace", "Earlier", earlier)
    ),
    markedText("Ask", { type: "dispatchAsk", attrs: { id: "ask" } }),
  ];
  renderDisplay({
    text: { markdown: "Served marks", tree: tree(paragraph("p", ...runs)) },
    thread: { markId: "chosen", children: "Thread" },
    threadAnchor: { blockId: "p" },
    threadPlacement: { kind: "placed", id: "p" },
  });
  const article = await drawnDocument();
  expect(
    [...article.querySelectorAll(".dispatch-mark-active")].map((span) =>
      span.getAttribute("data-id")
    )
  ).toEqual(["chosen"]);
  expect(article.querySelector('[data-id="other"]')).toHaveClass("mark-comment");
  expect(article.querySelector('[data-id="resolved"]')).not.toHaveClass("mark-comment");
  expect(article.querySelector('[data-id="insert"]')).toHaveClass("mark-insert");
  expect(article.querySelector('[data-id="delete"]')).toHaveClass("mark-delete");
  expect(article.querySelector('[data-id="late"]')).not.toHaveClass("mark-replace");
  expect(article.querySelector('[data-id="z-earlier"]')).not.toHaveClass("mark-replace");
  expect(article.querySelector('[data-id="late"]')).not.toHaveAttribute("data-kind");
  expect(article.querySelector('[data-id="z-earlier"]')).not.toHaveAttribute("data-kind");
  expect(article.querySelector('[data-id="later-id"]')).toHaveClass("mark-delete", "mark-replace");
  expect(
    article.querySelector('[data-mark-id="later-id"][data-dispatch-decoration]')
  ).toHaveTextContent("Winner");
  expect(article.querySelectorAll(".mark-replace-insert")).toHaveLength(1);
  expect(article.querySelector('[data-id="ask"]')).toHaveAttribute("data-dispatch", "ask");
  expect(readDocumentCounts()).toEqual(none);
});

test("V17: nested ordinary nodes gain no ids; a nested typed ask keeps its served id", async () => {
  const content = (displayTree(askMarkdown("nested")) as DocumentJSON).content ?? [];
  const served = tree(
    {
      type: "bullet_list",
      attrs: { blockId: "list" },
      content: [
        {
          type: "list_item",
          content: [paragraph(undefined, markedText("List words")), ...content],
        },
      ],
    },
    {
      type: "blockquote",
      attrs: { blockId: "quote" },
      content: [paragraph(undefined, markedText("Quote words"))],
    }
  );
  renderDisplay({ text: { markdown: "Nested decision", tree: served } });
  const article = await drawnDocument();
  expect(within(article).getByText("List words")).not.toHaveAttribute("data-block-id");
  expect(within(article).getByText("Quote words")).not.toHaveAttribute("data-block-id");
  expect(block(article, "nested").closest<HTMLElement>("ul")).toBe(block(article, "list"));
  expect(block(article, "nested")).toHaveAttribute("data-dispatch-ask-block", "nested");
  expect(readDocumentCounts()).toEqual(none);
});

test("V18: display registers no margin document and draws no toolbar or decisions navigator", async () => {
  const view = renderDisplay({ blockAsks: [openAsk], surface: "document-pane-body" });
  const article = await drawnDocument();
  expect(view.margin.current?.documentBridge).toBeUndefined();
  expect(within(article).queryByRole("toolbar")).toBeNull();
  expect(screen.queryByRole("navigation", { name: "Open decisions" })).toBeNull();
  expect(readDocumentCounts()).toEqual(none);
});

test("V19: displaying a search term does not write the live document's search highlight", async () => {
  const { highlights, restore } = installCssHighlights();
  try {
    renderDisplay({
      surface: "document-pane-body",
      text: { markdown: "The astrolabe reads altitude." },
    });
    expect(await drawnDocument()).toHaveTextContent("astrolabe");
    expect(highlights.has("dispatch-search")).toBe(false);
    expect(readDocumentCounts()).toEqual(none);
    const live = renderProofDocument({
      highlightTerm: "astrolabe",
      fake: fakeDocumentRuntime({ text: "The astrolabe reads altitude." }),
    });
    try {
      await live.sync();
      await waitFor(() => expect(highlights.has("dispatch-search")).toBe(true));
    } finally {
      live.view.unmount();
    }
  } finally {
    restore();
  }
});

test("V20: display does not activate the document scope or add a key binding", async () => {
  const release = appKeymap.register("document", [
    { effect: "moves nothing", id: "scope-probe", keys: "q", label: "Scope probe", run() {} },
  ]);
  try {
    const before = appKeymap.describe();
    renderDisplay({ surface: "document-pane-body" });
    await drawnDocument();
    expect(appKeymap.describe()).toEqual(before);
    expect(appKeymap.actions().some(({ id }) => id === "scope-probe")).toBe(false);
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    release();
  }
});

test("V21: an open issue offers the answer form, a closed issue shows the record without it", async () => {
  serveAsks(openAsk);
  const markdown = askMarkdown("q1");
  const admission = spyOn(api, "getArtifactText");
  const view = renderDisplay({
    blockAsks: [openAsk],
    surface: "document-pane-body",
    text: { markdown, tree: displayTree(markdown) },
  });
  try {
    const card = within(block(await drawnDocument(), "q1"));
    expect(card.getByRole("radio", { name: "Ship Release it" })).toBeInTheDocument();
    view.rerender({ readOnly: true, rowResolution: true });
    expect(card.queryByRole("button", { name: "Answer" })).toBeNull();
    expect(card.queryByRole("radio")).toBeNull();
    expect(card.getByText("Ship")).toBeInTheDocument();
    expect(admission).not.toHaveBeenCalled();
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    admission.mockRestore();
  }
});

test.each([false, true])(
  "V23: read-only checkbox state survives both whole and sliced paints (sliced %p)",
  async (sliced) => {
    const markdown = `${sliced ? "A preceding paragraph\n\n".repeat(ATTACH_BATCH) : ""}- [x] done\n- [ ] todo`;
    renderDisplay({ text: { markdown, tree: displayTree(markdown) } });
    const article = await drawnDocument();
    const boxes = within(article).getAllByRole<HTMLInputElement>("checkbox");
    expect(boxes).toHaveLength(2);
    expect(boxes[0]).toBeChecked();
    expect(boxes[1]).not.toBeChecked();
    for (const [index, words] of ["done", "todo"].entries()) {
      expect(boxes[index]).toBeDisabled();
      expect(boxes[index].closest("li")?.textContent).toBe(words);
      expect(boxes[index].closest("li")?.firstElementChild).toBe(boxes[index]);
    }
    expect(readDocumentCounts()).toEqual(none);
  }
);

test("a refused tree shows no Markdown fallback, and a later readable tree can still draw", async () => {
  const onRefused = mock((_reason: string) => {});
  const view = renderDisplay({
    onRefused,
    text: { markdown: "No fallback", tree: tree({ type: "unknownBlock" }) },
  });
  await waitFor(() =>
    expect(onRefused).toHaveBeenCalledWith('this editor has no node type "unknownBlock"')
  );
  expect(screen.queryByText("No fallback")).toBeNull();
  expect(screen.queryByRole("article", { name: "Document" })).toBeNull();
  view.rerender({
    text: { markdown: "New text", tree: tree(paragraph("fresh", markedText("New text"))) },
  });
  expect(await drawnDocument()).toHaveTextContent("New text");
  expect(readDocumentCounts()).toEqual(none);
});
