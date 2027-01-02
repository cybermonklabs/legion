import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { DisplayTree } from "@legion/contracts";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { snippetSource } from "../../__tests__/display-trees";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { linkedIssues } from "../../__tests__/linked-issues";
import { renderWithQueries } from "../../__tests__/query-provider";
import fixtures from "./__fixtures__/display-trees.json";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import {
  loadedEngine,
  type MarkdownEngine,
  setParseWorkerFactory,
  useMarkdownHeadline,
  warmMarkdownRenderer,
} from "./markdown-engine";
import { paintInlineMarkdown } from "./paint-inline-markdown";
import { cutScope, EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import { formTree, withoutFormComments } from "./task-form-drawing-fixture";
import { treeHead } from "./tree-fragment";

let parses = 0;
let engine: MarkdownEngine;
let countedParse: Mock<MarkdownEngine["parse"]>;

interface Fixture {
  readonly name: string;
  readonly markdown: string;
  readonly latest: DisplayTree;
  readonly version: DisplayTree;
  readonly snippet?: DisplayTree;
}

function stored(name: string): Fixture {
  const found = (fixtures as Fixture[]).find((fixture) => fixture.name === name);
  if (found === undefined) {
    throw new Error(`no stored text named ${name} in the display-tree fixture`);
  }
  return found;
}

function withQueries(children: ReactNode): ReactNode {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
}

beforeAll(async () => {
  await warmMarkdownRenderer();
  const loaded = loadedEngine();
  if (loaded === undefined) {
    throw new Error("the Markdown engine did not load");
  }
  engine = loaded;
});

beforeEach(() => {
  parses = 0;
  const own = engine.parse.bind(engine);
  countedParse = spyOn(engine, "parse").mockImplementation((...args) => {
    parses += 1;
    return own(...args);
  });
  setParseWorkerFactory(() => {
    throw new Error("a stored text was sent to the parse worker");
  });
});

afterEach(() => {
  try {
    setParseWorkerFactory(undefined);
    cleanup();
  } finally {
    countedParse.mockRestore();
  }
});

test("MarkdownBody draws a stored text's tree and parses no markdown for it", () => {
  const body = stored("formatted-body");
  const view = render(
    withQueries(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={body.markdown} tree={body.latest} />
    )
  );
  const root = view.container.querySelector("[data-markdown-fallback]");
  expect(root).toBeNull();
  expect(view.container.querySelector("h1")?.textContent).toBe("Deploy");
  expect(view.container.querySelector("strong")?.textContent).toBe("deploy");
  expect(view.container.querySelector("code")?.textContent).toBe("make check");
  expect(view.container.querySelectorAll("li")).toHaveLength(2);
  expect(parses).toBe(0);
});

test("MarkdownPreview draws a stored text's tree and parses no markdown for it", () => {
  const body = stored("formatted-body");
  const view = render(
    withQueries(
      <MarkdownPreview
        taskComments={WHOLE_TEXT}
        lines={2}
        markdown={body.markdown}
        tree={body.latest}
      />
    )
  );
  expect(view.container.textContent).toContain("Deploy");
  expect(view.container.querySelector("strong")?.textContent).toBe("deploy");
  expect(parses).toBe(0);
});

for (const surface of ["body", "preview"] as const) {
  const draw = (markdown: string, tree: DisplayTree): ReactNode =>
    surface === "body" ? (
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} tree={tree} />
    ) : (
      <MarkdownPreview taskComments={WHOLE_TEXT} lines={2} markdown={markdown} tree={tree} />
    );

  test(`a stored ${surface} keeps connected selected text when its tree is replaced by an equal clone`, async () => {
    const source = stored("one-paragraph");
    const view = renderWithQueries(draw(source.markdown, source.latest));
    const selection = document.getSelection();
    try {
      if (selection === null) throw new Error("the document has no selection");
      await afterFrameAndTasks();
      const body = view.container.querySelector(".dispatch-markdown");
      if (body === null) throw new Error("the stored text has no Markdown body");
      const paragraph = body.querySelector("p") ?? body;
      const text = paragraph.firstChild;
      if (!(text instanceof Text)) throw new Error("the stored text has no selectable words");
      const start = text.data.indexOf("deploy");
      expect(start).toBeGreaterThanOrEqual(0);
      act(() => selection.setBaseAndExtent(text, start, text, start + "deploy".length));
      expect(selection.toString()).toBe("deploy");
      const equal = structuredClone(source.latest);
      expect(equal).not.toBe(source.latest);
      expect(equal).toEqual(source.latest);

      view.rerender(draw(source.markdown, equal));
      await afterFrameAndTasks();

      expect(view.container.querySelector(".dispatch-markdown")).toBe(body);
      expect(body.isConnected).toBe(true);
      expect(body.textContent).toBe("Stop the deploy and report back.");
      expect(paragraph.firstChild).toBe(text);
      expect(text.isConnected).toBe(true);
      expect(body.contains(selection.anchorNode)).toBe(true);
      expect(body.contains(selection.focusNode)).toBe(true);
      expect(selection.anchorNode).toBe(text);
      expect(selection.focusNode).toBe(text);
      expect(selection.anchorOffset).toBe(start);
      expect(selection.focusOffset).toBe(start + "deploy".length);
      expect(selection.isCollapsed).toBe(false);
      expect(selection.toString()).toBe("deploy");
      expect(parses).toBe(0);
    } finally {
      selection?.removeAllRanges();
      view.unmount();
    }
  });

  test(`a ${surface} retains a deep parsed tree's selected text and draws a changed leaf`, async () => {
    const markdown =
      ">".repeat(100) +
      "[^a]: " +
      ">".repeat(100) +
      "[^a]: " +
      ">".repeat(47) +
      "Nested audit text";
    const parsed = engine.parse(markdown);
    if (parsed === undefined) throw new Error("the nested Markdown did not parse");
    parsed.check();
    const tree = parsed.toJSON() as DisplayTree;
    const parseCount = parses;
    let paints = 0;
    const onPaint = () => {
      paints += 1;
    };
    const drawCounted = (value: DisplayTree) =>
      surface === "body" ? (
        <MarkdownBody
          markdown={markdown}
          tree={value}
          taskComments={WHOLE_TEXT}
          onRendered={onPaint}
        />
      ) : (
        <MarkdownPreview
          markdown={markdown}
          tree={value}
          taskComments={WHOLE_TEXT}
          onTextPaint={onPaint}
          elementTiming="deep-preview"
          lines={2}
        />
      );
    const view = renderWithQueries(drawCounted(tree));
    const selection = document.getSelection();
    try {
      if (selection === null) throw new Error("the document has no selection");
      await afterFrameAndTasks();
      const body = view.container.querySelector(".dispatch-markdown");
      if (body === null) throw new Error("the nested text has no Markdown body");
      const paragraph = body.querySelector("p") ?? body;
      const text = paragraph.firstChild;
      if (!(text instanceof Text)) throw new Error("the nested text has no selectable words");
      const start = text.data.indexOf("audit");
      expect(start).toBeGreaterThanOrEqual(0);
      expect(paints).toBe(1);
      act(() => selection.setBaseAndExtent(text, start, text, start + "audit".length));
      const equal = structuredClone(tree);

      view.rerender(drawCounted(equal));
      await afterFrameAndTasks();

      expect(text.isConnected).toBe(true);
      expect(selection.anchorNode).toBe(text);
      expect(selection.focusNode).toBe(text);
      expect(selection.anchorOffset).toBe(start);
      expect(selection.focusOffset).toBe(start + "audit".length);
      expect(selection.toString()).toBe("audit");
      expect(body.textContent).toContain("Nested audit text");
      expect(paints).toBe(1);
      if (surface === "preview") {
        expect(body.getAttribute("elementtiming")).toBe("deep-preview");
      }

      const changed = JSON.parse(
        JSON.stringify(tree).replace("Nested audit text", "Changed nested text")
      ) as DisplayTree;
      view.rerender(drawCounted(changed));
      await waitFor(() => expect(body.textContent).toContain("Changed nested text"));
      expect(body.textContent).not.toContain("Nested audit text");
      expect(paints).toBe(2);
      expect(parses).toBe(parseCount);
    } finally {
      selection?.removeAllRanges();
      view.unmount();
    }
  });

  test(`a stored ${surface} draws a changed tree under unchanged Markdown`, async () => {
    const source = stored("one-paragraph");
    const view = renderWithQueries(draw(source.markdown, source.latest));
    const changed: DisplayTree = {
      content: [
        {
          content: [{ marks: [{ type: "strong" }], text: "Wait for the audit.", type: "text" }],
          type: "paragraph",
        },
      ],
      type: "doc",
    };
    try {
      await afterFrameAndTasks();
      expect(view.container.textContent).toBe("Stop the deploy and report back.");

      view.rerender(draw(source.markdown, changed));
      await waitFor(() =>
        expect(view.container.querySelector("strong")?.textContent).toBe("Wait for the audit.")
      );
      expect(view.container.textContent).toBe("Wait for the audit.");
      expect(parses).toBe(0);
    } finally {
      view.unmount();
    }
  });
}

function Headline({ max, tree }: { max: number; tree: DisplayTree }): ReactNode {
  return <span data-headline="">{useMarkdownHeadline(tree, max, WHOLE_TEXT)?.text}</span>;
}

test("useMarkdownHeadline takes the plain words of a tree and parses no markdown", async () => {
  const body = stored("formatted-body");
  const view = render(withQueries(<Headline max={100} tree={body.latest} />));
  await waitFor(() => {
    expect(view.container.querySelector("[data-headline]")?.textContent).toBe(
      "Deploy Stop the deploy and run make check first. one item two"
    );
  });
  expect(parses).toBe(0);
});

test("a headline writes a reference as a rendered body's link reads it before its title resolves", async () => {
  const body = stored("a-reference");
  const view = render(withQueries(<Headline max={100} tree={body.latest} />));
  await waitFor(() => {
    expect(view.container.querySelector("[data-headline]")?.textContent).toBe(
      "Tracked as dispatch://CORE-1 since Monday."
    );
  });
  expect(parses).toBe(0);
});

test("a mermaid block is drawn from the tree with no second parse of the body", () => {
  const body = stored("a-mermaid-block");
  const view = render(
    withQueries(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={body.markdown} tree={body.latest} />
    )
  );
  expect(view.container.querySelector("pre[data-language='mermaid']")).not.toBeNull();
  expect(parses).toBe(0);
});

test("a preview marks the runs the server matched, from the snippet's own tree", () => {
  const hit = stored("a-marked-snippet");
  if (hit.snippet === undefined) {
    throw new Error("the marked snippet carries no snippet tree");
  }
  const view = render(
    withQueries(
      <MarkdownPreview
        taskComments={EMPTY_CUT}
        highlightClassName="hit"
        lines={2}
        markdown={hit.markdown}
        tree={hit.snippet}
      />
    )
  );
  const marks = [...view.container.querySelectorAll("mark")];
  expect(marks.map((mark) => mark.textContent)).toEqual(["deploy", "port"]);
  expect(marks.every((mark) => mark.className === "hit")).toBe(true);
  expect(parses).toBe(0);
});

test("a hit inside a reference's own words is drawn inside the reference, in the surface's class", async () => {
  const getIssueSummary = spyOn(linkedIssues, "read").mockResolvedValue({
    documents: [],
    key: "CORE-1",
    status: "in_progress",
    title: "Design decision",
  });
  const hit = stored("a-marked-reference");
  if (hit.snippet === undefined) {
    throw new Error("the marked reference carries no snippet tree");
  }
  try {
    const view = render(
      withQueries(
        <MarkdownPreview
          taskComments={EMPTY_CUT}
          highlightClassName="hit"
          lines={2}
          markdown={snippetSource(hit.markdown)}
          tree={hit.snippet}
        />
      )
    );
    const mark = view.container.querySelector("mark");
    expect(mark?.className).toBe("hit");
    expect(mark?.textContent).toBe("CORE-1");
    expect(mark?.closest("[data-dispatch-ref]")?.textContent).toBe("dispatch://CORE-1");
    expect(parses).toBe(0);
    await waitFor(() => expect(getIssueSummary).toHaveBeenCalledWith("CORE-1"));
    await act(async () => {
      await getIssueSummary.mock.results[0]?.value;
    });
  } finally {
    getIssueSummary.mockRestore();
  }
});

test("a view that shows the head of a text cuts the tree and parses nothing", () => {
  const body = stored("a-long-answer");
  const view = render(
    withQueries(
      <MarkdownPreview
        taskComments={EMPTY_CUT}
        lines={3}
        markdown={body.markdown}
        tree={treeHead(body.latest, 40)}
      />
    )
  );
  const shown = view.container.textContent ?? "";
  expect(shown.endsWith("…")).toBe(true);
  expect(shown.length).toBeLessThanOrEqual(42);
  expect(body.markdown.startsWith(shown.slice(0, -1))).toBe(true);
  expect(parses).toBe(0);
});

test("a cut short of the whole text leaves it whole", () => {
  const body = stored("one-paragraph");
  expect(treeHead(body.latest, 400)).toBe(body.latest);
});

test("a preview node budget cuts a long prefix of textless blocks", () => {
  const rule = { type: "horizontal_rule" };
  const end = { content: [{ text: "Not in the excerpt", type: "text" }], type: "paragraph" };
  const source: DisplayTree = {
    content: [...Array.from({ length: 500 }, () => rule), end],
    type: "doc",
  };
  expect(treeHead(source, 512)).toBe(source);
  expect(treeHead(source, 512, { maxNodes: 4 }).content).toEqual([rule, rule, rule]);
});

test("a preview never keeps the first half of a word split across a mark boundary", () => {
  const text = { text: "See CORE-2", type: "text" };
  const marked = { marks: [{ type: "strong" }], text: "345", type: "text" };
  const source: DisplayTree = {
    content: [{ content: [text, marked], type: "paragraph" }],
    type: "doc",
  };
  const head = treeHead(source, text.text.length, { wholeWords: true });
  expect(head.content).toEqual([{ content: [{ text: "See …", type: "text" }], type: "paragraph" }]);
  expect(treeHead(source, 512, { wholeWords: true })).toBe(source);
});

test("a stored task of the form draws its comment as nothing in a body, a preview and a headline, and parses no markdown", async () => {
  const tree = formTree("task-form-checked-heading");
  const view = render(
    withQueries(
      <>
        <MarkdownBody taskComments={WHOLE_TEXT} markdown="" tree={tree} />
        <MarkdownPreview taskComments={WHOLE_TEXT} lines={2} markdown="" tree={tree} />
        <Headline max={80} tree={tree} />
      </>
    )
  );
  await waitFor(() =>
    expect(view.container.querySelector("[data-headline]")?.textContent).toBe("Heading CHARLIE")
  );
  expect(view.container.textContent).not.toContain("<!--");
  expect(view.container.querySelectorAll('input[type="checkbox"]')).toHaveLength(1);
  expect(parses).toBe(0);
});

function sharedEngine(): MarkdownEngine {
  const engine = loadedEngine();
  if (engine === undefined) throw new Error("the Markdown engine did not load");
  return engine;
}

function decoded(engine: MarkdownEngine, tree: DisplayTree): ProseMirrorNode {
  const doc = engine.draw(tree);
  if (doc === undefined) throw new Error("the engine refused the tree");
  return doc;
}

interface CheckedTask {
  readonly comment: ProseMirrorNode;
  readonly doc: ProseMirrorNode;
  readonly task: ProseMirrorNode;
}

function checkedTask(engine: MarkdownEngine): CheckedTask {
  const doc = decoded(engine, formTree("task-form-checked-heading"));
  const task = doc.child(0).child(0);
  return { comment: task.child(0), doc, task };
}

function withItem({ doc }: CheckedTask, item: ProseMirrorNode): ProseMirrorNode {
  const list = doc.child(0);
  return doc.copy(doc.content.replaceChild(0, list.copy(list.content.replaceChild(0, item))));
}

interface Sharing {
  readonly place: string;
  readonly build: (engine: MarkdownEngine, own: CheckedTask) => ProseMirrorNode;
}

const SHARING: readonly Sharing[] = [
  {
    build: (_engine, own) => {
      const { task } = own;
      return withItem(own, task.type.create({ ...task.attrs, checked: null }, task.content));
    },
    place: "an ordinary list item",
  },
  {
    build: (engine, own) => {
      const later = decoded(engine, formTree("inline-drawing-later-checked"));
      const words = later.child(0).child(0).child(0);
      return withItem(own, own.task.copy(own.task.content.addToStart(words)));
    },
    place: "a later paragraph",
  },
  {
    build: (_engine, { comment, doc }) => doc.copy(doc.content.replaceChild(0, comment)),
    place: "a cut that left the paragraph alone",
  },
];

function painted(
  engine: MarkdownEngine,
  doc: ProseMirrorNode,
  scope: TaskCommentScope = WHOLE_TEXT
): { html: string; kept: boolean } {
  const before = doc.toJSON();
  const element = document.createElement("span");
  paintInlineMarkdown(element, doc, engine, scope);
  return { html: element.innerHTML, kept: Bun.deepEquals(doc.toJSON(), before, true) };
}

function referencePaint(engine: MarkdownEngine, doc: ProseMirrorNode): string {
  return painted(engine, decoded(engine, withoutFormComments(doc.toJSON() as DisplayTree))).html;
}

for (const { build, place } of SHARING) {
  for (const taskFirst of [true, false]) {
    test(`the inline painter judges one paragraph node by where it stands, with one engine and serializer: the task and ${place}, ${taskFirst ? "the task first" : `${place} first`}`, () => {
      const engine = sharedEngine();
      const own = checkedTask(engine);
      const other = build(engine, own);
      let shared = false;
      other.descendants((node) => {
        shared ||= node === own.comment;
      });
      expect(shared, "the other tree holds the task's own paragraph node").toBe(true);
      const docs: [ProseMirrorNode, boolean][] = [
        [own.doc, true],
        [other, false],
      ];
      for (const [doc, form] of taskFirst ? docs : docs.reverse()) {
        const drawn = painted(engine, doc);
        expect(drawn.kept, "the painted document reads as it did").toBe(true);
        expect(drawn.html).toBe(referencePaint(engine, doc));
        expect(drawn.html.includes("&lt;!-- --&gt;"), form ? "the task" : place).toBe(!form);
      }
    });
  }
}

test("the inline painter draws the form's comment under the empty cut, and a cut's named comment as nothing", () => {
  const engine = sharedEngine();
  const own = checkedTask(engine);
  expect(painted(engine, own.doc, EMPTY_CUT).html).toContain("&lt;!-- --&gt;");
  const cut = SHARING[2].build(engine, own);
  expect(painted(engine, cut).html, "a whole text's cut paragraph").toContain("&lt;!-- --&gt;");
  const named = painted(engine, cut, cutScope([0]));
  expect(named.html).not.toContain("&lt;!--");
  expect(named.kept).toBe(true);
});

type TreeDraw = (engine: MarkdownEngine, tree: DisplayTree) => string;

const drawTree: TreeDraw = (engine, tree) => painted(engine, decoded(engine, tree)).html;

const deletingFromTree: TreeDraw = (engine, tree) => {
  const [list] = tree.content as DisplayTree[];
  const [item] = list.content as DisplayTree[];
  const [paragraph] = item.content as DisplayTree[];
  Reflect.deleteProperty(paragraph, "content");
  return drawTree(engine, tree);
};

for (const [drawing, draw, kept] of [
  ["the drawing", drawTree, true],
  ["mutant: a drawing that takes the comment out of its tree", deletingFromTree, false],
] as const) {
  // If this test fails because it is brittle, delete it.
  test(`${drawing} draws a stored task of the form as its reference, and the keeping check ${kept ? "passes" : "fails"}`, () => {
    const engine = sharedEngine();
    const tree = formTree("task-form-checked-heading");
    const before = structuredClone(tree);
    const want = drawTree(engine, withoutFormComments(formTree("task-form-checked-heading")));
    expect(want, "the reference draws no comment").not.toContain("&lt;!--");
    expect(draw(engine, tree), "what it draws").toBe(want);
    expect(Bun.deepEquals(tree, before, true), "the keeping check").toBe(kept);
  });
}
